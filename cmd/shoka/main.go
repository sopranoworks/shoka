package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/pprof"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sopranoworks/shoka/internal/adminapi"
	"github.com/sopranoworks/shoka/internal/config"
	"github.com/sopranoworks/shoka/internal/drafts"
	"github.com/sopranoworks/shoka/internal/httplog"
	"github.com/sopranoworks/shoka/internal/identity"
	"github.com/sopranoworks/shoka/internal/libconfig"
	"github.com/sopranoworks/shoka/internal/metrics"
	"github.com/sopranoworks/shoka/internal/notify"
	"github.com/sopranoworks/shoka/internal/scopeclean"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/internal/storage/filelock"
	"github.com/sopranoworks/shoka/internal/storage/walworker"
	"github.com/sopranoworks/shoka/internal/tools"
	"github.com/sopranoworks/shoka/internal/ui"
	"github.com/sopranoworks/shoka/internal/version"
	"github.com/sopranoworks/shoka/internal/watchdog"
	"github.com/sopranoworks/shoka/internal/webhooks"
	"github.com/sopranoworks/shoka/pkg/applog"
	"github.com/sopranoworks/shoka/pkg/auth"
	"github.com/sopranoworks/shoka/pkg/authapi"
	"github.com/sopranoworks/shoka/pkg/mcpserve"
	"github.com/sopranoworks/shoka/pkg/oauth"
	"github.com/sopranoworks/shoka/pkg/oauthstore"
	"github.com/sopranoworks/shoka/pkg/reqtrace"
	"github.com/sopranoworks/shoka/pkg/serverurl"
	"github.com/sopranoworks/shoka/pkg/uiws"
	"github.com/sopranoworks/shoka/pkg/userstore"
	"github.com/sopranoworks/shoka/pkg/webspa"
	"github.com/sopranoworks/shoka/server"
	"golang.org/x/sync/errgroup"
)

// boolPtr returns a pointer to b, for filling pointer-valued option/config fields.
func boolPtr(b bool) *bool { return &b }

func main() {
	// Subcommand dispatch: `shoka project ...` / `shoka wal ...` / `shoka snapshot ...`
	// run the CLI; anything else (flags or nothing) runs the server.
	if len(os.Args) >= 2 {
		switch os.Args[1] {
		case "project", "wal", "snapshot":
			if err := runCLI(os.Args[1:]); err != nil {
				fmt.Fprintln(os.Stderr, "error:", err)
				os.Exit(1)
			}
			return
		}
	}

	showVersion := flag.Bool("version", false, "Print the Shoka version and exit without starting the server.")
	configPath := flag.String("config", "shoka.yaml", "Path to configuration file")
	configCheck := flag.Bool("config-check", false, "Load and validate the config (strict — unknown/misplaced keys are errors), print 'config OK' or the exact error, and EXIT without starting the server or binding any port (Apache configtest-style).")
	profileAddr := flag.String("profile-addr", "", "If set, serve net/http/pprof on this loopback address (e.g. localhost:9060). Empty disables profiling.")
	// B-28 password recovery (case 2): operator-local account recovery as a SERVER
	// STARTUP MODE (the MySQL --init-file model — act, then EXIT without serving; NOT
	// --skip-grant-tables, no auth-disabled window). The new password is prompted on the
	// TTY/stdin, NEVER passed as a flag value. Runs only with the server stopped (the
	// userstore is single-writer). Authorization = whoever can start the server binary.
	resetPassword := flag.String("reset-password", "", "Operator-local recovery: reset this account's password (prompted on the TTY — never an argument), then EXIT without serving. Run with the server stopped.")
	clearTOTP := flag.String("clear-2fa", "", "Operator-local recovery: clear this account's two-factor (TOTP), then EXIT without serving. Run with the server stopped.")
	flag.Parse()

	// --version: print and exit without loading config or binding a port.
	if *showVersion {
		fmt.Printf("shoka %s\n", version.Version)
		return
	}

	// B-58 config dry-run: validate the config and exit, binding no port and starting
	// no server, so the operator can confirm a config (including a key's placement)
	// BEFORE a restart instead of discovering a silent miss by trial-connect.
	if *configCheck {
		if err := runConfigCheck(*configPath, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "config check failed:", err)
			os.Exit(1)
		}
		return
	}

	cfg, err := config.Load(*configPath)
	if err != nil {
		log.Fatalf("failed to load config: %v", err)
	}

	// B-66: resolve WHERE log output goes (the destination), defaulting to stderr.
	// slog.New already writes to any io.Writer; this selects which one from config
	// (stderr unchanged, or a bounded file). Fail loud on an unopenable destination
	// rather than silently falling back to stderr (B-58 fail-loud stance).
	logDest, err := openLogDestination(cfg.Server.Log)
	if err != nil {
		log.Fatalf("failed to open log destination: %v", err)
	}
	logger, err := applog.New(cfg.Server.Log.Level, cfg.Server.Log.Format, logDest.Writer)
	if err != nil {
		log.Fatalf("failed to initialize logger: %v", err)
	}
	slog.SetDefault(logger)
	// Closed last (registered before s.Close/stop) so every shutdown log line —
	// including "servers shut down gracefully" — still reaches the destination.
	defer logDest.Close()

	// B-28 password recovery (case 2): the operator-local reset startup mode. It opens
	// the userstore directly, resets/clears the named account (password prompted on the
	// TTY/stdin — never argv), and EXITS WITHOUT SERVING — no listener is bound, and no
	// auth-disabled window is opened (the --init-file model). It must run with the server
	// stopped (bbolt single-writer); a held lock yields a "stop the server first" error.
	if *resetPassword != "" || *clearTOTP != "" {
		if err := runUserReset(cfg, *resetPassword, *clearTOTP, os.Stdin, logger); err != nil {
			fmt.Fprintln(os.Stderr, "reset failed:", err)
			os.Exit(1)
		}
		return
	}

	// Setup context with signal handling
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// B-66: drive at-least-daily rotation of a file destination (no-op for
	// stderr). Tied to ctx, so it stops on SIGINT/SIGTERM with the rest.
	logDest.StartDailyRotation(ctx, logger)

	// Optional pprof endpoint: default off, loopback-only. Block and mutex
	// profiling rates are enabled only when the flag is set, so production runs
	// pay nothing. (Used by cmd/stress for the storage write-path investigation.)
	if *profileAddr != "" {
		startProfileServer(ctx, *profileAddr, logger, cfg.Server.ShutdownGrace.Std())
	}

	// In-process notification center: records recent storage activity for
	// future consumers (Web UI auto-refresh, drift-rescan triggers). Storage
	// publishes to it on successful writes/deletes/project-creates. It is always
	// constructed; no transport or subscriber API exists yet. The center is
	// reachable for future code via the storage that holds it (s).
	notifyCenter := notify.NewCenter(cfg.Notify.MaxEntries)

	storageOpts := storage.Options{
		FileLock: filelock.Config{
			MaxLeaseDuration: cfg.FileLock.MaxLeaseDuration.Std(),
			ReaperInterval:   cfg.FileLock.ReaperInterval.Std(),
		},
		WALMaxEntries: cfg.WAL.MaxEntries,
		WALWorker: walworker.Config{
			MinWorkers:     cfg.WALWorker.MinWorkers,
			MaxWorkers:     cfg.WALWorker.MaxWorkers,
			IdleTimeout:    cfg.WALWorker.IdleTimeout.Std(),
			ScanInterval:   cfg.WALWorker.ScanInterval.Std(),
			BackoffInitial: cfg.WALWorker.BackoffInitial.Std(),
			BackoffMax:     cfg.WALWorker.BackoffMax.Std(),
		},
		NotifyCenter: notifyCenter,
		// Single-user-mode commit identity (the 2026-06-01 identity-config
		// directive). PROVISIONAL — see internal/identity (backlog B-28).
		Identity: identity.Defaults{
			UserName:    cfg.Identity.User.Name,
			UserEmail:   cfg.Identity.User.Email,
			AgentName:   cfg.Identity.AgentDefault.Name,
			AgentWorker: cfg.Identity.AgentDefault.Worker,
		},
		// Deleted-file log (the 2026-06-18 deleted-log directive). No interval — the
		// repair is lazy (two triggers), never a sweep.
		DeletedLog: storage.DeletedLogOptions{
			Enabled:     boolPtr(cfg.Storage.DeletedLog.IsEnabled()),
			RepairDepth: cfg.Storage.DeletedLog.EffectiveRepairDepth(),
			MaxEntries:  cfg.Storage.DeletedLog.EffectiveMaxEntries(),
		},
	}
	s, err := storage.NewFSGitStorageWithOptions(cfg.Storage.BaseDir, storageOpts)
	if err != nil {
		log.Fatalf("failed to initialize storage: %v", err)
	}
	s.SetLogger(logger)
	defer s.Close()

	// The ranking's judge is installed by the librarian configuration's owner, below,
	// along with everything else that configuration determines.
	//
	// It stood here — one call, at startup, with a `judge != nil` beside it reporting
	// whether one was configured. Both were wrong for the same reason: this server
	// reloads its librarian configuration without restarting, so a fact stated once at
	// wiring time is a fact a reload can silently falsify, and an install that happens
	// once at wiring time is an install a reload does not repeat. See internal/libconfig.

	// Blocking startup gate (catalog directive §6): drain the WAL, then open or
	// rebuild every project's catalog and compute its drift state. This MUST
	// complete before either listener accepts a connection, so callers never
	// observe a project mid-initialisation.
	s.StartupInit(ctx)

	// Periodic background drift re-scan (the startup pass above already ran the
	// first one). Disabled when the interval is zero.
	if cfg.Storage.DriftScan.OnStartupEnabled() {
		s.StartDriftScan(ctx, cfg.Storage.DriftScan.Interval.Std())
	}

	// Lost+found worker (the 2026-06-02 directive): a periodic sweep that deletes
	// untracked files matching shoka.disposable and moves the rest to a
	// per-project lost+found area, restoring the tracked-only invariant. Runs
	// after StartupInit so catalogs/states are ready; disabled via config.
	if cfg.Storage.LostFound.IsEnabled() {
		s.StartLostFoundSweep(ctx, cfg.Storage.LostFound.Interval.Std())
	}

	// Index repair worker (the 2026-06-04 I1 directive): the fourth periodic sweep,
	// reconciling each project's derivative index.db with HEAD and rebuilding it
	// from working-tree bytes when stale/missing/corrupt. Runs after StartupInit
	// alongside the other sweeps; disabled via config. No query reads the index yet
	// (the fast path is I2/I3) — this only keeps the substrate warm.
	if cfg.Storage.Index.IsEnabled() {
		s.StartIndexSweep(ctx, cfg.Storage.Index.Interval.Std())
	}

	// Backup snapshot scheduler (B-70 phase 3): a periodic SnapshotScope→PruneSnapshots
	// cycle to the configured output dir. OFF by default; the scope string was
	// validated in config.Validate. StartSnapshotSweep is a no-op when disabled and
	// is tick-only (no immediate snapshot at boot). The same config also backs the
	// on-demand /api/snapshot admin endpoint below.
	backupScope, err := storage.ParseScope(cfg.Storage.Backup.Scope)
	if err != nil {
		log.Fatalf("invalid storage.backup.scope: %v", err)
	}
	backupSweepCfg := storage.SnapshotSweepConfig{
		Enabled:         cfg.Storage.Backup.IsEnabled(),
		Interval:        cfg.Storage.Backup.Interval.Std(),
		OutputDir:       cfg.Storage.Backup.OutputDir,
		Scope:           backupScope,
		RetentionCount:  cfg.Storage.Backup.EffectiveRetentionCount(),
		RetentionMaxAge: time.Duration(cfg.Storage.Backup.RetentionDays) * 24 * time.Hour,
	}
	s.StartSnapshotSweep(ctx, backupSweepCfg)

	notifier := webhooks.New(toWebhookConfigs(cfg.Webhooks))
	notifier.SetLogger(logger)
	s.SetChangeHandler(func(ev storage.ChangeEvent) {
		notifier.Emit(webhookEventFor(ev))
	})

	dm, err := drafts.NewManager(cfg.Storage.BaseDir)
	if err != nil {
		log.Fatalf("failed to initialize draft manager: %v", err)
	}

	uim := ui.NewManager(s, dm, notifyCenter)

	// The owner of the librarian's configuration and of everything derived from it: the
	// embedding's embedder and vector index and the ranking judge. It takes ONE destination,
	// the store.
	libOwner := libconfig.New(*configPath, s, logger)

	// Migration (warn-then-require): a configured librarian block with NO explicit
	// `librarian.enabled` still runs, but says so loudly. Presence-implies-enabled
	// is deprecated; fail-fast deliberately does NOT apply to it, so no existing
	// deployment is broken or delayed by this change.
	if cfg.Librarian.LibrarianInferred() {
		logger.Warn("librarian: the `librarian` block is present but `librarian.enabled` is not set; " +
			"presence-implies-enabled is DEPRECATED. Add `librarian.enabled: true` (or false) to your config. " +
			"A future release will refuse to start without it. Startup connectivity fail-fast applies only to an " +
			"explicitly declared capability, so this server will start even if the backend is unreachable.")
	}

	// DECLARED capabilities are verified SYNCHRONOUSLY, here — before any listener
	// is bound (the Web/MCP/metrics binds all happen further down). A declared
	// capability that cannot be used aborts the start with a non-zero exit and a
	// message naming the cause, rather than serving in a broken state.
	if err := verifyDeclaredCapabilities(ctx, declaredProbes(cfg, libOwner),
		cfg.Librarian.StartupProbeTimeout.Std(), logger, sleepCtx); err != nil {
		// stderr as well as the log: the operator watching a start must see this
		// even when logs go to a file. Nothing has been bound at this point.
		fmt.Fprintln(os.Stderr, "fatal:", err)
		logger.Error("startup aborted: a declared capability is not usable", "error", err.Error())
		os.Exit(1)
	}

	// E2E port reporting (nil in production): when SHOKA_E2E_PORTS_FILE is set, each
	// listener reports its actual OS-assigned port so a ":0" config can be read back
	// (see e2eports.go). Created here so the Server Info provider below and the
	// listeners further down share the one reporter.
	portRep := newPortReporter(logger)

	// Server Info: wire the network endpoint provider for the SERVER_NETWORK_INFO
	// ws op. Prefers each listener's ACTUAL bound port (so a ":0" config shows the
	// real port and a URL) over the configured value, composing a localhost URL
	// when external_url is unset; falls back to config in production (portRep nil).
	uim.SetNetworkInfoProvider(func() []ui.NetworkElement {
		eff := func(name, cfgListen, cfgURL string) (string, string) {
			listen, url := cfgListen, cfgURL
			if p, ok := portRep.port(name); ok {
				listen = fmt.Sprintf(":%d", p)
				if url == "" {
					url = fmt.Sprintf("http://localhost:%d", p)
				}
			}
			return listen, url
		}
		var elements []ui.NetworkElement
		httpListen, httpURL := eff("Web", cfg.Server.HTTP.Listen, cfg.Server.HTTP.ExternalURL)
		elements = append(elements, ui.NetworkElement{
			Label:         "HTTP",
			Protocol:      "https",
			ListenAddress: httpListen,
			ExternalURL:   httpURL,
			Status:        "active",
			Description:   "Web UI and API",
		})
		if cfg.Server.MCP.Plain.Listen != "" {
			desc := "Bearer token authentication"
			if !cfg.Server.MCP.Plain.BearerAuth {
				desc = "No authentication (loopback only)"
			}
			plainListen, plainURL := eff("MCP-plain", cfg.Server.MCP.Plain.Listen, cfg.Server.MCP.Plain.ExternalURL)
			elements = append(elements, ui.NetworkElement{
				Label:         "MCP (plain)",
				Protocol:      "mcp",
				ListenAddress: plainListen,
				ExternalURL:   plainURL,
				Status:        "active",
				Description:   desc,
			})
		}
		if cfg.Server.MCP.OAuth.Listen != "" {
			oauthListen, oauthURL := eff("MCP-oauth", cfg.Server.MCP.OAuth.Listen, cfg.Server.MCP.OAuth.ExternalURL)
			elements = append(elements, ui.NetworkElement{
				Label:         "MCP (OAuth)",
				Protocol:      "mcp",
				ListenAddress: oauthListen,
				ExternalURL:   oauthURL,
				Status:        "active",
				Description:   "OAuth 2.0 (CIMD/DCR/confidential)",
			})
		}
		return elements
	})

	// B-50: "is OAuth active" ≡ the OAuth MCP transport is configured (its listen
	// address is set). The former server.auth.oauth.enabled flag is gone. The
	// per-port listener wiring is phase 2; phase 1 only repoints the reads.
	oauthEnabled := cfg.Server.MCP.OAuth.Listen != ""
	// B-63 §0.1: the advertised client-registration posture is a config switch. Both
	// resolution code paths stay in the binary; only the advertised AS metadata differs.
	discoveryCfg := oauth.DiscoveryConfig{
		ExternalURL:      cfg.Server.MCP.OAuth.ExternalURL,
		RegistrationMode: oauth.RegistrationMode(cfg.Server.MCP.OAuth.RegistrationModeOrDefault()),
		Logger:           logger,
	}
	// authConfig carries ONLY the OAuth MCP transport's concerns — the RFC 9728
	// challenge composer and the token-enforcement closure, both set below when the
	// OAuth port is configured and consumed SOLELY by that port. server.auth's
	// static-bearer/origin policy is deliberately NOT here: it is the Web/non-MCP
	// routes' gate (webAuth, below) and the plain MCP port's bearer source (B-50
	// phase 2). Keeping them apart is what stops the OAuth closure from reaching a
	// Web route (B-50 phase 3 decoupling).
	var authConfig auth.Config
	var authServer *oauth.AuthServer
	var oauthStore *oauthstore.Store
	if oauthEnabled {
		if cfg.Server.MCP.OAuth.ExternalURL == "" {
			logger.Warn("oauth transport configured without server.mcp.oauth.external_url; " +
				"relying on per-request X-Forwarded-* headers to compose the public URL — " +
				"set external_url in production")
		}

		oc := cfg.Server.MCP.OAuth

		// The authorization-server trio (token store + AuthServer + enforcing
		// auth.Config: the RFC 9728 challenge composer and the ValidateToken closure)
		// is built by the promoted oauth.NewSetup — one shared copy of the store-open
		// / dead-series-cleaner / CIMD-verifier / AuthServer / token-enforcement
		// assembly that GitCote independently hand-copied (audit D3). Enabling oauth
		// ENFORCES tokens on the MCP path (it supersedes the static-bearer switch).
		// Service-specific steps (admin wiring, deprecated-key migration, self-issuer)
		// run below on the returned store; no listener serves a request until much
		// later in boot, so the relative order of these boot-time store mutations is
		// immaterial (trust is read live via the store's TrustedDomain).
		setup, serr := oauth.NewSetup(ctx, oauth.SetupConfig{
			StorePath:   filepath.Join(cfg.Storage.BaseDir, "oauth.db"),
			ExternalURL: cfg.Server.MCP.OAuth.ExternalURL,
			// The operator principal stamped on a token once a domain's per-domain
			// consent verifies the submission (B-71 Stage 2e). No global consent
			// secret is wired in.
			BoundPrincipal: oauthstore.Principal{
				Name:  cfg.Identity.User.Name,
				Email: cfg.Identity.User.Email,
			},
			AccessTTL:  oc.AccessTokenTTL.Std(),
			RefreshTTL: oc.RefreshTokenTTL.Std(),
			CodeTTL:    oc.AuthorizationCodeTTL.Std(),
			// Dead-series cleaner (2026-06-15 authz foundation): ON by default; runs
			// one sweep at boot (so restarts more frequent than the interval still
			// purge dead series), then on the ticker.
			Cleaner: oauthstore.CleanerConfig{
				Enabled:  cfg.Storage.OAuthCleaner.IsEnabled(),
				Interval: cfg.Storage.OAuthCleaner.Interval.Std(),
				Logger:   logger,
			},
			Logger: logger,
		})
		if serr != nil {
			log.Fatalf("failed to set up oauth authorization server: %v", serr)
		}
		oauthStore = setup.Store
		authServer = setup.AuthServer
		authConfig = setup.AuthConfig
		defer func() { _ = oauthStore.Close() }()

		// Wire the OAuth connection store into the Web UI manager so the
		// administrator-only OAUTH_LIST/OAUTH_REVOKE management requests can
		// enumerate and revoke connections (B-39 (c)). Admin authorization is enforced
		// by the stage-2 dispatch authzGate (OAUTH_* are admin-level); the former
		// config-admin seam was retired in stage 4.
		uim.SetOAuthStore(oauthStore)

		// B-71 Stage 2e: the static OAuth keys (trusted_client_metadata_domains, consent_credential)
		// are RETIRED as the place-of-configuration — the dynamic "domain" store, managed via the web
		// UI (Settings → OAuth), is the sole source of trust/consent/TTL. The keys remain PARSEABLE
		// for one purpose only: a one-time, marker-guarded migration that seeds the store on a
		// deployment that upgraded but has not yet seeded, so such a deployment is never stranded.
		// After the marker is set they are ignored. Warn the operator to remove them.
		if len(oc.TrustedClientMetadataDomains) > 0 || oc.ConsentCredential != "" {
			logger.Warn("server.auth.oauth.trusted_client_metadata_domains and consent_credential are " +
				"DEPRECATED (B-71 Stage 2e): trusted domains and per-domain consent are now managed in the " +
				"web UI (Settings → OAuth) and held in the dynamic domain store. These keys are consumed only " +
				"once, to migrate a not-yet-seeded deployment; remove them from your config.")
		}
		// The one-time migration: marker-guarded (registrations_seeded_v1). On an already-seeded
		// deployment this is a no-op; on an unseeded upgrade it carries the deprecated keys into the
		// store (each trusted domain becomes a "domain" entry with the consent + finite TTLs), so
		// existing connections keep working WITHOUT the keys after this run.
		if serr := oauthStore.SeedDomainRegistrationsFromDomains(
			oc.TrustedClientMetadataDomains, oc.ConsentCredential,
			oc.AccessTokenTTL.Std(), oc.RefreshTokenTTL.Std(), time.Now(),
		); serr != nil {
			log.Fatalf("failed to seed oauth domain registrations: %v", serr)
		}
		// The store is the source of truth now, so the operational signal is the store's content, not
		// the retired config. With no "domain" entries, no client can connect until the operator adds
		// at least the legitimate connector domain via the web UI.
		if regs, rerr := oauthStore.ListRegistrations(); rerr == nil {
			domains := 0
			for _, e := range regs {
				if e.RegistrationMode == oauthstore.RegistrationModeDomain {
					domains++
				}
			}
			if domains == 0 {
				logger.Warn("oauth enabled with no trusted domains configured; no client can connect " +
					"until at least the legitimate connector domain is added via the web UI (Settings → OAuth)")
			}
		}
		// Token-to-self (B-46b §2.2): the admin-gated OAUTH_ISSUE_SELF action mints
		// a fresh access token for the current-mode operator and shows it once in the
		// Web UI so it can be pasted into the CLI client config. It wraps the same
		// NewSeries primitive /token uses — with the operator principal, the
		// configured TTLs, and the RFC 8707 resource derived per-request exactly as
		// /authorize does — so a CLI token is indistinguishable from any other. All
		// oauth/serverurl/identity wiring stays here in main; the manager only
		// admin-gates and calls. The minted token is never logged on this path.
		uim.SetOAuthSelfIssuer(uiws.OAuthSelfIssuerFunc(func(r *http.Request, name, scope string, accessTTL time.Duration, extraPermissions map[string]any) (string, time.Time, error) {
			base, berr := serverurl.Base(cfg.Server.MCP.OAuth.ExternalURL, r)
			if berr != nil {
				return "", time.Time{}, berr
			}
			// B-71 Stage 4 — the operator's per-issuance FINITE expiry sets the issued token's
			// lifetime. A 0/non-positive choice falls back to the finite global default (never
			// infinite); a chosen positive value bounds BOTH access and refresh so the whole
			// series expires at the chosen time (the CLI uses the access token as a static bearer).
			if accessTTL <= 0 {
				accessTTL = oc.AccessTokenTTL.Std()
			}
			rec, nerr := oauthStore.NewSeries(
				oauthstore.SelfIssuedClientID,
				oauthstore.Principal{Name: cfg.Identity.User.Name, Email: cfg.Identity.User.Email},
				serverurl.ResourceURL(base),
				scope,
				name,
				time.Now(),
				accessTTL,
				accessTTL,
				extraPermissions,
			)
			if nerr != nil {
				return "", time.Time{}, nerr
			}
			return rec.AccessToken, rec.AccessExpiry, nil
		}))
	}
	// The Web/non-MCP routes (/drafts/, /ws/ui, /api/) get their OWN authenticator
	// carrying ONLY server.auth's static-bearer tokens + WS origin policy — never
	// the OAuth ValidateToken closure (B-50 phase 3). An OAuth access token is an
	// MCP-client credential; at HEAD it gated /api/ (the OAuth-wrapped admin route)
	// whenever the OAuth transport was configured, which locked the browser Web-UI
	// recovery dialog out — the latent bug this decoupling fixes. This is the
	// existing server.auth gate the Web routes were always built on, NOT a decision
	// about the Web UI's own auth model (static-bearer vs B-28 user-auth vs open),
	// which stays a separate, deferred question.
	webAuth := auth.New(webAuthConfig(cfg.Server.Auth))
	dm.SetOriginChecker(webAuth.OriginAllowed)
	uim.SetOriginChecker(webAuth.OriginAllowed)

	// Optional Prometheus metrics endpoint: default off, loopback-only (mirrors
	// the pprof endpoint's defaults). Started here — after the UI manager (the
	// notify-drop source) and the oauth store exist — so the collector bridge can
	// see beyond storage. uim is the notify-drop extra; the oauth store joins as a
	// second extra (M3). oauthStore is nil when OAuth is disabled, and a typed-nil
	// *oauthstore.Store boxed into an `any` would NOT be caught by the collector's
	// untyped-nil guard (the interface carries a type, so it is non-nil) — it would
	// wire a non-nil OAuthSource over a nil pointer and panic in Collect. So we drop
	// the nil BEFORE boxing: append the store only when non-nil, leaving the
	// collector's extras loop unchanged. OAuth disabled → no OAuth families.
	if cfg.Metrics.Addr != "" {
		// The subsystem-health adapter joins as a third extra (2026-07-30): it reads
		// only cached status, so a scrape originates no backend call.
		extras := []any{uim, newSubsystemHealthAdapter(libOwner)}
		if oauthStore != nil {
			extras = append(extras, oauthStore)
		}
		startMetricsServer(ctx, cfg.Metrics.Addr, cfg.Server.ShutdownGrace.Std(), s, logger, extras...)
	}

	mcpServer := setupMCPServer(ctx, cfg, s, logger, notifyCenter)

	// The whole configuration is installed, exactly once, through the one call that installs it:
	// whether a judge or an embedding is configured is the owner's answer, read from the
	// configuration it holds.
	libOwner.Apply(ctx, cfg)

	// What the startup probe already established about the embedding role goes to the owner, which is
	// where "is it usable, and how do we know" is answered: a DECLARED embedding passed the probe
	// above, so nothing is asked twice.
	libOwner.SeedStartupHealth(ctx, cfg)

	// The web UI's librarian surface: status, refresh and reload from the config file. ONE
	// collaborator, wired UNCONDITIONALLY, so a server with the tool switched off can still
	// reconfigure its ranking judge or its embedding from the UI.
	uim.SetLibrarian(libOwner)

	// WebUI multi-user login (B-28 stage 1): a server-level user/session store
	// (go-git-free bbolt sibling of oauth.db) backing the /auth/* login surface. It
	// is INDEPENDENT of the OAuth MCP transport — login works whether or not OAuth is
	// enabled — and strictly separate from the MCP token surface (B-50): a session is
	// an opaque cookie, never an OAuth token, and the OAuth ValidateToken closure is
	// never consulted on the Web path.
	totpKey, terr := userstore.ResolveTOTPKey(cfg.Server.Auth.Users.TOTPEncryptionKey, filepath.Join(cfg.Storage.BaseDir, "userstore.key"))
	if terr != nil {
		log.Fatalf("failed to resolve user-store TOTP key: %v", terr)
	}
	userStore, uerr := userstore.Open(filepath.Join(cfg.Storage.BaseDir, "users.db"), totpKey)
	if uerr != nil {
		log.Fatalf("failed to open user store: %v", uerr)
	}
	defer func() { _ = userStore.Close() }()

	// The super-user-only user-management ops (B-28 stage 3) ride /ws/ui, gated at
	// admin level by the stage-2 dispatch gate. Wiring the store enables them.
	uim.SetUserStore(userStore)
	uim.SetRPName(cfg.Server.Auth.WebAuthn.RPDisplayName)

	// Cascade cleanup (B-28 ns/proj management part 1): when a namespace/project is
	// deleted, every grant referencing it by name is purged from user + invite + token
	// scopes, so re-creating the same name never resurrects old access. Wired over the
	// user store and the (optional, possibly-nil) OAuth store; storage drives it from
	// inside DeleteProject/DeleteNamespace via the ScopeCleaner interface.
	s.SetScopeCleaner(scopeclean.New(userStore, oauthStore))

	// Bind the Web listener BEFORE building the WebAuthn engine. This is the
	// startup reorder: an E2E ":0" config cannot know its port until bind time, so
	// the origin a passkey ceremony will present (http://localhost:<port>) is
	// unknowable ahead of the bind. Binding first lets the WebAuthn engine be
	// configured with the ACTUAL bound origin. In production this is a behavioural
	// no-op: the port is fixed and known from config, rp_origins is set explicitly
	// (see the derive gate below), and nothing here is derived — binding a few
	// lines earlier holds the same socket, just sooner (and fails fast on a bind
	// error, as before). onBound reports "Web" exactly once, here.
	webLn, err := bindListener("Web", cfg.Server.HTTP.Listen, portRep.onBound)
	if err != nil {
		log.Fatalf("failed to bind Web listener: %v", err)
	}

	// WebAuthn engine: built only when a canonical rp_id is configured (the
	// per-deployment "passkeys on" choice). Empty rp_id ⇒ nil ⇒ passkeys disabled
	// while the password+TOTP floor still works (incl. a bare internal-IP deployment
	// that cannot host a WebAuthn RP ID). rp_id/origins live ONLY in config.
	//
	// rp_origins derivation (E2E ONLY): when passkeys are on but rp_origins was
	// left empty AND the server is in E2E port-reporting mode, derive the origins
	// from the bound web port (deriveWebAuthnOrigins returns nil for a nil
	// reporter, i.e. production). This is the only value in auth construction that
	// depends on the bound port; it NEVER overrides a configured rp_origins (the
	// len==0 guard), so a real deployment with concrete rp_origins is untouched.
	rpOrigins := cfg.Server.Auth.WebAuthn.RPOrigins
	var webAuthn *webauthn.WebAuthn
	if cfg.Server.Auth.WebAuthn.Enabled() {
		if len(rpOrigins) == 0 {
			if derived := portRep.deriveWebAuthnOrigins(webLn.Addr()); derived != nil {
				rpOrigins = derived
				portRep.setWebAuthnOrigins(derived)
				logger.Info("e2e: derived WebAuthn rp_origins from bound web port", "origins", derived)
			}
		}
		webAuthn, err = webauthn.New(&webauthn.Config{
			RPID:          cfg.Server.Auth.WebAuthn.RPID,
			RPDisplayName: cfg.Server.Auth.WebAuthn.RPDisplayName,
			RPOrigins:     rpOrigins,
		})
		if err != nil {
			log.Fatalf("failed to configure WebAuthn: %v", err)
		}
	}
	authHandler := authapi.New(authapi.Config{
		Users:              userStore,
		WebAuthn:           webAuthn,
		RPDisplayName:      cfg.Server.Auth.WebAuthn.RPDisplayName,
		SessionTTL:         cfg.Server.Auth.Users.SessionTTL.Std(),
		AllowFirstRunAdmin: cfg.Server.Auth.Users.FirstRunAdminAllowed(),
		Logger:             logger,
	})

	webHandler, err := setupWebHandler(s, dm, uim, webAuth, authHandler, backupSweepCfg)
	if err != nil {
		log.Fatalf("failed to setup web handler: %v", err)
	}

	g, ctx := errgroup.WithContext(ctx)

	// Web Server. reqtrace is the outermost layer (B-53): the Web listener is NOT
	// wrapped by httplog, so without this its routes (/api, /ws/ui, /drafts, /) had
	// no entry-to-exit trace at all. The surface label is a fixed category, never the
	// listen address.
	dumpHTTP := cfg.Server.Debug.DumpHTTP
	tracedWeb := tracedHandler(logger, "web", dumpHTTP, webHandler)
	g.Go(func() error {
		// Web already bound above (before the WebAuthn engine); serve on it. Its
		// port was reported via portRep.onBound at bind time, so it is not
		// re-reported here.
		return serveListener(ctx, "Web", webLn, cfg.Server.HTTP.TLS, tracedWeb, logger, cfg.Server.ShutdownGrace.Std())
	})

	// MCP transports (B-50 phase 2): open up to two MCP listeners over ONE shared
	// mcpServer, selected by config PRESENCE (Validate guarantees at least one is
	// set). Each opened port gets its OWN StreamableHTTPHandler instance, so a
	// Mcp-Session-Id minted on one port is unknown on the other (per-port session
	// maps — defense-in-depth; the OAuth middleware re-validates every request
	// regardless). Stateful mode (the SDK default) is required: it validates the
	// Mcp-Session-Id header and returns 404 for an unknown/stale id, which is how a
	// client recovers after a restart. The handler is path-agnostic, so the
	// documented /mcp endpoint is just one path it serves (see
	// docs/contracts/mcp-v1.md § Transport). Init stays SINGLE — one storage/
	// catalog/index, one notifyCenter, one mcpServer, one subscription-manager +
	// reaper — shared by both legs; duplicating any of them is the only way to
	// introduce a cross-transport race. No MCP TLS: Shoka terminates none; both
	// ports sit behind an external TLS-terminating reverse proxy.
	// SessionTimeout reaps sessions that go idle (no client->server POST) for the
	// configured duration, freeing their entry in each handler's session map. It is
	// the SDK's idle timer — reset by every request, so an active or legitimately
	// idle-but-alive session is never cut — and bounds only ABANDONED connections
	// (see config.MCPConfig.SessionTimeout; applyDefaults resolves unset to 72h).
	// Both handlers get the same value.
	// Construction goes through pkg/mcpserve rather than the SDK directly: the
	// handler and its per-request identity plumbing are shared with the other
	// Shoka-family MCP servers, so the stale-principal fix lands once for all of
	// them instead of being re-derived per service (which is how that defect spread
	// in the first place).
	mcpSessionTimeout := cfg.Server.MCP.SessionTimeout.Std()
	//
	// Each MCP listener also serves the shoka-cli upload route (ui.UploadRoutePrefix) beside
	// the MCP handler. It is not an MCP tool and does not pass through the MCP handler, whose
	// 4 MiB request body cap would otherwise bound every file; it sits behind the same
	// per-listener authenticator as /mcp, so the CLI's one endpoint and one bearer reach it.
	newMCPHandler := func(leg string) http.Handler {
		return withUploadRoute(mcpserve.StampLeg(leg, mcpserve.NewHandler(mcpServer, mcpserve.Options{
			Logger:         logger,
			SessionTimeout: mcpSessionTimeout,
		})), uim.ServeUpload)
	}

	// Authenticators are built here, ahead of the listeners, because the MCP
	// principal middleware needs every leg's credential policy: it re-derives the
	// caller's identity per request from the credential the request carries, and can
	// only do that for legs it knows about.
	mcpLegs := map[string]mcpserve.LegResolver{}
	var plainAuth, oauthAuth *auth.Authenticator
	if cfg.Server.MCP.Plain.Listen != "" {
		if cfg.Server.MCP.Plain.BearerAuth {
			plainAuth = auth.New(auth.Config{Enabled: true, Tokens: cfg.Server.Auth.Tokens})
		} else {
			plainAuth = auth.New(auth.Config{}) // disabled → allows all (loopback use)
		}
		mcpLegs[legPlain] = plainAuth
	}
	if cfg.Server.MCP.OAuth.Listen != "" {
		oauthAuth = auth.New(auth.Config{
			ResourceMetadataURL: authConfig.ResourceMetadataURL,
			ValidateToken:       authConfig.ValidateToken,
			Logger:              logger,
		})
		mcpLegs[legOAuth] = oauthAuth
	}
	// Registered LAST so it runs FIRST: the SDK wraps each newly-added receiving
	// middleware around the existing chain, so this executes ahead of the authz gate
	// installed in setupMCPServer — which is required, since that gate reads the
	// principal this middleware refreshes.
	mcpServer.AddReceivingMiddleware(mcpserve.PrincipalMiddlewareByLeg(mcpLegs))

	// Plain (internal) transport: static-bearer iff bearer_auth (validated against
	// server.auth.tokens), else unauthenticated loopback use. Never OAuth — no
	// discovery/AS surface, no token enforcement closure.
	if cfg.Server.MCP.Plain.Listen != "" {
		plainSettings := config.ServerSettings{
			Listen:      cfg.Server.MCP.Plain.Listen,
			ExternalURL: cfg.Server.MCP.Plain.ExternalURL,
		}
		// reqtrace outermost (B-53): one correlation id per request, raw-inbound entry
		// record, and response record (status+reason+route) — shared by httplog/auth's
		// lines via the context id.
		plainHandler := tracedHandler(logger, "mcp-plain", dumpHTTP,
			httplog.Middleware(logger)(plainAuth.Middleware(reqtrace.Route("mcp-dispatch", newMCPHandler(legPlain)))))
		g.Go(func() error {
			return runServer(ctx, "MCP-plain", plainSettings, plainHandler, logger, portRep.onBound, cfg.Server.ShutdownGrace.Std())
		})
	}

	// OAuth (external) transport: PURE OAuth — the OAuth-enforcing authenticator
	// (the ValidateToken closure over oauthStore.Lookup) behind a per-listener mux
	// that also mounts the discovery documents + the /authorize + /token endpoints
	// unauthenticated (they must be reachable before a token exists). It never
	// accepts a static bearer. Opened iff oauth.listen is set — which is exactly
	// oauthEnabled, so authServer and the authConfig closures below are non-nil.
	if cfg.Server.MCP.OAuth.Listen != "" {
		oauthSettings := config.ServerSettings{
			Listen:      cfg.Server.MCP.OAuth.Listen,
			ExternalURL: cfg.Server.MCP.OAuth.ExternalURL,
		}
		// reqtrace outermost (B-53): correlates the discovery / /authorize / /token /
		// MCP lines under one per-request id and adds the entry + response records — so
		// the live token-bearing initialize that 401s on path=/ is traceable end to end.
		oauthHandler := tracedHandler(logger, "mcp-oauth", dumpHTTP,
			httplog.Middleware(logger)(oauth.ListenerHandler(discoveryCfg, authServer, newMCPHandler(legOAuth), oauthAuth, "mcp-dispatch")))
		g.Go(func() error {
			return runServer(ctx, "MCP-oauth", oauthSettings, oauthHandler, logger, portRep.onBound, cfg.Server.ShutdownGrace.Std())
		})
	}

	// Operator-facing startup posture (B-50 phase 4): one line per opened surface
	// stating PRESENCE + AUTH POSTURE as categories, so the operator confirms the
	// deployment topology at a glance — important now that auth is split across
	// ports (an externally-reachable plain port left unauthenticated should be
	// visible here). Confidentiality is LOAD-BEARING: these lines carry ONLY
	// categories — never a listen address, port, host, domain, external_url, token,
	// or consent credential. (runServer logs the bind address separately; the lines
	// here are deliberately address-free and add no new address exposure.)
	for _, p := range describeStartupPostures(cfg) {
		if p.Policy != "" {
			logger.Info("startup transport posture", "surface", p.Surface, "auth", p.Auth, "policy", p.Policy)
		} else {
			logger.Info("startup transport posture", "surface", p.Surface, "auth", p.Auth)
		}
	}

	// B-57: make the verbatim HTTP-dump switch (server.debug.dump_http, B-56) state
	// VISIBLE at startup, so the operator confirms at a glance whether the dump is ON
	// without a trial connect — the gap that left B-56 "tests green, live silent" was
	// that the switch was undiscoverable and its state invisible. A bool only; never an
	// address or secret. When enabled=true the live log emits `http request dump` /
	// `http response dump` per request on all three surfaces, correlated by request_id.
	logger.Info("startup http dump", "enabled", dumpHTTP)

	if err := g.Wait(); err != nil && !errors.Is(err, context.Canceled) {
		logger.Error("server error", "error", err)
		os.Exit(1)
	}

	// Drain any in-flight webhook deliveries before exiting.
	notifier.Wait()

	logger.Info("servers shut down gracefully")
}

// openLogDestination maps the log config onto an applog.Destination: stderr by
// default (unchanged), or a bounded lumberjack-backed file. The mapping lives
// here (cmd/shoka already depends on both config and applog) so pkg/applog
// stays decoupled from internal/config. Validation has already rejected an
// unknown output or a file output with no path (config.Validate), so this only
// builds the writer; it does not re-validate.
func openLogDestination(c config.LogConfig) (*applog.Destination, error) {
	switch c.Output {
	case "", "stderr":
		return applog.Stderr(), nil
	case "file":
		rotateDaily := true // default: rotate at least daily even with no size pressure
		if c.File.RotateDaily != nil {
			rotateDaily = *c.File.RotateDaily
		}
		return applog.OpenFile(applog.FileConfig{
			Path:        c.File.Path,
			MaxSizeMB:   c.File.MaxSizeMB,
			MaxBackups:  c.File.MaxBackups,
			MaxAgeDays:  c.File.MaxAgeDays,
			Compress:    c.File.Compress,
			RotateDaily: rotateDaily,
		})
	default:
		return nil, fmt.Errorf("invalid log output %q (want stderr|file)", c.Output)
	}
}

func toWebhookConfigs(in []config.WebhookConfig) []webhooks.Config {
	out := make([]webhooks.Config, 0, len(in))
	for _, w := range in {
		out = append(out, webhooks.Config{
			Name:   w.Name,
			URL:    w.URL,
			Events: w.Events,
			Secret: w.Secret,
		})
	}
	return out
}

// llmConfig maps the Shoka config's llm block to the pkg/librarian/llm seam
// config (the API key is not carried — the SDK reads it from the environment).
// llmConfig stood here and is gone (2026-08-28). It was a fourth derivation of the
// librarian's LLM configuration — the file's values, without the web UI's persisted
// overrides folded in — read by the status card and by the startup capability probe. Both
// ask internal/libconfig.Owner.Resolve now, which is the one statement of what a librarian
// block means.

// setupMCPServer builds the MCP server and registers its tools. ask_the_librarian is registered
// here when the librarian is active and cannot be added live: a reload reconfigures the
// embedding and the ranking judge, never the tool's registration.
func setupMCPServer(ctx context.Context, cfg *config.Config, s *storage.FSGitStorage, logger *slog.Logger, notifyCenter *notify.Center) *mcp.Server {
	mcpServer := mcp.NewServer(
		&mcp.Implementation{
			Name:    "shoka",
			Version: version.Version,
		},
		&mcp.ServerOptions{Logger: logger},
	)

	// Core-first tools/list ordering (B-49 fix-1): the SDK emits tools/list sorted
	// alphabetically by name with no ordering hook; this receiving middleware
	// reorders the response so the core read/write tools appear first. It touches
	// only the listing order — registration and tools/call dispatch are unaffected.
	mcpServer.AddReceivingMiddleware(tools.CoreFirstToolsMiddleware())

	// The end of every MCP session (the idle reap included) writes one INFO line.
	mcpserve.WatchSessionEnds(mcpServer, logger)

	// Authorization choke point (2026-06-15 authz foundation): one receiving
	// middleware through which EVERY tools/call flows, so authz lives in a single
	// place rather than scattering across handlers as tools grow. It reads the
	// principal (already on ctx from the auth middleware) and the call's namespace/
	// project, and applies the scope grant. *-pass today (every token is Scope "*"),
	// with a dormant-but-tested else-branch that enforces a future pre-issued scoped
	// token automatically. It no-ops for non-tools/call methods.
	mcpServer.AddReceivingMiddleware(tools.AuthzMiddleware())

	// The watchdog (2026-11-23, a write that never answers): one bound, the request timeout
	// the server already applies to a call (librarian.request_timeout, resolved by
	// applyDefaults whether or not any model feature is on). A tool call in flight, an index
	// write transaction or a file lock held longer than that is logged once at WARN with the
	// holder, every call in flight, and the stacks of every goroutine; nothing is cancelled.
	// The same bound is how long a write waits for its turn at an index's write transaction
	// before it answers and leaves the index to the repair sweep. Installed last, so it
	// wraps every other middleware and a call is in flight from the moment it is dispatched.
	holdBound := cfg.Librarian.RequestTimeout.Std()
	s.SetIndexBusyBound(holdBound)
	inflight := watchdog.NewRegistry()
	mcpServer.AddReceivingMiddleware(watchdog.Middleware(inflight))
	go watchdog.Run(ctx, watchdog.Config{
		Bound:  holdBound,
		Logger: logger,
		Calls:  inflight,
		Sources: []watchdog.Source{
			func() []watchdog.Holder {
				var hs []watchdog.Holder
				for _, h := range s.IndexWriteHolds() {
					hs = append(hs, watchdog.Holder{Kind: "index_write", Project: h.Project, Detail: h.Label, Since: h.Since})
				}
				return hs
			},
			func() []watchdog.Holder {
				var hs []watchdog.Holder
				for _, l := range s.FileLeases() {
					hs = append(hs, watchdog.Holder{Kind: "file_lock", Detail: l.Path, Session: l.SessionID, Since: l.AcquiredAt})
				}
				return hs
			},
		},
	})

	// Scoped MCP change notifications (B-45b): the subscribe/unsubscribe tools let
	// an MCP client (e.g. an automation watcher) receive notifications/message for
	// external file changes under a subscribed namespace/project/path pattern,
	// reusing notifyCenter and its built-in sender-exclusion. Registered alongside
	// the file tools; the reaper drops subscriptions for sessions that disconnect.
	subMgr := tools.NewSubscriptionManager(notifyCenter, s, logger)
	// Every tool returns text only (docs/contracts/mcp-v1.md, "Result forms"); scrub takes the
	// server's data path out of an error before the caller sees it.
	scrub := tools.ErrorScrubber(cfg.Storage.BaseDir)

	mcp.AddTool(mcpServer, &mcp.Tool{
		Name:        "get_server_info",
		Description: "Get information about the server's public URL and configuration. Lines: `http ADDR`, `mcp ADDR`, `storage DIR`, then `external_url`, `wal_pending`, `wal_oldest_entry_age_s` and `wal_write_disabled` only when set.",
	}, tools.LoggedTool(logger, "get_server_info", tools.TextOnly(scrub, tools.GetServerInfoHandler(cfg, s), tools.RenderServerInfo)))

	mcp.AddTool(mcpServer, &mcp.Tool{
		Name:        "create_project",
		Description: "Create a new project with Git initialization",
	}, tools.LoggedTool(logger, "create_project", tools.TextOnly(scrub, tools.CreateProjectHandler(s), tools.RenderCreateProject)))

	mcp.AddTool(mcpServer, &mcp.Tool{
		Name:        "list_projects",
		Description: "List all projects in a namespace. One `namespace/project` per line.",
	}, tools.LoggedTool(logger, "list_projects", tools.TextOnly(scrub, tools.ListProjectsHandler(s), tools.RenderListProjects)))

	mcp.AddTool(mcpServer, &mcp.Tool{
		Name:        "read_file",
		Description: "Read a file from a project. Returns `etag HASH`, a blank line, then the file text as it is.",
	}, tools.LoggedTool(logger, "read_file", tools.TextOnly(scrub, tools.ReadFileHandler(s), tools.RenderReadFile)))

	mcp.AddTool(mcpServer, &mcp.Tool{
		Name:        "write_file",
		Description: "Create a new file OR overwrite an existing one, as one atomic Git commit (the prior content stays recoverable via get_history / read_file_at_version). Writing to an existing path replaces it; there is no separate delete needed. if_match is an OPTIONAL optimistic-concurrency guard: omit it and the overwrite always proceeds; pass the file's current etag (from read_file) and the write is rejected with a conflict if the file has changed since. Fails if the project does not exist. content is the file's text itself - this tool cannot read a file from the caller's machine; to put a local file into a project, run `shoka-cli file add` where a shell is available. Answers `written PATH` or `replaced PATH` (the path held a file), then `etag HASH`.",
	}, tools.LoggedTool(logger, "write_file", tools.TextOnly(scrub, tools.WriteFileHandler(s), tools.RenderWriteFile)))

	mcp.AddTool(mcpServer, &mcp.Tool{
		Name:        "delete_file",
		Description: "Delete a file from a project with atomic Git commit",
	}, tools.LoggedTool(logger, "delete_file", tools.TextOnly(scrub, tools.DeleteFileHandler(s), tools.RenderDeleteFile)))

	mcp.AddTool(mcpServer, &mcp.Tool{
		Name:        "append_to_file",
		Description: "Insert text into a file without resending the whole file: append at end (default) or insert before/after a unique anchor string. Server-side splice on the file's faithful bytes under the per-file lock; same atomic Git commit and if_match etag as write_file. For large append-mostly files (backlog, journal) this sends only the changed span. Answers `appended PATH`, then `etag HASH`.",
	}, tools.LoggedTool(logger, "append_to_file", tools.TextOnly(scrub, tools.AppendToFileHandler(s), tools.RenderAppendToFile)))

	mcp.AddTool(mcpServer, &mcp.Tool{
		Name:        "patch_file",
		Description: "Replace a single unique occurrence of old_string with new_string (str_replace-style; the server never guesses — zero or multiple matches are an error). Server-side splice on the file's faithful bytes under the per-file lock; same atomic Git commit and if_match etag as write_file. Sends only the changed span, not the whole file. Answers `patched PATH`, then `etag HASH`.",
	}, tools.LoggedTool(logger, "patch_file", tools.TextOnly(scrub, tools.PatchFileHandler(s), tools.RenderPatchFile)))

	mcp.AddTool(mcpServer, &mcp.Tool{
		Name:        "move_file",
		Description: "Rename or move a file within a project as a single atomic Git commit: a pure, history-preserving rename. It does not rewrite Markdown links that point at the file. Answers `moved FROM -> TO`, then `etag HASH`.",
	}, tools.LoggedTool(logger, "move_file", tools.TextOnly(scrub, tools.MoveFileHandler(s), tools.RenderMoveFile)))

	mcp.AddTool(mcpServer, &mcp.Tool{
		Name:        "copy_file",
		Description: "Copy a file from one namespace/project to another (or within the same project). Useful for using templates or correcting misplaced writes. Does NOT overwrite — fails if the destination path already exists. Does NOT delete the source (this is copy, not move). No destructive side effects. Answers `copied FROM -> TO`, then `etag HASH`.",
	}, tools.LoggedTool(logger, "copy_file", tools.TextOnly(scrub, tools.CopyFileHandler(s), tools.RenderCopyFile)))

	mcp.AddTool(mcpServer, &mcp.Tool{
		Name:        "list_files",
		Description: "List files in a project path. Rows, in directory order: `NAME  MODIFIED` (a directory's name ends in `/`; MODIFIED is the working-tree modification time, UTC to the second); with include_summaries each file is followed by its heading and its frontmatter as `  heading TEXT` and `  KEY: VALUE` lines.",
	}, tools.LoggedTool(logger, "list_files", tools.TextOnly(scrub, tools.ListFilesHandler(s), tools.RenderListFiles)))

	mcp.AddTool(mcpServer, &mcp.Tool{
		Name:        "get_history",
		Description: "Get Git commit history for a project or file, newest first. Rows: `HASH12 DATE OP AUTHOR | SUBJECT` (DATE keeps the offset it was authored in; OP is write, delete or move, `-` when the commit names none; AUTHOR is quoted when it holds a space). `since` is an RFC3339 timestamp or a commit hash (12 characters or more).",
	}, tools.LoggedTool(logger, "get_history", tools.TextOnly(scrub, tools.GetHistoryHandler(s), tools.RenderGetHistory)))

	mcp.AddTool(mcpServer, &mcp.Tool{
		Name:        "read_file_at_version",
		Description: "Read a file at a specific Git commit; the hash is a full hash or a unique prefix of at least 12 characters. Returns the file text as it was, with no header.",
	}, tools.LoggedTool(logger, "read_file_at_version", tools.TextOnly(scrub, tools.ReadFileAtVersionHandler(s), tools.RenderReadFileAtVersion)))

	mcp.AddTool(mcpServer, &mcp.Tool{
		Name:        "get_diff",
		Description: "Diff two explicit versions of a SINGLE file (Shoka commits one file per commit), returning a per-hunk diff. Pass from_hash and to_hash as commit hashes from get_history (a full hash or a unique prefix of at least 12 characters). Lines: `STATUS PATH` (modified, added or deleted), then each hunk as `@@ -OLDSTART,OLDLINES +NEWSTART,NEWLINES @@` followed by its lines prefixed with a space (unchanged), `-` (removed) or `+` (added); `binary` or `suppressed REASON` (too_large, timeout) stands in for a diff that was not made.",
	}, tools.LoggedTool(logger, "get_diff", tools.TextOnly(scrub, tools.GetDiffHandler(s), tools.RenderGetDiff)))

	mcp.AddTool(mcpServer, &mcp.Tool{
		Name:        "read_summary",
		Description: "Get a context-efficient summary of a Markdown file without its full body. Lines: `etag`, `size`, `modified`, `heading`, the frontmatter as `KEY: VALUE` lines, then `excerpt TEXT` (continuation lines indented two spaces).",
	}, tools.LoggedTool(logger, "read_summary", tools.TextOnly(scrub, tools.ReadSummaryHandler(s), tools.RenderReadSummary)))

	mcp.AddTool(mcpServer, &mcp.Tool{
		Name:        "list_files_since",
		Description: "List files changed after a given RFC3339 timestamp or commit hash (12 characters or more), with each file's change kind. Rows: `KIND HASH12 PATH` (added, modified or deleted; the hash is the commit of that change).",
	}, tools.LoggedTool(logger, "list_files_since", tools.TextOnly(scrub, tools.ListFilesSinceHandler(s), tools.RenderListFilesSince)))

	mcp.AddTool(mcpServer, &mcp.Tool{
		Name:        "search_files",
		Description: "Search a project's files by filename, content, or both, returning matches with context snippets. Default mode 'exact' is case-insensitive SUBSTRING search: it asks whether a file contains your query as one literal phrase, so a multi-word query usually finds nothing. With mode:'hybrid' the query's TERMS are scored too (BM25) and semantically similar files are returned as well, which is what makes a multi-word or natural-language query work. Each hybrid result is labeled match: 'exact'|'semantic'|'lexical'|'both' and carries a cosine 'similarity' (computed for every result, including exact matches — never a fake 1.0) and a 'lexical' term score, so a caller can tell 'contains my words' from 'is about my question'. Results are ranked by fusing those two signals; substring matches are never dropped. Hybrid degrades to exact+term matches (a `degraded` line) when the embedding backend is unavailable. Rows: `PATH[:LINE] MATCH sim S bm25 B` with the snippet on the lines after it, indented two spaces (LINE is 0-based; the other fields appear only when they apply); then `spread`, `degraded`, `notice`, `truncated` and `unindexed N` lines only when set, or `no matches`.",
	}, tools.LoggedTool(logger, "search_files", tools.TextOnly(scrub, tools.SearchFilesHandler(s), tools.RenderSearchFiles)))

	mcp.AddTool(mcpServer, &mcp.Tool{
		Name:        "list_deleted",
		Description: "List a project's currently-deleted files, a cheap read of the deleted-file log. Admin-only. Pair with revive_file to restore one. Rows: `PATH DELETED_AT HASH12` (UTC to the second; the hash is the deleting commit).",
	}, tools.LoggedTool(logger, "list_deleted", tools.TextOnly(scrub, tools.ListDeletedHandler(s), tools.RenderListDeleted)))

	mcp.AddTool(mcpServer, &mcp.Tool{
		Name:        "revive_file",
		Description: "Restore a deleted file by re-creating its last content as a NEW commit (forward-only; history is preserved). Pass the path from list_deleted; from_commit optionally overrides the deletion commit. Optional if_match makes the revive conditional (rejected with a conflict if the target changed since); to require the file is still deleted, pass the empty-content etag — omit if_match for a blind revive. Admin-only. Errors clearly if git no longer has the deletion (cap eviction or external history rewrite).",
	}, tools.LoggedTool(logger, "revive_file", tools.TextOnly(scrub, tools.ReviveFileHandler(s), tools.RenderReviveFile)))

	mcp.AddTool(mcpServer, &mcp.Tool{
		Name:        "restore_file_at_version",
		Description: "Restore a file's content to a past commit as a NEW forward commit (history is never rewritten; this is not git revert). Pass commit_hash from get_history (a full hash or a unique prefix of at least 12 characters). Idempotent: if the file's current content already matches that version, nothing is written and the answer is `unchanged PATH: already matches HASH12`; otherwise a new commit is made and the answer is `restored PATH to HASH12`, then `etag HASH`. Optional if_match (an etag from read_file) makes it conditional — rejected with a conflict if the file changed since, instead of overwriting; omit it for a blind restore. if_match is ignored on the no-op path (already at that version). Works on a live OR currently-deleted file (restoring a deleted file un-deletes it forward-only). Requires write access.",
	}, tools.LoggedTool(logger, "restore_file_at_version", tools.TextOnly(scrub, tools.RestoreFileAtVersionHandler(s), tools.RenderRestoreFile)))

	mcp.AddTool(mcpServer, &mcp.Tool{
		Name:        "recover_project",
		Description: "Recover a project stuck in a 'corrupted' (uncommitted working-tree drift) state by re-syncing its write-path baseline to the ACTUAL on-disk git HEAD and clearing a FALSE corrupted flag. Non-destructive: it neither commits nor discards working-tree content. Use it when a project went corrupted after an external git HEAD move (a host 'git reset', an out-of-band 'git add' landing/revert) even though the working tree is clean — writes are re-enabled. A project with GENUINE uncommitted drift stays corrupted (the response says so); resolve that from the Web UI recover action (accept-working-tree to adopt, accept-head to discard).",
	}, tools.LoggedTool(logger, "recover_project", tools.TextOnly(scrub, tools.RecoverProjectHandler(s), tools.RenderRecoverProject)))

	mcp.AddTool(mcpServer, &mcp.Tool{
		Name:        "delete_project",
		Description: "Permanently delete an ENTIRE project — its working tree, git history, and derivative state — distinct from delete_file (which removes one file). DESTRUCTIVE and irreversible. Requires admin on the target namespace.",
	}, tools.LoggedTool(logger, "delete_project", tools.TextOnly(scrub, tools.DeleteProjectHandler(s), tools.RenderDeleteProject)))

	mcp.AddTool(mcpServer, &mcp.Tool{
		Name:        "create_namespace",
		Description: "Create an explicit, empty namespace that is listed even with zero projects and survives deleting its last project. Requires a super-user.",
	}, tools.LoggedTool(logger, "create_namespace", tools.TextOnly(scrub, tools.CreateNamespaceHandler(s), tools.RenderCreateNamespace)))

	mcp.AddTool(mcpServer, &mcp.Tool{
		Name:        "delete_namespace",
		Description: "Permanently delete an EMPTY namespace. Refused if any project remains — you must delete each project first with delete_project; there is deliberately no cascade/force option, so this never bulk-destroys projects. Irreversible. Requires a super-user.",
	}, tools.LoggedTool(logger, "delete_namespace", tools.TextOnly(scrub, tools.DeleteNamespaceHandler(s), tools.RenderDeleteNamespace)))

	mcp.AddTool(mcpServer, &mcp.Tool{
		Name:        "namespace_health",
		Description: "Report managed-namespace health: for every namespace you administer (a super-user sees all), each managed project's state (healthy/corrupted/dangerous/missing), plus orphaned catalog/index DBs and untracked-foreign dirs (flagged adoptable). Read-only diagnostic — nothing is changed. Lines: a namespace name (then `missing` or `unhealthy` when it is), and under it two-space-indented `PROJECT STATE` and `NAME foreign [adoptable]` lines.",
	}, tools.LoggedTool(logger, "namespace_health", tools.TextOnly(scrub, tools.NamespaceHealthHandler(s), tools.RenderNamespaceHealth)))

	mcp.AddTool(mcpServer, &mcp.Tool{
		Name:        "namespace_recover",
		Description: "Run one explicit, non-destructive-by-default recovery action on the managed set: action 'drop_missing' (remove a registry record whose on-disk target is confirmed gone — for corrupted projects use recover_project instead), 'clean_orphaned' (remove a stray catalog/index DB with no project dir), or 'adopt' (bring a valid untracked namespace/project under management). Project-level actions need admin on the namespace; whole-namespace actions (omit project_name) need a super-user.",
	}, tools.LoggedTool(logger, "namespace_recover", tools.TextOnly(scrub, tools.NamespaceRecoverHandler(s), tools.RenderNamespaceRecover)))

	mcp.AddTool(mcpServer, &mcp.Tool{
		Name:        "move_project",
		Description: "Move an ENTIRE project from one namespace to another, preserving its name and full git history. The target namespace must already exist; refuses if a project of that name is already there (no overwrite). Distinct from delete — nothing is destroyed. Requires a super-user.",
	}, tools.LoggedTool(logger, "move_project", tools.TextOnly(scrub, tools.MoveProjectHandler(s), tools.RenderMoveProject)))

	mcp.AddTool(mcpServer, &mcp.Tool{
		Name:        "rename_project",
		Description: "Rename a project WITHIN its namespace, preserving its full git history and derivative state. Refuses if a project of the new name already exists in the namespace (no overwrite). Distinct from move (which changes the namespace) and delete (which destroys). Requires admin on the namespace.",
	}, tools.LoggedTool(logger, "rename_project", tools.TextOnly(scrub, tools.RenameProjectHandler(s), tools.RenderRenameProject)))

	mcp.AddTool(mcpServer, &mcp.Tool{
		Name:        "rename_namespace",
		Description: "Rename (relabel) an ENTIRE namespace, carrying every project under it with their full git history, and re-home every grant that referenced the old name. Allowed even when the namespace has projects (it is a relabel, not a delete). Refuses if the new name already exists, and the 'default' namespace cannot be renamed. Requires a super-user.",
	}, tools.LoggedTool(logger, "rename_namespace", tools.TextOnly(scrub, tools.RenameNamespaceHandler(s), tools.RenderRenameNamespace)))

	mcp.AddTool(mcpServer, &mcp.Tool{
		Name:        "subscribe",
		Description: "Subscribe to scoped file-change notifications. Pass a pattern '<namespace>/<project>/<path>' where namespace and project are required and literal (no wildcards) and the path part is a prefix (e.g. 'directives/') or a single-segment glob (e.g. 'directives/2026-*'); recursive '**' is not supported. The session then receives a notifications/message for each external file.write/file.move/file.delete under a matching pattern — never its own writes. Additive: call again to watch more patterns (Redis SUBSCRIBE semantics). Requires the client to issue logging/setLevel to receive the messages",
	}, tools.LoggedTool(logger, "subscribe", tools.TextOnly(scrub, subMgr.SubscribeHandler(), tools.RenderSubscribe)))

	mcp.AddTool(mcpServer, &mcp.Tool{
		Name:        "unsubscribe",
		Description: "Remove a change-notification pattern previously registered with subscribe; omit the pattern to clear ALL of this session's subscriptions (Redis UNSUBSCRIBE semantics)",
	}, tools.LoggedTool(logger, "unsubscribe", tools.TextOnly(scrub, subMgr.UnsubscribeHandler(), tools.RenderUnsubscribe)))

	// ask_the_librarian: registered ONLY when the librarian is configured (the
	// translate_file/OAuth conditional-registration pattern). It is semantic search
	// asked in a sentence: the ranked passages come back as the search produces them,
	// with their markers, and nothing is composed over them. It rides AuthzMiddleware
	// above (read-level), so the caller still needs the namespace/project scope.
	// The librarian and the embedding role are INDEPENDENT capabilities with their own
	// gates (2026-07-30 enablement directive). The embedding role is no longer nested
	// inside the librarian's gate, so semantic search (search_files mode:"hybrid",
	// the vector worker) can run with ask_the_librarian switched off — the cell that was
	// previously impossible. All four combinations are expressible:
	//   librarian on  + embedding on  → ask_the_librarian with vector search
	//   librarian on  + embedding off → ask_the_librarian over the full-text corpus
	//   librarian off + embedding on  → semantic search only, no ask_the_librarian
	//   librarian off + embedding off → neither; hybrid degrades to exact
	if cfg.Librarian.LibrarianActive() {
		mcp.AddTool(mcpServer, &mcp.Tool{
			Name:        "ask_the_librarian",
			Description: "Ask a natural-language question about a project's documents and get back the passages that bear on it. The project's files are searched (read-only) and the ranked results come back as they are, in rank order, each with its [[ref:N]] marker and path - the top ones as the text found in the document, the rest as the snippet they matched with - and no answer is written over them. Rows: `[[ref:N]] PATH (STATUS)` with the passage text on the lines after it, indented two spaces; `searched and found nothing` when there is no row, `unindexed N` when set. Requires read access to the namespace/project.",
		}, tools.LoggedTool(logger, "ask_the_librarian", tools.TextOnly(scrub, tools.AskTheLibrarianHandler(s), tools.RenderAsk)))
	}

	// The embedding role's embedder and vector index were installed here, and again in the
	// reload hook, with the two blocks kept in step by hand. Both are
	// internal/libconfig.Owner.Apply's now.

	// Wire the reaper to the live session set and start it (drops subscriptions for
	// disconnected sessions; the SDK exposes no tool-session close hook).
	subMgr.SetServer(mcpServer)
	subMgr.StartReaper(ctx)

	return mcpServer
}

// webAuthConfig returns the auth.Config for the Web/non-MCP routes (/drafts/,
// /ws/ui, /api/): server.auth's static-bearer tokens + WS allowed-origins ONLY. It
// deliberately carries NEITHER the OAuth ValidateToken closure nor the RFC 9728
// ResourceMetadataURL — an OAuth access token is an MCP-client credential and must
// never gate a browser route. This returns the gate the Web routes were always
// built on (server.auth); it is NOT a decision about the Web UI's own auth model
// (static-bearer vs B-28 user-auth vs open), which remains a separate, deferred
// question (B-50 phase 3 only removes the OAuth coupling).
func webAuthConfig(a config.AuthConfig) auth.Config {
	return auth.Config{
		Enabled:        a.Enabled,
		Tokens:         a.Tokens,
		AllowedOrigins: a.AllowedOrigins,
	}
}

// startupPosture describes one network surface for the operator-facing startup
// log (B-50 phase 4): which surface opened and its auth posture, expressed as
// CATEGORIES only. Confidentiality is load-bearing — a startupPosture never carries
// a listen address, port, host, domain, external_url, token, or secret; Surface and
// Auth (and the optional web Policy) are fixed enumerated strings, not config values.
// runConfigCheck implements the B-58 dry-run (`shoka --config-check`): it loads and
// validates the config under STRICT decoding and reports the result WITHOUT starting
// the server or binding any port (Apache `apachectl configtest`-style). config.Load
// binds nothing, so this is pure config validation. It returns the exact load error
// (an unknown/misplaced key named with its line, a bad value, or a failed Validate)
// on any problem, or nil after printing `config OK` plus a terse summary. The summary
// reuses describeStartupPostures + the dump flag, so it names ONLY categories and
// booleans — never a listen address, host, token, or other secret.
func runConfigCheck(configPath string, out io.Writer) error {
	cfg, err := config.Load(configPath)
	if err != nil {
		return err
	}
	fmt.Fprintln(out, "config OK")
	for _, p := range describeStartupPostures(cfg) {
		if p.Policy != "" {
			fmt.Fprintf(out, "  transport: %s (auth=%s, %s)\n", p.Surface, p.Auth, p.Policy)
		} else {
			fmt.Fprintf(out, "  transport: %s (auth=%s)\n", p.Surface, p.Auth)
		}
	}
	dumpState := "disabled"
	if cfg.Server.Debug.DumpHTTP {
		dumpState = "enabled"
	}
	fmt.Fprintf(out, "  http dump: %s\n", dumpState)
	// Report WHERE log output goes, without opening it (config-check stays
	// side-effect-free: it binds no port and opens no destination — B-58).
	switch cfg.Server.Log.Output {
	case "", "stderr":
		fmt.Fprintln(out, "  log output: stderr")
	case "file":
		fmt.Fprintf(out, "  log output: file %s (bounded)\n", cfg.Server.Log.File.Path)
	}
	return nil
}

type startupPosture struct {
	Surface string // "mcp-plain", "mcp-oauth", "web"
	Auth    string // "unauthenticated" | "static-bearer" | "oauth-protected" | "oauth-free"
	Policy  string // web-only sub-category: "open" | "static-bearer"; "" when n/a
}

// describeStartupPostures returns the presence+posture summary of the opened
// surfaces, derived purely from the loaded config: an MCP port appears only when its
// listen is set (matching the listener wiring above), and the Web UI always appears.
// It maps config flags to fixed category strings — by construction it cannot emit an
// address or secret, which is what the phase-4 confidentiality rule requires of every
// startup log line. The neither-MCP-port case is a config-load fatal (phase 1) and is
// not re-checked here.
func describeStartupPostures(cfg *config.Config) []startupPosture {
	var out []startupPosture
	if cfg.Server.MCP.Plain.Listen != "" {
		authPosture := "unauthenticated"
		if cfg.Server.MCP.Plain.BearerAuth {
			authPosture = "static-bearer"
		}
		out = append(out, startupPosture{Surface: "mcp-plain", Auth: authPosture})
	}
	if cfg.Server.MCP.OAuth.Listen != "" {
		// B-63 §0.1: surface the advertised client-registration posture (cimd|dcr) as a
		// category, so the operator confirms which signal the AS metadata advertises
		// before a live claude.ai connect. A fixed category — never an address or secret.
		out = append(out, startupPosture{Surface: "mcp-oauth", Auth: "oauth-protected", Policy: cfg.Server.MCP.OAuth.RegistrationModeOrDefault() + "-registration"})
	}
	webPolicy := "open"
	if cfg.Server.Auth.Enabled {
		webPolicy = "static-bearer"
	}
	out = append(out, startupPosture{Surface: "web", Auth: "oauth-free", Policy: webPolicy})
	return out
}

// The names the MCP listeners stamp on their requests (mcpserve.StampLeg), which tool dispatch
// uses to judge a request by the listener it came through.
const (
	legPlain = "plain"
	legOAuth = "oauth"
)

// withUploadRoute serves the shoka-cli upload route (ui.UploadRoutePrefix) beside the MCP
// handler on one MCP listener: that prefix goes to upload, every other path to the
// path-agnostic MCP handler. The listener's authenticator wraps the result, so both sit behind
// the same credential check.
func withUploadRoute(mcpHandler http.Handler, upload http.HandlerFunc) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc(ui.UploadRoutePrefix, upload)
	mux.Handle("/", mcpHandler)
	return mux
}

func setupWebHandler(s *storage.FSGitStorage, dm *drafts.Manager, uim *ui.Manager, authenticator *auth.Authenticator, authHandler *authapi.Handler, backupSweepCfg storage.SnapshotSweepConfig) (http.Handler, error) {
	mux := http.NewServeMux()
	// WebSocket endpoints accept the ?token= query fallback (browsers cannot set
	// an Authorization header on a WS handshake). The MCP/SSE endpoint uses the
	// header-only Middleware (see runServer wiring) so tokens never ride in URLs.
	// reqtrace.Route tags the routing stage (B-53 §2.5) INSIDE the auth layer, so a
	// request 401'd before the handler shows route="unrouted" while a served request
	// names its handler — both under the shared request_id.
	mux.Handle("/drafts/", authenticator.MiddlewareAllowQueryToken(reqtrace.Route("web-drafts", dm)))
	// /ws/ui additionally requires a valid WebUI login session ONCE a user exists
	// (B-28 stage 1): authHandler.RequireSession passes through while the user store
	// is empty (no-lockout) and 401s an un-authenticated connection afterward, so the
	// WebUI is used under the logged-in user's principal (attached by the outer
	// authHandler.Middleware that wraps this whole mux).
	mux.Handle("/ws/ui", authenticator.MiddlewareAllowQueryToken(authHandler.RequireSession(reqtrace.Route("web-ws-ui", uim))))

	// Multi-user login surface (B-28 stage 1): /auth/status|register|login|logout and
	// the WebAuthn passkey ceremonies. No bearer — it mints/clears the session cookie
	// itself, on the Web surface, never touching the MCP token path.
	mux.Handle("/auth/", reqtrace.Route("web-auth", authHandler))

	// Admin API (project state/rescan/recover) — shared by the `shoka project`
	// CLI and the Web UI recovery dialog. Header-bearer auth (no ?token=).
	mux.Handle("/api/", authenticator.Middleware(reqtrace.Route("web-api", adminapi.New(s, backupSweepCfg))))

	// Serve static files from embedded FS. The SPA static-serve+fallback logic
	// is the shared pkg/webspa.Handler (promoted from the D7 three-way copy in
	// Shoka/GitCote/Rohrpost); the reqtrace.Route("web-static", ...) wrap and the
	// "/" mux placement stay Shoka-specific here.
	distFS, err := fs.Sub(server.DistFS, "dist")
	if err != nil {
		return nil, err
	}
	mux.Handle("/", reqtrace.Route("web-static", webspa.Handler(distFS)))

	// Wrap the whole web mux so the WebUI session principal (B-28 stage 1) is
	// resolved from the session cookie and attached to the request context for every
	// route — /ws/ui then reads it (writes authored as the logged-in user; the
	// RequireSession gate checks it). Attaching never blocks; only RequireSession
	// gates. The principal is the SAME auth.Principal the MCP path uses, but it is
	// sourced from the user store, never the OAuth token closure (B-50 separation).
	return authHandler.Middleware(mux), nil
}

// isLoopbackHost reports whether host is a loopback address or "localhost".
func isLoopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// startProfileServer starts a dedicated http.Server exposing net/http/pprof on
// addr. The host is forced to loopback (a non-loopback host is rewritten to
// localhost with a WARN) so profiling is never reachable off-box. Block and
// mutex profiling are enabled here — and only here — so they cost nothing when
// the --profile-addr flag is absent. The server shuts down when ctx is done.
func startProfileServer(ctx context.Context, addr string, logger *slog.Logger, grace time.Duration) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		logger.Error("invalid --profile-addr; pprof endpoint not started", "addr", addr, "error", err)
		return
	}
	if !isLoopbackHost(host) {
		logger.Warn("--profile-addr is not a loopback host; forcing localhost", "given", host)
		host = "localhost"
		addr = net.JoinHostPort(host, port)
	}

	runtime.SetBlockProfileRate(1)
	runtime.SetMutexProfileFraction(1)

	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)

	srv := &http.Server{Addr: addr, Handler: mux}
	unstarted := trackUnstarted(srv)
	logger.Info("pprof profiling endpoint enabled", "addr", addr)

	go func() {
		<-ctx.Done()
		_ = stopGracefully(srv, unstarted, "pprof", grace, logger)
	}()
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("pprof server error", "error", err)
		}
	}()
}

// startMetricsServer starts a dedicated http.Server exposing /metrics in
// Prometheus format. Like the pprof endpoint, it is loopback-only (a non-loopback
// host is rewritten to localhost with a WARN) and is only started when the
// metrics.addr config is non-empty. The server shuts down when ctx is done. The
// variadic extras are optional bridge sources (e.g. the UI manager for the
// notify-drop counter) passed through to metrics.Handler; a nil extra is safe.
func startMetricsServer(ctx context.Context, addr string, grace time.Duration, src metrics.Source, logger *slog.Logger, extras ...any) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		logger.Error("invalid metrics.addr; metrics endpoint not started", "addr", addr, "error", err)
		return
	}
	if !isLoopbackHost(host) {
		logger.Warn("metrics.addr is not a loopback host; forcing localhost", "given", host)
		host = "localhost"
		addr = net.JoinHostPort(host, port)
	}

	mux := http.NewServeMux()
	mux.Handle("/metrics", metrics.Handler(src, extras...))
	srv := &http.Server{Addr: addr, Handler: mux}
	unstarted := trackUnstarted(srv)
	logger.Info("metrics endpoint enabled", "addr", addr)

	go func() {
		<-ctx.Done()
		_ = stopGracefully(srv, unstarted, "metrics", grace, logger)
	}()
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("metrics server error", "error", err)
		}
	}()
}

// unstartedConns tracks the connections a server has ACCEPTED but which have not begun a
// request, so that a shutdown can close them itself instead of waiting on them.
//
// WHY IT HAS TO. net/http will not close such a connection for five seconds.
// Server.Shutdown polls closeIdleConns, which treats a connection in StateNew as idle only
// once it is more than five seconds old (net/http/server.go, "Issue 22682"). Until then a
// socket that was accepted and has sent no byte keeps the whole server non-quiescent.
//
// MEASURED, 2026-09-11, and this is why the type exists. Every live MCP test that paid a
// five-second shutdown was blocked by exactly one such connection: six of six failing
// shutdowns in a reproduction run, each stuck on a single conn in state `new` whose last
// request was the empty string, closed at age 5.007s. Its origin was named from the client
// side — Go's own http.Transport had dialed it speculatively for a request that a freed
// connection served first, so it entered the client's idle pool having written nothing.
// Nothing is wrong with that client; every keep-alive client does it. The server must not
// spend its shutdown budget on it.
type unstartedConns struct {
	mu sync.Mutex
	m  map[net.Conn]struct{}
}

// trackUnstarted installs the ConnState hook. It must be called before the server serves.
func trackUnstarted(srv *http.Server) *unstartedConns {
	u := &unstartedConns{m: make(map[net.Conn]struct{})}
	srv.ConnState = func(c net.Conn, st http.ConnState) {
		u.mu.Lock()
		defer u.mu.Unlock()
		if st == http.StateNew {
			u.m[c] = struct{}{}
			return
		}
		delete(u.m, c)
	}
	return u
}

// closeAll closes every connection that has not begun a request and returns how many.
//
// A connection with no request on it has no request to preserve, so closing it is exactly
// the policy Shutdown already applies to an idle one. The race with a request arriving in
// the same instant is the ordinary shutdown race: net/http closes idle connections out from
// under a request the client is about to send too, and http.Transport retries an idempotent
// request on a connection that closed before it was written.
func (u *unstartedConns) closeAll() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	n := len(u.m)
	for c := range u.m {
		_ = c.Close()
	}
	clear(u.m)
	return n
}

// stopGracefully is what every Shoka HTTP listener does when the stop signal arrives:
// close the connections that never spoke, give the requests that ARE running the grace,
// and end whatever is still running when it expires.
//
// CONFIGURED. The grace is `server.shutdown_grace`, whose default is derived where the
// constant lives (internal/config's defaultShutdownGrace: four times the slowest request
// ever measured against a live Shoka server, rounded up to the next whole second). Every
// listener in this binary — Web, both MCP transports, pprof and metrics — takes it from
// that one key, so there is no second number to keep in step. The two seconds the pprof and
// metrics servers used to spend here were a third and fourth figure with no argument at
// all, and a debug listener is not a different promise from a serving one.
func stopGracefully(srv *http.Server, unstarted *unstartedConns, name string, grace time.Duration, logger *slog.Logger) error {
	closed := unstarted.closeAll()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()
	err := srv.Shutdown(shutdownCtx)
	if err != nil {
		// The grace is spent and something is STILL running. End it deliberately rather
		// than leaving it to the process exit: Shutdown having returned, the only thing
		// left holding a connection is a handler that is still writing — a streaming
		// response. The SDK offers no exported way to end an MCP session from outside
		// (mcp.StreamableHTTPHandler.closeAll is unexported), so the HTTP layer is where a
		// stream gets closed, and it gets closed here.
		logger.Warn("shutdown grace expired; closing what is left",
			"name", name, "grace", grace, "error", err)
		_ = srv.Close()
	}
	logger.Info("server stopped", "name", name,
		"unstarted_connections_closed", closed, "graceful", err == nil)
	return err
}

// tracedHandler applies the outermost reqtrace layer (B-53) to a listener's
// handler, threading the B-56 server.debug.dump_http switch. All three listeners
// (web / mcp-plain / mcp-oauth) wrap through this ONE helper, so the HTTP-dump
// enable is single-sourced — and the B-57 live-path test drives a request through
// THIS function with a config-loaded flag, proving the switch actually reaches the
// dump. That closes the "tests green, live silent" gap: the B-56 unit test
// constructed the middleware with dumpHTTP=true directly, bypassing the
// config-load + wiring path where the live silence actually originated. Pure
// observability wiring — behaviour-identical to the prior inline reqtrace wraps.
func tracedHandler(logger *slog.Logger, surface string, dumpHTTP bool, inner http.Handler) http.Handler {
	return reqtrace.Middleware(logger, surface, dumpHTTP)(inner)
}

// bindListener opens the listener explicitly (rather than letting
// http.Server.ListenAndServe do it) so the actual bound address is known before
// serving: a bind failure surfaces synchronously, and onBound reports the
// OS-assigned port when the config uses ":0" (the E2E port-reporting path — see
// e2eports.go). Splitting bind from serve lets the Web listener bind BEFORE the
// WebAuthn engine is built, so an E2E ":0" config can derive rp_origins from the
// real bound port (see the startup reorder in run()).
func bindListener(name, listen string, onBound func(name string, addr net.Addr)) (net.Listener, error) {
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return nil, fmt.Errorf("listen %s on %q: %w", name, listen, err)
	}
	if onBound != nil {
		onBound(name, ln.Addr())
	}
	return ln, nil
}

// serveListener serves handler on an already-bound listener until ctx is
// cancelled (graceful shutdown) or Serve returns a non-close error. Behaviour is
// identical to the pre-split runServer's serve half.
func serveListener(ctx context.Context, name string, ln net.Listener, tls config.TLSConfig, handler http.Handler, logger *slog.Logger, grace time.Duration) error {
	srv := &http.Server{Handler: handler}
	unstarted := trackUnstarted(srv)

	errChan := make(chan error, 1)
	go func() {
		logger.Info("starting server", "name", name, "addr", ln.Addr().String())
		var err error
		if tls.Enabled {
			logger.Info("tls enabled", "addr", ln.Addr().String())
			err = srv.ServeTLS(ln, tls.CertFile, tls.KeyFile)
		} else {
			err = srv.Serve(ln)
		}
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			errChan <- err
		}
	}()

	select {
	case <-ctx.Done():
		logger.Info("shutting down server", "name", name)
		return stopGracefully(srv, unstarted, name, grace, logger)
	case err := <-errChan:
		return err
	}
}

// runServer binds and serves in one call — the path used by listeners that do
// not need their bound port before construction of other components (the MCP
// transports). The Web listener instead binds early via bindListener and serves
// via serveListener, so its bound origin can feed the WebAuthn config.
func runServer(ctx context.Context, name string, settings config.ServerSettings, handler http.Handler, logger *slog.Logger, onBound func(name string, addr net.Addr), grace time.Duration) error {
	ln, err := bindListener(name, settings.Listen, onBound)
	if err != nil {
		return err
	}
	return serveListener(ctx, name, ln, settings.TLS, handler, logger, grace)
}

// maxStepsOwner stood here and is gone (2026-08-28). It adapted the owner to a web-UI
// interface that asked for a getter and a void setter, so the manager overlaid the number
// onto a snapshot it had read from a different collaborator. The owner answers the whole
// card now, and internal/ui asks one thing.

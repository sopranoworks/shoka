package config

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/sopranoworks/shoka/pkg/configload"
	yaml "go.yaml.in/yaml/v4"

	"github.com/sopranoworks/shoka/pkg/librarian/livecfg"
)

// Duration is a time.Duration that unmarshals from a YAML scalar written in
// Go's duration syntax ("5m", "100ms", "30s") or as a bare 0. An empty/absent
// value decodes to 0; callers treat 0 as "use the baked-in default" except for
// fields where 0 is itself meaningful (e.g. storage.drift_scan.interval, where
// 0 disables periodic re-scan).
type Duration time.Duration

// UnmarshalYAML parses the node's scalar value with time.ParseDuration.
func (d *Duration) UnmarshalYAML(value *yaml.Node) error {
	raw := value.Value
	if raw == "" || raw == "0" {
		*d = 0
		return nil
	}
	parsed, err := time.ParseDuration(raw)
	if err != nil {
		return fmt.Errorf("invalid duration %q: %w", raw, err)
	}
	*d = Duration(parsed)
	return nil
}

// Std returns the value as a time.Duration.
func (d Duration) Std() time.Duration { return time.Duration(d) }

type TLSConfig struct {
	Enabled  bool   `yaml:"enabled"`
	CertFile string `yaml:"cert_file"`
	KeyFile  string `yaml:"key_file"`
}

// LogConfig configures structured server logging. It controls WHERE log output
// goes (the destination), not just its level/format. An absent block means
// level "info", format "text", and the stderr destination — byte-for-byte the
// historical behaviour. Empty level/format are resolved to defaults by
// pkg/applog at startup; an empty/"stderr" Output keeps stderr.
type LogConfig struct {
	Level  string `yaml:"level"`  // error | warn | info | debug ("" = info)
	Format string `yaml:"format"` // text | json ("" = text)
	// Output selects the log destination: "stderr" (default, unchanged) or
	// "file". slog already writes to a configurable io.Writer; this is the knob
	// that selects which one. Room is left for further destinations later.
	Output string        `yaml:"output"` // stderr (default) | file
	File   LogFileConfig `yaml:"file"`   // used only when Output == "file"
}

// LogFileConfig configures the "file" log destination (B-66). The on-disk
// footprint is BOUNDED by lumberjack: the active file rotates on size, and old
// backups are pruned by count and age. Zero values resolve to bounded defaults
// (see pkg/applog) so a file destination can never grow without limit —
// lumberjack itself keeps every backup when MaxBackups and MaxAge are both zero,
// which we deliberately avoid. By default the file is also rotated at least once
// per day even with no size pressure (lumberjack rotates on size alone).
type LogFileConfig struct {
	Path       string `yaml:"path"`         // required when output: file
	MaxSizeMB  int    `yaml:"max_size_mb"`  // rotate when the active file exceeds this (0 => 100)
	MaxBackups int    `yaml:"max_backups"`  // rotated backups to retain (0 => 7)
	MaxAgeDays int    `yaml:"max_age_days"` // days to retain rotated backups (0 => 30)
	Compress   bool   `yaml:"compress"`     // gzip rotated backups (default false)
	// RotateDaily drives a once-per-day Rotate() so the active file cycles at
	// least daily regardless of size. Unset (nil) => true (the default must
	// rotate at-least-daily); set false for size-only rotation.
	RotateDaily *bool `yaml:"rotate_daily"`
}

type ServerSettings struct {
	Listen      string    `yaml:"listen"`
	ExternalURL string    `yaml:"external_url"`
	TLS         TLSConfig `yaml:"tls"`
}

// DebugConfig gates verbose, operator-only diagnostics. DumpHTTP (B-56) enables a
// verbatim dump of every HTTP request and response on the three listeners
// (secrets redacted to a fixed marker). It is OFF by default: when off, behaviour
// and the existing logs are unchanged; when on, the dump is complete (no field
// selection) so no future connect failure can hide in an un-logged field.
type DebugConfig struct {
	DumpHTTP bool `yaml:"dump_http"`
}

// AuthConfig configures static Bearer-token authentication and the WebSocket
// origin policy. As of B-50 this is NO LONGER a global MCP gate: MCP access is
// decided per transport by which port a request arrives on (see MCPConfig).
// AuthConfig now serves two roles: (1) the API-Token source the plain MCP
// transport validates against when server.mcp.plain.bearer_auth is on, and
// (2) the token + origin policy for the Web UI / non-MCP endpoints
// (/ws/ui, /drafts, /api). When Enabled is false (the default) those non-MCP
// endpoints require no token and accept all WebSocket origins, preserving
// single-operator local behaviour.
type AuthConfig struct {
	Enabled        bool            `yaml:"enabled"`
	Tokens         []string        `yaml:"tokens"`
	AllowedOrigins []string        `yaml:"allowed_origins"`
	Users          UsersAuthConfig `yaml:"users"`
	WebAuthn       WebAuthnConfig  `yaml:"webauthn"`
}

// UsersAuthConfig configures the multi-user WebUI login store (B-28 stage 1). The
// user DB lives at <base_dir>/users.db (a go-git-free bbolt sibling of oauth.db).
// AllowFirstRunAdmin (default TRUE) keeps the zero-config first-run wizard open so a
// fresh `docker run` / `apt` install is "usable right away": with no users yet, the
// first person to complete the WebUI wizard becomes the wildcard admin. A public
// deployment sets it FALSE — in the config it is already editing to expose the
// server — to close the open-registration window. TOTPEncryptionKey, when set, pins
// the key used to encrypt TOTP secrets at rest (any string, hashed to 32 bytes);
// empty means a random key generated once and persisted beside the store. SessionTTL
// is the login session lifetime (default 720h = 30d).
type UsersAuthConfig struct {
	AllowFirstRunAdmin *bool    `yaml:"allow_first_run_admin"`
	TOTPEncryptionKey  string   `yaml:"totp_encryption_key"`
	SessionTTL         Duration `yaml:"session_ttl"`
}

// FirstRunAdminAllowed reports the effective allow_first_run_admin value (default
// true — usable right away).
func (u UsersAuthConfig) FirstRunAdminAllowed() bool {
	return u.AllowFirstRunAdmin == nil || *u.AllowFirstRunAdmin
}

// WebAuthnConfig configures passkey/WebAuthn for the WebUI login (B-28 stage 1).
// RPID is the canonical registrable domain (a public domain via reverse proxy, or
// "localhost" for dev); an EMPTY RPID disables passkeys for this deployment (the
// allowed "don't use it" per-deployment choice) while password+TOTP still works as
// the universal floor. RPDisplayName is the human-facing RP name shown by the
// authenticator. RPOrigins is the allow-list of permitted fully-qualified origins
// (e.g. https://example.com). All three live ONLY in config, never in source (the
// trusted_client_metadata_domains pattern), so no host/domain ships in the binary.
// A bare internal IP cannot be a WebAuthn RP ID, so an IP-only deployment leaves
// RPID empty and logs in via the password/TOTP floor.
type WebAuthnConfig struct {
	RPID          string   `yaml:"rp_id"`
	RPDisplayName string   `yaml:"rp_display_name"`
	RPOrigins     []string `yaml:"rp_origins"`
}

// Enabled reports whether passkeys are configured (a non-empty RPID).
func (w WebAuthnConfig) Enabled() bool { return w.RPID != "" }

// MCPConfig configures the MCP transport surface (B-50). Shoka runs the MCP
// transport as up to two instances over one shared worker layer, selected by
// PRESENCE of a listen address:
//
//   - Plain.Listen set  → open the plain (normal/internal) transport;
//   - OAuth.Listen set  → open the OAuth (external) transport;
//   - both set          → open both (the external-OAuth + internal split);
//   - neither set        → startup error (a Shoka with no MCP transport is invalid).
//
// "Is OAuth active" reduces to "is OAuth.Listen configured" — there is no
// separate enable flag. Neither block carries TLS: Shoka terminates no TLS by
// design; both ports sit behind an external TLS-terminating reverse proxy.
type MCPConfig struct {
	Plain PlainTransportConfig `yaml:"plain"`
	OAuth OAuthTransportConfig `yaml:"oauth"`
	// SessionTimeout reaps an MCP session that has received no client->server
	// request (POST) for this idle duration, freeing its entry in the stateful
	// StreamableHTTP handler's session map. It is the SDK's own idle timer
	// (StreamableHTTPOptions.SessionTimeout): each request RESETS it, so it is a
	// true inactivity timeout, never an absolute cap on a session's lifetime — a
	// long-lived session that is merely idle survives as long as it stays active.
	// It applies to BOTH transports (one shared handler factory). 0/unset resolves
	// in applyDefaults to defaultMCPSessionTimeout (72h), chosen to outlast every
	// realistic idle gap in normal use (an agent between turns, a coder session
	// left open across a weekend) while still bounding an ABANDONED connection's
	// lifetime so leaked sessions cannot accumulate across a long server uptime.
	// The SDK client does not ping by default, so this must stay generous; an
	// operator with a longer idle pattern can raise it. There is deliberately no
	// max-session cap (see the 2026-07-26 reap-idle-mcp-sessions directive report).
	SessionTimeout Duration `yaml:"session_timeout"`
}

// PlainTransportConfig is the normal/internal MCP transport. With BearerAuth off
// it is unauthenticated (loopback/internal use — the internal client connects
// directly). With BearerAuth on it requires a static API-Token presented as
// `Authorization: Bearer <token>`, validated against server.auth.tokens — for a
// non-loopback internal host that must be behind a TLS-terminating proxy (the
// token rides in cleartext otherwise).
type PlainTransportConfig struct {
	Listen      string `yaml:"listen"`
	ExternalURL string `yaml:"external_url"`
	BearerAuth  bool   `yaml:"bearer_auth"`
}

// OAuthTransportConfig is the external MCP transport: PURELY OAuth (B-39 —
// authorize/token/PKCE/consent/CIMD). Static bearer auth is intentionally NOT
// mixed in (an accident risk on the external port, forbidden by design). It
// carries the OAuth fields relocated from the former server.auth.oauth block; the
// `enabled` flag is gone (presence of Listen is the switch). ExternalURL is the
// public origin behind the TLS proxy, used to compose the discovery / AS URLs
// (or the proxy's X-Forwarded-* headers when empty); see internal/serverurl.
type OAuthTransportConfig struct {
	Listen      string `yaml:"listen"`
	ExternalURL string `yaml:"external_url"`
	// ConsentCredential is DEPRECATED (B-71 Stage 2e): per-domain consent is now managed in
	// the web UI (Settings → OAuth) and held in the dynamic "domain" store, not in config. The
	// key remains parseable for ONE purpose — a one-time, marker-guarded migration that seeds an
	// as-yet-unseeded deployment's store on startup (so an upgrade is never stranded). After the
	// seed marker is set it is ignored; the runtime never reads it. Remove it from config; a
	// startup warning flags its presence.
	ConsentCredential string `yaml:"consent_credential"`
	// TrustedClientMetadataDomains is DEPRECATED (B-71 Stage 2e): trusted client (CIMD) metadata
	// domains are now managed in the web UI and held in the dynamic "domain" store, which is the
	// sole runtime source of trust. Like consent_credential above, the key remains parseable only
	// to feed the one-time, marker-guarded migration seed for a not-yet-seeded deployment; it is
	// ignored once the marker is set. Remove it from config; a startup warning flags its presence.
	TrustedClientMetadataDomains []string `yaml:"trusted_client_metadata_domains"`
	// Token lifetimes. 0/unset/negative is NOT "forever" — applyDefaults resolves it
	// to the finite default (access 1h, refresh 90d, code 1m; B-71 Stage 5's
	// no-indefinite floor). See defaultAccessTokenTTL/RefreshTokenTTL/CodeTTL.
	AccessTokenTTL       Duration `yaml:"access_token_ttl"`
	RefreshTokenTTL      Duration `yaml:"refresh_token_ttl"`
	AuthorizationCodeTTL Duration `yaml:"authorization_code_ttl"`
	// RegistrationMode selects which client-registration posture the OAuth AS
	// metadata advertises (B-63 §0.1). "cimd" (default, empty) advertises the CIMD
	// signal (client_id_metadata_document_supported:true) and NO registration_endpoint;
	// "dcr" advertises registration_endpoint (RFC 7591) and WITHHOLDS the CIMD signal.
	// The two cannot both be advertised if DCR is to be reachable: Claude's selection
	// rule skips Dynamic Client Registration whenever the CIMD signal is present, so
	// claude.ai would keep choosing CIMD and never call /register. Both modes keep
	// token_endpoint_auth_methods_supported:["none"] (public client). Both
	// client-resolution code paths stay in the binary and /register stays mounted in
	// either mode — only the advertised metadata differs, so the operator flips this
	// switch and re-tests the live claude.ai connect each way with no logic rebuild.
	RegistrationMode string `yaml:"registration_mode"`
}

// RegistrationModeOrDefault returns the effective registration posture, mapping an
// empty value to "cimd" (today's behaviour). Validate() guarantees the stored value
// is one of "", "cimd", "dcr".
func (o OAuthTransportConfig) RegistrationModeOrDefault() string {
	if o.RegistrationMode == "" {
		return "cimd"
	}
	return o.RegistrationMode
}

// WebhookConfig describes one outbound webhook subscription. Events is any of
// "file_written", "file_deleted", "project_created".
type WebhookConfig struct {
	Name   string   `yaml:"name"`
	URL    string   `yaml:"url"`
	Events []string `yaml:"events"`
	Secret string   `yaml:"secret"`
}

// DriftScanConfig controls the per-project working-tree-vs-git drift detection
// added by the storage redesign. OnStartup runs a scan once at startup; a
// non-zero Interval enables periodic re-scans (0 = disabled). OnStartup is a
// pointer so an absent block defaults to true while an explicit false is kept.
type DriftScanConfig struct {
	OnStartup *bool    `yaml:"on_startup"`
	Interval  Duration `yaml:"interval"`
}

// OnStartupEnabled reports the effective on_startup value (default true).
func (d DriftScanConfig) OnStartupEnabled() bool {
	return d.OnStartup == nil || *d.OnStartup
}

// LostFoundConfig controls the lost+found worker (the 2026-06-02 directive): a
// periodic sweep that deletes untracked files matching shoka.disposable and
// moves the rest to a per-project lost+found area, restoring the tracked-only
// invariant. Enabled is a pointer so an absent block defaults to true while an
// explicit false is kept; Interval defaults to 5m (applied in applyDefaults).
// Set enabled:false to disable for dev/debug.
type LostFoundConfig struct {
	Enabled  *bool    `yaml:"enabled"`
	Interval Duration `yaml:"interval"`
}

// IsEnabled reports the effective enabled value (default true).
func (l LostFoundConfig) IsEnabled() bool {
	return l.Enabled == nil || *l.Enabled
}

// IndexConfig controls the per-project derivative index repair worker (the
// 2026-06-04 I1 directive): a periodic sweep that reconciles each project's
// index.db with HEAD, rebuilding it wholesale from working-tree bytes when stale,
// missing, or corrupt. Enabled is a pointer so an absent block defaults to true
// while an explicit false is kept; Interval defaults to 5m (applied in
// applyDefaults), mirroring the lost+found cadence. Set enabled:false to disable
// for dev/debug.
type IndexConfig struct {
	Enabled  *bool    `yaml:"enabled"`
	Interval Duration `yaml:"interval"`
}

// IsEnabled reports the effective enabled value (default true).
func (i IndexConfig) IsEnabled() bool {
	return i.Enabled == nil || *i.Enabled
}

// OAuthCleanerConfig controls the OAuth dead-series cleaner sweep (the 2026-06-15
// authz/lifecycle foundation): a periodic sweep that deletes fully-dead token
// series (both access and refresh expired), since the OAuth store has no other GC
// and dead series otherwise accumulate forever. Enabled is a pointer so an absent
// block defaults to TRUE (the operator's intent — no point keeping dead tokens)
// while an explicit false is kept; Interval defaults to 1h (applied in
// applyDefaults). Set enabled:false to disable. There is NO grace: a series is
// swept as soon as its refresh is past expiry (B-71 Stage 5 removed grace — the
// former oauth_cleaner.grace key no longer exists, and strict-KnownFields config
// loading now REJECTS a config that still carries it).
type OAuthCleanerConfig struct {
	Enabled  *bool    `yaml:"enabled"`
	Interval Duration `yaml:"interval"`
}

// IsEnabled reports the effective enabled value (default true).
func (o OAuthCleanerConfig) IsEnabled() bool {
	return o.Enabled == nil || *o.Enabled
}

// BackupConfig controls the periodic snapshot backup scheduler (B-70). Unlike
// lost_found/index it is OFF by default: a backup writes archive files to an
// operator-chosen output_dir, so it runs only when explicitly enabled with a
// destination. Interval is the snapshot cadence (default 24h; <=0 disables the
// scheduler even if enabled). Scope selects which projects: "all" |
// "namespace:<ns>" | "project:<ns>/<proj>". RetentionCount keeps the N newest
// snapshots per project (pointer so an absent value defaults to 7 while an
// explicit 0 means "no count-based pruning"); RetentionDays prunes snapshots
// older than N days (0 = off).
type BackupConfig struct {
	Enabled        *bool    `yaml:"enabled"`
	Interval       Duration `yaml:"interval"`
	OutputDir      string   `yaml:"output_dir"`
	Scope          string   `yaml:"scope"`
	RetentionCount *int     `yaml:"retention_count"`
	RetentionDays  int      `yaml:"retention_days"`
}

// IsEnabled reports the effective enabled value (default FALSE — backups opt-in).
func (b BackupConfig) IsEnabled() bool {
	return b.Enabled != nil && *b.Enabled
}

// EffectiveRetentionCount returns the retention count, defaulting an absent value
// to 7; an explicit 0 stays 0 (count-based pruning off).
func (b BackupConfig) EffectiveRetentionCount() int {
	if b.RetentionCount == nil {
		return 7
	}
	return *b.RetentionCount
}

// DeletedLogConfig controls the per-project deleted-file log (the 2026-06-18
// deleted-log directive): the live currently-deleted set written at the commit
// funnel and rebuilt by a bounded recent-commit repair walk. Unlike index /
// lost_found / oauth_cleaner it has NO interval, because there is deliberately NO
// background sweep: repair is lazy on two triggers (the log is absent, or a
// revival finds its recorded commit gone). Enabled is a pointer so an absent block
// defaults to TRUE while an explicit false is kept. RepairDepth bounds the rebuild
// walk (default 50 — the cost report's stable since_last50 window); MaxEntries is
// the FIFO cap (default 1000). Both are pointers so an absent value takes the
// default while an explicit value (incl. 0 = unbounded) is honoured.
type DeletedLogConfig struct {
	Enabled     *bool `yaml:"enabled"`
	RepairDepth *int  `yaml:"repair_depth"`
	MaxEntries  *int  `yaml:"max_entries"`
}

// IsEnabled reports the effective enabled value (default true).
func (d DeletedLogConfig) IsEnabled() bool {
	return d.Enabled == nil || *d.Enabled
}

// EffectiveRepairDepth returns the repair-walk depth, defaulting an absent value
// to 50; an explicit value (including 0) is honoured.
func (d DeletedLogConfig) EffectiveRepairDepth() int {
	if d.RepairDepth == nil {
		return 50
	}
	return *d.RepairDepth
}

// EffectiveMaxEntries returns the FIFO cap, defaulting an absent value to 1000; an
// explicit value (including 0 = unbounded) is honoured.
func (d DeletedLogConfig) EffectiveMaxEntries() int {
	if d.MaxEntries == nil {
		return 1000
	}
	return *d.MaxEntries
}

// validateBackupScope checks a scope string is one of the accepted forms. It
// mirrors storage.ParseScope's syntax without importing storage (config stays
// dependency-light; storage.ParseScope is the authoritative runtime parser).
func validateBackupScope(s string) error {
	switch {
	case s == "" || s == "all":
		return nil
	case strings.HasPrefix(s, "namespace:"):
		if strings.TrimPrefix(s, "namespace:") == "" {
			return fmt.Errorf("storage.backup.scope %q: namespace must not be empty", s)
		}
		return nil
	case strings.HasPrefix(s, "project:"):
		ns, proj, ok := strings.Cut(strings.TrimPrefix(s, "project:"), "/")
		if !ok || ns == "" || proj == "" {
			return fmt.Errorf("storage.backup.scope %q: project must be <namespace>/<project>", s)
		}
		return nil
	default:
		return fmt.Errorf("storage.backup.scope %q is invalid (want all | namespace:<ns> | project:<ns>/<proj>)", s)
	}
}

// FileLockConfig configures the per-file lock manager (internal/storage/filelock).
type FileLockConfig struct {
	MaxLeaseDuration Duration `yaml:"max_lease_duration"` // default 5m
	ReaperInterval   Duration `yaml:"reaper_interval"`    // default 1s
}

// WALConfig configures the write-ahead log (internal/storage/wal).
type WALConfig struct {
	MaxEntries int `yaml:"max_entries"` // write-disabled threshold; default 1000
}

// NotifyConfig configures the in-process notification center
// (internal/notify): the ring-buffer size of recent storage-activity events.
type NotifyConfig struct {
	MaxEntries int `yaml:"max_entries"` // ring buffer size; default 1000
}

// WALWorkerConfig configures the background git-commit worker pool
// (internal/storage/walworker).
type WALWorkerConfig struct {
	MinWorkers     int      `yaml:"min_workers"`     // default 1
	MaxWorkers     int      `yaml:"max_workers"`     // default 8
	IdleTimeout    Duration `yaml:"idle_timeout"`    // default 30s
	ScanInterval   Duration `yaml:"scan_interval"`   // default 100ms
	BackoffInitial Duration `yaml:"backoff_initial"` // default 100ms
	BackoffMax     Duration `yaml:"backoff_max"`     // default 30s
}

// CatalogConfig configures the per-project catalog (the 2026-05-30 catalog
// directive). It currently exposes no tunable fields — bbolt defaults are used
// and the DB path is implicit (<base_dir>/<namespace>/<project>.db). The struct
// exists so a future directive can add knobs without changing the config schema.
type CatalogConfig struct{}

// MetricsConfig configures the optional Prometheus metrics endpoint. An empty
// Addr (the default) leaves the endpoint unregistered. A non-empty Addr is
// forced to a loopback host, mirroring the pprof endpoint's defaults.
type MetricsConfig struct {
	Addr string `yaml:"addr"`
}

// IdentityConfig configures who Shoka records as the author of the git commits
// it produces. PROVISIONAL: this is single-user mode — the floor of a larger
// authentication design (maintenance backlog B-28), NOT that design. There is no
// authentication here; User is the one configured operator, and a future
// multi-user auth mechanism substitutes a per-request authenticated user without
// changing this shape. Agents (MCP clients) declare their own name/worker at
// connect time (clientInfo + initialize _meta); AgentDefault is the fallback for
// clients that declare nothing.
type IdentityConfig struct {
	User struct {
		Name  string `yaml:"name"`
		Email string `yaml:"email"`
	} `yaml:"user"`
	AgentDefault struct {
		Name   string `yaml:"name"`
		Worker string `yaml:"worker"`
	} `yaml:"agent_default"`
}

// LLMConfig configures the ask_the_librarian module (B-73). It is the Shoka
// config that maps to pkg/librarian/llm.LLMConfig and is keyed `librarian:` in
// YAML — scoped to this module, NOT a generic `llm:` key, so a future module
// that also calls an LLM gets its own config namespace without colliding.
// provider selects the SDK (anthropic|openai|gemini); model is REQUIRED (the SDKs
// have no model env var); base_url is OPTIONAL (omitted ⇒ the SDK's production
// endpoint; set only for ollama/proxy).
//
// There is DELIBERATELY no api_key field: the API key is read from the
// environment by the SDK (ANTHROPIC_API_KEY / OPENAI_API_KEY / GEMINI_API_KEY or
// GOOGLE_API_KEY), never from config. With strict KnownFields decoding, an
// `api_key:` line is a hard config
// error — the intended guardrail against putting a secret in the config file.
// When unset (IsConfigured false), the ask_the_librarian tool is not registered.
type LLMConfig struct {
	// Enabled DECLARES whether the librarian chat tool is wanted. It is a pointer
	// so "absent" is distinguishable from an explicit false, which is what the
	// warn-then-require migration turns on:
	//   - true    → DECLARED. ask_the_librarian is registered and the backend MUST
	//               pass the startup probe or the server refuses to start.
	//   - false   → declared off. Not wired, not probed, tool not registered. The
	//               classifier may still run (they are independent).
	//   - absent  → legacy inference: a configured block (provider+model) is active,
	//               but a deprecation warning is emitted and fail-fast does NOT
	//               apply (an existing deployment is never broken by this change).
	// Use LibrarianActive/LibrarianDeclared/LibrarianInferred rather than reading
	// this field directly.
	Enabled  *bool  `yaml:"enabled"`
	Provider string `yaml:"provider"`
	BaseURL  string `yaml:"base_url"`
	Model    string `yaml:"model"`
	MaxSteps int    `yaml:"max_steps"`
	// ContextTokens is an OPTIONAL OVERRIDE of the model's context window, in
	// tokens. Leave it unset. Shoka DERIVES the window from the backend — Gemini's
	// models.get and Anthropic's models endpoint both report it outright, hosted
	// OpenAI resolves from a published-name table, and a local runtime is asked via
	// a blind read of the configured API style's models endpoint — and corrects itself from the limit
	// a backend states when a request overflows.
	//
	// Set it only when the derivation cannot work or is known to be wrong:
	//
	//   - an OpenAI-compatible server that is neither ollama nor LM Studio, which
	//     exposes no metadata endpoint Shoka can ask;
	//   - a server that states no window on its models endpoint (OpenAI and ollama
	//     both do exactly this);
	//   - a proxy or gateway in front of the backend that rewrites the effective
	//     window or the usage counters;
	//   - a num_ctx deliberately capped BELOW every value the backend would report,
	//     where the operator's number is the truth.
	//
	// It is first in the priority order, so an explicit value always wins.
	//
	// # Why it is not called chat_context_tokens
	//
	// It is one of three per-role input bounds — this one, RerankInputTokens and
	// ClassifierConfig.EmbeddingInputTokens — and since 2026-09-05 all three are stated
	// in TOKENS, which is the unit a backend states a limit in and the unit an operator
	// knows. What makes them one shape is not a shared prefix, though: under `librarian:`
	// the keys `provider`, `base_url`, `model`, `max_steps`, `temperature` and
	// `request_timeout` are ALL the chat model's, unprefixed. The file's rule is that an
	// unprefixed key under `librarian:` is the chat model's and a key for another role
	// names its role. Prefixing this one alone would make it the only chat key that says
	// "chat", which reads as though its six neighbours were somebody else's.
	//
	// Their relative position is one rule too: each role's limit sits beside that role's
	// model key — this one by `model`, RerankInputTokens by `rerank_model`,
	// EmbeddingInputTokens by `embedding_model`.
	//
	// It differs from the other two in WHAT it bounds, and the name says so: they bound
	// what Shoka SENDS in one request, this bounds the WINDOW Shoka budgets prompt and
	// completion against. That is why it is `context_` and they are `input_`.
	ContextTokens int `yaml:"context_tokens"`
	// StartupProbeTimeout bounds the startup connectivity retry for a DECLARED
	// capability whose backend is merely unreachable (see the per-HealthKind abort
	// table): a backend still coming up after a host reboot is waited for, a
	// permanently-down one aborts startup. Only "unreachable" is retried —
	// model_not_found / auth_failed / misconfigured abort immediately, since they
	// never self-heal. 0/unset resolves to defaultStartupProbeTimeout (90s).
	StartupProbeTimeout Duration `yaml:"startup_probe_timeout"`
	// RequestTimeout is the CEILING on ONE model round-trip of the librarian's
	// tool-call loop — the generation itself, which is the longest request on the
	// path and the only one whose duration is unpredictable.
	//
	// **What it is for.** It releases what an agent that has GONE is still
	// occupying. That job was assumed when the key was added on 2026-08-21 and
	// measured on the same day: an agent's disconnect does not reach this server.
	// Neither closing the TCP connection nor abandoning it closes the tool handler's
	// context (measured over 30 seconds in pkg/mcpserve/disconnect_test.go), and the
	// idle-session reap cannot help because session.Close WAITS for an active request
	// rather than cutting it. Only MCP's own cancellation notification reaches a
	// handler, and only a client that sends one. Without this ceiling, a generation
	// whose agent gave up runs to completion — holding a slot of the chat pool and,
	// while it searches, the rerank pool's worker (pkg/librarian/llm, pool.go) and a
	// share of the backend's throughput — and, against a backend that accepted the
	// request and then stopped answering, runs forever.
	//
	// It is a CEILING, not a budget: a caller whose own deadline is sooner keeps it,
	// and it can only ever cut a call short. It applies PER REQUEST — a loop of eight
	// round-trips gets it eight times — because what it exists to catch is one
	// request that stopped, not a question that legitimately needs several minutes of
	// model time.
	//
	// **An absent, zero or negative value resolves to defaultLibrarianRequestTimeout
	// (90s).** There is deliberately no way to spell "unbounded": that was the state
	// this field was added to end. An operator whose CLIENT waits longer than the
	// default must raise this with it — see defaultLibrarianRequestTimeout, which
	// takes its number from how long a client waits, not from how fast a model is.
	RequestTimeout Duration `yaml:"request_timeout"`
	// InFlight is how many chat requests Shoka has at the chat endpoint at once — the
	// consumer count of the chat role's pool (pkg/librarian/llm, pool.go, chat.go). It is
	// a property of the ENDPOINT, which is why it sits beside the endpoint's address and
	// model and is unprefixed like every other chat key under `librarian:`; the rerank
	// role's is `rerank_in_flight` beside `rerank_model`, and the embedder's is
	// `classifier.in_flight` beside `embedding_model`.
	//
	// Within one call the librarian's loop is sequential — one round trip at a time —
	// so this bounds CALLS: how many agents' questions are at the endpoint at once. An
	// MCP client that asks five questions at once puts five loops on the endpoint, and
	// until 2026-09-07 nothing bounded that. Absent or zero resolves to the client's
	// argued default (llm.DefaultChatInFlight, 2 — the smallest count at which a second
	// client's question is at the endpoint beside a running call); the resolution is
	// the configuration owner's (internal/libconfig). Negative is rejected at load.
	//
	// What a caller sees when the bound is full: its step waits, in arrival order, and
	// that wait is NOT under request_timeout — the ceiling starts when the request is
	// issued — so the only bound on it is the caller's own deadline, and the error a
	// caller gets when that ends names the queued interval.
	InFlight int `yaml:"in_flight"`
	// Temperature is the sampling temperature for the librarian's LLM. The zero
	// value (0, the default when the key is absent) keeps the deterministic,
	// greedy behavior every existing deployment already has; set it deliberately
	// only when variance is wanted.
	Temperature float64 `yaml:"temperature"`
	// ReturnPassages makes ask_the_librarian return what the search returns for the question -
	// the ranked rows, each with its marker, path and text, as the search path produces them -
	// instead of an answer the chat model writes (docs/contracts/mcp-v1.md, 4.33). No chat
	// model is consulted for it. Off by default, so the shipped tool answers; it is read when
	// the tool is registered, which is at startup, so changing it takes a restart.
	ReturnPassages bool `yaml:"return_passages"`
	// RerankProvider names the ranking judge, and **the name is the WIRE** — the API
	// shape the request is made in — never the vendor it came from. There are eight, in
	// two kinds:
	//
	// **Ranking wires**, which take a query and a list of passages and score each one:
	// `systemone` (a decision model's `/v1/systemone`, the default), `crossencoder` (the
	// plain `/v1/rerank` shape that llama.cpp `--reranking`,
	// text-embeddings-inference and vLLM serve), `voyage`, `cohere`, `google` (the Cloud
	// Ranking API's, under rerank_project).
	//
	// **Chat wires**, which rank with the deployment's own models and send no ranking
	// request at all: `anthropic`, `openai`, `gemini`, spelled exactly as `provider` is.
	// A chat model writes the answer the question would have and the candidates are
	// ordered by the cosine against the vectors the index already holds. None of the
	// three publishes a ranking service under the credential Shoka holds for it, so
	// there is nothing else such a name could mean.
	//
	// # A name is a shape, so a server of your own needs no word of its own
	//
	// With `rerank_url` given, the address is not a vendor's endpoint — it is the
	// operator's, served with the operator's key and the stated model — so the name is
	// carrying the shape and nothing else. A ranking server speaking Cohere's shape is
	// `rerank_provider: cohere` with your address; a chat server writing the
	// hypothetical answer is `rerank_provider: openai` with yours. See
	// docs/OPERATIONS.md for a worked configuration of each.
	//
	// `librarian.rerank_wire` existed for one commit to say which shape a "free"
	// provider name spoke. The premise was wrong — the name was already the shape — and
	// the key is gone; a configuration carrying it is rejected by the strict decode.
	// `self` is gone with it (see rankProviderSelf).
	//
	// **A shape none of the eight speak is not expressible.** A ranking name outside the
	// five leaves the request undefined and is refused by pkg/librarian/llm, the layer
	// that cannot serve it — so the file still loads and the judge is a recorded
	// failure, not a server that will not start.
	//
	// ABSENT MEANS `systemone`, not the chat `provider`: the decision model is the ranking
	// the product ships with (2026-10-19, directives/2026-10-19-decision-model-to-main.md),
	// and a configuration that has set rerank_url for a /v1/rerank server since 2026-08-07
	// now names `rerank_provider: crossencoder` to keep it. **A
	// judge is configured by this key or by rerank_url**; neither is no reranker, which
	// is the shipped default and a supported configuration — the ranking is its fusion's
	// own order. **Nothing is ever inferred**: a deployment that has a chat model and an
	// embedder does not thereby acquire a judge it never asked for.
	RerankProvider string `yaml:"rerank_provider"`
	// RerankURL is the address the ranking request is sent to, and setting it alone,
	// with no rerank_provider, is the `systemone` provider (until 2026-10-19 it was
	// `crossencoder`, which is now named with rerank_provider).
	//
	// **REQUIRED for a RANKING wire** (validateRerank, 2026-09-08): the operator says
	// where the ranking goes. **OPTIONAL for a CHAT wire**, where absent means that
	// vendor's own documented endpoint, or `base_url` when it is the wire the deployment
	// already chats with.
	//
	// **Given, it is not a vendor's endpoint.** It is the operator's, and what is used is
	// that address, the stated model and the operator's own key — nothing about the
	// vendor is in play. That is what makes every one of the eight wires self-hostable
	// with no second key: the name says the shape and this says who speaks it.
	//
	// Each wire's documented endpoint is still pkg/librarian/llm's default, for a Go
	// caller of that module that is not a Shoka configuration file. For a ranking wire
	// the address is also what decides the credential — the vendor's at the vendor's own
	// endpoint, the operator's at the operator's (llm, rank_credential.go). Nothing reads
	// the address to decide anything else: no localhost check, no hostname match, no
	// scheme test.
	//
	// **Despite living under `librarian:`, the judge applies to every search** —
	// search_files in hybrid mode and ask_the_librarian rank the same corpus through the
	// same judge. A judge that does not answer degrades to the unreranked order rather
	// than failing the query, and the store logs that it degraded.
	RerankURL string `yaml:"rerank_url"`
	// RerankModel is the model the judge is asked for: the ranking service's model, or
	// for a CHAT wire the model that WRITES the hypothetical answer.
	//
	// **Required where nothing can stand in for it, and only there** (validateRerank,
	// 2026-09-08):
	//
	//   - a chat wire EQUAL to `provider` falls back to `model` — the case an operator
	//     wants when the writer should be a smaller and cheaper model of the same
	//     vendor: name the model alone and the address comes with it;
	//   - a chat wire that DIFFERS has no matching block, so it is stated;
	//   - `voyage` and `cohere` require a model in every request and publish no default,
	//     so it is stated (wireAppliesNoDefaultModel);
	//   - `systemone`, `crossencoder` and `google` apply their own when the field is absent, so it may
	//     be OMITTED — a single-model `/v1/rerank` server ranks with what it loaded and
	//     may reject a model it was not built for, and the Ranking API applies its own
	//     current default.
	//
	// **Shoka never chooses a model.** Where a service has a default, an absent key means
	// the FIELD IS OMITTED from the request body and the service applies its own; there
	// is no name in this repository standing in for one, because such a name is a
	// measured value in code that goes stale on the vendor's schedule.
	RerankModel string `yaml:"rerank_model"`
	// RerankProject is the Google Cloud project the `google` wire calls the Ranking API
	// under, and the project the request is billed to (`X-Goog-User-Project`). Asked of
	// `rerank_provider: google` — the wire, which since the name IS the wire is the same
	// thing as the name, so the answer did not change when the free-word premise was
	// withdrawn — WHATEVER the address, because it is a header and a path segment of that
	// request; refused for every other. It is configuration, not a secret, but it appears
	// in no log or error the judge produces.
	RerankProject string `yaml:"rerank_project"`
	// RerankInputTokens is the largest PASSAGE Shoka sends the rerank endpoint in one
	// request, in TOKENS. A passage longer than the bound is cut at a rune boundary
	// before it is sent.
	//
	// # Why the reranker needs one of its own
	//
	// Because it already had one and it was the wrong model's. A passage is a chunk's
	// own text (pkg/search/rerank.go, C.rerank), a chunk's text is what
	// the splitter cut at max_bytes, and max_bytes is derived from the EMBEDDING
	// endpoint's input limit. Two different models, two different limits, one number —
	// set by whichever of them happens to be the embedder.
	//
	// **Absent is the normal case and absent means absent**: passages are sent whole,
	// which is what every deployment does today. Set it only for a rerank endpoint that
	// refuses or truncates a passage the embedder's bound allows — a refusal there
	// costs the whole ranking, since the judge's contract is that any error means "keep
	// the order you had" (pkg/librarian/llm/ranking.go). The hosted providers truncate
	// a long document themselves, at the limit their documentation states; a
	// self-hosted server may refuse instead, and this is the key for it.
	//
	// In TOKENS, and reached through the CEILING: a token spans at least one byte, so a
	// passage of N bytes is at most N tokens, and cutting at N bytes satisfies a bound
	// of N tokens exactly — for every tokeniser and every script, with nothing estimated
	// and so nothing discounted. See LLMConfig.ContextTokens for why the key is not
	// prefixed with its role and this one is.
	//
	// Negative is rejected at load. It is not a build condition — nothing stored depends
	// on it.
	RerankInputTokens int `yaml:"rerank_input_tokens"`
	// RerankInFlight is how many RANKINGS Shoka has at the ranking endpoint at once — the
	// consumer count of the ranking role's pool (pkg/librarian/llm, ranking.go). A
	// ranking is one job — for the `crossencoder` provider every pair of one search and
	// its verification re-read, issued by one worker as one uninterrupted run; for a
	// hosted provider one request carrying the list. Absent or zero resolves to the
	// PROVIDER's argued default (llm.DefaultRankInFlight: 1 for `crossencoder`, where on
	// the server family measured two rankings in flight share one decode and each score
	// is then a function of the other's presence, and 1 for `systemone`, where two at
	// once have not been measured; 2 for a hosted service, by the chat role's argument); the resolution is the configuration owner's (internal/libconfig).
	// Negative is rejected at load. No effect without a judge.
	//
	// Raising it for `crossencoder` is a claim that the server isolates its slots. If
	// the claim is wrong the verification re-read says so — a ranking whose first pair
	// does not reproduce is refused, and the search keeps the order it had — so the cost
	// of being wrong is a search's ranking, never its results.
	//
	// Refused at load for a CHAT wire (open.md items DE/ES): that judge sends no ranking
	// request at all — llm.NewRanker is never called on that arm — so there is no
	// ranking-role pool for this key to size. See validateRerank.
	RerankInFlight int              `yaml:"rerank_in_flight"`
	Classifier     ClassifierConfig `yaml:"embedding"`
}

// ClassifierConfig configures the optional classifier (vector embedding +
// similarity search). When Enabled is false or the section is absent, the
// librarian exposes no classifier. Provider and BaseURL default to the parent
// librarian's values when omitted.
type ClassifierConfig struct {
	Enabled          bool   `yaml:"enabled"`
	Provider         string `yaml:"provider"`
	EmbeddingModel   string `yaml:"embedding_model"`
	EmbeddingBaseURL string `yaml:"embedding_base_url"`

	// EmbeddingInputTokens is the largest text Shoka sends the EMBEDDING endpoint in
	// one request, in TOKENS. It is the operator's override of the request width
	// (storage.deriveInputBound rung 1).
	//
	// # The name, and the unit
	//
	// It replaces `max_input_tokens` (removed 2026-09-05). Two things were wrong with
	// that key and NEITHER of them was the unit.
	//
	// The NAME said neither the role it governs nor how it differs from the chat
	// window: `pkg/librarian/llm/anthropic.go` reads a backend field of exactly that
	// spelling as the CHAT context window, so one name meant two models' limits in one
	// repository. This one says which model it is about, and it sits in the block where
	// that model is configured, beside `embedding_model` — the same rule that puts
	// LLMConfig.RerankInputTokens beside `rerank_model`.
	//
	// The PLACEMENT was the second: a limit is only useful next to the address it
	// applies to, and until 2026-09-05 this rung's own value was multiplied by an
	// assumed 3.0 bytes per token and a 0.9 margin, so the one number an operator states
	// exactly was the number Shoka estimated over.
	//
	// The UNIT is tokens because that is what a model's limit IS, what a backend states,
	// and what an operator knows. Bytes are Shoka's own business — the index rule cuts
	// bytes, chunkWindows slices bytes — and the conversion needs no ratio: a token
	// spans at least one byte, so a text of N bytes is at most N tokens and sending at
	// most N bytes satisfies a bound of N tokens, exactly, for every tokeniser and every
	// script. That CEILING is what storage.deriveInputBound applies, to this rung and to
	// every rung below it (vectorbuild.go). Nothing is estimated, so nothing is
	// discounted: there is no safety margin on this value.
	//
	// **Absent is the normal case**: the ladder asks the endpoint (metadata, a
	// published-name table for a managed API, a probe at the resting width — the widest
	// limit the repository documents), and only what nothing answered is bounded at that
	// resting width itself (llm.RestingInputTokens).
	//
	// It is a BUILD CONDITION (BuildConditions.MaxBytes): changing it discards and
	// rebuilds every project's vector index. Negative is rejected at load.
	//
	// EndpointKind and ModelIdentity let the operator assert model identity explicitly
	// rather than relying on Shoka's auto-classification (see the invalidation design).
	//
	// There is NO query-time similarity floor here (the former min_similarity key was
	// removed 2026-09-04, open.md H, and strict-KnownFields loading now REJECTS a
	// config that still carries it). How far from a question a document may sit is the
	// caller's coarse choice — ask_the_librarian's `band` (open.md BB, the same day:
	// this line first named search_files, which carried the parameter for part of it)
	// — and not a deployment's number; see docs/OPERATIONS.md, Removed keys.
	EmbeddingInputTokens int    `yaml:"embedding_input_tokens"`
	EndpointKind         string `yaml:"endpoint_kind"`
	ModelIdentity        string `yaml:"model_identity"`

	// InFlight is how many embedding requests Shoka has at this endpoint at once — the
	// number of consumers behind the embedding role's pool (pkg/librarian/llm, pool.go).
	// It is a property of the ENDPOINT, which is why it lives beside the endpoint's
	// address and model: one local runner with one parallel slot answers two requests no
	// faster than one, a served model behind a balancer answers eight, and the operator
	// knows which they run. Absent or zero resolves to the client's argued default
	// (llm.DefaultEmbedInFlight, 2 — the smallest count under which the endpoint is
	// never idle between two of our requests, and a question can be in flight beside an
	// index build); the resolution is the configuration owner's (internal/libconfig).
	// Negative is rejected at load.
	InFlight int `yaml:"in_flight"`
}

// LibrarianDeclared reports whether enablement was stated explicitly
// (`librarian.enabled: true|false`). Only a DECLARED capability is subject to
// startup fail-fast; an inferred one keeps the legacy non-blocking behaviour.
func (c LLMConfig) LibrarianDeclared() bool { return c.Enabled != nil }

// LibrarianActive reports whether the librarian chat tool should be wired at all:
// the explicit declaration when present, else the legacy presence-implies-enabled
// inference. This is the single gate for registering ask_the_librarian; the
// classifier has its own independent gate (Classifier.Enabled), so all four
// combinations of the two are expressible.
func (c LLMConfig) LibrarianActive() bool {
	if c.Enabled != nil {
		return *c.Enabled
	}
	return c.IsConfigured()
}

// LibrarianInferred reports the migration case: no explicit declaration, but a
// configured block, so the librarian runs by inference. The caller emits the
// deprecation warning and must NOT apply fail-fast to it.
func (c LLMConfig) LibrarianInferred() bool { return c.Enabled == nil && c.IsConfigured() }

// librarianFieldsSet reports whether any librarian CONNECTION/behaviour field is
// filled in, ignoring the enablement declaration, the probe budget and the
// classifier sub-block. It distinguishes an untouched block from a
// half-configured one so the latter can still be rejected.
func (c LLMConfig) librarianFieldsSet() bool {
	return c.Provider != "" || c.BaseURL != "" || c.Model != "" || c.MaxSteps != 0 || c.Temperature != 0
}

// IsConfigured reports whether the librarian tool should be registered: a
// provider and a model. Whether the env API key is present/valid is verified by
// the startup health-check, not here.
func (c LLMConfig) IsConfigured() bool {
	return c.Provider != "" && c.Model != ""
}

// Validate checks a configured librarian for internal consistency: a known
// provider and a non-empty model. It is only meaningful when some librarian
// field is set; an entirely-empty LLMConfig is "not configured" and skipped by
// callers.
func (c LLMConfig) Validate() error {
	if c.Provider != llmProviderAnthropic && c.Provider != llmProviderOpenAI && c.Provider != llmProviderGemini {
		return fmt.Errorf("librarian.provider must be %q, %q or %q, got %q", llmProviderAnthropic, llmProviderOpenAI, llmProviderGemini, c.Provider)
	}
	if c.Model == "" {
		return fmt.Errorf("librarian.model is required (the provider has no model environment variable)")
	}
	if c.RerankInputTokens < 0 {
		return fmt.Errorf("librarian.rerank_input_tokens must not be negative, got %d", c.RerankInputTokens)
	}
	if c.InFlight < 0 {
		return fmt.Errorf("librarian.in_flight must not be negative, got %d", c.InFlight)
	}
	if c.RerankInFlight < 0 {
		return fmt.Errorf("librarian.rerank_in_flight must not be negative, got %d", c.RerankInFlight)
	}
	if err := c.validateRerank(); err != nil {
		return err
	}
	if c.Classifier.Enabled {
		if err := c.Classifier.validate(c.Provider); err != nil {
			return err
		}
	}
	return nil
}

// JudgeConfigured reports whether the ranking has a judge: a provider named, or an
// address for the default one. Whitespace is neither. It is the ONE reading of the
// question, made from the configuration alone — internal/libconfig answers it from here,
// and nothing asks a constructor's pointer.
func (c LLMConfig) JudgeConfigured() bool {
	return strings.TrimSpace(c.RerankProvider) != "" || strings.TrimSpace(c.RerankURL) != ""
}

// ResolvedRerankProvider is the ranking provider a judge is built for: the key's value,
// or `systemone` when it is absent (see RerankProvider for why not the parent's).
func (c LLMConfig) ResolvedRerankProvider() string {
	if p := strings.TrimSpace(c.RerankProvider); p != "" {
		return p
	}
	return rankProviderSystemOne
}

// validateRerank checks the ranking judge's keys against what its provider requires,
// so a judge that cannot be built is refused at load rather than at the first search.
// With no judge configured every rerank key is inert and none is checked, which is what
// "no effect without a judge" means.
//
// # The rule (2026-09-08): the name IS the wire
//
// `librarian.rerank_provider` names an API SHAPE, and there are two kinds of shape:
//
//	if the name is a CHAT wire (anthropic, openai, gemini):
//	    it ranks with the deployment's own models — a chat model writes the answer the
//	    question would have and the candidates are ordered by the cosine against the
//	    vectors the index measured. No ranking request is sent.
//	    classifier.enabled false → error   (that is where the vectors are)
//	    rerank_model empty and the wire is not librarian.provider → error
//	    rerank_url   empty → that vendor's own documented endpoint
//	    each empty key with the wire EQUAL to librarian.provider → the chat block's
//	    the credential is the chat client's own, and Shoka reads none
//	else (a RANKING wire: systemone, crossencoder, voyage, cohere, google):
//	    rerank_url   empty → error
//	    rerank_model empty → error only where that service publishes no default
//	    the credential is the service's, and its rule is llm's (rank_credential.go)
//
// # What a name supplies, and when
//
// Three things, and two of them only when a key is absent:
//
//   - **The wire** — always. It is what the request is shaped as, and nothing else can say
//     it.
//   - **The documented endpoint** — only when `rerank_url` is omitted. GIVEN AN ADDRESS THE
//     NAME CONTRIBUTES NO ENDPOINT AT ALL, and no vendor: what is used is that address, the
//     stated model and the operator's own key.
//   - **A default model** — only when `rerank_model` is omitted, and only where the service
//     has one to apply.
//
// So writing a name is doing vendor-specific work only where a key is absent, and with both
// keys given it selects a shape and nothing more. **That is why a server of the operator's
// needs no word of its own**: an operator whose ranking server speaks Cohere's shape writes
// `rerank_provider: cohere` with their own address, model and key, and an operator whose
// chat server writes the hypothetical answer writes `rerank_provider: openai` with theirs.
// `librarian.rerank_wire` existed for one commit on the premise that the name was a free
// word needing resolution to a shape; the name was already the shape, and the key is gone.
//
// # Which names exist is still not this function's business
//
// The ranking arm is defined NEGATIVELY — not a chat wire — so any word lands in it and is
// checked for what that arm requires. Whether a shape can be SERVED is pkg/librarian/llm's
// business: a name outside its four leaves the request shape undefined and is refused
// there, by the layer that cannot serve it, so the file still loads and the judge is a
// recorded failure rather than a server that will not start.
//
// # Where each check lives, and why it is not all in one place
//
// **Here**: everything that is a fact about the CONFIGURATION FILE — which keys are
// present, and which are meaningless for the arm the name is on. An operator meets these at
// load, with the key named, and never needs the source.
//
// **internal/libconfig (ResolveJudge)**: the fallbacks, because resolution is what that
// package does and it is where the chat block is already resolved once.
//
// **pkg/librarian/llm**: the credential, because a credential is an environment fact read
// where the request is made; and whether a name is a wire it speaks.
func (c LLMConfig) validateRerank() error {
	if !c.JudgeConfigured() {
		return nil
	}
	prov := c.ResolvedRerankProvider()
	url := strings.TrimSpace(c.RerankURL) != ""
	model := strings.TrimSpace(c.RerankModel) != ""
	project := strings.TrimSpace(c.RerankProject) != ""

	// `self` was a value here from 2026-09-08 until 2026-09-08 and never shipped. It
	// meant "rank with a chat model I will describe": an address, a model, and
	// `rerank_chat_provider` naming the chat wire that address spoke. With the name
	// being the wire that is the wire's own name with an address — the same
	// configuration written twice — so the word is refused rather than aliased, because
	// a second value meaning the first is the duplication this rule removes.
	if prov == rankProviderSelf {
		return fmt.Errorf("librarian.rerank_provider %q is not a name: a name is the WIRE, so write the chat wire your writer speaks — "+
			"%q for a server speaking the OpenAI chat shape, which is what %q meant, or %q or %q — and address it with librarian.rerank_url",
			rankProviderSelf, llmProviderOpenAI, rankProviderSelf, llmProviderAnthropic, llmProviderGemini)
	}

	if isChatProvider(prov) {
		// A CHAT wire: it ranks by the cosine between the hypothetical answer and
		// the vector the index measured, so a deployment with no embedder has
		// nothing for it to compare against. That is a configuration fact, known
		// here, and refusing it at load is better than a judge that degrades every
		// search.
		if !c.Classifier.Enabled {
			return fmt.Errorf("librarian.embedding.enabled must be true for rerank_provider %q: "+
				"it is a chat wire, so it ranks by the vectors the index measured, and without an embedder there are none", prov)
		}
		// The address is optional — absent is that vendor's own documented endpoint
		// — so only the model has to be stated, and only when this is not the wire
		// the deployment already chats with.
		if !model && prov != strings.TrimSpace(c.Provider) {
			return fmt.Errorf("librarian.rerank_model is required for rerank_provider %q when librarian.provider is not %q: "+
				"set it to the model that writes the hypothetical answer — it falls back to librarian.model only when "+
				"that is the same wire", prov, prov)
		}
		// A chat wire sends no ranking request (open.md items DE/ES): it ranks by the
		// cosine between the hypothetical answer and a vector the index already holds,
		// so there is no ranking-role pool for this key to size — `llm.NewRanker` is
		// never called on this arm at all. What actually bounds such a ranking is the
		// CHAT pool (the hypothetical answer's completion) and the EMBED pool (nothing
		// further, since the candidate vectors are already indexed), neither the
		// ranking role's. Refused here rather than resolved to a number that governs
		// nothing, the same shape rerank_project is refused in for a non-google wire.
		if c.RerankInFlight != 0 {
			return fmt.Errorf("librarian.rerank_in_flight has no effect for rerank_provider %q: it is a chat wire, "+
				"so no ranking request is ever sent — librarian.in_flight, the writer's own chat-pool key, "+
				"is what bounds this instead", prov)
		}
	} else {
		// A RANKING wire. It is nobody's chat block, so there is nothing for an
		// absent key to mean and the operator says where the ranking goes.
		if !url {
			return fmt.Errorf("librarian.rerank_url is required for rerank_provider %q: set it to the address the ranking request is sent to — "+
				"the service's own documented endpoint, or your own server speaking that wire", prov)
		}
		// The MODEL is required only where the service applies no default of its
		// own. Where it does, an absent key means the field is omitted from the
		// request and the service's own default applies — which is the whole of what
		// "a default model" can mean here, because a model name chosen by Shoka
		// would be a measured value in code that goes stale on a vendor's schedule.
		if !model && wireAppliesNoDefaultModel(prov) {
			return fmt.Errorf("librarian.rerank_model is required for rerank_provider %q: that service takes a model in every "+
				"request and applies no default when the field is absent, so there is nothing for an empty key to mean", prov)
		}
	}

	// The project belongs to one wire: it is a header and a path segment of the Ranking
	// API's request, so it is asked of that wire and is meaningless to every other. The
	// name being the wire changes nothing about which — it is `google`, as it was.
	if prov == rankProviderGoogle {
		if !project {
			return fmt.Errorf("librarian.rerank_project is required for rerank_provider %q: the Google Cloud project the Ranking API is called under", prov)
		}
	} else if project {
		return fmt.Errorf("librarian.rerank_project is the %q wire's and has no meaning for rerank_provider %q", rankProviderGoogle, prov)
	}
	return nil
}

// wireAppliesNoDefaultModel reports whether a ranking wire's service takes a model in every
// request rather than applying one of its own when the field is absent. It is read from
// what each service documents, not chosen:
//
//   - `voyage` — `model` is REQUIRED by the Reranker API. No default. Key required.
//   - `cohere` — `model` is REQUIRED by the Rerank API. No default. Key required.
//   - `systemone` — a decision-model server's `/v1/systemone`; the field is omitted when
//     the key is empty and the endpoint applies its own (rank_systemone.go). Key optional.
//   - `crossencoder` — a self-hosted `/v1/rerank` server serves ONE model; the field is
//     omitted from the request when the key is empty and the server ranks with what it
//     loaded, which a single-model server may in fact reject a `model` for. Key optional.
//   - `google` — `model` is optional and an absent field means the service's own current
//     default ranking model. The field is already omitted when empty
//     (rank_google.go, body). Key optional.
//
// A name that is none of the five is not asked for a model: what it is asked for is
// whether it is a wire at all, and that refusal is pkg/librarian/llm's.
func wireAppliesNoDefaultModel(prov string) bool {
	return prov == rankProviderVoyage || prov == rankProviderCohere
}

// isChatProvider reports whether name is one of the three chat wires — the names that make
// `librarian.rerank_provider` a judge that sends no ranking request. It is
// llm.RanksWithOwnModels' reading, duplicated for the same reason the wire names are.
func isChatProvider(name string) bool {
	return name == llmProviderAnthropic || name == llmProviderOpenAI || name == llmProviderGemini
}

func (c ClassifierConfig) validate(parentProvider string) error {
	if c.EmbeddingModel == "" {
		return fmt.Errorf("librarian.embedding.embedding_model is required when embedding is enabled")
	}
	prov := c.Provider
	if prov == "" {
		prov = parentProvider
	}
	if prov == llmProviderAnthropic {
		return fmt.Errorf("librarian.embedding: provider %q does not support embeddings", llmProviderAnthropic)
	}
	if prov != llmProviderOpenAI && prov != llmProviderGemini {
		return fmt.Errorf("librarian.embedding.provider must be %q or %q, got %q", llmProviderOpenAI, llmProviderGemini, prov)
	}
	if c.InFlight < 0 {
		return fmt.Errorf("librarian.embedding.in_flight must not be negative, got %d", c.InFlight)
	}
	if c.EmbeddingInputTokens < 0 {
		return fmt.Errorf("librarian.embedding.embedding_input_tokens must not be negative, got %d", c.EmbeddingInputTokens)
	}
	return nil
}

// ResolvedProvider returns the classifier's provider, falling back to the
// parent librarian's provider when omitted.
func (c ClassifierConfig) ResolvedProvider(parentProvider string) string {
	if c.Provider != "" {
		return c.Provider
	}
	return parentProvider
}

// ResolvedBaseURL returns the classifier's embedding base URL, falling back
// to the parent librarian's base URL when omitted.
func (c ClassifierConfig) ResolvedBaseURL(parentBaseURL string) string {
	if c.EmbeddingBaseURL != "" {
		return c.EmbeddingBaseURL
	}
	return parentBaseURL
}

// llm provider names, kept in sync with pkg/librarian/llm. They are duplicated
// (not imported) so internal/config carries no dependency on pkg/librarian.
const (
	llmProviderAnthropic = "anthropic"
	llmProviderOpenAI    = "openai"
	llmProviderGemini    = "gemini"
)

// Ranking provider names, kept in sync with pkg/librarian/llm.RankProviders for the same
// reason.
const (
	rankProviderCrossEncoder = "crossencoder"
	rankProviderSystemOne    = "systemone"
	rankProviderVoyage       = "voyage"
	rankProviderCohere       = "cohere"
	rankProviderGoogle       = "google"
	// rankProviderSelf is a REMOVED value of `librarian.rerank_provider`, kept only so
	// that validateRerank can refuse it by name and say what to write instead. It meant
	// "rank with a chat model I will describe" — an address, a model, and
	// `rerank_chat_provider` naming the chat wire that address spoke — which, once a name
	// is the wire, is that wire's own name with an address. It lived on one unmerged
	// branch and never shipped.
	rankProviderSelf = "self"
)

type Config struct {
	Server struct {
		HTTP  ServerSettings `yaml:"http"`
		MCP   MCPConfig      `yaml:"mcp"`
		Auth  AuthConfig     `yaml:"auth"`
		Log   LogConfig      `yaml:"log"`
		Debug DebugConfig    `yaml:"debug"`
		// ShutdownGrace is how long a listener waits, after the stop signal, for the
		// requests that are ALREADY RUNNING to finish before it ends them. It is not a
		// wait for clients to go away: a connection that has not begun a request is
		// closed at once (see serveListener in cmd/shoka), so this bounds in-flight
		// work only. Absent, zero or negative resolves to defaultShutdownGrace.
		ShutdownGrace Duration `yaml:"shutdown_grace"`
	} `yaml:"server"`
	Identity IdentityConfig `yaml:"identity"`
	Storage  struct {
		BaseDir      string             `yaml:"base_dir"`
		DriftScan    DriftScanConfig    `yaml:"drift_scan"`
		LostFound    LostFoundConfig    `yaml:"lost_found"`
		Index        IndexConfig        `yaml:"index"`
		Backup       BackupConfig       `yaml:"backup"`
		OAuthCleaner OAuthCleanerConfig `yaml:"oauth_cleaner"`
		DeletedLog   DeletedLogConfig   `yaml:"deleted_log"`
	} `yaml:"storage"`
	FileLock  FileLockConfig  `yaml:"filelock"`
	WAL       WALConfig       `yaml:"wal"`
	WALWorker WALWorkerConfig `yaml:"wal_worker"`
	Notify    NotifyConfig    `yaml:"notify"`
	Metrics   MetricsConfig   `yaml:"metrics"`
	Catalog   CatalogConfig   `yaml:"catalog"`
	Webhooks  []WebhookConfig `yaml:"webhooks"`
	Librarian LLMConfig       `yaml:"librarian"`
}

// OAuth token-lifetime defaults (B-71 Stage 5), finite and GitHub-informed. GitHub
// App expiring user tokens default to ~8h access / ~6mo rotating refresh; Shoka
// rotates refresh too, so it keeps a tighter 1h access (store-backed, instantly
// revocable) and a conservative 90d rotating refresh suited to a single-operator
// self-hosted server. These are also the no-indefinite floor: a 0/unset/negative
// TTL resolves UP to these in applyDefaults, so no path mints an unbounded expiry.
const (
	defaultAccessTokenTTL       = Duration(time.Hour)
	defaultRefreshTokenTTL      = Duration(90 * 24 * time.Hour)
	defaultAuthorizationCodeTTL = Duration(time.Minute)
)

// defaultStartupProbeTimeout bounds the startup connectivity retry for a DECLARED
// capability reporting "unreachable". It is a ONE-SHOT startup wait, never a
// recurring health poll: long enough that a backend still coming up alongside
// Shoka (an ollama restarting with the host) is waited for, short enough that a
// genuinely absent backend fails the start promptly rather than hanging a
// process supervisor.
const defaultStartupProbeTimeout = Duration(90 * time.Second)

// defaultLibrarianRequestTimeout is the ceiling one librarian model round-trip
// gets when `librarian.request_timeout` is absent, zero or negative.
//
// **The number comes from how long a CLIENT waits, not from how fast a model is.**
// That is the correction of 2026-08-21: the first value (10m) was reasoned from
// Shoka's own cross-encoder bound and a four-model speed comparison, and neither is
// about the case the ceiling exists for — an answer nobody is left to receive.
//
// Shoka's clients reach it over Streamable HTTP, and a Claude Code MCP tool call to
// an HTTP server carries three limits: a wall-clock limit (~28h by default), an idle
// window with no response and no progress notification (5 minutes), and a
// per-request timer covering everything up to the server's FIRST RESPONSE BYTE
// (60 seconds unless a per-server `timeout` or MCP_TOOL_TIMEOUT raises it).
//
// The first-byte timer is the one that binds, and that is measured rather than
// assumed: pkg/mcpserve's TestHandler_NothingReachesTheClientUntilTheToolAnswers
// records that ZERO bytes reach the client while a tool is still running. The SDK
// writes a priming event only when an event store is configured and the protocol
// predates 2026-07-28, and Shoka configures none; ask_the_librarian sends no
// progress notifications either. So a call that has not answered has sent nothing,
// and the client abandons it at sixty seconds.
//
// Ninety seconds is that sixty plus half again. The margin is deliberate and small:
// Shoka should never be the FIRST of the two to give up — a server-side cut is
// reported as an unreachable backend (see the HealthKind table), so beating the
// client's own timeout would turn Shoka's configuration into the apparent fault —
// while everything past the client's window is work for a caller who has gone.
// TestTheCeilingIsSizedByTheCallersPatience pins that band rather than the bare
// number, so a future change has to argue with the reason and not just the constant.
//
// An operator who RAISES the client's timeout (a per-server `timeout` in .mcp.json,
// or MCP_TOOL_TIMEOUT) must raise `librarian.request_timeout` with it, or Shoka will
// cut calls that client is still waiting on.
// It is livecfg's constant and not a second 90s written here (2026-08-28). The two were
// declared separately and kept equal by TestTheServerAndTheGatesAgreeOnTheCeiling, which is
// a test standing in for a declaration: it caught a divergence but could not prevent one,
// and the value the gates read and the value the server resolves are by definition the same
// number. livecfg owns it because livecfg is what a gate reads; this is the server saying so.
const defaultLibrarianRequestTimeout = Duration(livecfg.DefaultRequestTimeout)

// callerFirstByteTimeout is the documented default of the per-request timer a Claude
// Code MCP tool call to an HTTP server runs: the client abandons the call if the
// server has sent no byte of a response within this long. It is not Shoka's setting
// and Shoka cannot read it; it is recorded here because it is what
// defaultLibrarianRequestTimeout is derived FROM, and a derivation that lives only in
// prose drifts. See defaultLibrarianRequestTimeout.
const callerFirstByteTimeout = 60 * time.Second

// defaultShutdownGrace is how long a listener gives the requests already running
// when the stop signal arrives, if `server.shutdown_grace` is absent, zero or negative.
//
// **DERIVED from the slowest request a live Shoka server was measured to serve.** On
// 2026-09-11 the live suite's own instrumentation (pkg/testspan's Trip spans, 51 round
// trips across TestLiveHTTPInterop_*, TestLiveHTTPSessionCalls, TestEnablementMatrix_*
// and TestLiveMCP_TwoTransports_*) recorded a slowest round trip of 35.363 ms — a
// standalone-SSE `GET /mcp` — and a slowest tool dispatch (`POST /mcp`) of 15.999 ms.
// Four times the slowest measurement is 142 ms: the same factor cmd/shoka-test's
// -deadline-factor argues, that four times what a thing took is not slow but stuck. The
// constant is one second, the next whole second above it, because a bound written in tens
// of milliseconds is one a loaded machine turns into a false cut — and a second is still
// 28 times the slowest request ever measured here.
//
// **What it deliberately does NOT cover.** `ask_the_librarian` is bounded by
// `librarian.request_timeout` (90 s by default — see defaultLibrarianRequestTimeout), and
// a librarian call in flight when the operator stops the server IS cut by this grace. That
// is the intended trade and it is stated rather than discovered: the alternative is a
// process that ignores Ctrl-C for a minute and a half, and `signal.NotifyContext` keeps
// the handler registered, so a second Ctrl-C would not rescue the operator either. A
// deployment that would rather wait sets `server.shutdown_grace` to its own number.
const defaultShutdownGrace = Duration(time.Second)

// DefaultShutdownGrace is defaultShutdownGrace as a time.Duration, exported so that
// anything which has to OUTLAST a Shoka listener's shutdown derives its own bound from
// this one number instead of writing a second copy of it. Its only consumer today is the
// live test harness's stop(), whose five seconds used to equal the server's five seconds —
// a promise and its check being the same literal, which is not a check at all.
const DefaultShutdownGrace = time.Duration(defaultShutdownGrace)

// defaultMCPSessionTimeout is the idle-reap timeout for MCP sessions when
// server.mcp.session_timeout is unset (see MCPConfig.SessionTimeout). 72h clears
// the longest realistic idle gap in Shoka's single-operator workflow — a coder
// session left open across a full weekend — while still bounding an abandoned
// connection so leaked session-map entries cannot grow unbounded over a long
// uptime. The reap is idle-reset by the SDK, so an active session is never cut.
const defaultMCPSessionTimeout = Duration(72 * time.Hour)

// applyDefaults fills zero-valued storage-redesign tunables with the defaults
// from the directive (§12). These defaults also live in the component packages
// (so a zero value remains safe there); resolving them here keeps the wired
// configuration explicit and inspectable. Fields where 0 is a meaningful value
// (drift_scan.interval, metrics.addr) are left untouched.
func (c *Config) applyDefaults() {
	if c.FileLock.MaxLeaseDuration == 0 {
		c.FileLock.MaxLeaseDuration = Duration(5 * time.Minute)
	}
	if c.FileLock.ReaperInterval == 0 {
		c.FileLock.ReaperInterval = Duration(1 * time.Second)
	}
	if c.WAL.MaxEntries == 0 {
		c.WAL.MaxEntries = 1000
	}
	if c.Notify.MaxEntries == 0 {
		c.Notify.MaxEntries = 1000
	}
	if c.WALWorker.MinWorkers == 0 {
		c.WALWorker.MinWorkers = 1
	}
	if c.WALWorker.MaxWorkers == 0 {
		c.WALWorker.MaxWorkers = 8
	}
	if c.WALWorker.IdleTimeout == 0 {
		c.WALWorker.IdleTimeout = Duration(30 * time.Second)
	}
	if c.WALWorker.ScanInterval == 0 {
		c.WALWorker.ScanInterval = Duration(100 * time.Millisecond)
	}
	if c.WALWorker.BackoffInitial == 0 {
		c.WALWorker.BackoffInitial = Duration(100 * time.Millisecond)
	}
	if c.WALWorker.BackoffMax == 0 {
		c.WALWorker.BackoffMax = Duration(30 * time.Second)
	}
	if c.Server.ShutdownGrace <= 0 {
		c.Server.ShutdownGrace = defaultShutdownGrace
	}
	// WebUI login session lifetime (B-28 stage 1): default 30 days.
	if c.Server.Auth.Users.SessionTTL == 0 {
		c.Server.Auth.Users.SessionTTL = Duration(720 * time.Hour)
	}
	// Identity defaults (single-user mode). Absent config still yields a valid,
	// intentional author rather than falling back to environmental git config.
	if c.Identity.User.Name == "" {
		c.Identity.User.Name = "Shoka Operator"
	}
	if c.Identity.User.Email == "" {
		c.Identity.User.Email = "operator@shoka.local"
	}
	if c.Identity.AgentDefault.Name == "" {
		c.Identity.AgentDefault.Name = "shoka-agent"
	}
	// Lost+found worker: default to a 5-minute sweep interval (the directive's
	// default). Enabled defaults to true via LostFoundConfig.IsEnabled.
	if c.Storage.LostFound.Interval == 0 {
		c.Storage.LostFound.Interval = Duration(5 * time.Minute)
	}
	// Index repair worker (I1): default to a 5-minute sweep interval, mirroring
	// lost+found. Enabled defaults to true via IndexConfig.IsEnabled.
	if c.Storage.Index.Interval == 0 {
		c.Storage.Index.Interval = Duration(5 * time.Minute)
	}
	// OAuth dead-series cleaner (2026-06-15 authz foundation): default a 1h tick.
	// Enabled defaults to TRUE via OAuthCleanerConfig.IsEnabled (the operator's intent
	// — dead tokens are not worth keeping); the sweep only runs when the OAuth store
	// exists (OAuth configured). No grace (B-71 Stage 5): expiry ⇒ immediately swept.
	if c.Storage.OAuthCleaner.Interval == 0 {
		c.Storage.OAuthCleaner.Interval = Duration(time.Hour)
	}
	// OAuth token lifetimes (B-71 Stage 5): finite, GitHub-informed defaults, and a
	// NO-INDEFINITE floor — 0/unset/negative is NEVER "forever," it resolves to the
	// finite default here, so every consumer (the AS /token path AND the self-issued
	// OAUTH_ISSUE_SELF path) receives a finite TTL and no application path can mint an
	// unbounded expiry. (GitHub App expiring user tokens: access ~8h, refresh ~6mo,
	// rotating — Shoka rotates too; it keeps a tighter 1h access and a conservative 90d
	// rotating refresh for a single-operator self-hosted server.)
	if c.Server.MCP.OAuth.AccessTokenTTL <= 0 {
		c.Server.MCP.OAuth.AccessTokenTTL = defaultAccessTokenTTL
	}
	if c.Server.MCP.OAuth.RefreshTokenTTL <= 0 {
		c.Server.MCP.OAuth.RefreshTokenTTL = defaultRefreshTokenTTL
	}
	if c.Server.MCP.OAuth.AuthorizationCodeTTL <= 0 {
		c.Server.MCP.OAuth.AuthorizationCodeTTL = defaultAuthorizationCodeTTL
	}
	// MCP idle-session reap (2026-07-26 reap-idle-mcp-sessions): 0/unset/negative
	// resolves to the finite 72h default rather than the SDK's "never reap" — the
	// hardening intent is that an abandoned session is ALWAYS eventually bounded.
	// The reap is idle-reset (see MCPConfig.SessionTimeout), so this never cuts an
	// active or legitimately-idle-but-alive session.
	if c.Server.MCP.SessionTimeout <= 0 {
		c.Server.MCP.SessionTimeout = defaultMCPSessionTimeout
	}
	// Startup connectivity retry budget for declared capabilities (2026-07-30
	// enablement + fail-fast): 0/unset/negative resolves to the finite default so
	// an "unreachable" backend is always waited for a bounded, non-zero time.
	if c.Librarian.StartupProbeTimeout <= 0 {
		c.Librarian.StartupProbeTimeout = defaultStartupProbeTimeout
	}
	// The librarian generation's per-request ceiling (2026-08-21). Absent, zero and
	// negative all resolve to the finite default, so no deployment runs a generation
	// with nothing bounding it but its caller.
	if c.Librarian.RequestTimeout <= 0 {
		c.Librarian.RequestTimeout = defaultLibrarianRequestTimeout
	}
	// Backup scheduler (B-70): default a 24h cadence and whole-store scope.
	// Enabled defaults to FALSE (BackupConfig.IsEnabled); retention_count defaults
	// to 7 unless explicitly set (EffectiveRetentionCount).
	if c.Storage.Backup.Interval == 0 {
		c.Storage.Backup.Interval = Duration(24 * time.Hour)
	}
	if c.Storage.Backup.Scope == "" {
		c.Storage.Backup.Scope = "all"
	}
	if c.Storage.Backup.RetentionCount == nil {
		seven := 7
		c.Storage.Backup.RetentionCount = &seven
	}
	// ask_the_librarian (B-73): a sensible tool-call loop budget when the
	// librarian is configured but max_steps is left unset. Broad, multi-document
	// synthesis questions spend several steps searching/listing before they begin
	// reading, then need one step per document plus a final synthesis step; a live
	// trace of a six-document query exhausted a budget of 8 after reading only two
	// documents. 12 (matching the loop's own hardcoded fallback) leaves room to
	// gather several sources and still synthesize.
	if c.Librarian.IsConfigured() && c.Librarian.MaxSteps <= 0 {
		c.Librarian.MaxSteps = 12
	}
}

func (c *Config) Validate() error {
	if c.Storage.BaseDir == "" {
		return errors.New("storage.base_dir is required")
	}
	if c.Server.HTTP.Listen == "" {
		return errors.New("server.http.listen is required")
	}
	// B-50 presence semantics: at least one MCP transport must be configured.
	// Each opens iff its listen address is set; both is valid; neither is invalid
	// (a Shoka with no MCP transport serves nothing). This replaces the former
	// single `server.mcp.listen is required` check.
	if c.Server.MCP.Plain.Listen == "" && c.Server.MCP.OAuth.Listen == "" {
		return errors.New("at least one MCP transport must be configured: set server.mcp.plain.listen and/or server.mcp.oauth.listen")
	}
	switch c.Server.Log.Level {
	case "", "error", "warn", "info", "debug":
	default:
		return fmt.Errorf("server.log.level must be one of error|warn|info|debug, got %q", c.Server.Log.Level)
	}
	switch c.Server.Log.Format {
	case "", "text", "json":
	default:
		return fmt.Errorf("server.log.format must be one of text|json, got %q", c.Server.Log.Format)
	}
	// B-66 log destination: stderr (default) or file. A file destination needs a
	// path, and its bound knobs must be non-negative. The writer is not opened
	// here — validation is side-effect-free (B-58 --config-check binds nothing).
	switch c.Server.Log.Output {
	case "", "stderr":
	case "file":
		if c.Server.Log.File.Path == "" {
			return errors.New("server.log.file.path is required when server.log.output is \"file\"")
		}
	default:
		return fmt.Errorf("server.log.output must be one of stderr|file, got %q", c.Server.Log.Output)
	}
	if c.Server.Log.File.MaxSizeMB < 0 || c.Server.Log.File.MaxBackups < 0 || c.Server.Log.File.MaxAgeDays < 0 {
		return errors.New("server.log.file max_size_mb, max_backups and max_age_days must be >= 0 (0 = bounded default)")
	}
	// B-63 §2.3: the registration posture is cimd (default) or dcr; any other value
	// is a config error so a typo cannot silently leave the AS advertising neither.
	switch c.Server.MCP.OAuth.RegistrationMode {
	case "", "cimd", "dcr":
	default:
		return fmt.Errorf("server.mcp.oauth.registration_mode must be one of cimd|dcr, got %q", c.Server.MCP.OAuth.RegistrationMode)
	}
	if c.WALWorker.MinWorkers < 0 || c.WALWorker.MaxWorkers < 0 {
		return errors.New("wal_worker.min_workers and wal_worker.max_workers must be non-negative")
	}
	if c.WALWorker.MaxWorkers > 0 && c.WALWorker.MinWorkers > c.WALWorker.MaxWorkers {
		return fmt.Errorf("wal_worker.min_workers (%d) must not exceed max_workers (%d)", c.WALWorker.MinWorkers, c.WALWorker.MaxWorkers)
	}
	if c.WAL.MaxEntries < 0 {
		return errors.New("wal.max_entries must be non-negative")
	}
	// Backup (B-70): the scope syntax is always validated; a destination is
	// required only when the scheduler is enabled.
	if err := validateBackupScope(c.Storage.Backup.Scope); err != nil {
		return err
	}
	if c.Storage.Backup.IsEnabled() && c.Storage.Backup.OutputDir == "" {
		return errors.New("storage.backup.output_dir is required when storage.backup.enabled is true")
	}
	if c.Storage.Backup.RetentionDays < 0 {
		return errors.New("storage.backup.retention_days must be non-negative (0 = off)")
	}
	// ask_the_librarian + classifier: the two capabilities are INDEPENDENT, so
	// validate whichever is active rather than assuming the classifier rides on a
	// configured librarian.
	//   - librarian active  → the full block must cohere (known provider + model),
	//                         and LLMConfig.Validate also validates an enabled
	//                         classifier underneath it.
	//   - librarian off but classifier on → validate the classifier ALONE: it must
	//                         still resolve a provider (its own or the block's) and
	//                         name an embedding model, but no librarian `model` is
	//                         required. This makes the semantic-search-only cell
	//                         statically checkable by --config-check instead of
	//                         failing later at startup.
	// An entirely-empty block with no classifier is "not configured" and skipped.
	switch {
	case c.Librarian.LibrarianActive():
		if err := c.Librarian.Validate(); err != nil {
			return err
		}
	case c.Librarian.Classifier.Enabled:
		if err := c.Librarian.Classifier.validate(c.Librarian.Provider); err != nil {
			return err
		}
		if err := c.Librarian.validateRerank(); err != nil {
			return err
		}
	case c.Librarian.Enabled == nil && c.Librarian.librarianFieldsSet():
		// Neither capability is active, but the block is partially filled and was
		// never explicitly disabled — the long-standing guardrail against a
		// half-configured librarian (e.g. a provider with no model) still applies.
		// An explicit `enabled: false` silences it: the operator has said they mean
		// the block to be inert.
		if err := c.Librarian.Validate(); err != nil {
			return err
		}
	default:
		// The chat tool is off and there is no classifier. The ranking judge is still
		// independent of both — it applies to every search — so its keys are checked
		// on their own, the way the classifier's are in the cell above.
		if err := c.Librarian.validateRerank(); err != nil {
			return err
		}
	}
	return nil
}

func Load(path string) (*Config, error) {
	var cfg Config
	// Strict decoding (B-58): an unknown or misplaced key is a HARD error naming the
	// offending key + line, not silently dropped. Before B-58 yaml.Unmarshal ignored
	// unrecognised keys, so a typo'd / wrongly-nested setting (e.g. dump_http outside
	// server.debug) took effect nowhere with no error — discoverable only by restart
	// and trial-connect (the B-57 debug cycle). The strict, io.EOF-tolerant (empty ⇒
	// all-defaults) load MECHANISM is shared across the Shoka family via pkg/configload
	// (D9 promotion); only the section structs + applyDefaults/Validate below are
	// Shoka-specific. The full legitimate key set is the yaml tags on Config and its
	// nested structs; shoka.example.yaml decodes cleanly.
	//
	// The file is read here, rather than left to configload.Load, so the bytes can pass
	// through acceptLegacyClassifierKey first (open.md item BT) — the one exception to
	// "the full legitimate key set is the yaml tags": `librarian.classifier` is the old
	// spelling of `librarian.embedding` and is rewritten before strict decoding sees it,
	// silently, rather than becoming a hard load error.
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config file: %w", err)
	}
	if err := configload.Decode(acceptLegacyClassifierKey(data), &cfg); err != nil {
		return nil, err
	}

	cfg.applyDefaults()

	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("invalid configuration: %w", err)
	}

	return &cfg, nil
}

// acceptLegacyClassifierKey rewrites a config's `librarian.classifier` block to
// `librarian.embedding` before strict decoding (open.md item BT: the block was
// named for something it stopped being — nothing under it is a classifier any
// more — and the rename must not turn an old-spelled file into a load error).
//
// It is a no-op, returning data unchanged, whenever there is nothing to
// rewrite: malformed YAML, no `librarian` block, no `classifier` key under it,
// or an `embedding` key already present beside it (an ambiguous file — both
// spelled — is left for strict decoding to reject `classifier` as unknown,
// naming its own line). A caller who never wrote the old spelling gets back
// exactly the bytes it read; only a file that needs the rewrite is
// re-marshalled, so strict decoding's own line numbers are what every other
// mistake is reported against.
func acceptLegacyClassifierKey(data []byte) []byte {
	var doc map[string]any
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return data
	}
	librarian, ok := doc["librarian"].(map[string]any)
	if !ok {
		return data
	}
	old, hasOld := librarian["classifier"]
	if !hasOld {
		return data
	}
	if _, hasNew := librarian["embedding"]; hasNew {
		return data
	}
	librarian["embedding"] = old
	delete(librarian, "classifier")
	rewritten, err := yaml.Marshal(doc)
	if err != nil {
		return data
	}
	return rewritten
}

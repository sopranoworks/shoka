package tests

// The test configuration's ladder, for the gates in this package.
//
// # What this is, and what it is NOT
//
// `manifest/never.md` requires a test to take its endpoint and its model from the
// repository's own test configuration, and forbids reading the deployment's file to get
// either. `9923e11` wrote that configuration — `internal/librariansrc/testdata/embedder.yaml`
// — and a reader for it. This reads THE SAME FILE, through THE SAME LOADER
// (`libbench.LoadConfigs`), and applies THE SAME RULES (`livegate`). There is one
// configuration and one set of values; nothing here declares a backend.
//
// # Why the rungs are restated here rather than shared
//
// The reader `9923e11` wrote is `internal/librariansrc/testconfig_test.go`, in
// `package librariansrc_test`. An external test package is not importable — by anything,
// ever — and it cannot be moved into `package librariansrc` either, because it uses
// `libbench.LoadConfigs` and `libbench` imports `librariansrc`, which is an import cycle.
// So the rungs are restated, and this is the one place in the tree where they are.
//
// What it would take to remove the restatement: the reader moved into an importable
// package — `libbench` is the candidate, since it already owns the loader and the shape —
// which costs the guarantee `9923e11` §3 chose deliberately, that no non-test build
// contains the code naming the path. That is a decision, not a tidy-up, and it is named in
// `reports/2026-08-27-the-other-eleven.md` rather than taken in passing.
//
// It does NOT read `SHOKA_CONFIG`, and `livecfg` supplies only the residency probe, the
// credential's variable name and the endpoint's host — none of which opens a file.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/pkg/librarian/livecfg"
	"github.com/sopranoworks/shoka/pkg/librarian/livegate"
)

// testBackendConfigPath is the same file `internal/librariansrc/testconfig_test.go` reads,
// from this package's directory — which is where `go test` runs this binary. It is
// deliberately not derived from an environment variable: a path that can be repointed is a
// path that can be pointed at the deployment's file.
const testBackendConfigPath = "../internal/librariansrc/testdata/embedder.yaml"

// testConfiguredBackend walks the CHAT ladder over the test configuration and returns the
// backend, in the shape (`livecfg.Backend`) the gates in this package already consume.
//
// The rungs are `livegate.Backend`'s, in `livegate.Backend`'s order: a configured model, an
// endpoint for it, a credential — or, at a loopback address that authorises nothing, the
// inert placeholder `internal/storage`'s `diagKey` has supplied since `34e5c42` —
// reachability, and residency READ BEFORE any generation and never satisfied by one.
//
// RequestTimeout is RESOLVED the way the server resolves it: an omitted value becomes
// `livecfg.DefaultRequestTimeout`. RerankURL and RerankModel are READ from the file as of
// 2026-08-28, like every other field. `rerank_url` names the operator's llama.cpp reranker,
// recovered that day from this project's report for `a10282e`
// (`reports/2026-08-07-reranking-end-to-end-complete.md` §1.3's verbatim call, corroborated
// at §4.2 and §5) — CORRECTED from an earlier note here that said no address was chosen
// because none was recoverable. It was recoverable; it was in a report rather than in the
// tree, because the gate read it from the environment. `rerank_model` stays empty: the
// working request in §1.3 carried no model field and the server named its own, which is the
// single-model case `internal/config/config.go` says to send no model to.
// `internal/librariansrc/testdata/embedder.yaml` holds the values and the whole account.
func testConfiguredBackend(t *testing.T, unchecked string) livecfg.Backend {
	t.Helper()

	if _, err := os.Stat(testBackendConfigPath); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			livegate.Unmet(t, fmt.Sprintf(
				"no test configuration at %s — the repository names no backend for a gate to ask, "+
					"and the deployment's file is not read to fill the gap",
				testBackendConfigPath), unchecked)
		}
		livegate.Unmet(t, fmt.Sprintf("the test configuration %s could not be stat'd: %v",
			testBackendConfigPath, err), unchecked)
	}

	// Past this line the configuration is PRESENT, so what follows is the repository being
	// wrong rather than a run that could not happen.
	configs, err := libbench.LoadConfigs(testBackendConfigPath)
	if err != nil {
		t.Fatalf("TEST CONFIG INVALID: %s did not load: %v", testBackendConfigPath, err)
	}
	if len(configs) != 1 {
		t.Fatalf("TEST CONFIG INVALID: %s holds %d configs; this reader takes exactly one, so that "+
			"a file which grows a second arm cannot have its first silently chosen",
			testBackendConfigPath, len(configs))
	}
	cfg, source := configs[0], testBackendConfigPath

	if strings.TrimSpace(cfg.Model) == "" {
		livegate.Unmet(t, fmt.Sprintf("%s names no model, so there is no chat backend to ask", source),
			unchecked)
	}
	if strings.TrimSpace(cfg.BaseURL) == "" {
		livegate.Unmet(t, fmt.Sprintf(
			"%s names no base_url, so provider %q would be called at ITS OWN hosted endpoint; "+
				"this gate calls local endpoints only, and issued no request",
			source, cfg.Provider), unchecked)
	}

	present, names := (livecfg.Backend{Provider: cfg.Provider}).KeyPresent()
	switch {
	case present:
		// An exported credential is used and never overwritten.
	case len(names) == 0:
		t.Fatalf("TEST CONFIG INVALID: %s names provider %q, for which no credential variable is "+
			"known", source, cfg.Provider)
	case !loopbackEndpoint(cfg.BaseURL):
		livegate.Unmet(t, fmt.Sprintf(
			"no credential in the environment for provider %q (the SDK reads %s; Shoka never "+
				"handles a key, so the environment IS the key's configuration) and %s names %s, "+
				"which is not a loopback address — a placeholder would be sent to a host that can "+
				"refuse it, so no request was issued",
			cfg.Provider, strings.Join(names, " or "), source, livecfg.Origin(cfg.BaseURL)), unchecked)
	default:
		t.Setenv(names[0], "local-endpoint-placeholder")
		t.Logf("no %s exported, and %s names the loopback endpoint %s, which authorises nothing: an "+
			"inert placeholder is supplied for this test only, as internal/storage's diagKey does",
			names[0], source, livecfg.Origin(cfg.BaseURL))
	}

	host := livecfg.HostPort(cfg.BaseURL)
	conn, derr := net.DialTimeout("tcp", host, 1*time.Second)
	if derr != nil {
		livegate.Unmet(t, fmt.Sprintf(
			"the backend %s names is unreachable at %s: %v — ask_the_librarian cannot work without it",
			source, host, derr), unchecked)
	} else {
		_ = conn.Close()
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	loaded, known, perr := livecfg.Resident(ctx, cfg.BaseURL, cfg.Model)
	if perr != nil {
		livegate.Unmet(t, fmt.Sprintf(
			"residency at %s could not be read: %v — so whether a run would LOAD the model %s names "+
				"is unknown, and a gate must not find that out by loading one",
			livecfg.Origin(cfg.BaseURL), perr, source), unchecked)
	}
	if known && !loaded {
		livegate.Unmet(t, fmt.Sprintf(
			"the model %q that %s names is not resident at %s (it holds %v); a gate must not be the "+
				"thing that loads a model — a run of it must not evict what the deployment is serving",
			cfg.Model, source, livecfg.Origin(cfg.BaseURL),
			livecfg.ResidentNames(ctx, cfg.BaseURL)), unchecked)
	}

	residencyUnchanged(t, cfg.BaseURL)

	timeout := cfg.RequestTimeout
	if timeout <= 0 {
		timeout = livecfg.DefaultRequestTimeout
	}
	return livecfg.Backend{
		Source:         source,
		Provider:       cfg.Provider,
		BaseURL:        cfg.BaseURL,
		Model:          cfg.Model,
		MaxSteps:       cfg.MaxSteps,
		RerankURL:      cfg.RerankURL,
		RerankModel:    cfg.RerankModel,
		RequestTimeout: timeout,
		Classifier: livecfg.Embeddings{
			Enabled:  cfg.EmbedModel != "",
			Provider: cfg.Provider,
			BaseURL:  cfg.BaseURL,
			Model:    cfg.EmbedModel,
		},
	}
}

// loopbackEndpoint reports whether a base URL addresses this machine. The reserved name
// below is a name for THIS machine, not the address of any backend — nothing here says
// where a model is, which is the configuration's to say.
func loopbackEndpoint(baseURL string) bool {
	host, _, err := net.SplitHostPort(livecfg.HostPort(baseURL))
	if err != nil {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// residencyUnchanged reads what the endpoint holds BEFORE this gate asks it anything, and
// again on the way out, and FAILS when the two differ. The ladder above already refuses to
// run when the model is not resident, so this is not the safety mechanism — it is the
// evidence that a gate whose premise is "a run of it must not evict what the deployment is
// serving" did not. It is a t.Cleanup because the run that most needs the after-reading is
// the run that FAILED.
//
// It is `internal/librariansrc/testconfig_test.go`'s, restated here for the same reason the
// ladder is: an external test package cannot be imported. See the note at the top.
func residencyUnchanged(t *testing.T, baseURL string) {
	t.Helper()

	before := livecfg.ResidentNames(context.Background(), baseURL)
	sort.Strings(before)
	t.Logf("RESIDENT BEFORE (%s): %v", livecfg.Origin(baseURL), before)

	t.Cleanup(func() {
		after := livecfg.ResidentNames(context.Background(), baseURL)
		sort.Strings(after)
		t.Logf("RESIDENT AFTER  (%s): %v", livecfg.Origin(baseURL), after)
		if !reflect.DeepEqual(before, after) {
			t.Errorf("the set of models resident at %s is not what it was before this gate ran "+
				"(before %v, after %v). Either this gate loaded one — which it must never do, "+
				"because a load evicts what the deployment is serving — or something else on the "+
				"machine changed it while the gate was running. Both readings are reportable and "+
				"neither is ignorable, so this fails rather than choosing between them.",
				livecfg.Origin(baseURL), before, after)
		}
	})
}

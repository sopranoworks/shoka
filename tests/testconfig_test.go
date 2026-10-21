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
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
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

// testBackendConfig resolves the arm this package's gates read, and is the rung under every
// other one: an ABSENT configuration is a precondition the run lacked (`livegate.Unmet`), an
// INVALID one is the repository being wrong (`t.Fatalf`). It is the same line
// `internal/librariansrc/testconfig_test.go` draws, in the same words, for the same file.
//
// It was inline in `testConfiguredBackend` until 2026-09-04 (`open.md` item C). It came out
// because the calibration rung runs BEFORE the head — a row must not ask a backend anything
// to discover that its patterns are not that backend's — and so needs the arm without walking
// the ladder to get it.
func testBackendConfig(t *testing.T, unchecked string) (libbench.Config, string) {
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
	return configs[0], testBackendConfigPath
}

// testConfiguredBackend walks the CHAT ladder over the test configuration and returns the
// backend, in the shape (`livecfg.Backend`) the gates in this package already consume.
//
// The rungs are `livegate.Backend`'s, in `livegate.Backend`'s order: a configured model, an
// endpoint for it, a credential — or, at a loopback address that authorises nothing, the
// inert placeholder `internal/storage`'s `diagKey` has supplied since `34e5c42` —
// reachability, and — since 2026-09-03 — whether the backend will call a tool at all
// (`livegate.ToolsUsable`).
//
// CORRECTED 2026-09-03, twice on the same day. This list used to end "and residency READ
// BEFORE any generation and never satisfied by one". Item AO deleted the residency rung, and
// item AQ added a rung that IS a generation — so both halves of that clause are now false and
// the sentence is rewritten rather than left standing.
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
	livegate.RefuseInHermeticScope(t, "testConfiguredBackend") // before the configuration is read or anything dialled

	cfg, source := testBackendConfig(t, unchecked)

	if strings.TrimSpace(cfg.Model) == "" {
		livegate.Unmet(t, fmt.Sprintf("%s names no model, so there is no chat backend to ask", source),
			unchecked)
	}
	if strings.TrimSpace(cfg.BaseURL) == "" && !cfg.HostedChat() {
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
	var conn net.Conn
	var derr error
	if !cfg.HostedChat() { // a hosted vendor's endpoint is not dialled: the tool rung below is the first request
		// DERIVED, and it is the same number for the same reason as pkg/librarian/livegate's
		// Reachable and internal/librariansrc's testConfiguredBackend: a TCP connect to an
		// address the operator's config names completes in microseconds on loopback and under a
		// millisecond on a LAN, and one second is 28 times the slowest whole HTTP round trip
		// ever measured against a live Shoka server here (35.363ms). Only an address that is not
		// answering reaches it, which is the finding the gate reports.
		conn, derr = net.DialTimeout("tcp", host, 1*time.Second)
	}
	if derr != nil {
		livegate.Unmet(t, fmt.Sprintf(
			"the backend %s names is unreachable at %s: %v — ask_the_librarian cannot work without it",
			source, host, derr), unchecked)
	} else if conn != nil {
		_ = conn.Close()
	}

	// The residency rung that stood here is REMOVED — 2026-09-03, open.md item AO.
	//
	// It read `GET {origin}/api/ps` and refused the run when the endpoint stated
	// residency and was not holding the model this head resolves, on the premise that a
	// gate causing a load evicts what the deployment is serving. **The premise does not
	// hold**: an endpoint that evicts in order to serve the model it is configured for is
	// doing what it was configured to do, and the side hosting the model is what logs it;
	// one that rejects the request instead states its reason, and the rung that got the
	// rejection fails carrying the endpoint's own words.
	//
	// The evidence step (`livegate.ResidencyUnchanged`) went with it, and with it the
	// claim these rows PRODUCED evidence that they evicted nothing. What remains true, and
	// is the whole of what was ever guaranteed: this head asks for the model the configuration names and
	// no other.

	timeout := cfg.RequestTimeout
	if timeout <= 0 {
		timeout = livecfg.DefaultRequestTimeout
	}
	backend := livecfg.Backend{
		Source:         source,
		Provider:       cfg.Provider,
		BaseURL:        cfg.BaseURL,
		Model:          cfg.Model,
		MaxSteps:       cfg.MaxSteps,
		RerankURL:      cfg.RerankURL,
		RerankModel:    cfg.RerankModel,
		RerankProvider: cfg.RerankProvider,
		RequestTimeout: timeout,
		Classifier: livecfg.Embeddings{
			Enabled:  cfg.EmbedModel != "",
			Provider: cfg.EmbedderProvider(),
			BaseURL:  cfg.EmbedderBaseURL(),
			Model:    cfg.EmbedModel,
		},
	}

	// The rung that follows the dial is `livegate.ToolsUsable` — ADDED 2026-09-03, open.md
	// item AQ. It asks the configured backend one question it cannot answer without the one
	// tool it is given, and fails when no tool is asked for: a backend whose tools cannot be
	// used is unusable for the librarian in the same way one that will not connect is, and
	// both are access facts rather than calibrations. **It is the first rung that is itself a
	// generation** — every rung before it reads or dials — and that is deliberate: the
	// question cannot be answered without asking it.
	//
	// It is applied HERE and not in `testEmbedderBackend`: a row that contacts the embedding
	// endpoint and never a chat model is not downstream of a tool call and must not fail for
	// one.
	if !livegate.ToolsUsable(t, backend, unchecked) {
		return livecfg.Backend{}
	}
	return backend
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

// # The residency evidence that stood here — GONE 2026-09-03 (open.md item AO)
//
// A three-line history, kept in one place so the next reader does not find two half-truths.
//
//  1. Until 2026-09-03 each of the three ladder heads carried its own verbatim copy of a
//     `residencyUnchanged`, reading what the endpoint held before a gate ran and again
//     after, and failing when the two differed.
//  2. Item M moved it into `livegate.ResidencyUnchanged` — one implementation — and fixed
//     the half that made it unable to fail: an endpoint answering no residency reading used
//     to arrive as an empty list on both sides, so the check compared two unanswered
//     questions.
//  3. Item AO deleted all of it, the same day: `ResidencyUnchanged`, `livecfg.Resident`,
//     `livecfg.ResidentNames`, the rungs in these heads, and the pin that they were called.
//
// **The claim that is withdrawn**: that these rows produce evidence that a run did not
// evict what the deployment is serving. It is withdrawn not because it was unprovable here
// — M had made it provable — but because **the harm it was evidence about is not harm**. An
// endpoint that evicts what it holds in order to serve the model it is configured for is
// doing what it was configured to do, and the side hosting the model is what logs it; one
// that rejects the request instead states its reason, and the failing rung carries the
// endpoint's own words.
//
// **What is still true, and is all that was ever guaranteed**: this head asks for the model
// the configuration names and no other.

package tests

// The test configuration's ladder, for the gates in this package.
//
// # What this is, and what it is NOT
//
// A test takes its endpoint and its model from the repository's own test configuration,
// `internal/librariansrc/testdata/embedder.yaml`, and never from the deployment's file. This
// reads THE SAME FILE, through THE SAME LOADER (`libbench.LoadConfigs`), and applies THE SAME
// RULES (`livegate`) as the root module's reader for it. There is one configuration and one
// set of values; nothing here declares a backend.
//
// # Why the rungs are restated here rather than shared
//
// An external test package is not importable — by anything,
// ever — and it cannot be moved into `package librariansrc` either, because it uses
// `libbench.LoadConfigs` and `libbench` imports `librariansrc`, which is an import cycle.
// So the rungs are restated, and this is the one place in the tree where they are.
//
// What it would take to remove the restatement: the reader moved into an importable
// package — `libbench` is the candidate, since it already owns the loader and the shape —
// which costs the guarantee, chosen deliberately, that no non-test build contains the code
// naming the path. That is a trade-off, not a tidy-up.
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
// It used to be inline in `testConfiguredBackend`. It came out because the calibration rung
// runs BEFORE the head — a row must not ask a backend anything to discover that its patterns
// are not that backend's — and so needs the arm without walking the ladder to get it.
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
// RequestTimeout is RESOLVED the way the server resolves it: an omitted value becomes
// `livecfg.DefaultRequestTimeout`. RerankURL and RerankModel are READ from the file, like
// every other field. `rerank_url` names a local reranker. `rerank_model` stays empty: the
// server names its own model, which is the single-model case `internal/config/config.go`
// says to send no model to. `internal/librariansrc/testdata/embedder.yaml` holds the values
// and the whole account.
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
		// millisecond on a LAN, and one second is many times what a whole HTTP round trip to a
		// live Shoka server takes. Only an address that is not answering reaches it, which is what
		// the gate reports.
		conn, derr = net.DialTimeout("tcp", host, 1*time.Second)
	}
	if derr != nil {
		livegate.Unmet(t, fmt.Sprintf(
			"the backend %s names is unreachable at %s: %v — ask_the_librarian cannot work without it",
			source, host, derr), unchecked)
	} else if conn != nil {
		_ = conn.Close()
	}

	// There is no residency rung here.
	//
	// Reading `GET {origin}/api/ps` and refusing the run when the endpoint states
	// residency and is not holding the model this head resolves would rest on the premise
	// that a gate causing a load evicts what the deployment is serving.
	//
	// Nor do these rows claim to PRODUCE evidence that they evicted nothing. What is
	// guaranteed is this: the head asks for the model the configuration names and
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

	// The rung that follows the dial is `livegate.ToolsUsable`. It asks the configured
	// backend one question it cannot answer without the one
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

// # No residency evidence
//
//
//
// These rows produce no evidence that a run did not
// evict what the deployment is serving, and need none, because
// **the harm it would be evidence about is not harm**. An
// endpoint that evicts what it holds in order to serve the model it is configured for is
// doing what it was configured to do, and the side hosting the model is what logs it; one
// that rejects the request instead states its reason, and the failing rung carries the
// endpoint's own words.
//
// **What is still true, and is all that was ever guaranteed**: this head asks for the model
// the configuration names and no other.

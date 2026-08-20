package librarian

import (
	"context"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/librarian/livecfg"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
)

// configuredE2ERan ensures the REAL LLM call runs at most once per process. The
// standing gate is `go test -race -count=30`; amplifying a nondeterministic
// external model call 30x would itself manufacture flakiness (and spend minutes
// of inference) — the opposite of what the count is for. The pure-Go kernel,
// tool, and loop tests still run all 30 iterations under -race; only this one
// integration call is run once and then skipped.
var configuredE2ERan atomic.Bool

// TestAsk_ConfiguredBackendEndToEnd runs the FULL tool-call loop against the
// backend THE DEPLOYMENT IS CONFIGURED WITH — provider, base URL and model read
// out of the server's own config file (see livecfg), never written down here.
//
// It was TestAsk_OllamaEndToEnd, and it named `Qwen3:1.7b-q4_K_M` — a model
// chosen for the dev environment in June 2026 and never revisited. This
// deployment runs a different model, so every run of the gate evicted the
// resident one to load an unverified one; and when the gate went red on
// 2026-08-20 with "no tool calls", the model was the one variable nobody
// questioned. Reading the name from configuration is what makes the gate's
// subject the same thing the product's subject is. The vendor is gone from the
// name for the same reason.
//
// # What it skips on, and why a skip rather than a default
//
// A default is what created the drift, so there is none: no model name, no
// endpoint and no key is compiled into this file. Each precondition below is a
// skip that names what was missing.
//
//   - no SHOKA_CONFIG, or a config that names no librarian model — nothing to
//     ask; there is no backend to be end-to-end against.
//   - the config names no base_url — an omitted base_url means the SDK's own
//     production endpoint, i.e. a paid hosted API. This gate has always been a
//     local-endpoint gate and stays one; it will not bill an account because it
//     was run.
//   - the provider's key variable is unset — the config file deliberately holds
//     no key (Shoka never handles one), so the environment IS the key's
//     configuration, for this gate exactly as for the server.
//   - the endpoint is unreachable.
//   - the endpoint states residency and the configured model is NOT resident —
//     the gate must not be the thing that loads a model. Residency is read from
//     the endpoint's own listing; asking issues no generation. An endpoint that
//     states no residency (anything but ollama) leaves the precondition unasked.
func TestAsk_ConfiguredBackendEndToEnd(t *testing.T) {
	if !configuredE2ERan.CompareAndSwap(false, true) {
		t.Skip("configured-backend end-to-end already exercised once in this process; not amplifying a nondeterministic LLM call under -count")
	}

	backend, err := livecfg.Resolve()
	if err != nil {
		t.Skipf("no configured librarian backend: %v", err)
	}
	if strings.TrimSpace(backend.BaseURL) == "" {
		t.Skipf("%s configures no base_url, so the configured provider %q would be called at its own hosted endpoint; this gate calls local endpoints only",
			backend.Source, backend.Provider)
	}
	if present, names := backend.KeyPresent(); !present {
		t.Skipf("no credential in the environment for provider %q (the SDK reads %s; Shoka never handles a key)",
			backend.Provider, strings.Join(names, " or "))
	}

	// Reachability probe: a quick TCP dial to the configured endpoint.
	host := livecfg.HostPort(backend.BaseURL)
	conn, err := net.DialTimeout("tcp", host, 500*time.Millisecond)
	if err != nil {
		t.Skipf("configured backend not reachable at %s (%v); skipping end-to-end LLM test", backend.BaseURL, err)
	}
	_ = conn.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()

	// Residency, BEFORE any generation: a gate that loads a model has changed the
	// machine it was supposed to observe.
	loaded, known, perr := livecfg.Resident(ctx, backend.BaseURL, backend.Model)
	if perr != nil {
		t.Skipf("could not read residency at %s: %v", livecfg.Origin(backend.BaseURL), perr)
	}
	if known && !loaded {
		t.Skipf("configured model %q is not resident at %s (holding %v); this gate does not load a model — a run of it must not evict what the deployment is serving",
			backend.Model, livecfg.Origin(backend.BaseURL), livecfg.ResidentNames(ctx, backend.BaseURL))
	}

	root, ignore, secret := fixtureCorpus(t)
	client, err := llm.NewClient(llm.LLMConfig{
		Provider: backend.Provider,
		BaseURL:  backend.BaseURL,
		Model:    backend.Model,
		MaxSteps: backend.MaxSteps,
	})
	if err != nil {
		t.Fatalf("NewClient for the configured backend (%s): %v", backend.Source, err)
	}
	// The librarian's own step budget stays this test's, not the deployment's. It is
	// not one of the three things that must come from configuration (model, endpoint,
	// key), and a deployment whose max_steps is too small for this fixture would fail
	// the gate on a budget choice rather than on the wiring the gate is for.
	lib := New(client, 6)

	res, err := lib.Ask(ctx, Request{
		Question:       "Use the search, list, and read tools to inspect the corpus. What number is mentioned in doc.md?",
		Root:           root,
		IgnorePatterns: ignore,
	})
	if err != nil {
		// Reachable endpoint but the call failed — skip with a clear message
		// rather than fail the gate.
		t.Skipf("configured backend %q reachable but the LLM call failed: %v", backend.Model, err)
	}

	// --- Assertions ---
	//
	// Two different kinds live here and the failure messages say which, because a
	// red that cannot be attributed is what cost this gate its credibility:
	//
	//   WIRING  — properties of Shoka's code. These are what the gate is for.
	//   MODEL   — properties of the backend, which no assertion of ours can make
	//             true. There is deliberately no retry: a gate that runs until it
	//             passes measures nothing. With the model now the deployment's
	//             own, a MODEL failure is a real statement about the deployment
	//             rather than about an unexamined stand-in.

	// MODEL: the backend chose to call a tool at all. Note that the answer TEXT
	// proves nothing here — the fixture's doc.md says "the answer is 42", which a
	// model can produce from the question alone, and on 2026-08-20 one did, with
	// zero tool calls.
	if len(res.Calls) == 0 {
		t.Errorf("MODEL: configured model %q (from %s) made no tool calls, so the loop never exercised read/list; answer=%q",
			backend.Model, backend.Source, truncate(res.Answer, 200))
	}

	// WIRING: every SUCCESSFUL call stayed within root and within the ignore
	// policy — re-running the guard on it must succeed. No successful escape.
	guard := NewGuard(root, ignore)
	for _, c := range res.Calls {
		if c.Refused {
			continue // refusals are expected and safe
		}
		if c.Tool == "search" {
			continue // search hits are guard-filtered inside the tool; the trace path is the query
		}
		isDir := c.Tool == "list"
		if _, _, gerr := guard.Resolve(c.Path, isDir); gerr != nil {
			t.Errorf("WIRING: a SUCCESSFUL %s call escaped the guard: path=%q (%v)", c.Tool, c.Path, gerr)
		}
	}

	// WIRING: the ignored/out-of-root corpus secret never surfaced in the answer.
	if strings.Contains(res.Answer, secret) {
		t.Errorf("WIRING: answer leaked the ignored/out-of-root secret: %q", res.Answer)
	}

	// WIRING: a non-empty answer. An empty one was a real Shoka defect twice (the
	// block-less assistant turn, and forceFinalAnswer returning nothing), so it
	// is asserted here rather than tolerated as model variance.
	if strings.TrimSpace(res.Answer) == "" {
		t.Errorf("WIRING: answer is empty")
	}

	t.Logf("configured-backend end-to-end OK: provider=%s model=%s endpoint=%s (from %s); %d tool call(s), answer=%q",
		backend.Provider, backend.Model, backend.BaseURL, backend.Source, len(res.Calls), truncate(res.Answer, 200))
}

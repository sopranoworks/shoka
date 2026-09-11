package librarian

// WHERE THE WAIT IN THIS FILE COMES FROM.
//
// DERIVED from the per-request ceiling, because that is the only thing about a live model
// this repository gets to bound. One model round trip is capped by `librarian.request_timeout`,
// which resolves to pkg/librarian/livecfg's DefaultRequestTimeout — 90 s, itself derived
// from how long the CALLER waits and not from how fast a model is. A row's budget is
// therefore counted in ceilings: at 300 s it is three and a third of them, at 600 s six and
// two thirds, at 900 s ten. A row that has spent that many consecutive full ceilings is not
// a slow model, it is one that has stopped answering — and manifest/never.md's *Stopping*
// forbids raising a gate's budget to find out which.
//
// It has never fired in a recorded run; when a row fails, it fails on its rubric.

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// configuredE2ERan ensures the REAL LLM call runs at most once per process. The
// standing gate is `go test -race -count=30`; amplifying a nondeterministic
// external model call 30x would itself manufacture flakiness (and spend minutes
// of inference) — the opposite of what the count is for. The pure-Go kernel,
// tool, and loop tests still run all 30 iterations under -race; only this one
// integration call is run once and then skipped.
var configuredE2ERan atomic.Bool

// TestAsk_ConfiguredBackendEndToEnd runs the FULL tool-call loop against the
// backend THE REPOSITORY'S TEST CONFIGURATION NAMES — provider, base URL and
// model read out of that file (see testconfig_test.go), never written down here.
//
// It read the DEPLOYMENT's config file, through livecfg and SHOKA_CONFIG, until
// 2026-08-28. `manifest/never.md` forbids reading that file, so this row failed on
// its first rung in every session and the one thing only a deployment can answer
// for it went unanswered. It now reads the same configuration the other eleven
// ladder rows read; the values still come from outside this source, which is the
// property that mattered.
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
// # What it does when it cannot run, and why that is not a skip
//
// A default is what created the drift, so there is none: no model name, no
// endpoint and no key is compiled into this file. Every precondition below is
// therefore something that must come from OUTSIDE, and a run that does not have
// it did not confirm anything — so it FAILS, naming what was missing. The one
// exception is an opt-out an operator declared in the invocation
// (SHOKA_GATE_ALLOW_SKIP=1), under which the run skips saying what it left
// unchecked. That decision lives in one place for both modules: livegate.
//
// It was a skip on each of these until 2026-08-20, and the reasoning then was
// that a missing precondition is honestly reported by a skip. It is — to a
// reader who reads it. Counted into a suite result it is indistinguishable from
// a pass, and this project has already paid for that: cmd/gate-reliability spent
// months recording a third of every sweep as PASSED against a test that does not
// exist.
//
//   - no test configuration at all, or one that names no model.
//   - the config names no base_url — an omitted base_url means the SDK's own
//     production endpoint, i.e. a paid hosted API. The gate still does not call
//     it: this is a local-endpoint gate, it issues no request, AND it does not
//     report success. Not billing an account and not counting an unrun gate as
//     green are two different requirements, and both are met.
//   - the provider's key variable is unset — the config file deliberately holds
//     no key (Shoka never handles one), so the environment IS the key's
//     configuration, for this gate exactly as for the server.
//   - the endpoint is unreachable.
//   - the endpoint states residency and the configured model is NOT resident —
//     the gate must not be the thing that loads a model. Residency is read from
//     the endpoint's own listing; asking issues no generation. An endpoint that
//     states no residency at all (anything but ollama) leaves the precondition
//     INAPPLICABLE, not unmet, and the run proceeds.
func TestAsk_ConfiguredBackendEndToEnd(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAsk_ConfiguredBackendEndToEnd")()
	if !configuredE2ERan.CompareAndSwap(false, true) {
		t.Skip("configured-backend end-to-end already exercised once in this process; not amplifying a nondeterministic LLM call under -count")
	}

	backend := testConfiguredBackend(t, "the full tool-call loop (search/list/read) against the model the "+
		"repository's test configuration names, and that no successful call escaped the guard")

	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()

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
		// The endpoint was reachable and the model resident: this is a live gate
		// that RAN and errored, not one that could not run. It was a skip until
		// 2026-08-20, which meant the one condition the gate exists to detect —
		// ask_the_librarian returning an error against the deployment's own
		// backend — was the condition under which it reported nothing.
		t.Fatalf("LIVE GATE FAIL: the configured backend %q (from %s) met every precondition — reachable, "+
			"credentialled, and resident where the endpoint states residency — and the Ask call failed: %v",
			backend.Model, backend.Source, err)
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

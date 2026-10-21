package librarian

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// Window derivation (2026-08-01). The window is a property of the MODEL, and the
// model changes at runtime, so it cannot be a startup constant. These are hermetic:
// fake clients and an httptest ollama, no backend.

// --- per-case floors --------------------------------------------------------

// TestFloors_HostedNoLongerGets4096 is the present defect this fixes. Before, a
// universal 4096 applied to every backend: right for a bare local runtime, absurd
// for a hosted 200k-token model, which would summarise constantly for no reason.
func TestFloors_HostedNoLongerGets4096(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestFloors_HostedNoLongerGets4096")()
	cases := []struct {
		name string
		fp   Fingerprint
		want int
		why  string
	}{
		{"hosted, recognised name", Fingerprint{Provider: "openai", Model: "gpt-4o"}, 128000,
			"a recognised managed name resolves from the table on the FIRST query, not to a floor"},
		{"hosted, recognised o-series", Fingerprint{Provider: "openai", Model: "o3-mini"}, 200000, ""},
		{"hosted, dated snapshot", Fingerprint{Provider: "openai", Model: "gpt-4o-2024-11-20"}, 128000,
			"a dated snapshot resolves to its family"},
		{"hosted, unrecognised name", Fingerprint{Provider: "anthropic", Model: "some-new-model"}, llm.FloorManaged,
			"an unrecognised MANAGED model falls to 8192, never to 4096"},
		{"local runtime", Fingerprint{Provider: "openai", BaseURL: "http://localhost:11434/v1", Model: "gpt-oss:20b"}, llm.FloorLocal,
			"4096 survives HERE alone — it is ollama's own default and a local server may genuinely serve that little"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := c.fp.Floor(); got != c.want {
				t.Errorf("Floor() = %d, want %d — %s", got, c.want, c.why)
			}
		})
	}

	// The headline: the same model name that would once have yielded 4096.
	hosted := Fingerprint{Provider: "openai", Model: "gpt-4o"}
	if hosted.Floor() == DefaultWindowTokens {
		t.Errorf("a hosted gpt-4o still floors at %d — the universal-4096 defect is not fixed", DefaultWindowTokens)
	}
}

// --- the local-runtime derivation --------------------------------------------

// fakeOllama serves the two metadata endpoints, so the preference between them is
// exercised against real wire shapes rather than asserted.
func fakeOllama(t *testing.T, psCtx int, showTrained int) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/ps", func(w http.ResponseWriter, r *http.Request) {
		if psCtx <= 0 {
			_ = json.NewEncoder(w).Encode(map[string]any{"models": []any{}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"models": []any{
			map[string]any{"name": "gpt-oss:20b", "model": "gpt-oss:20b", "context_length": psCtx},
		}})
	})
	mux.HandleFunc("/api/show", func(w http.ResponseWriter, r *http.Request) {
		if showTrained <= 0 {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"model_info": map[string]any{
			"general.architecture":                        "gptoss",
			"gptoss.context_length":                       showTrained,
			"gptoss.rope.scaling.original_context_length": 4096,
		}})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL + "/v1"
}

// windowerClient is a Client that also reports a window, so the Librarian's
// derivation path can be driven without a backend.
type windowerClient struct {
	scriptedClient
	tokens int
	source string
	err    error
	calls  int
}

func (c *windowerClient) ContextWindow(ctx context.Context) (int, string, error) {
	c.calls++
	return c.tokens, c.source, c.err
}

// The /api/ps-vs-/api/show test that stood here is deleted, not adapted: the
// behaviour it asserted is gone. Those are one vendor's private endpoints, and a
// derivation built on them cannot survive an operator swapping what listens on the
// port — which is the case that matters. The blind read that replaced it is covered in
// llm/window_blind_test.go, where the acceptance test is the swap itself.

// TestFingerprint_ChangeDropsToTheFloorThenRises pins the asymmetry that
// justifies not blocking the first query: too SMALL is degraded, too LARGE is
// broken, so the transient after a change is deliberately the small one.
func TestFingerprint_ChangeDropsToTheFloorThenRises(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestFingerprint_ChangeDropsToTheFloorThenRises")()
	c := &windowerClient{tokens: 128000, source: llm.WindowSourceTable}
	l := New(c, 8).WithFingerprint(0, Fingerprint{Provider: "openai", Model: "gpt-4o"})

	// Before deriving: the floor for this kind of backend.
	if w := l.currentWindow(); w.tokens != 128000 || w.source != SourceFloor {
		t.Fatalf("pre-derivation: %+v, want the gpt-4o table floor with source floor", w)
	}
	l.DeriveWindow(context.Background())
	if w := l.currentWindow(); w.tokens != 128000 || w.source != llm.WindowSourceTable {
		t.Errorf("post-derivation: %+v, want 128000 from the table", w)
	}

	// A model switch to a SMALLER-windowed local runtime: the budget must fall
	// immediately, not keep the old, larger number.
	c.tokens, c.source = 8192, llm.WindowSourceAPI
	l.SetFingerprint(Fingerprint{Provider: "openai", BaseURL: "http://localhost:11434/v1", Model: "gpt-oss:20b"})
	if w := l.currentWindow(); w.tokens != llm.FloorLocal || w.source != SourceFloor {
		t.Fatalf("after the switch: %+v, want an IMMEDIATE drop to the local floor — "+
			"carrying the previous model's larger window forward is the failure mode", w)
	}
	l.DeriveWindow(context.Background())
	if w := l.currentWindow(); w.tokens != 8192 {
		t.Errorf("after re-derivation: %+v, want 8192", w)
	}
}

// A window the operator declared is the first of the priorities, so the backend is not asked
// for one: the derivation could not change the budget and its request would be a metadata read
// made for nothing. Undeclared, it is asked, as before.
func TestDeriveWindow_AsksNothingWhenTheOperatorDeclaredTheWindow(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDeriveWindow_AsksNothingWhenTheOperatorDeclaredTheWindow")()
	fp := Fingerprint{Provider: "openai", BaseURL: "http://localhost:11434/v1", Model: "m"}

	declared := &windowerClient{tokens: 131072, source: llm.WindowSourceAPI}
	l := New(declared, 8).WithFingerprint(32768, fp)
	l.DeriveWindow(context.Background())
	if declared.calls != 0 {
		t.Errorf("a declared window was derived anyway: the backend was asked %d time(s)", declared.calls)
	}
	if w := l.currentWindow(); w.tokens != 32768 || w.source != SourceConfigured {
		t.Errorf("window = %+v, want the declared 32768 from configuration", w)
	}

	undeclared := &windowerClient{tokens: 131072, source: llm.WindowSourceAPI}
	l2 := New(undeclared, 8).WithFingerprint(0, fp)
	l2.DeriveWindow(context.Background())
	if undeclared.calls != 1 {
		t.Errorf("an undeclared window must be derived: the backend was asked %d time(s), want 1", undeclared.calls)
	}
}

// TestFingerprint_UnchangedDoesNotReset is the other half of the fingerprint rule: an idempotent set
// must not discard a derived value.
func TestFingerprint_UnchangedDoesNotReset(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestFingerprint_UnchangedDoesNotReset")()
	fp := Fingerprint{Provider: "openai", Model: "gpt-4o"}
	c := &windowerClient{tokens: 128000, source: llm.WindowSourceTable}
	l := New(c, 8).WithFingerprint(0, fp)
	l.DeriveWindow(context.Background())

	l.SetFingerprint(fp) // same triple
	if w := l.currentWindow(); w.source != llm.WindowSourceTable {
		t.Errorf("an unchanged fingerprint discarded the derivation: %+v", w)
	}

	// Each component individually changes it.
	for _, changed := range []Fingerprint{
		{Provider: "anthropic", Model: "gpt-4o"},
		{Provider: "openai", Model: "gpt-4o", BaseURL: "http://x/v1"},
		{Provider: "openai", Model: "gpt-4.1"},
	} {
		l2 := New(&windowerClient{tokens: 128000, source: llm.WindowSourceTable}, 8).WithFingerprint(0, fp)
		l2.DeriveWindow(context.Background())
		l2.SetFingerprint(changed)
		if w := l2.currentWindow(); w.source != SourceFloor {
			t.Errorf("changing to %+v did not re-derive: %+v", changed, w)
		}
	}
}

// --- convergence, and scoping ------------------------------------------------

// TestOracle_CorrectsAnOverEstimate is the oracle's whole purpose. An over-estimated window
// that overflows once must be corrected, so the retry succeeds rather than failing
// identically.
func TestOracle_CorrectsAnOverEstimate(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestOracle_CorrectsAnOverEstimate")()
	fp := Fingerprint{Provider: "openai", BaseURL: "http://localhost:11434/v1", Model: "gpt-oss:20b"}
	c := &windowerClient{tokens: 131072, source: llm.WindowSourceAPI} // an over-estimate
	l := New(c, 8).WithFingerprint(0, fp)
	l.DeriveWindow(context.Background())
	if w := l.currentWindow(); w.tokens != 131072 {
		t.Fatalf("precondition: %+v, want the over-estimate installed", w)
	}

	// The backend states its real limit.
	l.NoteOverflow(fp, 65536)
	w := l.currentWindow()
	if w.tokens != 65536 {
		t.Fatalf("after the correction: %d, want 65536 — an over-estimate must "+
			"self-correct on first contact rather than fail repeatedly", w.tokens)
	}
	if w.source != SourceCorrected {
		t.Errorf("source = %q, want %q so the correction is visible", w.source, SourceCorrected)
	}
	// It outranks the derivation, because it is the backend describing itself.
	l.DeriveWindow(context.Background())
	if got := l.currentWindow().tokens; got != 65536 {
		t.Errorf("a later derivation overwrote the backend's own statement: %d", got)
	}
}

// TestOracle_ScopedToItsFingerprint: a limit measured against one model
// says nothing about another.
func TestOracle_ScopedToItsFingerprint(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestOracle_ScopedToItsFingerprint")()
	fp := Fingerprint{Provider: "openai", Model: "gpt-4o"}
	l := New(&windowerClient{}, 8).WithFingerprint(0, fp)
	l.NoteOverflow(fp, 65536)
	if got := l.currentWindow().tokens; got != 65536 {
		t.Fatalf("precondition: %d", got)
	}

	l.SetFingerprint(Fingerprint{Provider: "openai", Model: "gpt-4.1"})
	if got := l.currentWindow(); got.tokens == 65536 {
		t.Errorf("the correction survived a model switch: %+v", got)
	}

	// A correction carrying a stale fingerprint is ignored outright.
	l.NoteOverflow(fp, 999)
	if got := l.currentWindow().tokens; got == 999 {
		t.Errorf("a correction from a different fingerprint was accepted")
	}
}

// TestOracle_ZeroNeverSetsANumber pins the never-widen-on-a-guess rule at its most
// dangerous point: a recognised-but-unparseable overflow.
func TestOracle_ZeroNeverSetsANumber(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestOracle_ZeroNeverSetsANumber")()
	fp := Fingerprint{Provider: "openai", Model: "gpt-4o"}
	l := New(&windowerClient{}, 8).WithFingerprint(0, fp)
	before := l.currentWindow()
	l.NoteOverflow(fp, 0)
	if after := l.currentWindow(); after != before {
		t.Errorf("a zero window changed the budget: %+v -> %+v", before, after)
	}
}

// TestOverride_AlwaysWins keeps the demoted key's contract: it is no longer
// required, but an explicit statement still outranks everything.
func TestOverride_AlwaysWins(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestOverride_AlwaysWins")()
	fp := Fingerprint{Provider: "openai", Model: "gpt-4o"}
	l := New(&windowerClient{tokens: 128000, source: llm.WindowSourceTable}, 8).WithFingerprint(16384, fp)
	l.DeriveWindow(context.Background())
	l.NoteOverflow(fp, 65536)
	if w := l.currentWindow(); w.tokens != 16384 || w.source != SourceConfigured {
		t.Errorf("%+v, want the operator's 16384 to outrank both derivation and correction", w)
	}
}

// TestClientWithoutWindower_KeepsTheFloor is the degradation path: a client that
// cannot report leaves the floor in place and nothing breaks.
func TestClientWithoutWindower_KeepsTheFloor(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestClientWithoutWindower_KeepsTheFloor")()
	fp := Fingerprint{Provider: "openai", Model: "gpt-4o"}
	l := New(&scriptedClient{}, 8).WithFingerprint(0, fp)
	l.DeriveWindow(context.Background()) // no ContextWindower — a no-op
	if w := l.currentWindow(); w.tokens != 128000 || w.source != SourceFloor {
		t.Errorf("%+v, want the floor retained", w)
	}
}

// TestDeriveWindow_FailureKeepsTheFloor: an erroring derivation must not install
// anything.
func TestDeriveWindow_FailureKeepsTheFloor(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDeriveWindow_FailureKeepsTheFloor")()
	fp := Fingerprint{Provider: "openai", BaseURL: "http://localhost:1/v1", Model: "m"}
	l := New(&windowerClient{err: fmt.Errorf("unreachable")}, 8).WithFingerprint(0, fp)
	l.DeriveWindow(context.Background())
	if w := l.currentWindow(); w.tokens != llm.FloorLocal || w.source != SourceFloor {
		t.Errorf("%+v, want the local floor after a failed derivation", w)
	}
}

// TestConvergence_OverflowThenRetrySucceeds is the end-to-end case and the whole point
// of the oracle: a query that overflows must end up answered on the corrected
// window, not fail.
//
// The client refuses any prompt above its real window with the backend's own typed
// error, exactly as ollama does with truncate:false — so the correction has to come
// from the error, not from anything Shoka guessed.
//
// UPDATED 2026-08-04. It previously asserted that the FIRST Ask fails and only the
// second succeeds. That is no longer the contract: the first query must be answered
// correctly, so Ask now reduces and asks again within the same call. Everything this
// test was written to guard is unchanged and still asserted — the backend's stated
// limit is installed for the fingerprint, the trace shows the corrected window, and
// a subsequent query overflows zero times. What changed is that the caller no longer
// pays for the discovery with a failed answer.
func TestConvergence_OverflowThenRetrySucceeds(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestConvergence_OverflowThenRetrySucceeds")()
	const realWindowTokens = 2000 // the backend's truth, which Shoka does not know

	root, paths := budgetCorpus(t, 3, 4000) // 12 KB — far more than that window holds
	fp := Fingerprint{Provider: "openai", BaseURL: "http://localhost:11434/v1", Model: "gpt-oss:20b"}

	c := &overflowingClient{realWindowChars: realWindowTokens * CharsPerToken, paths: paths}
	// Start from a large OVER-estimate, as a trained-length ceiling would give.
	l := New(c, 16).WithFingerprint(0, fp)
	l.mu.Lock()
	l.derived, l.derivedSource = 131072, llm.WindowSourceAPI
	l.mu.Unlock()

	// First attempt: the budget is far too large, so the whole corpus is admitted
	// and the request overflows — and Ask must recover from that WITHIN the call.
	res1, err1 := l.Ask(context.Background(), Request{Question: "q", Root: root})
	if err1 != nil {
		t.Fatalf("first attempt failed: %v — the first query must be answered correctly, "+
			"which means the overflow is corrected inside the call, not by the caller", err1)
	}
	if res1.Answer == "" {
		t.Fatalf("first attempt produced no answer")
	}
	if res1.Trace.BudgetAttempts < 2 || res1.Trace.BudgetReduceReason != "overflow-error" {
		t.Errorf("trace does not record the recovery: attempts=%d reason=%q reduced_from=%d",
			res1.Trace.BudgetAttempts, res1.Trace.BudgetReduceReason, res1.Trace.BudgetReducedFrom)
	}
	if c.overflows != 1 {
		t.Errorf("the backend was overflowed %d times in one query; want exactly 1 "+
			"(discover the limit once, then fit)", c.overflows)
	}
	if got := l.currentWindow(); got.tokens != realWindowTokens || got.source != SourceCorrected {
		t.Fatalf("the backend stated its limit and it was not installed: %+v — this is "+
			"the mechanism that makes an over-estimate self-correcting", got)
	}

	// Second attempt: same question, corrected window, and it must now succeed
	// because the budget bounds what is admitted.
	c.reset()
	res, err2 := l.Ask(context.Background(), Request{Question: "q", Root: root})
	if err2 != nil {
		t.Fatalf("second attempt failed identically — the budget did not converge: %v", err2)
	}
	if res.Answer == "" {
		t.Errorf("second attempt produced no answer")
	}
	if c.overflows != 0 {
		t.Errorf("the retry overflowed %d times; the corrected budget should fit", c.overflows)
	}
	if res.Trace.BudgetTokens != realWindowTokens {
		t.Errorf("the trace shows window %d, want the corrected %d", res.Trace.BudgetTokens, realWindowTokens)
	}
}

// overflowingClient reads every document, then answers — refusing any request whose
// assembled prompt exceeds its real window, with ollama's typed error carrying
// n_ctx, the only structured window any backend states.
type overflowingClient struct {
	realWindowChars int
	paths           []string
	i               int
	overflows       int
}

func (c *overflowingClient) reset() { c.i, c.overflows = 0, 0 }

func (c *overflowingClient) CreateMessage(_ context.Context, p llm.CreateMessageParams) (llm.Message, error) {
	size := len(p.System)
	for _, m := range p.Messages {
		for _, b := range m.Content {
			size += len(b.Text) + len(b.Content) + len(b.Input)
		}
	}
	if size > c.realWindowChars {
		c.overflows++
		tok := size / CharsPerToken
		win := c.realWindowChars / CharsPerToken
		return llm.Message{}, fmt.Errorf(
			`{"error":{"code":400,"type":"exceed_context_size_error",`+
				`"message":"request (%d tokens) exceeds the available context size (%d tokens)",`+
				`"n_prompt_tokens":%d,"n_ctx":%d}}`, tok, win, tok, win)
	}
	if c.i < len(c.paths) {
		in, _ := json.Marshal(map[string]any{"path": c.paths[c.i]})
		id := fmt.Sprintf("t%d", c.i)
		c.i++
		return llm.Message{Role: llm.RoleAssistant, Content: []llm.Block{
			{Type: llm.BlockToolUse, ID: id, Name: "read", Input: in},
		}}, nil
	}
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.Block{
		{Type: llm.BlockText, Text: "The answer is 42."},
	}}, nil
}

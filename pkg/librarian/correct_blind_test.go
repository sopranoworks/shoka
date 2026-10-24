package librarian

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// The blind correction (2026-08-04). ONE implementation has to be right against
// backends that fail in incompatible ways, with Shoka told nothing about which is
// listening.
//
// That is the whole reason the rule is not "if prompt_tokens equals the window then
// the window is prompt_tokens". These servers are the counterexamples to it, in
// order: a refuser never sends a pinned count at all; a clamper that reports no
// usage never sends one either; and a backend answering normally with a prompt that
// legitimately ends at the window sends one while nothing is wrong. Only one fact is
// available against all four — Shoka asked and was not answered — and these tests
// pin that it is the fact acted on.
//
// Every server here speaks the OpenAI wire format over httptest, so the whole stack
// runs: the real SDK client, the real usage/finish_reason conversion, the real
// window derivation. Nothing is stubbed at the seam the behaviour depends on.

const (
	// The corpus is sized so the budget genuinely binds. At the DERIVED window
	// everything is admitted whole and the assembled request exceeds what these
	// servers process; at half of it, per-document capping brings the request under.
	// That is what makes "ask again with less" a real remedy here rather than a
	// gesture.
	blindDocs      = 20
	blindDocChars  = 15000
	blindServed    = 250000 // request bytes this backend will actually process
	blindAdvertise = 131072 // tokens the models endpoint advertises — an over-estimate
)

// blindBackend is an OpenAI-compatible server whose behaviour on an oversized
// request is chosen by mode. It reports every path it was asked for, so a test can
// assert no vendor-private endpoint was touched.
type blindBackend struct {
	mode  string
	paths []string
	// silentModels makes the models endpoint state nothing (a 404), as the backends the
	// vendor-route asks used to serve do: the only place the backend states its window is
	// then its refusal.
	silentModels bool

	mu       sync.Mutex
	requests int      // chat round-trips served
	oversize int      // of those, requests larger than it processes
	seen     []string // URL paths requested
	srv      *httptest.Server
}

func newBlindBackend(t *testing.T, mode string, paths []string) *blindBackend {
	t.Helper()
	b := &blindBackend{mode: mode, paths: paths}
	b.srv = httptest.NewServer(http.HandlerFunc(b.handle))
	t.Cleanup(b.srv.Close)
	return b
}

func (b *blindBackend) baseURL() string { return b.srv.URL + "/v1" }

func (b *blindBackend) counts() (int, int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.requests, b.oversize
}

func (b *blindBackend) paths_() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.seen...)
}

func (b *blindBackend) handle(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	b.seen = append(b.seen, r.URL.Path)
	b.mu.Unlock()

	if r.Method == http.MethodGet && b.silentModels {
		http.NotFound(w, r)
		return
	}
	if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/models") {
		// vLLM-shaped: it states a window, and the window it states is larger than
		// what it will actually process. Shoka has no way to know that.
		writeBlindJSON(w, map[string]any{"object": "list", "data": []any{
			map[string]any{"id": "the-model", "object": "model", "max_model_len": blindAdvertise},
		}})
		return
	}
	if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
		http.NotFound(w, r)
		return
	}

	body := make([]byte, 0, 1<<20)
	buf := make([]byte, 1<<16)
	for {
		n, err := r.Body.Read(buf)
		body = append(body, buf[:n]...)
		if err != nil {
			break
		}
	}

	b.mu.Lock()
	b.requests++
	over := len(body) > blindServed
	if over {
		b.oversize++
	}
	b.mu.Unlock()

	if b.mode == "broken" {
		// Unrelated failure. Nothing about it says the budget is too large.
		http.Error(w, `{"error":{"message":"upstream is on fire","type":"server_error"}}`,
			http.StatusInternalServerError)
		return
	}

	if over {
		switch b.mode {
		case "refuse":
			// A typed refusal naming the limit, in named fields (ollama's shape).
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprintf(w, `{"error":{"code":400,"type":"exceed_context_size_error",`+
				`"message":"request (%d tokens) exceeds the available context size (%d tokens)",`+
				`"n_prompt_tokens":%d,"n_ctx":%d}}`,
				len(body)/CharsPerToken, blindServed/CharsPerToken,
				len(body)/CharsPerToken, blindServed/CharsPerToken)
			return
		case "clamp":
			// Silent truncation: 200, nothing said, prompt count pinned at the window.
			writeBlindJSON(w, map[string]any{
				"id": "chatcmpl-clamp", "object": "chat.completion", "model": "the-model",
				"choices": []any{map[string]any{"index": 0, "finish_reason": "length",
					"message": map[string]any{"role": "assistant", "content": ""}}},
				"usage": map[string]any{
					"prompt_tokens": blindServed / CharsPerToken, "completion_tokens": 1,
					"total_tokens": blindServed/CharsPerToken + 1},
			})
			return
		case "clamp_silent":
			// Worse: it truncates and reports NOTHING. No usage, no finish reason.
			// Every counter-based rule is blind here; the empty answer is not.
			writeBlindJSON(w, map[string]any{
				"id": "chatcmpl-mute", "object": "chat.completion", "model": "the-model",
				"choices": []any{map[string]any{"index": 0,
					"message": map[string]any{"role": "assistant", "content": ""}}},
			})
			return
		}
	}

	// The ordinary path: read everything on the first turn, then answer. Note that
	// "at_window" reaches here even when the request IS large — that is the case
	// being modelled: a backend that simply answers, whatever it reports about size.
	tools := blindToolMessages(body)
	usage := map[string]any{"prompt_tokens": len(body) / CharsPerToken, "completion_tokens": 20}
	finish := "stop"
	if b.mode == "at_window" {
		// The trap for a pinned-prompt rule: this backend reports the prompt as
		// ending EXACTLY at the window, and reports the reply as length-stopped
		// (its own output cap), on a request that is perfectly fine and is answered.
		usage["prompt_tokens"] = blindAdvertise
		finish = "length"
	}

	if tools < len(b.paths) {
		calls := make([]any, 0, len(b.paths))
		for i, p := range b.paths {
			args, _ := json.Marshal(map[string]string{"path": p})
			calls = append(calls, map[string]any{
				"id": fmt.Sprintf("call_%d", i), "type": "function",
				"function": map[string]any{"name": "read", "arguments": string(args)},
			})
		}
		writeBlindJSON(w, map[string]any{
			"id": "chatcmpl-tools", "object": "chat.completion", "model": "the-model",
			"choices": []any{map[string]any{"index": 0, "finish_reason": "tool_calls",
				"message": map[string]any{"role": "assistant", "content": nil, "tool_calls": calls}}},
			"usage": usage,
		})
		return
	}
	writeBlindJSON(w, map[string]any{
		"id": "chatcmpl-final", "object": "chat.completion", "model": "the-model",
		"choices": []any{map[string]any{"index": 0, "finish_reason": finish,
			"message": map[string]any{"role": "assistant",
				"content": "The Handler agent is selected per Order from a profile list."}}},
		"usage": usage,
	})
}

// blindToolMessages counts the tool results already in the request, so the handler
// is STATELESS: a retry restarts the transcript and the count restarts with it,
// which is exactly what a real backend would see.
func blindToolMessages(body []byte) int {
	var req struct {
		Messages []struct {
			Role string `json:"role"`
		} `json:"messages"`
	}
	if json.Unmarshal(body, &req) != nil {
		return 0
	}
	n := 0
	for _, m := range req.Messages {
		if m.Role == "tool" {
			n++
		}
	}
	return n
}

func writeBlindJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// newBlindLibrarian wires a real OpenAI-SDK client at the fake backend and derives
// the window the way the product does. context_tokens is NEVER set — it is not part
// of the answer, and every case here runs with it unset.
func newBlindLibrarian(t *testing.T, b *blindBackend) *Librarian {
	t.Helper()
	t.Setenv("OPENAI_API_KEY", "test")
	fp := Fingerprint{Provider: "openai", BaseURL: b.baseURL(), Model: "the-model"}
	c, err := llm.NewClient(llm.LLMConfig{Provider: "openai", BaseURL: b.baseURL(), Model: "the-model"})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	l := New(c, 8).WithFingerprint(0, fp)
	l.DeriveWindow(context.Background())
	if w := l.currentWindow(); w.tokens != blindAdvertise {
		t.Fatalf("precondition: derived window %+v, want the advertised %d — these tests "+
			"are about an over-derivation, so the over-estimate must be in place", w, blindAdvertise)
	}
	return l
}

// TestBlindCorrection_FiveFailureShapes is the acceptance criterion: one
// implementation, five backends that fail differently, Shoka told nothing.
func TestBlindCorrection_FiveFailureShapes(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBlindCorrection_FiveFailureShapes")()
	for _, tc := range []struct {
		name string
		mode string

		wantAnswered bool
		wantAttempts int
		wantReason   string
		wantWindow   int          // the window in force AFTER the query
		wantSource   BudgetSource // and where that number came from
	}{
		{
			// It refuses and names its limit. The stated number beats halving.
			name: "refuses with the limit named", mode: "refuse",
			wantAnswered: true, wantAttempts: 2, wantReason: "overflow-error",
			wantWindow: blindServed / CharsPerToken, wantSource: SourceCorrected,
		},
		{
			// It clamps and answers 200 with nothing. No error exists to classify;
			// the empty answer is the only signal, and it is enough.
			name: "clamps silently, prompt count pinned", mode: "clamp",
			wantAnswered: true, wantAttempts: 2, wantReason: "empty-answer",
			wantWindow: blindAdvertise / 2, wantSource: SourceCapped,
		},
		{
			// It clamps and reports NOTHING. Identical handling, which is the point.
			name: "clamps silently, reports no usage at all", mode: "clamp_silent",
			wantAnswered: true, wantAttempts: 2, wantReason: "empty-answer",
			wantWindow: blindAdvertise / 2, wantSource: SourceCapped,
		},
		{
			// It answers, while reporting a prompt that ends exactly at the window
			// and a length-stopped reply. A pinned-prompt rule fires here and is
			// wrong; this one never runs, because there was an answer.
			name: "answers normally at exactly the window", mode: "at_window",
			wantAnswered: true, wantAttempts: 1, wantReason: "",
			wantWindow: blindAdvertise, wantSource: llm.WindowSourceAPI,
		},
		{
			// Broken for reasons that have nothing to do with size. Reducing the
			// budget would not help and must not be attempted or recorded.
			name: "fails for an unrelated reason", mode: "broken",
			wantAnswered: false, wantAttempts: 1, wantReason: "",
			wantWindow: blindAdvertise, wantSource: llm.WindowSourceAPI,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, paths := budgetCorpus(t, blindDocs, blindDocChars)
			b := newBlindBackend(t, tc.mode, paths)
			l := newBlindLibrarian(t, b)

			res, err := l.Ask(context.Background(), Request{Question: "who selects the Handler?", Root: root})

			if tc.wantAnswered {
				if err != nil {
					t.Fatalf("the FIRST query was not answered: %v — trace: attempts=%d reason=%q window=%d/%s",
						err, res.Trace.BudgetAttempts, res.Trace.BudgetReduceReason,
						res.Trace.BudgetTokens, res.Trace.BudgetSource)
				}
				if strings.TrimSpace(res.Answer) == "" {
					t.Fatalf("answered with nothing")
				}
			} else if err == nil {
				t.Fatalf("a broken backend produced a successful answer %q", res.Answer)
			}

			if res.Trace.BudgetAttempts != tc.wantAttempts {
				t.Errorf("attempts = %d, want %d (this is the termination bound in action)",
					res.Trace.BudgetAttempts, tc.wantAttempts)
			}
			if res.Trace.BudgetReduceReason != tc.wantReason {
				t.Errorf("reduce reason = %q, want %q", res.Trace.BudgetReduceReason, tc.wantReason)
			}
			if tc.wantAttempts > 1 && res.Trace.BudgetReducedFrom != blindAdvertise {
				t.Errorf("reduced_from = %d, want the original %d", res.Trace.BudgetReducedFrom, blindAdvertise)
			}

			if got := l.currentWindow(); got.tokens != tc.wantWindow || got.source != BudgetSource(tc.wantSource) {
				t.Errorf("window after the query = %+v, want %d from %q",
					got, tc.wantWindow, tc.wantSource)
			}

			// No vendor path, ever — 9524047's guarantee must survive this change.
			for _, p := range b.paths_() {
				if strings.Contains(p, "/api/") {
					t.Errorf("a vendor-private path was requested: %q", p)
				}
			}
		})
	}
}

// TestBlindCorrection_SecondQueryDoesNotRepeatTheDiscovery: the correction has to be
// worth having. Once a backend has answered at a smaller budget, the next query must
// start there rather than paying the failed attempt again.
func TestBlindCorrection_SecondQueryDoesNotRepeatTheDiscovery(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBlindCorrection_SecondQueryDoesNotRepeatTheDiscovery")()
	root, paths := budgetCorpus(t, blindDocs, blindDocChars)
	b := newBlindBackend(t, "clamp", paths)
	l := newBlindLibrarian(t, b)

	if _, err := l.Ask(context.Background(), Request{Question: "q1", Root: root}); err != nil {
		t.Fatalf("first query: %v", err)
	}
	_, firstOversize := b.counts()
	if firstOversize == 0 {
		t.Fatalf("precondition: the first query never exceeded what the backend serves")
	}

	res, err := l.Ask(context.Background(), Request{Question: "q2", Root: root})
	if err != nil {
		t.Fatalf("second query: %v", err)
	}
	if res.Trace.BudgetAttempts != 1 {
		t.Errorf("second query took %d attempts; the ceiling learned from the first "+
			"should make one enough", res.Trace.BudgetAttempts)
	}
	if res.Trace.BudgetSource != SourceCapped {
		t.Errorf("second query ran at source %q, want %q", res.Trace.BudgetSource, SourceCapped)
	}
	if _, total := b.counts(); total != firstOversize {
		t.Errorf("the second query sent %d more oversized requests; the correction did not stick",
			total-firstOversize)
	}
}

// TestBlindCorrection_NeverWidens: nothing in this mechanism may raise a budget. A
// ceiling learned from experience only comes off when the backend itself states a
// number, or when the fingerprint changes and every belief is discarded.
func TestBlindCorrection_NeverWidens(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBlindCorrection_NeverWidens")()
	fp := Fingerprint{Provider: "openai", BaseURL: "http://localhost:1/v1", Model: "m"}
	l := New(&scriptedClient{}, 8).WithFingerprint(0, fp)
	l.mu.Lock()
	l.derived, l.derivedSource = 100000, SourceAPI
	l.mu.Unlock()

	l.noteCap(fp, 40000)
	if w := l.currentWindow(); w.tokens != 40000 || w.source != SourceCapped {
		t.Fatalf("%+v, want the ceiling applied over the derivation", w)
	}
	// A larger observation is not evidence the ceiling was wrong.
	l.noteCap(fp, 90000)
	if w := l.currentWindow(); w.tokens != 40000 {
		t.Errorf("%+v, want the ceiling to stay at its lowest — noteCap must never widen", w)
	}
	// A ceiling for a DIFFERENT backend is not this backend's business.
	l.noteCap(Fingerprint{Provider: "openai", BaseURL: "http://elsewhere/v1", Model: "m"}, 10)
	if w := l.currentWindow(); w.tokens != 40000 {
		t.Errorf("%+v, want a foreign fingerprint's ceiling ignored", w)
	}
	// The backend stating its own limit outranks the ceiling — the one way up.
	l.NoteOverflow(fp, 60000)
	if w := l.currentWindow(); w.tokens != 60000 || w.source != SourceCorrected {
		t.Errorf("%+v, want the stated number to supersede the experiential ceiling", w)
	}
	// A fingerprint change discards everything, ceiling included.
	l.SetFingerprint(Fingerprint{Provider: "openai", BaseURL: "http://localhost:1/v1", Model: "other"})
	if w := l.currentWindow(); w.source != SourceFloor {
		t.Errorf("%+v, want the floor after a fingerprint change", w)
	}
}

// TestBlindCorrection_TerminatesAtTheFloor: a backend that answers nothing at ANY
// budget must stop, not spin. The bound is the fixed retry count and the floor,
// whichever is reached first.
func TestBlindCorrection_TerminatesAtTheFloor(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBlindCorrection_TerminatesAtTheFloor")()
	root, ignore, _ := fixtureCorpus(t)
	fp := Fingerprint{Provider: "openai", BaseURL: "http://localhost:1/v1", Model: "m"}
	c := &emptyAfter{}
	l := New(c, 4).WithFingerprint(0, fp)
	l.mu.Lock()
	l.derived, l.derivedSource = 100000, SourceAPI
	l.mu.Unlock()

	res, err := l.Ask(context.Background(), Request{Question: "q", Root: root, IgnorePatterns: ignore})
	if err == nil {
		t.Fatalf("want the empty-answer failure to survive when reducing never helps")
	}
	if res.Trace.BudgetAttempts != maxBudgetRetries+1 {
		t.Errorf("attempts = %d, want exactly %d — the retry bound", res.Trace.BudgetAttempts, maxBudgetRetries+1)
	}
	// Nothing was learned, so nothing may be recorded: reducing did not fix it.
	if w := l.currentWindow(); w.tokens != 100000 || w.source != SourceAPI {
		t.Errorf("%+v, want the budget untouched — no retry succeeded, so there is no "+
			"evidence the smaller budget is the right one", w)
	}
}

// --- the resting window (2026-10-24) -------------------------------------------

// newRestingLibrarian is newBlindLibrarian for a backend whose ladder answers nothing: the
// window the product derives is the resting one, and context_tokens is never set.
func newRestingLibrarian(t *testing.T, b *blindBackend) *Librarian {
	t.Helper()
	t.Setenv("OPENAI_API_KEY", "test")
	fp := Fingerprint{Provider: "openai", BaseURL: b.baseURL(), Model: "the-model"}
	c, err := llm.NewClient(llm.LLMConfig{Provider: "openai", BaseURL: b.baseURL(), Model: "the-model"})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	l := New(c, 8).WithFingerprint(0, fp)
	l.DeriveWindow(context.Background())
	if w := l.currentWindow(); w.tokens != llm.RestingWindowTokens() || w.source != SourceResting {
		t.Fatalf("precondition: window %+v, want the resting %d from %q - a backend whose ladder answers nothing "+
			"must NOT land on the floor", w, llm.RestingWindowTokens(), SourceResting)
	}
	return l
}

// TestBlindCorrection_StatesItsWindowOnlyInTheRefusal is the pin the floor was the defect
// of: a backend whose ladder answers nothing and whose overflow states its window derives
// that window inside the FIRST Ask, which is answered.
//
// At the floor this could never happen - a floor-sized request is never refused for size,
// so the refusal that carries the number was never provoked. The budget starts from the
// resting window, the first attempt is refused with the backend's limit named, and the
// second runs at it.
func TestBlindCorrection_StatesItsWindowOnlyInTheRefusal(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBlindCorrection_StatesItsWindowOnlyInTheRefusal")()
	root, paths := budgetCorpus(t, blindDocs, blindDocChars)
	b := newBlindBackend(t, "refuse", paths)
	b.silentModels = true
	l := newRestingLibrarian(t, b)

	res, err := l.Ask(context.Background(), Request{Question: "who selects the Handler?", Root: root})
	if err != nil {
		t.Fatalf("the FIRST query was not answered: %v (attempts=%d reason=%q)", err,
			res.Trace.BudgetAttempts, res.Trace.BudgetReduceReason)
	}
	if res.Trace.BudgetAttempts != 2 || res.Trace.BudgetReduceReason != "overflow-error" {
		t.Errorf("attempts=%d reason=%q, want 2 attempts and overflow-error", res.Trace.BudgetAttempts, res.Trace.BudgetReduceReason)
	}
	if res.Trace.BudgetReducedFrom != llm.RestingWindowTokens() {
		t.Errorf("reduced_from = %d, want the resting window %d", res.Trace.BudgetReducedFrom, llm.RestingWindowTokens())
	}
	if w := l.currentWindow(); w.tokens != blindServed/CharsPerToken || w.source != SourceCorrected {
		t.Errorf("window learned = %+v, want %d from %q", w, blindServed/CharsPerToken, SourceCorrected)
	}
	for _, p := range b.paths_() {
		if strings.Contains(p, "/api/") {
			t.Errorf("a vendor-private path was requested: %q", p)
		}
	}
}

// TestBlindCorrection_RestingWindowDescendsWhereNothingIsStated: the backends that state
// nothing anywhere - not on the models path, not in the refusal (a silent clamp). The
// descent from the resting window takes as many halvings as it needs, and the first query
// is still answered.
func TestBlindCorrection_RestingWindowDescendsWhereNothingIsStated(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBlindCorrection_RestingWindowDescendsWhereNothingIsStated")()
	for _, mode := range []string{"clamp", "clamp_silent"} {
		t.Run(mode, func(t *testing.T) {
			root, paths := budgetCorpus(t, blindDocs, blindDocChars)
			b := newBlindBackend(t, mode, paths)
			b.silentModels = true
			l := newRestingLibrarian(t, b)

			res, err := l.Ask(context.Background(), Request{Question: "who selects the Handler?", Root: root})
			if err != nil {
				t.Fatalf("the FIRST query was not answered: %v (attempts=%d window=%d)", err,
					res.Trace.BudgetAttempts, res.Trace.BudgetTokens)
			}
			if res.Trace.BudgetAttempts < 2 {
				t.Errorf("attempts = %d, want a descent", res.Trace.BudgetAttempts)
			}
			if w := l.currentWindow(); w.source != SourceCapped || w.tokens >= llm.RestingWindowTokens() {
				t.Errorf("window learned = %+v, want a capped window below the resting one", w)
			}
		})
	}
}

// TestBlindCorrection_AnswersNothingAtAnySizeEndsAtTheFloor: the floor is what is left
// for a backend that answers nothing at any size. The descent from the resting window
// reaches it - and stops there, and says so.
func TestBlindCorrection_AnswersNothingAtAnySizeEndsAtTheFloor(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBlindCorrection_AnswersNothingAtAnySizeEndsAtTheFloor")()
	root, ignore, _ := fixtureCorpus(t)
	fp := Fingerprint{Provider: "openai", BaseURL: "http://localhost:1/v1", Model: "m"}
	l := New(&emptyAfter{}, 4).WithFingerprint(0, fp)
	l.mu.Lock()
	l.derived, l.derivedSource = llm.RestingWindowTokens(), SourceResting
	l.mu.Unlock()

	res, err := l.Ask(context.Background(), Request{Question: "q", Root: root, IgnorePatterns: ignore})
	if err == nil {
		t.Fatalf("want the empty-answer failure to survive when reducing never helps")
	}
	want := retryBound(windowSpec{tokens: llm.RestingWindowTokens(), source: SourceResting}, fp.Floor()) + 1
	if res.Trace.BudgetAttempts != want {
		t.Errorf("attempts = %d, want %d: one per halving from the resting window to the floor", res.Trace.BudgetAttempts, want)
	}
	if res.Trace.BudgetTokens != fp.Floor() {
		t.Errorf("the last attempt ran at %d, want the floor %d", res.Trace.BudgetTokens, fp.Floor())
	}
}

// retryBound is two for a window something stated, and the halvings to the floor for the
// resting window - derived from the two numbers.
func TestRetryBound(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRetryBound")()
	if n := retryBound(windowSpec{tokens: 131072, source: SourceAPI}, 4096); n != maxBudgetRetries {
		t.Errorf("a stated window: bound %d, want %d", n, maxBudgetRetries)
	}
	n := retryBound(windowSpec{tokens: llm.RestingWindowTokens(), source: SourceResting}, 4096)
	w := llm.RestingWindowTokens()
	for i := 0; i < n; i++ {
		w /= 2
	}
	if w > 4096 {
		t.Errorf("bound %d leaves %d above the floor", n, w)
	}
	if n < 1 {
		t.Errorf("bound %d, want at least one halving", n)
	}
	// One fewer would not reach the floor.
	w = llm.RestingWindowTokens()
	for i := 0; i < n-1; i++ {
		w /= 2
	}
	if w <= 4096 {
		t.Errorf("bound %d is more than the floor needs", n)
	}
}

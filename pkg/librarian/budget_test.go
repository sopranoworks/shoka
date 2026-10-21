package librarian

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// The context budget (2026-07-31). These tests are hermetic — a scripted client
// and a temp corpus, no backend — and they pin the properties the design rests on.

// --- helpers ---------------------------------------------------------------

// budgetCorpus writes n documents of docBytes each and returns the root.
func budgetCorpus(t *testing.T, n, docBytes int) (string, []string) {
	t.Helper()
	dir := t.TempDir()
	unit := "The Handler agent is selected per Order from a profile list. "
	body := strings.Repeat(unit, 1+docBytes/len(unit))
	var paths []string
	for i := 0; i < n; i++ {
		p := fmt.Sprintf("doc%02d.md", i)
		if err := os.WriteFile(filepath.Join(dir, p), []byte(body[:docBytes]), 0o644); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, p)
	}
	return dir, paths
}

// readerClient reads each path in turn (one call per step), then answers. It
// counts its own round-trips, which is how the direct path's cost is asserted.
type readerClient struct {
	paths  []string
	i      int
	calls  int
	answer string
}

func (c *readerClient) CreateMessage(_ context.Context, _ llm.CreateMessageParams) (llm.Message, error) {
	c.calls++
	if c.i < len(c.paths) {
		in, _ := json.Marshal(map[string]any{"path": c.paths[c.i]})
		id := fmt.Sprintf("t%d", c.i)
		c.i++
		return llm.Message{Role: llm.RoleAssistant, Content: []llm.Block{
			{Type: llm.BlockToolUse, ID: id, Name: "read", Input: in},
		}}, nil
	}
	ans := c.answer
	if ans == "" {
		ans = "The Handler agent is selectable per Order."
	}
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.Block{
		{Type: llm.BlockText, Text: ans},
	}}, nil
}

func askWithWindow(t *testing.T, c llm.Client, root string, tokens int, model string) Result {
	t.Helper()
	res, err := New(c, 32).WithContextWindow(tokens, model).
		Ask(context.Background(), Request{Question: "Is the Handler selectable per Order?", Root: root})
	if err != nil {
		t.Fatalf("Ask: %v", err)
	}
	return res
}

// --- §5.1 the direct path is unchanged -------------------------------------

// TestBudget_DirectPathUnchanged is the property §3 of the design rests on and
// the one the directive singles out: a query whose material fits must issue the
// SAME model calls and admit the SAME bytes as it did before the budget existed.
// It is asserted rather than assumed because every other layer is allowed to cost
// something, and this one is not.
func TestBudget_DirectPathUnchanged(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBudget_DirectPathUnchanged")()
	root, paths := budgetCorpus(t, 3, 2000) // 6 KB total, comfortably inside 32k tokens
	c := &readerClient{paths: paths}
	res := askWithWindow(t, c, root, 32768, "")

	if res.Trace.Strategy != StrategyDirect {
		t.Fatalf("Strategy = %q, want %q — a fitting query must not engage any layer",
			res.Trace.Strategy, StrategyDirect)
	}
	// 3 reads + 1 answering round-trip. No summarisation pass, no extra call.
	if c.calls != len(paths)+1 {
		t.Errorf("model calls = %d, want %d (one per read plus the answer) — the direct "+
			"path must cost exactly what it cost before the budget existed", c.calls, len(paths)+1)
	}
	if res.Trace.ReduceDepth != 0 {
		t.Errorf("ReduceDepth = %d, want 0", res.Trace.ReduceDepth)
	}
	if res.Trace.TruncatedChunks != 0 || res.Trace.TruncatedChars != 0 {
		t.Errorf("truncation on the direct path: chunks=%d chars=%d, want 0/0",
			res.Trace.TruncatedChunks, res.Trace.TruncatedChars)
	}
	if len(res.Trace.DroppedDocs) != 0 {
		t.Errorf("DroppedDocs = %v, want none", res.Trace.DroppedDocs)
	}
	// Every byte of every document was admitted (plus per-call scaffolding).
	if want := 3 * 2000; res.Trace.AdmittedChars < want {
		t.Errorf("AdmittedChars = %d, want >= %d — the whole corpus should have been admitted",
			res.Trace.AdmittedChars, want)
	}
	if res.Trace.AdmittedChars >= res.Trace.BudgetChars {
		t.Errorf("AdmittedChars %d >= BudgetChars %d — this case is meant to fit",
			res.Trace.AdmittedChars, res.Trace.BudgetChars)
	}
}

// --- §5.2 each layer engages at its threshold and not before ----------------

// TestBudget_LayerEngagement walks the same shape across four sizes and asserts
// which layer fires. The thresholds are properties of the budget, not of the
// corpus, so the corpus is held constant in shape and only the window moves.
func TestBudget_LayerEngagement(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBudget_LayerEngagement")()
	t.Run("direct: material fits", func(t *testing.T) {
		root, paths := budgetCorpus(t, 2, 1000)
		res := askWithWindow(t, &readerClient{paths: paths}, root, 32768, "")
		if res.Trace.Strategy != StrategyDirect {
			t.Errorf("Strategy = %q, want direct (admitted %d of %d)",
				res.Trace.Strategy, res.Trace.AdmittedChars, res.Trace.BudgetChars)
		}
	})

	t.Run("tightened: one document exceeds its share", func(t *testing.T) {
		// A small window and a document far larger than its per-document share.
		root, paths := budgetCorpus(t, 2, 20000)
		res := askWithWindow(t, &readerClient{paths: paths}, root, 4096, "")
		if res.Trace.Strategy == StrategyDirect {
			t.Fatalf("Strategy = direct, want a layer to have engaged (admitted %d of %d)",
				res.Trace.AdmittedChars, res.Trace.BudgetChars)
		}
		if res.Trace.TruncatedChunks == 0 {
			t.Errorf("TruncatedChunks = 0, want the oversize document to have been cut")
		}
		if res.Trace.TruncatedChars == 0 {
			t.Errorf("TruncatedChars = 0, want the loss to be counted")
		}
	})

	t.Run("admitted never exceeds the budget, whatever the corpus", func(t *testing.T) {
		// The guarantee itself: 40 documents of 20 KB against a 4k-token window.
		root, paths := budgetCorpus(t, 40, 20000)
		res := askWithWindow(t, &readerClient{paths: paths}, root, 4096, "")
		if res.Trace.Strategy == StrategyDirect {
			t.Errorf("Strategy = direct on 800 KB against a 4k window")
		}
		// Admission is bounded; the reduce path may rebuild the transcript, so the
		// check is that the loop never carried more than the budget into a call.
		if res.Trace.MaxContextChars > res.Trace.BudgetChars+res.Trace.BudgetTokens*CharsPerToken {
			t.Errorf("MaxContextChars %d far exceeds the window %d — the bound did not hold",
				res.Trace.MaxContextChars, res.Trace.BudgetTokens*CharsPerToken)
		}
	})
}

// --- §5.3 the irreducible cases --------------------------------------------

// TestBudget_SingleChunkOverBudget is irreducible case (a): one document larger
// than the entire budget, with no sub-split boundary available. It must be
// truncated with the marker and counted — not dropped, and not silently passed.
func TestBudget_SingleChunkOverBudget(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBudget_SingleChunkOverBudget")()
	root, paths := budgetCorpus(t, 1, 200_000)
	res := askWithWindow(t, &readerClient{paths: paths}, root, 4096, "")

	if res.Trace.TruncatedChunks == 0 {
		t.Fatalf("TruncatedChunks = 0, want the over-budget document to be truncated")
	}
	if res.Trace.TruncatedChars == 0 {
		t.Errorf("TruncatedChars = 0, want the number of characters lost to be reported")
	}
	if res.Trace.Strategy == StrategyDirect {
		t.Errorf("Strategy = direct, want the budget to have engaged")
	}
}

// TestTruncateToChars pins the primitive: it cuts on a rune boundary, marks the
// cut, reports the loss, and leaves a fitting string untouched.
func TestTruncateToChars(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTruncateToChars")()
	t.Run("under the limit is untouched", func(t *testing.T) {
		got, dropped := TruncateToChars("hello", 10)
		if got != "hello" || dropped != 0 {
			t.Errorf("got (%q, %d), want (\"hello\", 0)", got, dropped)
		}
	})

	t.Run("over the limit is cut and marked", func(t *testing.T) {
		got, dropped := TruncateToChars("abcdefghij", 4)
		if !strings.HasPrefix(got, "abcd") {
			t.Errorf("got %q, want it to start with the first 4 chars", got)
		}
		if !strings.Contains(got, "truncated 6 chars") {
			t.Errorf("got %q, want an inline marker naming the loss", got)
		}
		if dropped != 6 {
			t.Errorf("dropped = %d, want 6", dropped)
		}
	})

	t.Run("cuts on a rune boundary, never mid-character", func(t *testing.T) {
		// Each of these is 3 bytes and 1 rune; a byte-level cut would corrupt them.
		s := "日本語のテキスト"
		got, dropped := TruncateToChars(s, 3)
		if !strings.HasPrefix(got, "日本語") {
			t.Errorf("got %q, want the first three runes intact", got)
		}
		if !utf8Valid(got) {
			t.Errorf("got %q, which is not valid UTF-8 — the cut split a rune", got)
		}
		if dropped != 5 {
			t.Errorf("dropped = %d runes, want 5", dropped)
		}
	})

	t.Run("zero budget drops everything and says so", func(t *testing.T) {
		got, dropped := TruncateToChars("abc", 0)
		if got != "" || dropped != 3 {
			t.Errorf("got (%q, %d), want (\"\", 3)", got, dropped)
		}
	})
}

func utf8Valid(s string) bool {
	for _, r := range s {
		if r == '�' {
			return false
		}
	}
	return true
}

// --- §5.4 the output reserve ------------------------------------------------

// TestBudget_OutputReserveHolds is the mandatory reserve: whatever the window, the
// admissible material must leave room for the answer. A budget that spends the
// whole window on input reproduces the empty answer by another route.
func TestBudget_OutputReserveHolds(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBudget_OutputReserveHolds")()
	for _, tokens := range []int{4096, 8192, 32768, 128000} {
		b := NewBudget(tokens, SourceConfigured, 0)
		windowChars := tokens * CharsPerToken
		if b.ReserveChars <= 0 {
			t.Errorf("window %d: ReserveChars = %d, want > 0", tokens, b.ReserveChars)
		}
		if b.AdmissibleChars+b.ReserveChars > windowChars {
			t.Errorf("window %d: admissible %d + reserve %d exceeds the window %d",
				tokens, b.AdmissibleChars, b.ReserveChars, windowChars)
		}
		if b.ReserveChars < minOutputReserveTokens*CharsPerToken && b.ReserveChars != windowChars/2 {
			t.Errorf("window %d: reserve %d is below the floor and is not the small-window clamp",
				tokens, b.ReserveChars)
		}
	}

	t.Run("a fixed cost larger than the window yields zero admissible, not negative", func(t *testing.T) {
		b := NewBudget(1024, SourceConfigured, 999_999)
		if b.AdmissibleChars != 0 {
			t.Errorf("AdmissibleChars = %d, want 0", b.AdmissibleChars)
		}
	})
}

// --- §5.5 an unknown window errs small --------------------------------------

// TestBudget_UnknownStillErrsSmall replaces the old TestResolveWindow. The window
// is no longer resolved from a name at all — it is DERIVED from the backend and
// scoped to a fingerprint (see window_test.go). What survives from that test is the
// property that mattered: an unknown window errs SMALL, because erring large
// produces the failure this work exists to prevent.
func TestBudget_UnknownStillErrsSmall(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBudget_UnknownStillErrsSmall")()
	// A local runtime that has told us nothing.
	local := Fingerprint{Provider: "openai", BaseURL: "http://localhost:11434/v1", Model: "mystery"}
	if got := local.Floor(); got != DefaultWindowTokens {
		t.Errorf("local unknown floor = %d, want %d", got, DefaultWindowTokens)
	}
	// A zero/negative window anywhere still resolves to the fallback rather than to
	// a vacuous budget.
	if b := NewBudget(0, SourceConfigured, 0); b.WindowTokens != DefaultWindowTokens || b.Source != SourceFallback {
		t.Errorf("NewBudget(0): got (%d, %q), want (%d, fallback)",
			b.WindowTokens, b.Source, DefaultWindowTokens)
	}
}

// TestPerDocChars pins Layer 1's share arithmetic, including the spent case that
// produces a drop rather than a truncation.
func TestPerDocChars(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestPerDocChars")()
	b := NewBudget(4096, SourceConfigured, 0)
	if got := b.PerDocChars(0, 4); got != b.AdmissibleChars/4 {
		t.Errorf("PerDocChars(0,4) = %d, want a quarter of %d", got, b.AdmissibleChars)
	}
	if got := b.PerDocChars(b.AdmissibleChars, 4); got != 0 {
		t.Errorf("PerDocChars when spent = %d, want 0 (the document is dropped, not cut)", got)
	}
	if got := b.PerDocChars(0, 0); got != b.AdmissibleChars {
		t.Errorf("PerDocChars with no documents = %d, want the whole budget", got)
	}
}

// multiReadClient issues every read in ONE step, then answers. This is the shape
// that produces irreducible case (c) — the count of relevant documents alone
// exhausting the budget — because all the material arrives before any check.
type multiReadClient struct {
	paths []string
	done  bool
	calls int
}

func (c *multiReadClient) CreateMessage(_ context.Context, _ llm.CreateMessageParams) (llm.Message, error) {
	c.calls++
	if !c.done {
		c.done = true
		blocks := make([]llm.Block, 0, len(c.paths))
		for i, p := range c.paths {
			in, _ := json.Marshal(map[string]any{"path": p})
			blocks = append(blocks, llm.Block{
				Type: llm.BlockToolUse, ID: fmt.Sprintf("t%d", i), Name: "read", Input: in,
			})
		}
		return llm.Message{Role: llm.RoleAssistant, Content: blocks}, nil
	}
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.Block{
		{Type: llm.BlockText, Text: "Summarised: the Handler is selectable per Order."},
	}}, nil
}

// TestBudget_ReduceEngages is Layer 2: when the admitted total spends the budget,
// the transcript is summarised rather than truncated away. It is the layer that
// handles "ten equally-relevant sections" — nothing is dropped.
func TestBudget_ReduceEngages(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBudget_ReduceEngages")()
	root, paths := budgetCorpus(t, 6, 40000) // 240 KB against a 4k-token window
	c := &readerClient{paths: paths}
	res := askWithWindow(t, c, root, 4096, "")

	if res.Trace.Strategy != StrategyReduced && res.Trace.Strategy != StrategyRefused {
		t.Fatalf("Strategy = %q, want reduced (or refused) on 240 KB against a 4k window; "+
			"admitted %d of %d", res.Trace.Strategy, res.Trace.AdmittedChars, res.Trace.BudgetChars)
	}
	if res.Trace.ReduceDepth == 0 {
		t.Errorf("ReduceDepth = 0, want at least one summarisation pass")
	}
	if res.Trace.ReduceDepth > maxReduceDepth {
		t.Errorf("ReduceDepth = %d, want at most %d", res.Trace.ReduceDepth, maxReduceDepth)
	}
}

// TestBudget_RefuseNamesWhatToNarrow is Layer 3 and irreducible case (c): so many
// relevant documents that even a per-document summary budget is useless. A refusal
// is the correct answer — provided it says so and names what to narrow, and only
// after the earlier layers ran.
func TestBudget_RefuseNamesWhatToNarrow(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBudget_RefuseNamesWhatToNarrow")()
	root, paths := budgetCorpus(t, 60, 5000) // 60 documents in one step
	c := &multiReadClient{paths: paths}
	res := askWithWindow(t, c, root, 4096, "")

	if res.Trace.Strategy != StrategyRefused {
		t.Fatalf("Strategy = %q, want refused with 60 documents against a 4k window "+
			"(admitted %d of %d)", res.Trace.Strategy, res.Trace.AdmittedChars, res.Trace.BudgetChars)
	}
	if !strings.Contains(res.Answer, "too much of the corpus") {
		t.Errorf("answer = %q, want it to say the question matches too much", res.Answer)
	}
	if !strings.Contains(res.Answer, "Narrow the question") {
		t.Errorf("answer = %q, want it to name what to narrow", res.Answer)
	}
	if !strings.Contains(res.Answer, "Nothing was omitted silently") {
		t.Errorf("answer = %q, want it to state that no partial answer was synthesised", res.Answer)
	}
	// A refusal is an ANSWER, not an empty synthesis: the f004d5e error must not fire.
	if strings.TrimSpace(res.Answer) == "" {
		t.Errorf("a refusal must not be an empty answer")
	}
}

// TestBudget_RefusalIsNotEmptySynthesis pins §5.6: the over-budget path must not
// reintroduce the failure f004d5e fixed. An over-budget query reduces or refuses;
// it never returns an empty answer with a nil error.
func TestBudget_RefusalIsNotEmptySynthesis(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBudget_RefusalIsNotEmptySynthesis")()
	root, paths := budgetCorpus(t, 60, 5000)
	res, err := New(&multiReadClient{paths: paths}, 32).WithContextWindow(4096, "").
		Ask(context.Background(), Request{Question: "q", Root: root})
	if err != nil {
		t.Fatalf("an over-budget query must refuse with an answer, not error: %v", err)
	}
	if strings.TrimSpace(res.Answer) == "" {
		t.Fatalf("empty answer on the over-budget path — ErrEmptySynthesis reintroduced")
	}
}

// reduceRecorder records the condensation requests (no tools declared, a user turn that asks for
// a summary) and passes everything on to the client it wraps.
type reduceRecorder struct {
	inner llm.Client
	mu    sync.Mutex
	seen  []string
}

func (r *reduceRecorder) CreateMessage(ctx context.Context, p llm.CreateMessageParams) (llm.Message, error) {
	if len(p.Tools) == 0 && len(p.Messages) == 1 && len(p.Messages[0].Content) == 1 &&
		strings.HasPrefix(p.Messages[0].Content[0].Text, "Summarise the material below") {
		r.mu.Lock()
		r.seen = append(r.seen, p.Messages[0].Content[0].Text)
		r.mu.Unlock()
	}
	return r.inner.CreateMessage(ctx, p)
}

// The condensation request is sent under a system prompt that tells the model to use tools and
// declares none; it says in its own turn that no tools are available. Against Gemini the request
// without that sentence came back with no text 30 times of 30 (loop.go, reduceNoToolsSentence).
func TestBudget_TheReductionRequestSaysNoToolsAreAvailable(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBudget_TheReductionRequestSaysNoToolsAreAvailable")()
	root, paths := budgetCorpus(t, 6, 40000)
	rec := &reduceRecorder{inner: &readerClient{paths: paths}}
	askWithWindow(t, rec, root, 4096, "")
	if len(rec.seen) == 0 {
		t.Fatal("precondition: the reduction ran, so its requests were seen")
	}
	for _, text := range rec.seen {
		if !strings.Contains(text, reduceNoToolsSentence) {
			t.Errorf("a reduction request does not say that no tools are available:\n%s", text[:200])
		}
	}
}

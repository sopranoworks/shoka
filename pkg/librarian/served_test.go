package librarian

// One passage, one admission — and stop when retrieval stops moving (2026-08-07).
//
// The failure these pin is not subtle once measured: asked one question at a 4096-token
// window, the librarian returned the Layer-3 refusal "21 documents were relevant" over a
// corpus that had surfaced eight, because four near-paraphrase searches auto-read the
// same top three documents again and again. The three outcomes a twelve-trial capture
// recorded were the same refusal with three different counts — 18, 21, 24 — so the answer
// was a function of which paraphrases the model happened to try.
//
// Both halves are tested here: that a body already in the transcript is not sent twice,
// and that a search returning only already-surfaced documents ends the loop with a
// synthesis rather than another round-trip.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// --- the memo's own rules ---

func TestServed_SameBytesTwiceIsSuppressed(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestServed_SameBytesTwiceIsSuppressed")()
	m := newServedMemo()
	body := []byte(strings.Repeat("x", 100))
	assert.True(t, m.admit("a.md", body), "first admission is real")
	assert.False(t, m.admit("a.md", body), "the same bytes again are redundant")

	_, _, redundant, suppressed := m.stat()
	assert.Equal(t, 1, redundant)
	assert.Equal(t, 100, suppressed, "the bytes not re-sent are counted")
}

// TestServed_ADifferentSpanIsNewMaterial is the boundary that keeps this from becoming a
// path-level cache: reading a different part of a large document is not a repeat.
func TestServed_ADifferentSpanIsNewMaterial(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestServed_ADifferentSpanIsNewMaterial")()
	m := newServedMemo()
	head := []byte("the first section of a long document")
	tail := []byte("a later section, about something else entirely")
	require.True(t, m.admit("big.md", head))
	assert.True(t, m.admit("big.md", tail), "different bytes are new material")
	assert.False(t, m.admit("big.md", head), "but the same bytes again are not")

	distinct, _, redundant, _ := m.stat()
	assert.Equal(t, 1, distinct, "both of them are the same DOCUMENT")
	assert.Equal(t, 1, redundant)
}

// TestServed_TheSameBytesUnderDifferentArgumentsAreOneAdmission is the loophole that
// keying on (path, offset, limit) left open, and the reason the key is the content: the
// model asked for `{"path":…,"offset":0,"limit":200}` where the auto-read had already
// delivered the whole file, and on a document shorter than 200 lines that is the same
// text. Three copies of one document reached the transcript that way.
func TestServed_TheSameBytesUnderDifferentArgumentsAreOneAdmission(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestServed_TheSameBytesUnderDifferentArgumentsAreOneAdmission")()
	m := newServedMemo()
	whole := []byte("# Unify minting\n\nORD-<second>-<seq>\n")
	require.True(t, m.admit("r.md", whole), "the auto-read, whole file")
	assert.False(t, m.admit("r.md", whole),
		"the same text asked for as `limit: 200` lines is the same admission")
}

func TestServed_HeldTracksDocumentsNotSpans(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestServed_HeldTracksDocumentsNotSpans")()
	m := newServedMemo()
	assert.False(t, m.held("a.md"))
	m.admit("a.md", []byte("a fragment"))
	assert.True(t, m.held("a.md"), "any span of it makes the document held")
}

func TestServed_BarrenIsASearchThatSurfacedNothingNew(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestServed_BarrenIsASearchThatSurfacedNothingNew")()
	m := newServedMemo()
	assert.Equal(t, 3, m.noteSearch([]string{"a", "b", "c"}, SearchCoverage{}))
	assert.False(t, m.converged(), "one search cannot converge")

	assert.Equal(t, 0, m.noteSearch([]string{"c", "b", "a"}, SearchCoverage{}), "the same set, reordered")
	assert.True(t, m.converged(), "a fully-contained result set means retrieval has stopped moving")
}

// TestServed_OneNewDocumentIsEnoughToKeepGoing: the rule is "nothing new", not "little
// new". A search that surfaces even one unseen document is progress.
func TestServed_OneNewDocumentIsEnoughToKeepGoing(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestServed_OneNewDocumentIsEnoughToKeepGoing")()
	m := newServedMemo()
	m.noteSearch([]string{"a", "b", "c"}, SearchCoverage{})
	m.noteSearch([]string{"a", "b", "c", "d"}, SearchCoverage{})
	assert.False(t, m.converged())

	m.noteSearch([]string{"d", "a"}, SearchCoverage{})
	assert.True(t, m.converged(), "and the run resumes when nothing new arrives")
}

// TestServed_EmptySearchesNeedARunOfTwo is where the stopping moved on 2026-09-09.
//
// This test used to be TestServed_EmptySearchIsNotConvergence, and it asserted the
// opposite: "empty results never converge, however many there are", because an empty result
// set was the deleted predicate's question and it had "a better answer". That answer is
// gone, so emptiness is convergence — and it is the STRONGEST instance of what this counts,
// a search that offered nothing new because it offered nothing.
//
// What it does not get is barrenRun. One empty search is a fact about the phrasing (measured
// on `nf-adjacent-cluster`: the second phrasing returns nothing, the third returns eight
// documents never seen before), so emptiness needs a run of two.
func TestServed_EmptySearchesNeedARunOfTwo(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestServed_EmptySearchesNeedARunOfTwo")()
	one := newServedMemo()
	one.noteSearch([]string{"a"}, SearchCoverage{})
	one.noteSearch(nil, SearchCoverage{})
	assert.False(t, one.converged(), "one empty search is one observation about one phrasing")

	two := newServedMemo()
	two.noteSearch(nil, SearchCoverage{})
	two.noteSearch(nil, SearchCoverage{})
	assert.True(t, two.converged(), "two, and the loop has read what there is")

	// A search that returns something new resets it, empties included.
	recovered := newServedMemo()
	recovered.noteSearch(nil, SearchCoverage{})
	recovered.noteSearch([]string{"a", "b"}, SearchCoverage{})
	assert.False(t, recovered.converged())
	recovered.noteSearch(nil, SearchCoverage{})
	assert.False(t, recovered.converged(), "the run starts again from the empty one")
	recovered.noteSearch(nil, SearchCoverage{})
	assert.True(t, recovered.converged())

	// And a BARREN non-empty search still needs only one: every path of the set had
	// already been surfaced, which is the strictness barrenRun rests on.
	mixed := newServedMemo()
	mixed.noteSearch([]string{"a"}, SearchCoverage{})
	mixed.noteSearch(nil, SearchCoverage{})
	assert.False(t, mixed.converged())
	mixed.noteSearch([]string{"a"}, SearchCoverage{})
	assert.True(t, mixed.converged(), "the run holds one search that returned a set, in full")
}

// TestServed_ConvergenceReadsNoTermStatistic: the same path sequences under coverages that
// could not differ more must converge identically. Nothing decides not-found — or anything
// else — from a statistic about terms (2026-09-09).
func TestServed_ConvergenceReadsNoTermStatistic(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestServed_ConvergenceReadsNoTermStatistic")()
	uncovered := SearchCoverage{Covered: 0, Total: 10, Known: true}
	covered := SearchCoverage{Covered: 10, Total: 10, Known: true}
	unknown := SearchCoverage{}

	for _, seq := range [][][]string{
		{{"a", "b"}, {"a", "b"}},
		{nil, nil},
		{{"a"}, nil, {"a"}},
		{{"a"}, {"b"}, {"c"}},
	} {
		var got []bool
		for _, cov := range []SearchCoverage{uncovered, covered, unknown} {
			m := newServedMemo()
			for _, paths := range seq {
				m.noteSearch(paths, cov)
			}
			got = append(got, m.converged())
		}
		assert.Equal(t, []bool{got[0], got[0], got[0]}, got,
			"%v converges the same way whatever the coverage says", seq)
	}
}

// TestServed_CoverageIsRecordedInOrder: the observation moved here when searchExhaustion
// was deleted, and it is kept exactly as it arrives — one per search, in order, including
// the unmeasurable ones.
func TestServed_CoverageIsRecordedInOrder(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestServed_CoverageIsRecordedInOrder")()
	m := newServedMemo()
	m.noteSearch([]string{"a"}, SearchCoverage{Covered: 1, Total: 2, Known: true})
	m.noteSearch(nil, SearchCoverage{})
	m.noteSearch([]string{"b"}, SearchCoverage{Covered: 0, Total: 3, Known: true})

	got := m.coverage()
	require.Len(t, got, 3)
	assert.Equal(t, "1/2 ? 0/3", formatCoverage(got))

	var nilMemo *servedMemo
	assert.Nil(t, nilMemo.coverage(), "nil-safe like everything else here")
}

func TestServed_NilMemoIsInert(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestServed_NilMemoIsInert")()
	var m *servedMemo
	assert.True(t, m.admit("a.md", []byte("x")), "a nil memo admits everything")
	assert.False(t, m.held("a.md"))
	assert.Equal(t, 0, m.noteSearch([]string{"a"}, SearchCoverage{}))
	assert.False(t, m.converged())
	m.suppress()
	distinct, searches, redundant, suppressed := m.stat()
	assert.Zero(t, distinct+searches+redundant+suppressed)
}

// --- the tools, with a live memo ---

func servedCorpusRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	// Several LINES, not one long one: a ranged read has to be able to return bytes that
	// genuinely differ from the whole file, or "a different span is new material" cannot
	// be exercised at all.
	require.NoError(t, os.WriteFile(filepath.Join(root, "a.md"),
		[]byte("ALPHA\n"+strings.Repeat("alpha body text.\n", 40)+"OMEGA final line\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(root, "b.md"),
		[]byte("BRAVO\n"+strings.Repeat("bravo body text.\n", 40)), 0o644))
	return root
}

// fixedHitsCorpus returns the same two documents for every query — the shape of a corpus
// asked two paraphrases of one question.
type fixedHitsCorpus struct {
	root     string
	searches int
}

func (c *fixedHitsCorpus) Search(_ context.Context, _ string, _ int) ([]Hit, error) {
	c.searches++
	return []Hit{{Path: "a.md"}, {Path: "b.md"}}, nil
}
func (c *fixedHitsCorpus) Read(_ context.Context, path string, _, _ int) ([]byte, error) {
	return os.ReadFile(filepath.Join(c.root, path))
}
func (c *fixedHitsCorpus) List(context.Context, string) ([]Entry, error) { return nil, nil }

func TestServed_SecondAutoReadOfTheSameDocumentIsAMarker(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestServed_SecondAutoReadOfTheSameDocumentIsAMarker")()
	root := servedCorpusRoot(t)
	c := &fixedHitsCorpus{root: root}
	mem := newServedMemo()
	search := searchDispatch(NewGuard(root, nil), c, mem)

	first := search(context.Background(), json.RawMessage(`{"query":"alpha","limit":10}`))
	require.False(t, first.isError)
	assert.Contains(t, first.content, "ALPHA", "the first search delivers the body")
	assert.Contains(t, first.content, "BRAVO")

	second := search(context.Background(), json.RawMessage(`{"query":"alpha again","limit":10}`))
	require.False(t, second.isError)
	assert.NotContains(t, second.content, "alpha body text",
		"a document already in the transcript must not be sent again")
	assert.Contains(t, second.content, "already provided in full earlier")
	assert.Contains(t, second.content, "a.md", "and it must still be NAMED, so the model sees it is available")
	assert.Less(t, len(second.content), len(first.content)/2,
		"the whole point is that the second search costs a fraction of the first")

	_, _, redundant, _ := mem.stat()
	assert.Equal(t, 2, redundant, "both documents were suppressed")
}

// TestServed_AnExplicitReadIsAlwaysServed is the boundary the temporal-same-day live gate
// drew. Suppressing a re-read the MODEL asked for starved it: it received
// "(already provided in full earlier)" for two small notes it had auto-read moments
// before, then emitted no text and no further tool call, three attempts running. Only
// Shoka's own auto-reads are suppressed.
func TestServed_AnExplicitReadIsAlwaysServed(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestServed_AnExplicitReadIsAlwaysServed")()
	root := servedCorpusRoot(t)
	mem := newServedMemo()
	read := readDispatch(NewGuard(root, nil), NewFSCorpus(root), mem)

	first := read(context.Background(), json.RawMessage(`{"path":"a.md"}`))
	require.False(t, first.isError)
	assert.Contains(t, first.content, "ALPHA")

	again := read(context.Background(), json.RawMessage(`{"path":"a.md"}`))
	require.False(t, again.isError)
	assert.Equal(t, first.content, again.content,
		"the model asked for it; it gets it, byte for byte")
	assert.NotContains(t, again.content, "already provided")

	// The RECORD is still kept, which is what lets a later auto-read skip the document.
	assert.True(t, mem.held("a.md"))

	// And nothing is counted as a saving, because there was none (2026-08-28). These two
	// counters measure what the transcript was SPARED; the bytes above were sent twice, in
	// full, on purpose. readDispatch called `admit` and discarded its answer until this
	// commit, so a re-read the model asked for arrived in Result.Trace as an admission
	// suppressed and its whole length as characters not re-sent. See served.go, noteRead.
	_, _, redundant, suppressed := mem.stat()
	assert.Zero(t, redundant, "nothing was suppressed: the model asked and was served")
	assert.Zero(t, suppressed, "and no character was spared, so none is counted as spared")
}

// TestServed_WithoutTheMemoNothingChanges is the fail-open property: every call site takes
// a nil memo and behaves exactly as it did before this existed.
func TestServed_WithoutTheMemoNothingChanges(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestServed_WithoutTheMemoNothingChanges")()
	root := servedCorpusRoot(t)
	c := &fixedHitsCorpus{root: root}
	search := searchDispatch(NewGuard(root, nil), c, nil)

	a := search(context.Background(), json.RawMessage(`{"query":"alpha","limit":10}`))
	b := search(context.Background(), json.RawMessage(`{"query":"alpha","limit":10}`))
	assert.Equal(t, a.content, b.content, "with no memo the second search is byte-identical to the first")
	assert.Contains(t, b.content, "alpha body text")
}

// --- a leaked tool-call argument blob is not an answer ---

func TestLeak_ToolArgumentBlobIsRecognised(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLeak_ToolArgumentBlobIsRecognised")()
	defs := []llm.ToolDef{
		{Name: "search", Properties: map[string]any{"query": nil, "limit": nil}},
		{Name: "read", Properties: map[string]any{"path": nil, "offset": nil, "limit": nil}},
	}
	// The literal five of eight cold starts returned as their answer.
	assert.True(t, answerIsToolArguments(`{"limit":10,"query":"internal/orderid"}`, defs))
	assert.True(t, answerIsToolArguments("  \n{\"path\":\"a.md\",\"offset\":0}\n ", defs),
		"surrounding whitespace does not make it prose")

	// And what must NOT be caught.
	assert.False(t, answerIsToolArguments("The Order ID format is ORD-<second>-<seq>.", defs))
	assert.False(t, answerIsToolArguments("", defs))
	assert.False(t, answerIsToolArguments(`{"listen":"127.0.0.1:8080","enabled":true}`, defs),
		"a JSON answer whose keys are NOT tool properties is a legitimate answer")
	assert.False(t, answerIsToolArguments(`{"query":"x"} and here is what that means`, defs),
		"prose after the object means it is not a bare blob")
	assert.False(t, answerIsToolArguments(`{}`, defs), "an empty object carries no arguments")
	assert.False(t, answerIsToolArguments(`{"query":"x"}`, nil),
		"with no tools registered nothing can be a tool-argument blob")
}

// leaksThenAnswers emits a reply whose TEXT is a tool-call argument blob and which carries
// no tool_use block — exactly what ollama produces when its harmony parser does not
// recognise a gpt-oss tool call. The loop's rule for "the model has answered" is a reply
// with text and no tool calls, which is why the blob was returned verbatim.
type leaksThenAnswers struct {
	calls int
}

func (c *leaksThenAnswers) CreateMessage(_ context.Context, _ llm.CreateMessageParams) (llm.Message, error) {
	c.calls++
	if c.calls == 1 {
		return llm.Message{Role: llm.RoleAssistant, Content: []llm.Block{
			{Type: llm.BlockText, Text: `{"limit":10,"query":"internal/orderid"}`},
		}}, nil
	}
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.Block{
		{Type: llm.BlockText, Text: "The format is ORD-<second>-<seq>."},
	}}, nil
}

// TestLeak_TheCallIsRecoveredAndExecuted is the repair rather than the guard: the model
// asked for a search, so the loop runs that search and carries on. No round-trip is
// wasted, nothing is degraded, and the blob never reaches the caller.
func TestLeak_TheCallIsRecoveredAndExecuted(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLeak_TheCallIsRecoveredAndExecuted")()
	root := servedCorpusRoot(t)
	c := &fixedHitsCorpus{root: root}
	client := &leaksThenAnswers{}

	res, err := askServed(t, client, c, root)
	require.NoError(t, err)
	assert.Equal(t, "The format is ORD-<second>-<seq>.", res.Answer)
	assert.NotContains(t, res.Answer, "internal/orderid")
	assert.Equal(t, 1, c.searches, "the leaked call was DISPATCHED, not discarded")
	require.NotEmpty(t, res.Calls)
	assert.Equal(t, "search", res.Calls[0].Tool)
	assert.Equal(t, "internal/orderid", res.Calls[0].Path, "with the arguments the model gave")
}

func TestLeak_WhichToolIsReadFromTheSchemas(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLeak_WhichToolIsReadFromTheSchemas")()
	defs := []llm.ToolDef{
		{Name: "search", Properties: map[string]any{"query": nil, "limit": nil}, Required: []string{"query"}},
		{Name: "read", Properties: map[string]any{"path": nil, "offset": nil, "limit": nil}, Required: []string{"path"}},
		{Name: "list", Properties: map[string]any{"dir": nil}, Required: []string{}},
	}
	mk := func(s string) map[string]json.RawMessage {
		var m map[string]json.RawMessage
		require.NoError(t, json.Unmarshal([]byte(s), &m))
		return m
	}
	n, ok := toolForArguments(mk(`{"limit":10,"query":"internal/orderid"}`), defs)
	assert.True(t, ok)
	assert.Equal(t, "search", n)

	n, ok = toolForArguments(mk(`{"path":"a.md","offset":0}`), defs)
	assert.True(t, ok)
	assert.Equal(t, "read", n)

	n, ok = toolForArguments(mk(`{"dir":"reports"}`), defs)
	assert.True(t, ok)
	assert.Equal(t, "list", n)

	// A key no tool declares: not recoverable, and the loop falls back to forcing a
	// synthesis rather than inventing a call.
	_, ok = toolForArguments(mk(`{"query":"x","nonsense":1}`), defs)
	assert.False(t, ok)

	// A bare `{"limit":10}` fits search's properties but not its required `query`, and
	// fits read's properties but not its required `path`; `list` declares neither, so it
	// is the only candidate — which is the right answer, not a guess.
	n, ok = toolForArguments(mk(`{}`), defs)
	assert.True(t, ok)
	assert.Equal(t, "list", n)
}

// TestLeak_UnrecoverableBlobStillNeverBecomesTheAnswer keeps the guard behind the repair:
// when no tool can be identified, the text is still not an answer.
func TestLeak_UnrecoverableBlobStillNeverBecomesTheAnswer(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLeak_UnrecoverableBlobStillNeverBecomesTheAnswer")()
	root := servedCorpusRoot(t)
	c := &fixedHitsCorpus{root: root}
	client := &leaksAmbiguously{}

	res, err := askServed(t, client, c, root)
	require.NoError(t, err)
	assert.Equal(t, "The format is ORD-<second>-<seq>.", res.Answer)
	assert.True(t, res.Trace.ForcedFinal, "a synthesis was forced instead")
}

// leaksAmbiguously emits a blob whose keys belong to no single tool, so it cannot be
// recovered as a call — `query` is search's and `path` is read's.
type leaksAmbiguously struct{ calls int }

func (c *leaksAmbiguously) CreateMessage(_ context.Context, p llm.CreateMessageParams) (llm.Message, error) {
	c.calls++
	nudged := false
	if n := len(p.Messages); n > 0 {
		for _, b := range p.Messages[n-1].Content {
			if b.Type == llm.BlockText && strings.Contains(b.Text, "Do not call any more tools") {
				nudged = true
			}
		}
	}
	if nudged {
		return llm.Message{Role: llm.RoleAssistant, Content: []llm.Block{
			{Type: llm.BlockText, Text: "The format is ORD-<second>-<seq>."},
		}}, nil
	}
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.Block{
		{Type: llm.BlockText, Text: `{"query":"x","path":"a.md"}`},
	}}, nil
}

// --- the loop ---

// searchesForever asks for the same search every step and never answers on its own,
// unless it is asked to (the force-final nudge carries no tools in attempt 2, but attempt
// 1 does, so the stub answers whenever the last message is the nudge).
type searchesForever struct {
	calls    int
	answer   string
	queries  []string
	refuseTo int // number of force-final attempts to answer with a tool call instead
	refused  int
}

func (s *searchesForever) CreateMessage(_ context.Context, p llm.CreateMessageParams) (llm.Message, error) {
	s.calls++
	nudged := false
	if n := len(p.Messages); n > 0 {
		for _, b := range p.Messages[n-1].Content {
			if b.Type == llm.BlockText && strings.Contains(b.Text, "Do not call any more tools") {
				nudged = true
			}
		}
	}
	if nudged && s.refused >= s.refuseTo {
		return llm.Message{Role: llm.RoleAssistant, Content: []llm.Block{
			{Type: llm.BlockText, Text: s.answer},
		}}, nil
	}
	if nudged {
		s.refused++
	}
	q := fmt.Sprintf("paraphrase %d", s.calls)
	s.queries = append(s.queries, q)
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.Block{{
		Type: llm.BlockToolUse, ID: fmt.Sprintf("t%d", s.calls), Name: "search",
		Input: json.RawMessage(fmt.Sprintf(`{"query":%q,"limit":10}`, q)),
	}}}, nil
}

func askServed(t *testing.T, client llm.Client, c Corpus, root string) (Result, error) {
	t.Helper()
	l := New(client, 8).WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))
	return l.Ask(context.Background(), Request{Question: "q", Root: root, Corpus: c})
}

// TestConverge_LoopAnswersInsteadOfRetrievingTheSameSetAgain is the behaviour the
// directive asks for: the model would have searched eight times; it searches twice,
// because the second search returned a set the first had already returned in full.
func TestConverge_LoopAnswersInsteadOfRetrievingTheSameSetAgain(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestConverge_LoopAnswersInsteadOfRetrievingTheSameSetAgain")()
	root := servedCorpusRoot(t)
	c := &fixedHitsCorpus{root: root}
	client := &searchesForever{answer: "ORD-<second>-<seq>, minted by internal/orderid.New"}

	res, err := askServed(t, client, c, root)
	require.NoError(t, err)

	assert.Equal(t, "ORD-<second>-<seq>, minted by internal/orderid.New", res.Answer,
		"it answers from what it holds")
	assert.True(t, res.Trace.RetrievalConverged)
	assert.False(t, res.Trace.BudgetExhausted, "and it did NOT run out of steps to get there")
	assert.Equal(t, 2, c.searches, "two searches, not eight")
	assert.Equal(t, 2, res.Trace.Steps)
	assert.Equal(t, 2, res.Trace.DistinctDocs, "the two documents the corpus has")
	assert.Equal(t, 2, res.Trace.RedundantAdmissions, "the second search's two re-reads")
	// SuppressedChars stays zero on the auto-read path and that is the design, not a
	// gap: the decision is made BEFORE the read, so the size avoided is never learned.
	// The saving is real — it is simply counted in documents rather than in characters.
	//
	// CORRECTION (2026-08-28). This note used to end "Only an explicit re-read of a named
	// span, which must read first to know the path is still there, contributes a byte
	// count." That was true of the code and wrong as a specification: an explicit re-read
	// is SERVED in full (tools.go, readDispatch, and the pin above), so its bytes were
	// never spared and counting them here made the field say the opposite of what it
	// means. Nothing suppresses on that path, so nothing contributes a byte count from it;
	// see served.go, noteRead, and TestRepeat_AnExplicitReReadIsServedAndCostsAStep.
	assert.Zero(t, res.Trace.SuppressedChars)
}

// readsTheSameFileTwice asks for the SAME explicit read on two consecutive steps and then
// answers, keeping every tool result it was handed so the pin can assert what the MODEL
// received rather than what the loop says it sent.
type readsTheSameFileTwice struct {
	reads  int
	served []string
	answer string
}

func (c *readsTheSameFileTwice) CreateMessage(_ context.Context, p llm.CreateMessageParams) (llm.Message, error) {
	if n := len(p.Messages); n > 0 {
		for _, b := range p.Messages[n-1].Content {
			if b.Type == llm.BlockToolResult {
				c.served = append(c.served, b.Content)
			}
		}
	}
	if c.reads == 2 {
		return llm.Message{Role: llm.RoleAssistant, Content: []llm.Block{
			{Type: llm.BlockText, Text: c.answer},
		}}, nil
	}
	c.reads++
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.Block{{
		Type: llm.BlockToolUse, ID: fmt.Sprintf("r%d", c.reads), Name: "read",
		Input: json.RawMessage(`{"path":"a.md"}`),
	}}}, nil
}

// TestRepeat_AnExplicitReReadIsServedAndCostsAStep is what the loop does when the model
// asks for a call it has already made, asserted rather than described (2026-08-28).
//
// The trace that prompted it is `d9c3c88` §3.3, off the one live run of the wire-capture
// row: `read file1.md` at steps 5, 7 and 9 and `list ""` at steps 4 and 8, on a corpus of
// two files, inside a budget of twelve, with the run ending at step 10.
//
// Three things are pinned, and two of them are deliberately UNCHANGED behaviour:
//
//   - The bytes come back, both times. Suppressing an explicit re-read was tried and
//     measured, and it starved the temporal-same-day live gate deterministically — the
//     model received "(already provided in full earlier)" for two notes it had auto-read
//     moments before and then emitted no text and no further tool call, three attempts
//     running (TestServed_AnExplicitReadIsAlwaysServed). A read the model asks for is its
//     deliberate act and Shoka cannot predict what refusing it does to the conversation.
//   - It costs a step. Not charging for it would make the budget a function of what the
//     model happened to repeat, and would let a model that repeats for ever never exhaust
//     it; the budget is what bounds the loop, and an unbounded loop is a worse failure than
//     a wasted step.
//   - What is NOT unchanged: the trace no longer reports the re-served bytes as bytes the
//     transcript was spared. That was a saving that did not happen, counted as one.
func TestRepeat_AnExplicitReReadIsServedAndCostsAStep(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRepeat_AnExplicitReReadIsServedAndCostsAStep")()
	root := servedCorpusRoot(t)
	c := &fixedHitsCorpus{root: root}
	client := &readsTheSameFileTwice{answer: "The first line is ALPHA."}

	res, err := askServed(t, client, c, root)
	require.NoError(t, err)
	assert.Equal(t, "The first line is ALPHA.", res.Answer)

	require.Len(t, client.served, 2, "the second read was dispatched, not elided")
	assert.Equal(t, client.served[0], client.served[1],
		"the model asked twice and received the same bytes twice, byte for byte")
	assert.Contains(t, client.served[1], "ALPHA")
	assert.NotContains(t, client.served[1], "already provided",
		"the marker is the auto-read path's; an explicit read is never answered with it")

	assert.Equal(t, 3, res.Trace.Steps, "two reads and the answer: the repeat spent a step")
	assert.Equal(t, 1, res.Trace.DistinctDocs, "one document, served twice")
	assert.Zero(t, res.Trace.RedundantAdmissions,
		"nothing was suppressed, so nothing is reported as suppressed")
	assert.Zero(t, res.Trace.SuppressedChars,
		"the bytes were re-sent in full; reporting them as spared made the field say the "+
			"opposite of what it means")
}

// TestConverge_AnswersFromTheVerbatimMaterialNotADigest pins the ORDERING, which is what
// decided six of ten cold starts.
//
// The loop must reach its converged synthesis BEFORE the reduce ladder replaces the
// documents with summaries of them. A summary keeps what a document is about and loses
// the strings inside it, and every measured wrong answer was a literal the summariser had
// paraphrased away. Here the corpus states a format that appears nowhere else; the client
// echoes back whatever material it is finally given, so the assertion is simply whether
// the format survived to the synthesis.
func TestConverge_AnswersFromTheVerbatimMaterialNotADigest(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestConverge_AnswersFromTheVerbatimMaterialNotADigest")()
	root := t.TempDir()
	// Big enough that the admitted total spends a small budget, so the reduce ladder
	// would fire on this step if it were reached first.
	for _, n := range []string{"a.md", "b.md"} {
		require.NoError(t, os.WriteFile(filepath.Join(root, n),
			[]byte("# minting\n\nThe format is ORD-20260722-153004-550231.\n"+
				strings.Repeat("Surrounding prose that carries no literal.\n", 200)), 0o644))
	}
	c := &fixedHitsCorpus{root: root}
	client := &echoesMaterial{}
	l := New(client, 8).WithContextWindow(4096, "").
		WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))
	res, err := l.Ask(context.Background(), Request{
		Question: "What format does an Order ID have?", Root: root, Corpus: c})
	require.NoError(t, err)

	assert.True(t, res.Trace.RetrievalConverged)
	assert.Zero(t, res.Trace.ReduceDepth,
		"a converged loop has nothing left to retrieve, so it must not summarise first")
	assert.Contains(t, res.Answer, "ORD-20260722-153004-550231",
		"the literal the question asks for must reach the synthesis intact")
}

// TestConverge_LiteralSurvivesAReductionOnAnEarlierStep is the other half, and the one the
// reordering alone did not cover: reduction fires on the step BEFORE the barren search
// that converges the loop, so by the time convergence is detected the documents have
// already been replaced by summaries. Six of ten cold starts took exactly that path.
//
// The pre-reduction transcript is kept for precisely this, and convergence is what makes
// using it sound — the searches since the snapshot returned nothing the snapshot lacks.
func TestConverge_LiteralSurvivesAReductionOnAnEarlierStep(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestConverge_LiteralSurvivesAReductionOnAnEarlierStep")()
	root := t.TempDir()
	c := &wideningCorpus{}
	client := &echoesMaterial{}
	l := New(client, 8).WithContextWindow(4096, "").
		WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))
	res, err := l.Ask(context.Background(), Request{
		Question: "What format does an Order ID have?", Root: root, Corpus: c})
	require.NoError(t, err)

	require.True(t, res.Trace.RetrievalConverged)
	require.Positive(t, res.Trace.ReduceDepth,
		"the case is only meaningful if a reduction DID happen before convergence")
	assert.Contains(t, res.Answer, "ORD-20260722-153004-550231",
		"the summariser ran, but the answer must still come from the documents")
}

// wideningCorpus surfaces three fresh documents on the first search and three more on the
// second — enough admitted material to cross the budget and trigger a reduction — then
// repeats itself, so the third search is barren and converges the loop one step too late
// to have avoided that reduction. The new documents rank first so the auto-read reaches
// them.
type wideningCorpus struct{ searches int }

func (c *wideningCorpus) Search(_ context.Context, _ string, _ int) ([]Hit, error) {
	c.searches++
	first := []Hit{{Path: "d1.md"}, {Path: "d2.md"}, {Path: "d3.md"}}
	second := []Hit{{Path: "d4.md"}, {Path: "d5.md"}, {Path: "d6.md"}}
	if c.searches == 1 {
		return first, nil
	}
	return append(append([]Hit(nil), second...), first...), nil
}
func (c *wideningCorpus) Read(_ context.Context, path string, _, _ int) ([]byte, error) {
	return []byte("# minting\n\nThe format is ORD-20260722-153004-550231.\n" +
		strings.Repeat("Surrounding prose that carries no literal.\n", 200) + path), nil
}
func (c *wideningCorpus) List(context.Context, string) ([]Entry, error) { return nil, nil }

// echoesMaterial searches twice, then returns whatever tool-result text it was given —
// standing in for a model synthesising from what it holds. If the material has been
// summarised away, the literal is not there to echo.
//
// calls is an atomic counter, not a plain int: TestConverge_LiteralSurvivesAReductionOnAnEarlierStep
// drives it through a reduction, and the reduce ladder issues its per-document summaries
// concurrently (loop.go, reduceTranscript) — this stand-in is called from several goroutines
// at once during that phase, same as any real chat client behind the pool.
type echoesMaterial struct{ calls atomic.Int64 }

func (c *echoesMaterial) CreateMessage(_ context.Context, p llm.CreateMessageParams) (llm.Message, error) {
	calls := c.calls.Add(1)
	nudged := false
	if n := len(p.Messages); n > 0 {
		for _, b := range p.Messages[n-1].Content {
			if b.Type == llm.BlockText && strings.Contains(b.Text, "Do not call any more tools") {
				nudged = true
			}
		}
	}
	if nudged {
		var held []string
		for _, m := range p.Messages {
			for _, b := range m.Content {
				if b.Type == llm.BlockToolResult {
					held = append(held, b.Content)
				} else if b.Type == llm.BlockText {
					held = append(held, b.Text)
				}
			}
		}
		return llm.Message{Role: llm.RoleAssistant, Content: []llm.Block{
			{Type: llm.BlockText, Text: strings.Join(held, "\n")},
		}}, nil
	}
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.Block{{
		Type: llm.BlockToolUse, ID: fmt.Sprintf("t%d", calls), Name: "search",
		Input: json.RawMessage(fmt.Sprintf(`{"query":"format %d","limit":10}`, calls)),
	}}}, nil
}

// TestConverge_EmptySynthesisDoesNotEndTheLoop: converging is a statement about
// retrieval, not a licence to return nothing. If the forced synthesis comes back empty
// the loop carries on with the steps it has left.
func TestConverge_EmptySynthesisDoesNotEndTheLoop(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestConverge_EmptySynthesisDoesNotEndTheLoop")()
	root := servedCorpusRoot(t)
	c := &fixedHitsCorpus{root: root}
	// The first two force-final attempts answer with a tool call instead of text.
	client := &searchesForever{answer: "the format is ORD-<second>-<seq>", refuseTo: 2}

	res, err := askServed(t, client, c, root)
	require.NoError(t, err)
	assert.Equal(t, "the format is ORD-<second>-<seq>", res.Answer,
		"a later attempt succeeded and its answer is returned")
	assert.Greater(t, c.searches, 2, "the loop kept going after the empty synthesis")
	assert.NotEmpty(t, res.Answer)
}

// TestConverge_NovelRetrievalIsNeverCutShort is the other direction, and the one that
// protects real exploration: while searches keep surfacing documents, nothing stops.
func TestConverge_NovelRetrievalIsNeverCutShort(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestConverge_NovelRetrievalIsNeverCutShort")()
	root := servedCorpusRoot(t)
	// A corpus that returns a fresh document every time — a model working through a
	// broad question, which must not be interrupted.
	c := &freshHitsCorpus{root: root}
	client := &searchesForever{answer: "done"}

	res, err := askServed(t, client, c, root)
	require.NoError(t, err)
	assert.False(t, res.Trace.RetrievalConverged, "novel retrieval never converges")
	assert.Equal(t, 8, res.Trace.Steps, "it ran its full step budget, as before")
	assert.True(t, res.Trace.BudgetExhausted)
}

type freshHitsCorpus struct {
	root     string
	searches int
}

func (c *freshHitsCorpus) Search(_ context.Context, _ string, _ int) ([]Hit, error) {
	c.searches++
	return []Hit{{Path: fmt.Sprintf("s%d.md", c.searches)}}, nil
}
func (c *freshHitsCorpus) Read(_ context.Context, path string, _, _ int) ([]byte, error) {
	return []byte("body of " + path), nil
}
func (c *freshHitsCorpus) List(context.Context, string) ([]Entry, error) { return nil, nil }

// TestReduce_DepthExhaustionAnswersInsteadOfRefusing is the third defect this directive
// exposed, and the one that decided half the cold starts.
//
// Layer 3 refused on TWO different conditions and treated them alike. One is genuine —
// so many documents that summarising each would say nothing — and still refuses
// (TestBudget_RefuseNamesWhatToNarrow). The other is merely "the ladder has already run
// twice", and after a reduction the transcript holds a digest built to fit. Refusing
// there discards material that is in hand and within budget, and it is what produced
// "12 documents were relevant … narrow the question" on a question whose answering
// document had been auto-read by the FIRST search.
func TestReduce_DepthExhaustionAnswersInsteadOfRefusing(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestReduce_DepthExhaustionAnswersInsteadOfRefusing")()
	// Six documents far larger than a 4k window, read one per step: each read is
	// truncated to its share, the total spends the budget repeatedly, and the ladder
	// runs to its depth limit.
	root, paths := budgetCorpus(t, 6, 40000)
	c := &readerClient{paths: paths, answer: "ORD-<second>-<seq>, minted by internal/orderid.New"}
	res := askWithWindow(t, c, root, 4096, "")

	assert.Equal(t, "ORD-<second>-<seq>, minted by internal/orderid.New", res.Answer,
		"the material was condensed and fits; the answer must come from it")
	assert.NotContains(t, res.Answer, "too much of the corpus",
		"exhausting the reduce ladder is not the same as being unable to represent the material")
	assert.Equal(t, maxReduceDepth, res.Trace.ReduceDepth)
	assert.Equal(t, StrategyReduced, res.Trace.Strategy,
		"and the strategy says so, rather than understating it as `tightened`")
	assert.True(t, res.Trace.ForcedFinal)
}

// TestReduce_TooManyDocumentsStillRefuses is the boundary: the genuine case is untouched.
// It is the same assertion TestBudget_RefuseNamesWhatToNarrow makes, kept here so the two
// halves of the split are visible together — if a later change makes depth exhaustion and
// document count share a path again, one of these two fails.
func TestReduce_TooManyDocumentsStillRefuses(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestReduce_TooManyDocumentsStillRefuses")()
	root, paths := budgetCorpus(t, 60, 5000)
	c := &multiReadClient{paths: paths}
	res := askWithWindow(t, c, root, 4096, "")

	assert.Equal(t, StrategyRefused, res.Trace.Strategy)
	assert.Contains(t, res.Answer, "too much of the corpus")
	assert.Contains(t, res.Answer, "Narrow the question")
}

// TestServed_RepeatedRetrievalNoLongerSpendsTheBudget is the regression, stated as the
// budget arithmetic that produced the refusal.
//
// Eight searches over the same two documents used to admit sixteen bodies; now they admit
// two. The assertion is on AdmittedChars rather than on the answer text, because that is
// the quantity Layer 3 refuses on.
func TestServed_RepeatedRetrievalNoLongerSpendsTheBudget(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestServed_RepeatedRetrievalNoLongerSpendsTheBudget")()
	root := servedCorpusRoot(t)
	c := &fixedHitsCorpus{root: root}
	client := &searchesForever{answer: "done"}

	res, err := askServed(t, client, c, root)
	require.NoError(t, err)

	bodies := 0
	for _, call := range res.Calls {
		if call.Tool == "read" {
			bodies++
		}
	}
	assert.Equal(t, 2, bodies,
		"two searches, two documents — and the trace records two reads because only two "+
			"happened. A suppressed auto-read is not logged as a read it did not make; "+
			"before this change the same run recorded four.")
	assert.Equal(t, 2, res.Trace.DistinctDocs)
	assert.NotEqual(t, StrategyRefused, res.Trace.Strategy,
		"a question whose documents repeat must not be refused for exceeding the budget")
	assert.Less(t, res.Trace.AdmittedChars, res.Trace.BudgetChars,
		"admitted material stays inside the bound because nothing is admitted twice")
}

// ProjectDocuments: this stand-in's project holds no documents.
func (c *fixedHitsCorpus) ProjectDocuments(context.Context) ([]string, error) { return nil, nil }

// ProjectDocuments: this stand-in's project holds no documents.
func (c *wideningCorpus) ProjectDocuments(context.Context) ([]string, error) { return nil, nil }

// ProjectDocuments: this stand-in's project holds no documents.
func (c *freshHitsCorpus) ProjectDocuments(context.Context) ([]string, error) { return nil, nil }

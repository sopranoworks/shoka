package tests

// ask_the_librarian, through a real MCP session, with no deployment.
//
// # What it is tested for
//
// The tool is semantic search asked in a sentence: it returns the ranked rows the search
// produced for the question, each with its marker, path, status and text, and nothing
// composed over them. Every dependency it has is exercisable without a model or an
// endpoint: the store is real, the corpus is generated, and the handler is the production
// handler. What these assertions observe is retrieval, the read cut, the references and the
// text form - and whether the document a question needs is among the rows, and at what
// place.
//
// # It goes through the surface, not around it
//
// Every assertion below reads the text of the result - the one text block the CLIENT SESSION
// received over an MCP transport, with nothing structured beside it. A line or part absent from
// that text is one the caller never received, and a Go struct with a zero field says nothing
// about it. That is the same discipline search_files_mcp_test.go applies to its own contract
// clause, for the same reason.
//
// # No model, no endpoint, no network
//
// No config file is read, no credential is sought, no model name is chosen. The transport is
// mcp.NewInMemoryTransports - a pair of in-process pipes, so this file does not open a socket
// at all. There is no embedder unless a gate asks for one: the corpus is searched on the
// lexical route, which is the route the needle case was measured on.

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sopranoworks/shoka/internal/librariansrc"
	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/internal/storage/storagetest"
	"github.com/sopranoworks/shoka/internal/tools"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

const (
	standInNS      = "ns"
	standInProject = "standin"

	// standInCase is the corpus these gates run over: the generated haystack with the
	// planted needle, built by the same Case the needle gate grades. It fetches nothing and
	// it is byte-identical on every host.
	standInCase = "generated-recall"
)

// standInSession is one MCP session over one project built from a libbench Case.
type standInSession struct {
	sess   *mcp.ClientSession
	s      *storage.FSGitStorage
	corpus libbench.TrialCorpus
}

// newStandInSession builds the store, writes the case's corpus into it, wires the
// PRODUCTION handler over the librarian driven by r, and connects a client.
//
// at fixes the commit clock. Every document then shares one instant, so recency ties
// everywhere and the tie-break falls to the path, which is total — the same reason
// libbench.buildTrialEnv fixes it. A caller comparing repeats passes the same instant
// to each, so a second boundary crossing mid-test cannot make two runs differ.
//
// vector turns the semantic half on, from the feature-hashed stand-in embedder — no
// model, no endpoint. It is off by default because the gates below assert on the
// LEXICAL route, which is the route the needle case was measured on
// (librarian_movedgate_test.go, standInConfig).
func newStandInSession(t *testing.T, caseName string, at time.Time, vector bool) *standInSession {
	t.Helper()
	var e llm.Embedder
	if vector {
		e = libbench.HashEmbedder{}
	}
	x, err := newStandInSessionWith(t, caseName, at, e)
	require.NoError(t, err)
	return x
}

// newStandInSessionWith is newStandInSession with the embedder named: nil leaves the
// semantic half off; anything else is installed as the store's embedding backend. It is
// the seam through which librarian_standin_wait_test.go puts a COUNTING embedder under
// this builder, so what the builder sends to an embedding endpoint is a measured number
// and not a reading of its source.
func newStandInSessionWith(t *testing.T, caseName string, at time.Time, embedder llm.Embedder) (*standInSession, error) {
	t.Helper()
	return buildStandInSession(t, caseName, at, embedder)
}

// buildStandInSession is the builder newStandInSessionWith delegates to.
func buildStandInSession(t *testing.T, caseName string, at time.Time, embedder llm.Embedder) (*standInSession, error) {
	t.Helper()
	ctx := context.Background()

	s, err := storage.NewFSGitStorage(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	require.NoError(t, s.CreateProject(standInNS, standInProject))
	s.SetCommitClock(func() time.Time { return at })

	w := libbench.NewStoreWriter(s, standInNS, standInProject)
	require.NoError(t, libbench.Cases[caseName].Build(ctx, w), "build the corpus for case "+caseName)
	require.True(t, s.WaitForWAL(storage.WALDrainCeiling), "WAL drain")

	// The vector half, when a gate asks for it.
	if embedder != nil {
		s.SetVectorConfig(&storage.VectorIndexConfig{
			Embedder: embedder, Model: libbench.HashEmbedderModel,
			Dimensions: libbench.HashEmbedderDims,
		})
		storagetest.StartVectorWorker(t, s, 0)
		// The readiness wait: the store's own per-project flag (WaitVectorReady, 9b0fbc1d),
		// woken by the sweep's broadcast — no search, no interval, no clock written here.
		// The bound is the test's own context, which ends when the test does
		// (go test -timeout), so no duration is written into this file.
		//
		// # What it is for at THIS site, established 2026-09-03 (open.md B)
		//
		// It is the builder's contract for a session whose semantic half is on: the
		// session is handed over with its index BUILT and WHOLE. The shortfall the wait
		// returns is refused below, so a document that did not embed fails the build here,
		// by name, rather than reaching a gate as a corpus short a vector.
		//
		// No gate in this file observes the index being built. The one caller that turns
		// the semantic half on asks a question whose words the corpus does not hold, and
		// what it asserts — searched_and_not_found, and unindexed absent — comes out the
		// same over a partial index as over a whole one: term coverage is measured by the
		// term derivation, which runs whether or not the index is ready
		// (internal/librariansrc/corpus.go, coverageOf), and a pass that has not concluded
		// reports no shortfall. That was measured, not reasoned, with the wait deleted and
		// the embedder held: the wire was byte-identical. So the wait is insurance for the
		// gate this builder does not yet have — one that asserts on a SERVED set with the
		// semantic half on — and it is kept as the builder's contract rather than as a
		// property any gate here needs.
		//
		// # What it must not do, and what pins it
		//
		// It must send nothing to an embedding endpoint. The wait this replaced ran a
		// hybrid search every 100 ms — 1,200 searches at worst inside its 120 s — and that
		// door EMBEDS THE QUERY. Here that reached the feature-hashed stand-in, so the site
		// cost nothing; it was changed because a form that is copied is the form the next
		// site copies. librarian_standin_wait_test.go pins it: a counting embedder under
		// this builder, the count compared against the same corpus built through the store
		// alone, and — because "it waits" cannot be observed without a clock — the syntax
		// tree of this function read for the call.
		// RETURNED rather than failed on t (open.md item AY): the ordinary caller
		// (newStandInSession) still wants a hard failure and gets one, via
		// require.NoError below; a pin that wants to OBSERVE a refusal — a
		// CountingEmbedder{Refuse: …} standing in for a document the endpoint
		// would not take — needs the fact as a value, not a t.FailNow it cannot
		// see coming.
		short, werr := s.WaitVectorReady(t.Context(), standInNS, standInProject)
		if werr != nil {
			return nil, fmt.Errorf("the offline vector index did not become ready: %w", werr)
		}
		if short != 0 {
			return nil, fmt.Errorf("the offline vector index is short %d document(s)", short)
		}
	}

	// The production handler and nothing else.
	srv := mcp.NewServer(&mcp.Implementation{Name: "shoka-standin", Version: "0.0.0"}, nil)
	mcp.AddTool(srv, &mcp.Tool{Name: "ask_the_librarian"}, tools.TextOnly(tools.ErrorScrubber(""), tools.AskTheLibrarianHandler(s), tools.RenderAsk))

	ct, st := mcp.NewInMemoryTransports()
	_, err = srv.Connect(ctx, st, nil)
	require.NoError(t, err)
	client := mcp.NewClient(&mcp.Implementation{Name: "standin-client", Version: "0"}, nil)
	sess, err := client.Connect(ctx, ct, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = sess.Close() })

	return &standInSession{sess: sess, s: s, corpus: w.Manifest()}, nil
}

// askResult is an ask_the_librarian result as the CLIENT received it: the text, split into its
// passages (`[[ref:N]] PATH (STATUS)` and the indented text under it) and its trailer lines
// (`searched and found nothing`, `unindexed N`).
type askResult struct {
	text     string
	passages []askPassage
	trailers []string
}

// has reports whether the result carries the trailer line.
func (a askResult) has(word string) bool {
	_, ok := trailer(a.trailers, word)
	return ok
}

// ask issues one ask_the_librarian call and returns the result as the CLIENT received it.
func (x *standInSession) ask(t *testing.T, question string) askResult {
	t.Helper()
	res, err := x.sess.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "ask_the_librarian",
		Arguments: map[string]any{
			"namespace":    standInNS,
			"project_name": standInProject,
			"question":     question,
		},
	})
	text := mustText(t, res, err)
	ps, tr := askAnswer(text)
	return askResult{text: text, passages: ps, trailers: tr}
}

// holds reports whether the project holds a document at path, asked of the store rather
// than assumed of the corpus.
func (x *standInSession) holds(path string) bool {
	_, err := x.s.ReadFile(standInNS, standInProject, path)
	return err == nil
}

// --- reading the text --------------------------------------------------------

// pathsOf is the path of every passage, in the order the text carries them.
func pathsOf(ps []askPassage) []string {
	out := make([]string, 0, len(ps))
	for _, p := range ps {
		out = append(out, p.Path)
	}
	return out
}

// passageFor is the passage for one path, or nil.
func passageFor(out askResult, path string) *askPassage {
	for i := range out.passages {
		if out.passages[i].Path == path {
			return &out.passages[i]
		}
	}
	return nil
}

// placeOf is the 1-based place of path among the rows, or 0.
func placeOf(out askResult, path string) int {
	for i, p := range out.passages {
		if p.Path == path {
			return i + 1
		}
	}
	return 0
}

func logRows(t *testing.T, out askResult) {
	t.Helper()
	t.Logf("  trailers: %v", out.trailers)
	for i, c := range out.passages {
		t.Logf("  row %d: marker=%v path=%v status=%v text=%d chars", i+1, c.Marker, c.Path, c.Status, len(c.Text))
	}
}

// --- the gates ---------------------------------------------------------------

// TestLibrarianStandIn_MCP_TheNeededDocumentIsAmongTheRows is the question this tool is
// measured by: for a question with a known answering document, was it among the rows, and at
// what place. The needle is the one document of the generated haystack that answers the case's
// question; it must come back as a row, and a row of the read cut carries the text found in it.
func TestLibrarianStandIn_MCP_TheNeededDocumentIsAmongTheRows(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLibrarianStandIn_MCP_TheNeededDocumentIsAmongTheRows")()
	c := libbench.Cases[standInCase]
	x := newStandInSession(t, standInCase, time.Now().Truncate(time.Second), false)
	t.Logf("case=%s %s", standInCase, x.corpus)

	out := x.ask(t, c.Question())
	logRows(t, out)

	place := placeOf(out, libbench.NeedlePath)
	require.NotZero(t, place, "%s answers the question and must be among the rows", libbench.NeedlePath)
	t.Logf("%s is row %d of %d", libbench.NeedlePath, place, len(out.passages))
	row := passageFor(out, libbench.NeedlePath)
	require.NotNil(t, row)
	require.Equal(t, string(librarian.ReferenceRead), row.Status,
		"the needle is in the read cut: its row carries the text found in the document")
	require.NotEmpty(t, row.Text)
	require.Regexp(t, `^\[\[ref:[1-9][0-9]*\]\]$`, row.Marker, "the marker is the form the search hands out")
	for _, p := range pathsOf(out.passages) {
		require.True(t, x.holds(p), "row %s is a document of the project", p)
	}
}

// TestLibrarianStandIn_MCP_TheRowsAreInTheSearchsOrder: the rows come back in the order the
// search produced them, the read rows with the document's text and the others as the snippet
// they matched with, each path once.
func TestLibrarianStandIn_MCP_TheRowsAreInTheSearchsOrder(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLibrarianStandIn_MCP_TheRowsAreInTheSearchsOrder")()
	c := libbench.Cases[standInCase]
	x := newStandInSession(t, standInCase, time.Now().Truncate(time.Second), false)

	out := x.ask(t, c.Question())
	rows := out.passages
	require.Greater(t, len(rows), librarian.AutoReadPlaces(), "FIXTURE: more rows than the read cut, so both statuses occur")

	seen := map[string]bool{}
	for i, r := range rows {
		p := r.Path
		require.False(t, seen[p], "row %d repeats %s", i+1, p)
		seen[p] = true
	}
	reads := 0
	for _, r := range rows {
		if r.Status == string(librarian.ReferenceRead) {
			reads++
		}
	}
	require.LessOrEqual(t, reads, librarian.AutoReadPlaces(), "no more rows are read than the read cut allows")
	require.Positive(t, reads)

	// The same search run directly, over the same store, gives the same paths in the same order.
	root, err := x.s.ProjectPath(standInNS, standInProject)
	require.NoError(t, err)
	direct, err := librarian.Search(context.Background(), librarian.Request{
		Question: c.Question(), Root: root, IgnorePatterns: []string{".shoka*"},
		Corpus: librariansrc.NewCorpus(x.s, standInNS, standInProject),
	})
	require.NoError(t, err)
	var want []string
	for _, p := range direct.Passages {
		want = append(want, p.Path)
	}
	require.Equal(t, want, pathsOf(rows), "the text carries the rows in the order the search produced them")
}

// TestLibrarianStandIn_MCP_AFileNameInTheTextIsNotARow: the needle's own sentence names
// README.md and this project holds no README.md. A name in a document's text is text; it is
// not a row.
func TestLibrarianStandIn_MCP_AFileNameInTheTextIsNotARow(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLibrarianStandIn_MCP_AFileNameInTheTextIsNotARow")()
	c := libbench.Cases[standInCase]
	x := newStandInSession(t, standInCase, time.Now().Truncate(time.Second), false)

	out := x.ask(t, c.Question())
	row := passageFor(out, libbench.NeedlePath)
	require.NotNil(t, row)
	require.Contains(t, row.Text, libbench.NeedleMissingDoc,
		"FIXTURE: the needle's text names %s", libbench.NeedleMissingDoc)
	require.False(t, x.holds(libbench.NeedleMissingDoc), "FIXTURE: this project must not hold %s", libbench.NeedleMissingDoc)
	for _, p := range pathsOf(out.passages) {
		require.NotEqual(t, libbench.NeedleMissingDoc, p, "a name in the text is not a row")
	}
}

// TestLibrarianStandIn_MCP_TheDeclaredOutputShapeHolds: the text form docs/contracts/mcp-v1.md
// 4.33 promises, present or absent as the clause says, read off the text the client received:
// nothing structured is sent, every line is a passage head, passage text or a declared trailer,
// and a trailer that does not apply is not printed.
func TestLibrarianStandIn_MCP_TheDeclaredOutputShapeHolds(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLibrarianStandIn_MCP_TheDeclaredOutputShapeHolds")()
	// The forms 4.33 declares, and nothing else may appear beside them: a passage head, its
	// indented text, and the two trailers.
	head := regexp.MustCompile(`^\[\[ref:[1-9][0-9]*\]\] \S+ \((read|listed)\)$`)
	checkLines := func(t *testing.T, text string) {
		t.Helper()
		for _, l := range textLines(text) {
			ok := head.MatchString(l) || strings.HasPrefix(l, "  ") || l == "searched and found nothing" || regexp.MustCompile(`^unindexed [1-9][0-9]*$`).MatchString(l)
			require.True(t, ok, "the text carries the line %q, which 4.33 does not declare", l)
		}
	}

	t.Run("AQuestionThatFoundSomething", func(t *testing.T) {
		c := libbench.Cases[standInCase]
		x := newStandInSession(t, standInCase, time.Now().Truncate(time.Second), false)
		out := x.ask(t, c.Question())
		logRows(t, out)

		checkLines(t, out.text)
		require.NotEmpty(t, out.passages, "rows were found, so passages apply")
		require.False(t, out.has("searched and found nothing"), "rows were found, so it does not apply and must not be printed")
		require.False(t, out.has("unindexed"),
			"this project's index holds every document, so `unindexed` does not apply and must not be printed")

		statuses := map[string]bool{
			string(librarian.ReferenceRead):   true,
			string(librarian.ReferenceListed): true,
		}
		for i, r := range out.passages {
			require.NotEmpty(t, r.Marker, "passages[%d] carries no marker", i)
			require.NotEmpty(t, r.Path, "passages[%d] carries no path", i)
			require.True(t, statuses[r.Status], "passages[%d] status %v is neither read nor listed", i, r.Status)
		}
	})

	t.Run("AQuestionThatFoundNothing", func(t *testing.T) {
		// A question whose words this corpus does not hold: the search returns no row, which
		// is `searched and found nothing` and not a failure.
		const unanswerable = "zzqxwv jabberwock frumious bandersnatch"
		// The tiny in-repo `smoke` corpus, and the vector half ON: coverage is only
		// measurable when the lexical half is not degraded.
		x := newStandInSession(t, "smoke", time.Now().Truncate(time.Second), true)
		out := x.ask(t, unanswerable)
		logRows(t, out)

		checkLines(t, out.text)
		require.True(t, out.has("searched and found nothing"))
		require.Empty(t, out.passages, "no row was returned, so no passage is printed")
		require.False(t, out.has("unindexed"), "the vector half is on and its index is whole")
	})
}

// TestLibrarianStandIn_MCP_IsDeterministic is the property that makes the gates above gates
// rather than samples: same corpus hash, same rows in order, same bytes across repeats. The
// whole text is compared, not a chosen line.
func TestLibrarianStandIn_MCP_IsDeterministic(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLibrarianStandIn_MCP_IsDeterministic")()
	c := libbench.Cases[standInCase]
	at := time.Now().Truncate(time.Second)

	const runs = 3
	type outcome struct{ corpus, wire string }
	var got [runs]outcome
	for i := 0; i < runs; i++ {
		x := newStandInSession(t, standInCase, at, false)
		out := x.ask(t, c.Question())
		got[i] = outcome{corpus: x.corpus.String(), wire: out.text}
		t.Logf("run %d: %s wire=%d bytes", i+1, got[i].corpus, len(got[i].wire))
	}
	for i := 1; i < runs; i++ {
		require.Equal(t, got[0].corpus, got[i].corpus, "run %d built a different corpus", i+1)
		require.Equal(t, got[0].wire, got[i].wire, "run %d put different bytes on the wire", i+1)
	}
}

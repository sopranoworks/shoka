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
// serialization - and whether the document a question needs is among the rows, and at what
// place.
//
// # It goes through the surface, not around it
//
// Every assertion below reads res.StructuredContent - the object the CLIENT SESSION decoded
// from bytes that crossed an MCP transport. A key absent from that map is a key the caller
// never received, and a Go struct with a zero field says nothing about it. That is the same
// discipline search_files_mcp_test.go applies to its own contract clause, for the same
// reason.
//
// # No model, no endpoint, no network
//
// No config file is read, no credential is sought, no model name is chosen. The transport is
// mcp.NewInMemoryTransports - a pair of in-process pipes, so this file does not open a socket
// at all. There is no embedder unless a gate asks for one: the corpus is searched on the
// lexical route, which is the route the needle case was measured on.

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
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
	mcp.AddTool(srv, &mcp.Tool{Name: "ask_the_librarian"}, tools.AskTheLibrarianHandler(s))

	ct, st := mcp.NewInMemoryTransports()
	_, err = srv.Connect(ctx, st, nil)
	require.NoError(t, err)
	client := mcp.NewClient(&mcp.Implementation{Name: "standin-client", Version: "0"}, nil)
	sess, err := client.Connect(ctx, ct, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = sess.Close() })

	return &standInSession{sess: sess, s: s, corpus: w.Manifest()}, nil
}

// ask issues one ask_the_librarian call and returns the result as the CLIENT decoded it
// from the wire.
func (x *standInSession) ask(t *testing.T, question string) map[string]any {
	t.Helper()
	res, err := x.sess.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "ask_the_librarian",
		Arguments: map[string]any{
			"namespace":    standInNS,
			"project_name": standInProject,
			"question":     question,
		},
	})
	require.NoError(t, err, "the MCP call itself")
	require.False(t, res.IsError, "ask_the_librarian returned an error result: %+v", res.Content)
	out, ok := res.StructuredContent.(map[string]any)
	require.True(t, ok, "structured content is %T, not an object", res.StructuredContent)
	return out
}

// holds reports whether the project holds a document at path, asked of the store rather
// than assumed of the corpus.
func (x *standInSession) holds(path string) bool {
	_, err := x.s.ReadFile(standInNS, standInProject, path)
	return err == nil
}

// --- reading the wire --------------------------------------------------------

// objects is a wire array of objects, as the client received it.
func objects(t *testing.T, out map[string]any, key string) []map[string]any {
	t.Helper()
	raw, ok := out[key].([]any)
	require.True(t, ok, "%s is %T, not an array", key, out[key])
	res := make([]map[string]any, 0, len(raw))
	for i, r := range raw {
		m, ok := r.(map[string]any)
		require.True(t, ok, "%s[%d] is %T, not an object", key, i, r)
		res = append(res, m)
	}
	return res
}

// pathsOf is the `path` of every row, in wire order.
func pathsOf(t *testing.T, rows []map[string]any) []string {
	t.Helper()
	out := make([]string, 0, len(rows))
	for i, r := range rows {
		p, ok := r["path"].(string)
		require.True(t, ok, "row %d carries no string path: %+v", i, r)
		out = append(out, p)
	}
	return out
}

// passageFor is the passage for one path, or nil.
func passageFor(t *testing.T, out map[string]any, path string) map[string]any {
	t.Helper()
	for _, c := range objects(t, out, "passages") {
		if c["path"] == path {
			return c
		}
	}
	return nil
}

// placeOf is the 1-based place of path among the rows, or 0.
func placeOf(t *testing.T, out map[string]any, path string) int {
	t.Helper()
	for i, p := range pathsOf(t, objects(t, out, "passages")) {
		if p == path {
			return i + 1
		}
	}
	return 0
}

// keysOf is a wire object's keys, sorted, for a set comparison whose failure message
// says what was actually there.
func keysOf(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func logRows(t *testing.T, out map[string]any) {
	t.Helper()
	t.Logf("  wire keys: %v", keysOf(out))
	if _, ok := out["passages"]; ok {
		for i, c := range objects(t, out, "passages") {
			t.Logf("  row %d: marker=%v path=%v status=%v text=%d chars", i+1, c["marker"], c["path"], c["status"], len(fmt.Sprint(c["text"])))
		}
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

	place := placeOf(t, out, libbench.NeedlePath)
	require.NotZero(t, place, "%s answers the question and must be among the rows", libbench.NeedlePath)
	t.Logf("%s is row %d of %d", libbench.NeedlePath, place, len(objects(t, out, "passages")))
	row := passageFor(t, out, libbench.NeedlePath)
	require.Equal(t, string(librarian.ReferenceRead), row["status"],
		"the needle is in the read cut: its row carries the text found in the document")
	require.NotEmpty(t, row["text"])
	require.Regexp(t, `^\[\[ref:[1-9][0-9]*\]\]$`, row["marker"], "the marker is the form the search hands out")
	for _, p := range pathsOf(t, objects(t, out, "passages")) {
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
	rows := objects(t, out, "passages")
	require.Greater(t, len(rows), librarian.AutoReadPlaces(), "FIXTURE: more rows than the read cut, so both statuses occur")

	seen := map[string]bool{}
	for i, r := range rows {
		p := fmt.Sprint(r["path"])
		require.False(t, seen[p], "row %d repeats %s", i+1, p)
		seen[p] = true
	}
	reads := 0
	for _, r := range rows {
		if r["status"] == string(librarian.ReferenceRead) {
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
	require.Equal(t, want, pathsOf(t, rows), "the wire carries the rows in the order the search produced them")
}

// TestLibrarianStandIn_MCP_AFileNameInTheTextIsNotARow: the needle's own sentence names
// README.md and this project holds no README.md. A name in a document's text is text; it is
// not a row.
func TestLibrarianStandIn_MCP_AFileNameInTheTextIsNotARow(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLibrarianStandIn_MCP_AFileNameInTheTextIsNotARow")()
	c := libbench.Cases[standInCase]
	x := newStandInSession(t, standInCase, time.Now().Truncate(time.Second), false)

	out := x.ask(t, c.Question())
	row := passageFor(t, out, libbench.NeedlePath)
	require.NotNil(t, row)
	require.Contains(t, fmt.Sprint(row["text"]), libbench.NeedleMissingDoc,
		"FIXTURE: the needle's text names %s", libbench.NeedleMissingDoc)
	require.False(t, x.holds(libbench.NeedleMissingDoc), "FIXTURE: this project must not hold %s", libbench.NeedleMissingDoc)
	for _, p := range pathsOf(t, objects(t, out, "passages")) {
		require.NotEqual(t, libbench.NeedleMissingDoc, p, "a name in the text is not a row")
	}
}

// TestLibrarianStandIn_MCP_TheDeclaredOutputShapeHolds: every field docs/contracts/mcp-v1.md
// 4.33 promises, present or absent as the clause says, read off the bytes the client received.
func TestLibrarianStandIn_MCP_TheDeclaredOutputShapeHolds(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLibrarianStandIn_MCP_TheDeclaredOutputShapeHolds")()
	// The fields 4.33 declares, and nothing else may appear beside them.
	declared := map[string]bool{"passages": true, "searched_and_not_found": true, "unindexed": true}

	t.Run("AQuestionThatFoundSomething", func(t *testing.T) {
		c := libbench.Cases[standInCase]
		x := newStandInSession(t, standInCase, time.Now().Truncate(time.Second), false)
		out := x.ask(t, c.Question())
		logRows(t, out)

		for _, k := range keysOf(out) {
			require.True(t, declared[k], "the wire carries %q, which 4.33 does not declare", k)
		}
		require.Contains(t, out, "passages", "rows were found, so `passages` applies")
		require.NotContains(t, out, "searched_and_not_found", "rows were found, so it does not apply and must be omitted")
		require.NotContains(t, out, "unindexed",
			"this project's index holds every document, so `unindexed` does not apply and must be omitted")

		statuses := map[string]bool{
			string(librarian.ReferenceRead):   true,
			string(librarian.ReferenceListed): true,
		}
		for i, r := range objects(t, out, "passages") {
			require.Equal(t, []string{"marker", "path", "status", "text"}, keysOf(r), "passages[%d] carries other than the four declared", i)
			require.True(t, statuses[fmt.Sprint(r["status"])], "passages[%d] status %v is neither read nor listed", i, r["status"])
		}
	})

	t.Run("AQuestionThatFoundNothing", func(t *testing.T) {
		// A question whose words this corpus does not hold: the search returns no row, which
		// is `searched_and_not_found` and not a failure.
		const unanswerable = "zzqxwv jabberwock frumious bandersnatch"
		// The tiny in-repo `smoke` corpus, and the vector half ON: coverage is only
		// measurable when the lexical half is not degraded.
		x := newStandInSession(t, "smoke", time.Now().Truncate(time.Second), true)
		out := x.ask(t, unanswerable)
		logRows(t, out)

		for _, k := range keysOf(out) {
			require.True(t, declared[k], "the wire carries %q, which 4.33 does not declare", k)
		}
		require.Equal(t, true, out["searched_and_not_found"])
		require.NotContains(t, out, "passages", "no row was returned, so `passages` is omitted rather than sent empty")
		require.NotContains(t, out, "unindexed", "the vector half is on and its index is whole")
	})
}

// TestLibrarianStandIn_MCP_IsDeterministic is the property that makes the gates above gates
// rather than samples: same corpus hash, same rows in order, same bytes across repeats. The
// whole decoded wire object is compared, not a chosen field.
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
		b, err := json.Marshal(out)
		require.NoError(t, err)
		got[i] = outcome{corpus: x.corpus.String(), wire: string(b)}
		t.Logf("run %d: %s wire=%d bytes", i+1, got[i].corpus, len(got[i].wire))
	}
	for i := 1; i < runs; i++ {
		require.Equal(t, got[0].corpus, got[i].corpus, "run %d built a different corpus", i+1)
		require.Equal(t, got[0].wire, got[i].wire, "run %d put different bytes on the wire", i+1)
	}
}

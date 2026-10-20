package tests

// The readiness wait in buildStandInSession (the body newStandInSessionWith delegates to), observed (2026-09-03, open.md B).
//
// # What was wrong
//
// 7421ba66 replaced the 100 ms hybrid-search poll at that site with one call to the
// store's own WaitVectorReady, and then measured that the gate set passes with the poll
// put back AND with the wait deleted outright. The site carried a change whose whole
// point was that it stops sending, and a session that put the search back would not
// have been told. 9b0fbc1d pinned the same property one module over, in
// libbench/indexwait_test.go, with a counting embedder; this site got the replacement
// and not the pin.
//
// # Two directions, two instruments
//
// "It sends nothing" is a count, and a count is measured: the builder is run over a
// counting embedder and its calls are compared against the same corpus built through
// the store alone. Put a search back and the count moves, because the door embeds the
// query.
//
// "It waits" is not a count. With the stand-in, three documents through a hashing
// embedder are indexed before the MCP client has connected, so a builder that did not
// wait would hand over a built index anyway; and holding the embedder to make it slow
// turns "it waited" into "it has not returned yet", which is observable only against a
// clock — the shape 9b0fbc1d §2.4 refused for the broadcast beside the readiness flag.
// So that direction is read off the syntax tree of the builder: the call is there, and
// no search is. A comment cannot satisfy it, because a comment is not a *ast.CallExpr.

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// standInBuilderFile is where the builder lives, and standInBuilder is the function whose
// body the syntax-tree pin reads. Both are named here so a rename fails the pin rather
// than emptying it: a function that is not found is a failure below, not a pass.
const (
	standInBuilderFile = "librarian_standin_mcp_test.go"
	standInBuilder     = "buildStandInSession"
)

// TestLibrarianStandIn_TheIndexWaitSendsNothing is the count. The builder, with the
// semantic half on, sends exactly the requests the corpus BUILD sends, and none for
// the wait. The build's own cost is measured on the same corpus through the store alone,
// waited on by the same store flag the libbench pin established sends nothing — so the
// number is the corpus's, not a constant.
func TestLibrarianStandIn_TheIndexWaitSendsNothing(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLibrarianStandIn_TheIndexWaitSendsNothing")()
	ctx := context.Background()
	at := time.Now().Truncate(time.Second)
	const caseName = "smoke"

	// The reference: the same case, written into a fresh store, indexed, and waited on
	// through WaitVectorReady directly. Every request this sends is one the BUILD needs.
	ref := &libbench.CountingEmbedder{}
	{
		s, err := storage.NewFSGitStorage(t.TempDir())
		require.NoError(t, err)
		t.Cleanup(func() { _ = s.Close() })
		require.NoError(t, s.CreateProject(standInNS, standInProject))
		s.SetCommitClock(func() time.Time { return at })
		w := libbench.NewStoreWriter(s, standInNS, standInProject)
		require.NoError(t, libbench.Cases[caseName].Build(ctx, w))
		require.True(t, s.WaitForWAL(storage.WALDrainCeiling), "WAL drain")
		s.SetVectorConfig(&storage.VectorIndexConfig{
			Embedder: ref, Model: libbench.HashEmbedderModel, Dimensions: libbench.HashEmbedderDims,
		})
		s.StartVectorWorker(ctx, 0)
		short, werr := s.WaitVectorReady(t.Context(), standInNS, standInProject)
		require.NoError(t, werr)
		require.Zero(t, short)
	}
	built := ref.Calls.Load()
	require.Positive(t, built, "the BUILD embeds; if it did not, this test is not measuring what it thinks")
	t.Logf("case=%s: the build sends %d embedding request(s)", caseName, built)

	// The site: the same case through the builder, over a counting embedder.
	e := &libbench.CountingEmbedder{}
	x, xerr := newStandInSessionWith(t, caseName, &libbench.ServedReader{Query: "unused", Limit: 10}, at, e)
	require.NoError(t, xerr)
	require.Equal(t, built, e.Calls.Load(),
		"the stand-in session builder sent %d embedding request(s) beyond the %d its corpus build needs; "+
			"the readiness wait must send none", e.Calls.Load()-built, built)

	// FIXTURE: a hybrid search is one embedding request, so the equality above is a
	// measurement and not a coincidence of two zeros. Asked of the store the builder
	// returned, after the builder, so it is charged to nothing above.
	_, serr := x.s.SearchFilesHybrid(ctx, standInNS, standInProject, "readiness probe", "content", 5, "", "")
	require.NoError(t, serr)
	require.Equal(t, built+1, e.Calls.Load(),
		"FIXTURE: one hybrid search must cost exactly one embedding request; it cost %d", e.Calls.Load()-built)
}

// TestLibrarianStandIn_ARefusedDocumentIsObservable is open.md item AY's proof: the
// builder's readiness wait returns its shortfall as an error a caller can see, rather
// than failing t itself. A CountingEmbedder refuses one smoke document ("fuigo",
// present only in smokeNeedlePath) and newStandInSessionWith must come back with a
// non-nil error naming the shortfall — deterministically, not by a break-and-restore
// against the whole suite.
func TestLibrarianStandIn_ARefusedDocumentIsObservable(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLibrarianStandIn_ARefusedDocumentIsObservable")()
	at := time.Now().Truncate(time.Second)
	e := &libbench.CountingEmbedder{Refuse: "fuigo"}

	x, err := newStandInSessionWith(t, "smoke", &libbench.ServedReader{Query: "unused", Limit: 10}, at, e)
	require.Error(t, err, "a refused document must be observable as an error, not silently absorbed")
	require.Nil(t, x, "a session must not be handed back over a short index")
	require.Contains(t, err.Error(), "short", "the error should name the shortfall")
}

// TestLibrarianStandIn_TheBuilderWaitsOnTheStoreAndSearchesNothing is the syntax tree.
// The builder's body calls WaitVectorReady and calls nothing named Search*. It reads
// the tree and not the text, so the comment above the call — which names both — cannot
// satisfy it, and a call moved into a comment fails it.
func TestLibrarianStandIn_TheBuilderWaitsOnTheStoreAndSearchesNothing(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLibrarianStandIn_TheBuilderWaitsOnTheStoreAndSearchesNothing")()
	src, err := os.ReadFile(standInBuilderFile)
	require.NoError(t, err)
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, standInBuilderFile, src, 0)
	require.NoError(t, err)

	var body *ast.BlockStmt
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Name.Name == standInBuilder {
			body = fd.Body
		}
	}
	require.NotNil(t, body, "%s declares no function %s; the pin is reading the wrong file or the builder was renamed", standInBuilderFile, standInBuilder)

	waits, searches := 0, []string{}
	ast.Inspect(body, func(n ast.Node) bool {
		ce, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := ce.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		switch {
		case sel.Sel.Name == "WaitVectorReady":
			waits++
		case strings.HasPrefix(sel.Sel.Name, "Search"):
			searches = append(searches, fset.Position(ce.Pos()).String()+" "+sel.Sel.Name)
		}
		return true
	})
	require.Equalf(t, 1, waits,
		"%s calls WaitVectorReady %d time(s); the readiness wait is exactly one call to the store's own flag", standInBuilder, waits)
	require.Emptyf(t, searches,
		"%s runs a search: %v — a search in the builder is the readiness poll coming back, and that door embeds the query", standInBuilder, searches)
	t.Logf("%s: one WaitVectorReady, no Search* call", standInBuilder)
}

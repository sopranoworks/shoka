package storage

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/internal/storage/index"
	"github.com/sopranoworks/shoka/pkg/recency"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// The BM25 statistics are maintained at write time and read by a search. These are the
// assertions that make that safe to rely on: the stored numbers ARE the walked numbers,
// a write keeps them true in the one direction an append-only update would get wrong,
// delete and move keep them true, and the walk is reachable only as a fallback.

// lexIndexFixture is a project written through the normal write path — which is the
// point: the statistics must be there because Write put them there, with no sweep, no
// WAL drain and no rebuild in between.
func lexIndexFixture(t *testing.T, docs map[string]string) *FSGitStorage {
	t.Helper()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	for path, body := range docs {
		_, err := s.Write(context.Background(), "sess", "ns", "proj", path, body, nil)
		require.NoError(t, err)
	}
	// Drained, because the ordering key in the postings is written twice — once at the
	// write API from the record as it stands, and again at commit-land from the record
	// the commit produced. A fixture that read between the two would be reading a
	// provisional key.
	require.True(t, s.WaitForWAL(WALDrainCeiling), "WAL drain")
	return s
}

// storedStats opens the term source a query would score against, and fails if the index
// cannot answer — so a test that means to exercise the stored path cannot silently
// measure the fallback walk instead.
func storedStats(t *testing.T, s *FSGitStorage, qterms []string) termSource {
	t.Helper()
	ix := s.indexForRead("ns", "proj")
	require.NotNil(t, ix, "no index handle: this test would be measuring the fallback walk")
	src, err := indexedTermSource(ix, qterms)
	require.NoError(t, err)
	require.NotNil(t, src, "the index holds no statistics: this test would be measuring the fallback walk")
	return src
}

// docCount and holdsTerm are what a test asks a term source, now that the source is an
// interface and not a struct a test can reach into.
func docCount(src termSource) int { n, _ := src.corpus(); return n }

func holdsTerm(src termSource, term, path string) bool {
	p, ok := src.postings([]string{term}, "", path)[term]
	return ok && p.count > 0
}

// streamOf drains a term source's retrieval, which is what a ranking is now: the query's
// terms most informative first, each term's documents newest first.
func streamOf(src termSource, qterms []string) []lexicalHit {
	var out []lexicalHit
	for h := range termStream(src, qterms, recency.Range{}) {
		out = append(out, h)
	}
	return out
}

// TestStoredStatisticsScoreIdenticallyToTheWalk is §3's requirement asserted the way it
// asks: the two are COMPUTED and COMPARED, not two rankings observed to agree.
//
// Agreeing rankings would be a much weaker statement. BM25 scores collapse to an order,
// and an order survives a systematic error in idf or in avgdl that moves every score by
// the same factor — which is exactly the kind of error maintaining a corpus-wide
// statistic incrementally can introduce. So the assertion is on the float, per document,
// with no tolerance: the arithmetic is the same code over the same integers, and if it is
// ever not bit-identical, something has changed that this test exists to catch.
//
// The corpus deliberately includes a document containing no query term (which must score
// zero on both sides, not merely be absent from both), repeated terms, terms carried only
// by a filename, and a run of non-delimiting script — the case where dl and the term
// count are different quantities.
func TestStoredStatisticsScoreIdenticallyToTheWalk(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestStoredStatisticsScoreIdenticallyToTheWalk")()
	s := lexIndexFixture(t, map[string]string{
		"beacon-notes.md":    "the keeper trims the lamp; the lamp is trimmed at dusk and the lamp again at dawn",
		"harbour.md":         "the harbour was rebuilt last spring, and the harbour wall with it",
		"unrelated.md":       "a recipe for bread, with flour and salt and time",
		"nonspacing.md":      "Rohrpostの実装は灯台の記録に従う",
		"deep/nested/log.md": "the beacon and the harbour appear together here, beacon first",
	})

	projectPath, err := s.getProjectPath("ns", "proj")
	require.NoError(t, err)
	// The SAME record the postings were keyed from — the walk reproduces the postings'
	// order rather than holding a second opinion about it, and it can only do that by
	// asking the same module the same question.
	walked, err := buildLexicalStats(projectPath, func(rel string) recency.Order {
		return s.orderOf("ns", "proj", rel)
	})
	require.NoError(t, err)

	for _, query := range []string{
		"beacon harbour",
		"lamp",
		"nested log beacon",
		"灯台",
		"beacon harbour recipe flour",
	} {
		t.Run(query, func(t *testing.T) {
			qterms := lexicalTokens(query)
			stored := storedStats(t, s, qterms)

			wn, wavg := walked.corpus()
			sn, savg := stored.corpus()
			require.Equal(t, wn, sn, "document count")
			require.Equal(t, wavg, savg,
				"average document length: total/n over the same integers, so exactly equal")

			for _, term := range qterms {
				require.Equal(t, walked.df(term), stored.df(term), "df of %q", term)
				require.Equal(t, idfOf(walked, term), idfOf(stored, term), "idf of %q", term)
			}

			// Every document the walk knows about, including the ones that score
			// zero — a stored statistic that simply LOST a document would otherwise
			// pass by being absent from both sides of a ranking comparison.
			require.NotEmpty(t, walked.tf)
			for path := range walked.tf {
				require.Equal(t, scoreOf(walked, qterms, path), scoreOf(stored, qterms, path),
					"BM25 of %q for %q", query, path)
			}

			require.Equal(t, coverageOf(walked, qterms), coverageOf(stored, qterms))
			require.Equal(t, rankedTermsOf(walked, qterms), rankedTermsOf(stored, qterms))
			// And therefore the retrieval, document for document, in order, scores
			// and all — the walked source reproduces the postings' own order rather
			// than a second opinion about it.
			require.Equal(t, streamOf(walked, qterms), streamOf(stored, qterms),
				"the two sources must stream the same documents in the same order")
		})
	}
}

// TestARewriteDropsTheTermsThatLeftTheDocument is the case §7 names: the one an
// append-only update gets wrong and no ranking test would catch.
//
// A term removed from a document must stop being findable AND must stop counting toward
// its own document frequency. The second half is the corpus-wide one: a df left inflated
// by one lowers that term's idf for every OTHER document in the project, so a single
// file's stale write silently rescales scores it has nothing to do with.
func TestARewriteDropsTheTermsThatLeftTheDocument(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestARewriteDropsTheTermsThatLeftTheDocument")()
	s := lexIndexFixture(t, map[string]string{
		"notes.md": "the lighthouse keeper trims the lamp at dusk",
		"other.md": "the keeper of the tide tables writes at dawn",
	})

	before := storedStats(t, s, lexicalTokens("lighthouse keeper"))
	require.Equal(t, 1, before.df("lighthouse"))
	require.Equal(t, 2, before.df("keeper"))
	require.Equal(t, 2, docCount(before))

	_, err := s.Write(context.Background(), "sess", "ns", "proj", "notes.md",
		"the keeper trims the lamp at dusk", nil)
	require.NoError(t, err)

	after := storedStats(t, s, lexicalTokens("lighthouse keeper"))
	require.Equal(t, 0, after.df("lighthouse"),
		"the term left the only document that had it; its df must be 0, not 1")
	require.Equal(t, 2, after.df("keeper"), "a term that stayed is unaffected")
	require.Equal(t, 2, docCount(after), "a rewrite is not a new document")
	require.False(t, holdsTerm(after, "lighthouse", "notes.md"),
		"the rewritten document must no longer appear in the departed term's postings")
	require.True(t, holdsTerm(after, "keeper", "notes.md"),
		"and must still appear in the postings of the terms it kept")

	// And the search agrees, which is the part a caller sees.
	q, _ := askProject(t, s, "ns", "proj", "lighthouse", 0)
	ranked, derr := q.ToClex()
	require.NoError(t, derr)
	require.Zero(t, ranked.Len(), "nothing in the project contains the term any more")
	// The coverage is the term retrieval's, carried by the set it fed, and it
	// survives a set that holds nothing — which is the case that needs it.
	require.Equal(t, []string{"lighthouse"}, ranked.MakeResult().Terms.Absent)

	// The document's stored length followed its content down.
	ix := s.indexForRead("ns", "proj")
	require.NotNil(t, ix)
	dl, had, lerr := ix.LexDocLength("notes.md")
	require.NoError(t, lerr)
	require.True(t, had)
	require.Equal(t, lexicalLength("notes.md")+lexicalLength("the keeper trims the lamp at dusk"), dl)
}

// TestDeleteRemovesADocumentFromTheStatistics covers the delete path: the document, its
// postings, and its contribution to n and to the total length all go.
func TestDeleteRemovesADocumentFromTheStatistics(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDeleteRemovesADocumentFromTheStatistics")()
	s := lexIndexFixture(t, map[string]string{
		"notes.md": "the lighthouse keeper trims the lamp at dusk",
		"other.md": "the keeper of the tide tables writes at dawn",
	})
	require.NoError(t, s.DeleteFile("ns", "proj", "notes.md"))

	after := storedStats(t, s, lexicalTokens("lighthouse keeper"))
	require.Equal(t, 1, docCount(after))
	require.Equal(t, 0, after.df("lighthouse"), "the only document holding it is gone")
	require.Equal(t, 1, after.df("keeper"))
	require.False(t, holdsTerm(after, "keeper", "notes.md"), "the deleted document is gone from every term")

	ix := s.indexForRead("ns", "proj")
	require.NotNil(t, ix)
	_, had, err := ix.LexDocLength("notes.md")
	require.NoError(t, err)
	require.False(t, had, "the deleted document keeps no length behind to inflate avgdl")

	// avgdl is now the surviving document's own length, which is the check that the
	// total followed the count.
	other := lexicalLength("other.md") + lexicalLength("the keeper of the tide tables writes at dawn")
	_, avgdl := after.corpus()
	require.Equal(t, float64(other), avgdl)
}

// TestMoveRedirectsTheStatisticsIncludingTheFilenamesTerms covers the move path, using the
// half a rename actually changes.
//
// A move is a pure rename of bytes, so the BODY's terms are unchanged — which makes the
// filename the interesting part: the path is tokenised into the document (lexicalDoc), so
// the source name's terms must leave the corpus and the destination name's must enter it.
// Copying the source's record to the destination would pass every body-term assertion and
// fail this one.
func TestMoveRedirectsTheStatisticsIncludingTheFilenamesTerms(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMoveRedirectsTheStatisticsIncludingTheFilenamesTerms")()
	body := "the keeper trims the lamp at dusk"
	s := lexIndexFixture(t, map[string]string{"lighthouse-notes.md": body})

	_, _, err := s.Move(context.Background(), "sess", "ns", "proj",
		"lighthouse-notes.md", "harbour-notes.md", nil)
	require.NoError(t, err)

	after := storedStats(t, s, lexicalTokens("lighthouse harbour keeper"))
	require.Equal(t, 1, docCount(after), "a move is one document before and one after")
	require.Equal(t, 0, after.df("lighthouse"), "the source name's term left the corpus with the source path")
	require.Equal(t, 1, after.df("harbour"), "the destination name's term entered it")
	require.Equal(t, 1, after.df("keeper"), "the body is unchanged and is counted once, not twice")
	require.False(t, holdsTerm(after, "keeper", "lighthouse-notes.md"), "the source path is gone")
	require.True(t, holdsTerm(after, "keeper", "harbour-notes.md"), "the destination path is there")
}

// TestSearchFallsBackToTheWalkWhenThereAreNoStatistics is §4's ladder asserted at its
// bottom rung: with the index gone, the search is slow and CORRECT, not fast and empty.
//
// This is the state an index built at schema version 1 is in after the bump, and the
// state a project is in between a corrupt store being discarded and the repair sweep
// rebuilding it.
func TestSearchFallsBackToTheWalkWhenThereAreNoStatistics(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSearchFallsBackToTheWalkWhenThereAreNoStatistics")()
	s := lexIndexFixture(t, map[string]string{
		"notes.md": "the lighthouse keeper trims the lamp at dusk",
		"other.md": "the keeper of the tide tables writes at dawn",
	})
	s.removeIndexFile("ns", "proj")

	require.Nil(t, s.indexForRead("ns", "proj"), "the fixture must really have no index")

	q, _ := askProject(t, s, "ns", "proj", "lighthouse", 0)
	ranked, derr := q.ToClex()
	require.NoError(t, derr)
	require.Equal(t, 1, ranked.Len(), "the walk still finds it")
	require.Equal(t, []string{"notes.md"}, ranked.Keys())
	for cd := range ranked.All() {
		require.Greater(t, cd.Evaluation(), 0.0, "%s", cd.Key())
	}
	require.Equal(t, []string{"lighthouse"}, ranked.MakeResult().Terms.Present)
}

// TestTheSweepRebuildsStatisticsThatAreMissingAtHEAD is the upgrade path, asserted.
//
// An index written before this change holds file records and no statistics, and its
// marker equals HEAD — so the sweep's cheap marker check would call it current and never
// rebuild, and every search in that project would take the fallback walk forever. "A
// fallback that runs often is the walk with extra steps", so the sweep asks the second
// question too.
//
// This is also what let CurrentSchemaVersion stay at "1": a bump would have discarded
// every project's bigram and outbound-link records to re-derive data that was never
// wrong.
func TestTheSweepRebuildsStatisticsThatAreMissingAtHEAD(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheSweepRebuildsStatisticsThatAreMissingAtHEAD")()
	s := lexIndexFixture(t, map[string]string{
		"notes.md": "the lighthouse keeper trims the lamp at dusk",
	})
	require.True(t, s.WaitForWAL(WALDrainCeiling))

	ix := s.indexForRead("ns", "proj")
	require.NotNil(t, ix)
	head, ok := s.headCommit("ns", "proj")
	require.True(t, ok)

	// Put the index into exactly the pre-change state: records, a current marker, no
	// statistics.
	records := map[string]index.IndexRecord{"notes.md": {Etag: "x", Bigrams: index.Bigrams("the lighthouse")}}
	require.NoError(t, ix.ReplaceAll(records, nil, head))
	require.True(t, lexStatisticsMissing(ix), "the fixture must really be in the state under test")
	require.True(t, s.IndexHealthy("ns", "proj"),
		"and the marker must really be current, or the marker check alone would have caught it")

	s.reconcileIndex("ns", "proj")

	require.False(t, lexStatisticsMissing(ix), "the sweep rebuilt what was missing")
	after := storedStats(t, s, lexicalTokens("lighthouse"))
	require.Equal(t, 1, docCount(after))
	require.Equal(t, 1, after.df("lighthouse"))
}

// TestASearchWalksNoFilesForItsTermStatistics is the structural half of "a search reads
// what it needs and walks nothing".
//
// buildLexicalStats opens every file in the project. It still exists, because the
// fallback and the repair sweep need it — but it must be reachable from exactly one
// place, the fallback, and the moment a second caller appears the walk is back on the
// search path without anything looking wrong in review. That is the kind of regression a
// benchmark reports as a mysterious slowdown three commits later; this reports it by
// name.
func TestASearchWalksNoFilesForItsTermStatistics(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestASearchWalksNoFilesForItsTermStatistics")()
	const (
		theWalk    = "buildLexicalStats"
		soleCaller = "termSourceFor"
	)
	fset := token.NewFileSet()
	entries, err := os.ReadDir(".")
	require.NoError(t, err)

	var callers []string
	scanned := 0
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, perr := parser.ParseFile(fset, name, nil, 0)
		require.NoError(t, perr, name)
		scanned++

		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil || fn.Name.Name == theWalk {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				id, ok := n.(*ast.Ident)
				if !ok || id.Name != theWalk {
					return true
				}
				if fn.Name.Name != soleCaller {
					callers = append(callers, fmt.Sprintf("%s in %s", fset.Position(id.Pos()), fn.Name.Name))
				}
				return true
			})
		}
	}
	require.GreaterOrEqual(t, scanned, 40,
		"the scan found %d source files under internal/storage; the walker is broken", scanned)
	require.Empty(t, callers,
		"%s reads every file in the project; only %s may call it, and only when there are no statistics to read",
		theWalk, soleCaller)
}

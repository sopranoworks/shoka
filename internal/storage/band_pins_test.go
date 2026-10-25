package storage

// The band is the caller's, and it is the only cosine cut the product makes
// (2026-09-04, open.md H). Through the door — SearchFilesForAnswer, the call the
// ask_the_librarian search makes — a search at loose returns candidates a search at strong
// does not, normal sits between, and a question nobody set a band on is a question at
// normal.
//
// # It used to read the other door, and what it asserted is unchanged (open.md BB)
//
// Until 2026-09-04 these two pins ran through SearchFilesHybrid, because that was where
// the band was: `search_files` took the word on the wire. It does not any more — a caller
// that is handed rows, each with its score and its provenance, needs nothing from the
// product to help it ignore one, and the tool that hands its caller passages without their scores or provenance is
// `ask_the_librarian`. So the band moved to the door that tool speaks through and
// these moved with it. The claims are the same three; the door is the other one.
//
// The third pin below is the one BB adds: `search_files`' own door still asks at normal,
// so the parameter leaving changed no answer.
//
// The refusal of a fourth value is NOT here any more, and that is structural rather than
// a gap: this door takes a parsed search.Band, so there is no word left for it to refuse.
// Where the word is taken is the MCP door, and where the refusal is pinned is
// tests/librarian_band_mcp_test.go (TestMCP_AskTheLibrarian_BandOnTheWire).

import (
	"context"
	"sort"
	"testing"

	"github.com/sopranoworks/shoka/pkg/document"
	"github.com/sopranoworks/shoka/pkg/search"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
	"github.com/stretchr/testify/require"
)

// bandFixture is four documents at four cosines to the query "beacon" → [1,0,0,0]:
// 1.0, 0.6, 0.3 and 0.0 — one above every band's floor, one that only strong declines,
// one that only loose admits, and one at the bottom of the scale. None contains the
// query as a substring and none shares a term with it, so every row is the meaning
// half's and the band is the only thing deciding it.
func bandFixture(t *testing.T) *FSGitStorage {
	t.Helper()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	docs := []struct {
		path, content string
		vec           []float64
	}{
		{"on.md", "the very topic, restated in its own words", []float64{1, 0, 0, 0}},
		{"near.md", "a neighbouring matter, related but not the same", []float64{0.6, 0.8, 0, 0}},
		{"far.md", "a distant subject with a passing connection", []float64{0.3, 0.9539392, 0, 0}},
		{"off.md", "nothing whatsoever about anything nearby", []float64{0, 0, 0, 1}},
	}
	for _, d := range docs {
		_, err := s.Write(context.Background(), "sess", "ns", "proj", d.path, d.content, nil)
		require.NoError(t, err)
	}
	emb := &scriptedEmbedder{dims: 4, vec: map[string][]float64{"beacon": {1, 0, 0, 0}}}
	s.SetVectorConfig(&VectorIndexConfig{Embedder: emb, Model: "test-model", Dimensions: 4})
	st, err := s.vectorFor("ns", "proj")
	require.NoError(t, err)
	qv, err := vector.New([]float64{1, 0, 0, 0})
	require.NoError(t, err)
	for _, d := range docs {
		require.NoError(t, st.PutFileChunks(d.path, []byte(d.path),
			[]document.Chunk{mustStoredChunk(t, d.path, 0, document.Span{
				StartLine: 0, EndLine: 1, StartByte: 0, EndByte: len(d.content),
			}, d.vec)}))
		// FIXTURE: the cosine each document carries against the query, quoted before
		// any band is asked.
		dv, verr := vector.New(d.vec)
		require.NoError(t, verr)
		cos, cerr := vector.Cosine(qv, dv)
		require.NoError(t, cerr)
		t.Logf("FIXTURE %s cosine to the query: %.4f", d.path, cos)
	}
	s.concludeVectorPass("ns", "proj", 0, 0)
	require.True(t, s.WaitForWAL(WALDrainCeiling), "WAL drain")
	markComplete(t, s)
	return s
}

func bandRows(t *testing.T, s *FSGitStorage, band search.Band) []string {
	t.Helper()
	res, err := s.SearchFilesForAnswer(context.Background(), "ns", "proj", "beacon", "content", 10, "", "", band, 0, nil)
	require.NoError(t, err)
	require.False(t, res.Degraded, "the fixture must exercise the meaning half, not a degrade")
	paths := make([]string, 0, len(res.Matches))
	for _, m := range res.Matches {
		require.Equalf(t, "semantic", m.Match, "%s: every row here is the meaning half's, so the band is the only thing deciding it", m.Path)
		paths = append(paths, m.Path)
	}
	sort.Strings(paths)
	return paths
}

// TestABandIsTheCallersAndLooseAdmitsWhatStrongDoesNot: strong ⊂ normal ⊂ loose, strictly
// at each step on this fixture, through the door.
func TestABandIsTheCallersAndLooseAdmitsWhatStrongDoesNot(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestABandIsTheCallersAndLooseAdmitsWhatStrongDoesNot")()
	s := bandFixture(t)
	strong := bandRows(t, s, search.BandStrong)
	normal := bandRows(t, s, search.BandNormal)
	loose := bandRows(t, s, search.BandLoose)
	t.Logf("strong=%v normal=%v loose=%v", strong, normal, loose)

	require.Subset(t, normal, strong, "a document strong admits, normal admits")
	require.Subset(t, loose, normal, "a document normal admits, loose admits")
	require.Greater(t, len(normal), len(strong), "a search at normal returns a candidate a search at strong does not")
	require.Greater(t, len(loose), len(normal), "a search at loose returns a candidate a search at normal does not")
	require.Equal(t, []string{"far.md", "near.md", "off.md", "on.md"}, loose,
		"loose is as loose as it can be: every document the index holds is a candidate, and the seats bound it")
}

// TestARequestThatNamesNoBandIsARequestAtNormal: the ZERO search.Band and BandNormal are
// one question, row for row. That is what makes the default a property of the type rather
// than of whichever caller remembered to fill the field in.
func TestARequestThatNamesNoBandIsARequestAtNormal(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestARequestThatNamesNoBandIsARequestAtNormal")()
	s := bandFixture(t)
	require.Equal(t, bandRows(t, s, search.BandNormal), bandRows(t, s, search.Band("")),
		"a question that names no band is a question at normal")
}

// TestSearchFilesHybridAsksAtLoose is open.md item BC's pin, replacing BB's own
// TestSearchFilesHybridStillAsksAtNormal: `search_files`' caller sees every row it gets
// and can judge it, so BB's own argument for keeping a floor OFF this tool's parameter
// is now applied to the band this tool asks at too. The door takes no band parameter, so
// what it returns must be exactly what the band it asks at returns — and if somebody
// changes what it asks at, this goes red naming the two sets.
func TestSearchFilesHybridAsksAtLoose(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSearchFilesHybridAsksAtLoose")()
	s := bandFixture(t)
	res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", "beacon", "content", 10, "", "")
	require.NoError(t, err)
	require.False(t, res.Degraded, "the fixture must exercise the meaning half, not a degrade")
	got := make([]string, 0, len(res.Matches))
	for _, m := range res.Matches {
		got = append(got, m.Path)
	}
	sort.Strings(got)
	t.Logf("search_files door=%v", got)
	require.Equal(t, bandRows(t, s, search.BandLoose), got,
		"search_files' door asks at loose — every document the index holds is a candidate, and limit/the seats are this caller's own cut")
	require.NotEqual(t, bandRows(t, s, search.BandNormal), got,
		"this pin exists to catch a return to normal, so the fixture must actually distinguish the two bands")
}

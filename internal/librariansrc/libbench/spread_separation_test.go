package libbench

import (
	"context"
	"hash/fnv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// The corpus-scale resemblance pin: at R, in the ordinary suite, on the
// generator's corpora — a redundant shape and a diverse one, the same question
// shape, and the figure separates them. The semantics pins live beside the
// answer (internal/storage/search/spread_test.go) and the wire pin beside the
// MCP session (tests/search_files_mcp_test.go).

// spreadTFEmbedder embeds a text as its term frequencies, feature-hashed into a
// fixed number of buckets. Deterministic, offline, and cosine tracks token
// overlap — which is what near-duplication IS in a generated corpus, and what a
// content-hash embedder cannot represent (two texts differing by one word hash
// to unrelated vectors). It is a stand-in for measuring the PATH, not a model.
type spreadTFEmbedder struct{ dims int }

func (e spreadTFEmbedder) Embed(_ context.Context, text string) (*vector.EvaluationVector, error) {
	v := make([]float64, e.dims)
	any := false
	for _, w := range strings.Fields(strings.ToLower(text)) {
		w = strings.Trim(w, ".,;:!?#*-—()[]`'\"")
		if len(w) < 3 {
			continue
		}
		h := fnv.New32a()
		h.Write([]byte(w))
		v[h.Sum32()%uint32(e.dims)]++
		any = true
	}
	if !any {
		v[0] = 1 // the constructor refuses an all-zero vector; an empty text is "at the origin bucket"
	}
	return vector.New(v)
}

// spreadPinCorpus generates one corpus for this pin at a stated seed, indexes it
// with the offline embedder, and returns its PLANTED questions as the queries.
//
// Until 2026-08-24 the redundant corpus duplicated FILLER (NearDupFraction) and
// the queries were title-derived, because filler is material no planted question
// retrieves — redundancy the questions could not see, which is exactly what the
// "redundancy that reaches the answer" directive found wrong with that shape.
// The corpus now restates the ANSWERING documents (AnswerDupLevels), so each
// question's own retrieval surfaces the redundancy and the pin asks the
// questions the corpus was built for, with no query contrivance.
func spreadPinCorpus(t *testing.T, seed uint64, answerDups int) (*indexedCorpus, []string) {
	t.Helper()
	spec := DefaultSpec()
	spec.Seed = seed
	spec.Documents = 200
	spec.Questions = 8
	spec.NotFoundFraction = 0
	spec.SupersededFraction = 0
	// The diverse corpus must be diverse IN THE PIN'S OWN EMBEDDING SPACE. Under
	// the tf stand-in, two overlap-1.0 documents (every content word from the one
	// shared pool) and two near-misses of one topic are near-restatements whatever
	// their meaning — so those axes are held low and level zero, identically on
	// BOTH corpora, and the only difference between the two remains the
	// answer-restatement axis.
	spec.OverlapLevels = []float64{0, 0.25}
	spec.NearMissLevels = []int{0}
	if answerDups > 0 {
		spec.AnswerDupLevels = []int{answerDups}
		spec.AnswerDupSimilarity = 0.9
	}
	corpus, err := Generate(spec)
	require.NoError(t, err)

	var queries []string
	for _, q := range corpus.Questions {
		if q.Answerable {
			queries = append(queries, q.Text)
		}
	}
	require.NotEmpty(t, queries, "the pin needs the corpus's own questions")

	cfg := Config{Vector: true, EmbedModel: "pin-tf-256"}
	ic, err := buildIndexedCorpus(context.Background(), cfg, corpus,
		nil, llm.Embedder(spreadTFEmbedder{dims: 256}), 5*time.Minute, nil)
	require.NoError(t, err)
	t.Cleanup(ic.Close)
	return ic, queries
}

// TestSpread_SeparatesARedundantAnswerFromADiverseOne: the same question shape
// over two corpora that differ only in their redundancy axis, and the carried
// values separate them — rows of the redundant corpus's answers point backward
// at their cluster with high cosines, rows of the diverse corpus's answers
// carry only its background. This is the pin the "stop carrying the figure"
// break turns red, on both corpora at once.
func TestSpread_SeparatesARedundantAnswerFromADiverseOne(t *testing.T) {
	ctx := context.Background()

	count := func(seed uint64, answerDups int) (high, rowsWithValue, rows int) {
		ic, queries := spreadPinCorpus(t, seed, answerDups)
		for _, query := range queries {
			res, err := ic.store.SearchFilesHybrid(ctx, genRunNS, genRunProject, query, "content", 10, "", "")
			require.NoError(t, err)
			seen := map[string]int{}
			for i, m := range res.Matches {
				rows++
				if m.Resembles != nil {
					rowsWithValue++
					// The invariant the wire pin re-asserts: the pointer names
					// an EARLIER row of this same answer, never anything wider.
					at, ok := seen[m.Resembles.Path]
					require.True(t, ok && at < i,
						"row %d of %q points at %q, which is not an earlier row",
						i, query, m.Resembles.Path)
					if m.Resembles.Similarity >= 0.9 {
						high++
					}
				}
				seen[m.Path] = i
			}
		}
		return high, rowsWithValue, rows
	}

	redHigh, redVals, redRows := count(0x59D0003, 9)
	divHigh, divVals, divRows := count(0x59D0004, 0)
	t.Logf("redundant: %d/%d rows resemble an earlier row at >=0.9 (%d carry a value); diverse: %d/%d (%d carry a value)",
		redHigh, redRows, redVals, divHigh, divRows, divVals)

	require.Greater(t, redVals, 0, "the figure is carried at all — rows after the first are measured")
	require.Greater(t, divVals, 0, "on the diverse corpus too: carrying is not conditional on redundancy")
	require.Greater(t, redHigh, 4*(divHigh+1),
		"a redundant corpus's answers read as restatements and a diverse one's do not: "+
			"redundant %d rows >=0.9 vs diverse %d", redHigh, divHigh)
}

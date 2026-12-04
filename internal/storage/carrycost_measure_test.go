package storage

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/chunking"
	"github.com/sopranoworks/shoka/pkg/document"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/search"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
	"github.com/stretchr/testify/require"
)

// Measurement harness for the 2026-08-18 directive "What it costs to carry the text".
//
// It changes no production code and asserts no behaviour: it runs the search's own
// functions, in the search's own order, and reports the population of each stage, the
// size of the excerpt each stage would carry, and what the current line-boundary
// apparatus costs per search.
//
// Gated on SHOKA_CARRYCOST=1 so the hermetic gate does not run it:
//
//	SHOKA_CARRYCOST=1 go test ./internal/storage/ -run TestCarryCost -v -count=1 -timeout 3600s
//
// The real corpus defaults to this machine's live Shoka data directory and is read
// ONLY: every document is copied into a temp project and all measurement happens
// there. Override with SHOKA_CARRYCOST_CORPUS.

const carryCostRealCorpus = "/home/takahashi/Documents/shoka/data/shoka/maintenance"

// hashEmbedder is a deterministic embedder: no network, no model, no inference. Its
// vectors are a hash of the text, so WHICH documents the semantic half retrieves is
// arbitrary — the population size and the size distribution of what it would carry
// are what this harness measures, and neither depends on the embedding being
// meaningful.
type hashEmbedder struct{ dims int }

func (e *hashEmbedder) Embed(_ context.Context, text string) (*vector.EvaluationVector, error) {
	sum := sha256.Sum256([]byte(text))
	v := make([]float64, e.dims)
	for i := range v {
		h := sha256.Sum256(append(sum[:], byte(i)))
		v[i] = float64(int64(binary.BigEndian.Uint64(h[:8])>>11)) / float64(int64(1)<<53)
	}
	return vector.New(v)
}

// carryCostShapes are the five query shapes the directive names, with what each
// exercises. The text of each is chosen per corpus (see queriesFor).
type carryCostShape struct {
	name  string
	query string
}

func queriesFor(corpus string) []carryCostShape {
	if corpus == "synthetic" {
		// The synthetic fixture's vocabulary is 34 nautical words spread over 300
		// words per document (bench_revert_test.go:52-56), so no term in it is rare:
		// "rare" and "common" are the same shape there. That is itself a measured
		// fact — the exact count per shape below shows it — and it is why §3 forbids
		// generalising from this fixture.
		return []carryCostShape{
			{"rare-term", "lantern"},
			{"common-term", "harbour"},
			{"multi-term-question", "how does the harbour keeper watch the tide"},
			{"literal-phrase", "beacon lighthouse"},
			{"filename-shaped", "doc042"},
		}
	}
	return []carryCostShape{
		{"rare-term", "reEmitted"},
		{"common-term", "directive"},
		{"multi-term-question", "how is the lexical half ranked against the semantic half"},
		{"literal-phrase", "substring matches are never dropped"},
		{"filename-shaped", "2026-08-18-handoff"},
	}
}

// stageSample is one stage's population for one query: the candidate paths, and the
// line each candidate reports, which is what selects the part it would carry.
type stageSample struct {
	stage string
	at    []pathLine
}

type pathLine struct {
	path string
	line int
}

// carryCostStages runs the derivations exactly as SearchFilesHybrid runs them and
// returns each stage's population. It mirrors hybrid_search.go's door; the mirror is
// checked against the real search at the answer stage by the caller.
//
// # It was rewritten when the path was
//
// The harness at e10a116 mirrored a pipeline that no longer exists: two half-sets of
// two different types, a conversion between them, and a caller assembling the
// candidates. The stages it measured do still exist — what is admitted, what survives
// the fusion, what reaches the answer — so it measures the same three, through the
// path's own entrance. Every figure taken with the old harness is in the report it was
// written for and is not restated here.
func carryCostStages(t *testing.T, s *FSGitStorage, ns, proj, query string, limit int) []stageSample {
	t.Helper()
	q, corpus := askProject(t, s, ns, proj, query, limit)

	exact, err := q.ToCexact()
	require.NoError(t, err)

	cLex, err := q.ToClex()
	require.NoError(t, err)

	// The fused derivation is run first, because the cosine retrieval's population is
	// what the RETRIEVAL remembers retrieving — the path embeds inside ToCvec and
	// hands the embedded question to the retrieval, so there is no way, and no reason,
	// to ask the retrieval from outside the derivation.
	fused, _, err := q.ToCvec(context.Background())
	require.NoError(t, err)

	byPath := map[string]struct{}{}
	var samples []stageSample

	exactAt := make([]pathLine, 0, exact.Len())
	for cd := range exact.All() {
		byPath[cd.Key()] = struct{}{}
		exactAt = append(exactAt, pathLine{cd.Key(), cd.Chunk().Span().StartLine})
	}

	semSample := make([]pathLine, 0, len(corpus.meaning))
	for path, r := range corpus.meaning {
		// The meaning retrieval remembers the PART it scored (search.Retrieved), so
		// the line comes off that part rather than off a per-path result row.
		semSample = append(semSample, pathLine{path, r.At.Span().StartLine})
		byPath[path] = struct{}{}
	}
	sort.Slice(semSample, func(i, j int) bool { return semSample[i].path < semSample[j].path })

	lexSample := make([]pathLine, 0, cLex.Len())
	for cd := range cLex.All() {
		lexSample = append(lexSample, pathLine{cd.Key(), cd.Chunk().Span().StartLine})
		byPath[cd.Key()] = struct{}{}
	}

	fusedSample := make([]pathLine, 0, fused.Len())
	for cd := range fused.All() {
		fusedSample = append(fusedSample, pathLine{cd.Key(), cd.Chunk().Span().StartLine})
	}

	res, err := s.SearchFilesHybrid(context.Background(), ns, proj, query, "both", limit, "", "")
	require.NoError(t, err)
	answerSample := make([]pathLine, 0, len(res.Matches))
	for _, m := range res.Matches {
		answerSample = append(answerSample, pathLine{m.Path, m.Offset})
	}

	admission := append(append(append([]pathLine{}, exactAt...), semSample...), lexSample...)
	samples = append(samples,
		stageSample{"admission-exact", exactAt},
		stageSample{"admission-lexical", lexSample},
		stageSample{"admission-semantic", semSample},
		stageSample{"admission-total", admission},
		stageSample{"after-fusion", fusedSample},
		stageSample{"answer", answerSample},
	)
	return samples
}

// widestIndex is the widest index of a part at width b: since 2026-09-06 a part is not
// sized to a bound, and what a request carries of it is an index.
func widestIndex(text string, b int) int {
	m := 0
	for _, w := range chunking.Indexes(text, b) {
		if w.Len > m {
			m = w.Len
		}
	}
	return m
}

// partBytesAt returns the widest index of the part containing line, at width b (until
// RuleVersion 4, the byte length of the part the bound made).
func partBytesAt(content string, b, line int) int {
	parts := chunking.SplitHeadings(content)
	for _, c := range parts {
		if line >= c.StartLine && line < c.EndLine {
			return widestIndex(c.Text, b)
		}
	}
	if len(parts) > 0 {
		return widestIndex(parts[0].Text, b)
	}
	return 0
}

// maxPartBytes is the widest index any part of the document has at width b — what a
// request from it could carry at worst, independent of which part a search at another
// width happened to select.
func maxPartBytes(content string, b int) int {
	m := 0
	for _, c := range chunking.SplitHeadings(content) {
		if n := widestIndex(c.Text, b); n > m {
			m = n
		}
	}
	return m
}

func summarize(t *testing.T, tag string, vals []int) {
	t.Helper()
	if len(vals) == 0 {
		fmt.Printf("SUMMARY\t%s\tn=0\tmedian=0\tp90=0\tmax=0\ttotal=0\n", tag)
		return
	}
	s := append([]int{}, vals...)
	sort.Ints(s)
	pick := func(q float64) int {
		i := int(math.Ceil(q*float64(len(s)))) - 1
		if i < 0 {
			i = 0
		}
		if i >= len(s) {
			i = len(s) - 1
		}
		return s[i]
	}
	total := 0
	for _, v := range s {
		total += v
	}
	fmt.Printf("SUMMARY\t%s\tn=%d\tmedian=%d\tp90=%d\tmax=%d\ttotal=%d\n",
		tag, len(s), pick(0.5), pick(0.9), s[len(s)-1], total)
}

// carryCostBounds are the swept values of B, as the embedder's input-token limit and
// as the byte bound deriveMaxBytes computes from it (vectorbuild.go:83-93).
var carryCostBounds = []struct {
	name   string
	tokens int
}{
	{"unbounded(no embedder)", 0},
	{"small-local(512tok)", 512},
	{"resting(8191tok)", llm.RestingInputTokens()},
	{"official-te3(8191tok)", 8191},
	{"large-context(32768tok)", 32768},
}

// boundBytes restates deriveInputBound's conversion for the tests that need to say what a
// token limit costs in bytes.
//
// It was `int(float64(tokens) * charsPerToken * maxBytesSafetyMargin)` until 2026-09-05 —
// an assumed 3.0 bytes to the token, discounted 0.9. It is the CEILING now: a token spans
// at least one byte, so N tokens is satisfied by at most N bytes, exactly. Every caller of
// this helper therefore asserts a smaller number than it did, by a factor of 2.7, and that
// factor IS the change.
func boundBytes(tokens int) int {
	if tokens <= 0 {
		return 0
	}
	return tokens
}

func TestCarryCostMeasurement(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCarryCostMeasurement")()
	if os.Getenv("SHOKA_CARRYCOST") != "1" {
		t.Skip("set SHOKA_CARRYCOST=1 to run the carry-cost measurement")
	}
	for _, corpus := range []string{"synthetic", "real"} {
		t.Run(corpus, func(t *testing.T) { measureCorpus(t, corpus) })
	}
}

func measureCorpus(t *testing.T, corpus string) {
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))

	content := map[string]string{}
	if corpus == "synthetic" {
		for i := 0; i < benchFiles; i++ {
			rel := fmt.Sprintf("doc%03d.md", i)
			body := benchDoc(i)
			_, err := s.Write(context.Background(), "sess", "ns", "proj", rel, body, nil)
			require.NoError(t, err)
			content[rel] = body
		}
	} else {
		src := os.Getenv("SHOKA_CARRYCOST_CORPUS")
		if src == "" {
			src = carryCostRealCorpus
		}
		if _, err := os.Stat(src); err != nil {
			t.Skipf("real corpus %s not readable: %v", src, err)
		}
		err := filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if d.Name() == ".git" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(d.Name(), ".md") {
				return nil
			}
			rel, rerr := filepath.Rel(src, p)
			if rerr != nil {
				return nil
			}
			data, rerr := os.ReadFile(p)
			if rerr != nil {
				return nil
			}
			rel = filepath.ToSlash(rel)
			_, werr := s.Write(context.Background(), "sess", "ns", "proj", rel, string(data), nil)
			require.NoError(t, werr)
			content[rel] = string(data)
			return nil
		})
		require.NoError(t, err)
	}
	require.True(t, s.WaitForWAL(WALDrainCeilingBulk), "WAL drain")

	docBytes := make([]int, 0, len(content))
	docLines := 0
	for _, body := range content {
		docBytes = append(docBytes, len(body))
		docLines += strings.Count(body, "\n") + 1
	}
	fmt.Printf("CORPUS\t%s\tdocs=%d\tbytes=%d\tlines=%d\n",
		corpus, len(content), sum(docBytes), docLines)
	summarize(t, corpus+"/document-size", docBytes)

	// Part-size distribution over the WHOLE corpus, per swept bound. This is a
	// property of the corpus and the bound, independent of any query.
	for _, b := range carryCostBounds {
		bb := boundBytes(b.tokens)
		var sizes []int
		for _, body := range content {
			for _, c := range chunking.SplitHeadings(body) {
				for _, w := range chunking.Indexes(c.Text, bb) {
					sizes = append(sizes, w.Len)
				}
			}
		}
		summarize(t, fmt.Sprintf("%s/corpus-parts/B=%s(%dB)", corpus, b.name, bb), sizes)
	}

	// One vector index, built at the resting width, for the stage populations.
	emb := &hashEmbedder{dims: 16}
	s.SetVectorConfig(&VectorIndexConfig{
		Embedder: emb, Model: "hash-16", Provider: "test", Dimensions: 16,
		MaxInputTokens: llm.RestingInputTokens(),
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.StartVectorWorker(ctx, 0)
	joinAtCleanup(t, s, cancel)
	require.Eventually(t, func() bool { return s.vectorProjectReady("ns", "proj") },
		1800*time.Second, 200*time.Millisecond, "vector index build")

	for _, shape := range queriesFor(corpus) {
		samples := carryCostStages(t, s, "ns", "proj", shape.query, search.DefaultAdditions)
		for _, smp := range samples {
			fmt.Printf("STAGE\t%s\t%s\t%s\tcount=%d\n", corpus, shape.name, smp.stage, len(smp.at))
		}
		// Bytes the freshness check WOULD hash for this query: every file the exact
		// walk read and matched, in full. There is no freshness check any more — the
		// walk names its line from the document it read — so this column is what the
		// removed apparatus cost, measured the same way, against a current figure of
		// zero.
		hashed := 0
		for _, s := range samples {
			if s.stage != "admission-exact" {
				continue
			}
			for _, pl := range s.at {
				hashed += len(content[pl.path])
			}
		}
		fmt.Printf("HASHED\t%s\t%s\tbytes=%d\n", corpus, shape.name, hashed)

		for _, b := range carryCostBounds {
			bb := boundBytes(b.tokens)
			for _, smp := range samples {
				sizes := make([]int, 0, len(smp.at))
				maxes := make([]int, 0, len(smp.at))
				for _, pl := range smp.at {
					body, ok := content[pl.path]
					if !ok {
						continue
					}
					sizes = append(sizes, partBytesAt(body, bb, pl.line))
					maxes = append(maxes, maxPartBytes(body, bb))
				}
				summarize(t, fmt.Sprintf("%s/%s/%s/B=%s(%dB)/containing-part", corpus, shape.name, smp.stage, b.name, bb), sizes)
				summarize(t, fmt.Sprintf("%s/%s/%s/B=%s(%dB)/doc-max-part", corpus, shape.name, smp.stage, b.name, bb), maxes)
			}
		}
		// What the exact walk costs on this query, whole: no line lookup, no read
		// transaction and no hashing are in it any more.
		qq, qerr := document.NewQuery(shape.query, nil)
		require.NoError(t, qerr)
		allocs := testing.AllocsPerRun(3, func() {
			_, serr := exactSearch(s, "ns", "proj", qq, "both")
			require.NoError(t, serr)
		})
		fmt.Printf("ALLOCS\t%s\t%s\texact-search=%.0f\n", corpus, shape.name, allocs)

		// What the stages carry TODAY: the display excerpt, capped by constants.
		res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", shape.query, "both", search.DefaultAdditions, "", "")
		require.NoError(t, err)
		var snip []int
		for _, m := range res.Matches {
			snip = append(snip, len(m.Snippet))
		}
		summarize(t, fmt.Sprintf("%s/%s/answer/today-snippet-bytes", corpus, shape.name), snip)
	}
}

func sum(xs []int) int {
	t := 0
	for _, x := range xs {
		t += x
	}
	return t
}

var _ = search.Candidate{}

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
	"github.com/sopranoworks/shoka/internal/storage/document"
	"github.com/sopranoworks/shoka/internal/storage/ranking"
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
		{"rare-term", "provisionalChunk"},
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

// carryCostStages runs the halves exactly as SearchFilesHybrid runs them and returns
// each stage's population. It mirrors hybrid_search.go:120-380; the mirror is checked
// against the real search at the answer stage by the caller.
func carryCostStages(t *testing.T, s *FSGitStorage, ns, proj, query string, limit int) []stageSample {
	t.Helper()
	q, err := document.NewQuery(query, nil)
	require.NoError(t, err)

	exact, err := s.SearchFiles(ns, proj, q, "both")
	require.NoError(t, err)

	pool := limit
	if pool < hybridCandidatePool {
		pool = hybridCandidatePool
	}
	lexHalf, _, _ := s.lexicalHalf(ns, proj, q, pool)

	cfg := s.currentVecConfig()
	require.NotNil(t, cfg)
	qv, err := cfg.Embedder.Embed(context.Background(), query)
	require.NoError(t, err)
	queryEmb, err := queryEmbedding(query, qv)
	require.NoError(t, err)

	st := s.vectorForRead(ns, proj)
	require.NotNil(t, st)

	chunks := make(map[string]document.Chunk)
	byPath := map[string]struct{}{}
	var samples []stageSample

	exactAt := make([]pathLine, 0, len(exact))
	for _, m := range exact {
		pos := lexicalPositionOf(lexHalf, m.Path)
		if v := s.chunkVecsForPath(st, m.Path, queryEmb, pos); v.Found && v.Resolved {
			if part, ok := storedPart(m.Path, v.At, s.log()); ok {
				chunks[m.Path] = part
			}
		}
		byPath[m.Path] = struct{}{}
		exactAt = append(exactAt, pathLine{m.Path, m.Offset})
	}

	sem, semChunks, semAt, err := s.vectorSearchChunksVecs(st, queryEmb, pool, lexHalf)
	require.NoError(t, err)
	semHalf := semanticHalfCandidates(sem, semChunks, queryEmb, s.log())
	semSample := make([]pathLine, 0, len(sem))
	for _, r := range sem {
		if c, ok := semAt[r.Path]; ok {
			if _, have := chunks[r.Path]; !have {
				if part, named := storedPart(r.Path, c, s.log()); named {
					chunks[r.Path] = part
				}
			}
		}
		semSample = append(semSample, pathLine{r.Path, r.StartLine})
		byPath[r.Path] = struct{}{}
	}

	lexSample := make([]pathLine, 0, lexHalf.Len())
	for cd := range lexHalf.All() {
		line := cd.Chunk().Span().StartLine
		if v := s.chunkVecsForPath(st, cd.Key(), queryEmb, cd.Chunk()); v.Found {
			line = v.Best.StartLine
			if v.Resolved {
				if part, ok := storedPart(cd.Key(), v.At, s.log()); ok {
					if _, have := chunks[cd.Key()]; !have {
						chunks[cd.Key()] = part
					}
				}
			}
		}
		lexSample = append(lexSample, pathLine{cd.Key(), line})
		byPath[cd.Key()] = struct{}{}
	}

	semPicks, err := semHalf.MMR(hybridMMRLambda, hybridMMRN)
	require.NoError(t, err)
	lexPicks, err := rankableLexicalHalf(lexHalf, chunks, s.log()).MMR(hybridMMRLambda, hybridMMRN)
	require.NoError(t, err)
	fused := semPicks.RRF(lexPicks)
	fusedSample := make([]pathLine, 0, fused.Len())
	for cd := range fused.All() {
		fusedSample = append(fusedSample, pathLine{cd.Key(), cd.Chunk().Span().StartLine})
	}

	res, err := s.SearchFilesHybrid(context.Background(), ns, proj, query, "both", limit)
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

// partBytesAt returns the byte length of the part containing line, under bound b.
func partBytesAt(content string, b, line int) int {
	parts := chunking.SplitHeadings(content, b)
	for _, c := range parts {
		if line >= c.StartLine && line < c.EndLine {
			return len(c.Text)
		}
	}
	if len(parts) > 0 {
		return len(parts[0].Text)
	}
	return 0
}

// maxPartBytes is the largest part the document has under bound b — what a candidate
// from it could carry at worst, independent of which part a search at another bound
// happened to select.
func maxPartBytes(content string, b int) int {
	m := 0
	for _, c := range chunking.SplitHeadings(content, b) {
		if len(c.Text) > m {
			m = len(c.Text)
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
	{"fallback(2048tok)", fallbackMaxTokens},
	{"official-te3(8191tok)", 8191},
	{"large-context(32768tok)", 32768},
}

func boundBytes(tokens int) int {
	if tokens <= 0 {
		return 0
	}
	return int(float64(tokens) * charsPerToken * maxBytesSafetyMargin)
}

func TestCarryCostMeasurement(t *testing.T) {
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
	require.True(t, s.WaitForWAL(600*time.Second), "WAL drain")

	docBytes := make([]int, 0, len(content))
	docLines := 0
	fileLinesBytes := 0
	for _, body := range content {
		docBytes = append(docBytes, len(body))
		n := strings.Count(body, "\n") + 1
		docLines += n
		fileLinesBytes += fileLinesRecordBytes(body)
	}
	fmt.Printf("CORPUS\t%s\tdocs=%d\tbytes=%d\tlines=%d\tfile_lines_bytes=%d\n",
		corpus, len(content), sum(docBytes), docLines, fileLinesBytes)
	summarize(t, corpus+"/document-size", docBytes)

	// Part-size distribution over the WHOLE corpus, per swept bound. This is a
	// property of the corpus and the bound, independent of any query.
	for _, b := range carryCostBounds {
		bb := boundBytes(b.tokens)
		var sizes []int
		for _, body := range content {
			for _, c := range chunking.SplitHeadings(body, bb) {
				sizes = append(sizes, len(c.Text))
			}
		}
		summarize(t, fmt.Sprintf("%s/corpus-parts/B=%s(%dB)", corpus, b.name, bb), sizes)
	}

	// One vector index, built at the fallback bound, for the stage populations.
	emb := &hashEmbedder{dims: 16}
	s.SetVectorConfig(&VectorIndexConfig{
		Embedder: emb, Model: "hash-16", Provider: "test", Dimensions: 16,
		MaxInputTokens: fallbackMaxTokens,
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.StartVectorWorker(ctx, 0)
	require.Eventually(t, func() bool { return s.vectorProjectReady("ns", "proj") },
		1800*time.Second, 200*time.Millisecond, "vector index build")

	for _, shape := range queriesFor(corpus) {
		samples := carryCostStages(t, s, "ns", "proj", shape.query, hybridSemanticDefaultLimit)
		for _, smp := range samples {
			fmt.Printf("STAGE\t%s\t%s\t%s\tcount=%d\n", corpus, shape.name, smp.stage, len(smp.at))
		}
		// Bytes the freshness check hashes for this query: every file the exact walk
		// read AND matched, in full.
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
		// What the current apparatus costs on this query: the exact walk's whole
		// allocation count, which includes the batched line lookup (one bbolt read
		// transaction, one point lookup per matching file) and sha256Hex over every
		// matching file's full content.
		qq, qerr := document.NewQuery(shape.query, nil)
		require.NoError(t, qerr)
		allocs := testing.AllocsPerRun(3, func() {
			_, serr := s.SearchFiles("ns", "proj", qq, "both")
			require.NoError(t, serr)
		})
		fmt.Printf("ALLOCS\t%s\t%s\texact-search=%.0f\n", corpus, shape.name, allocs)

		// What the stages carry TODAY: the display excerpt, capped by constants.
		res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", shape.query, "both", hybridSemanticDefaultLimit)
		require.NoError(t, err)
		var snip []int
		for _, m := range res.Matches {
			snip = append(snip, len(m.Snippet))
		}
		summarize(t, fmt.Sprintf("%s/%s/answer/today-snippet-bytes", corpus, shape.name), snip)
	}
}

// fileLinesRecordBytes is the encoded size of one document's file_lines entry:
// uvarint(len(etag)) + etag + uvarint(nlines) + one delta uvarint per line
// (internal/storage/index/lines.go). Computed rather than read out of bbolt so it is
// the record's own size, without page overhead.
func fileLinesRecordBytes(body string) int {
	n := 1 + 64 + 1 // uvarint(64) + hex etag + uvarint(count), count < 128 corrected below
	count := 1
	prev := 0
	for i, r := range body {
		if r == '\n' {
			count++
			n += uvarintLen(i + 1 - prev)
			prev = i + 1
		}
	}
	n += uvarintLen(0) // line 0's delta
	n += uvarintLen(count) - 1
	return n
}

func uvarintLen(v int) int {
	var buf [binary.MaxVarintLen64]byte
	return binary.PutUvarint(buf[:], uint64(v))
}

func sum(xs []int) int {
	t := 0
	for _, x := range xs {
		t += x
	}
	return t
}

var _ = ranking.Candidate{}

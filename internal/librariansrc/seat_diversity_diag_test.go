package librariansrc_test

// WHERE THE WAITS IN THIS FILE COME FROM.
//
// DERIVED from the campaign, not from a request. This is an OPT-IN DIAGNOSTIC: no scope runs
// it, it is started by hand with its own build tag or -run pattern, and what it drives is a
// live model over many trials rather than one call. So its budget is the product of two
// things the file itself states — how many trials it runs, and what one trial is bounded by,
// which is `librarian.request_timeout` (pkg/librarian/livecfg's DefaultRequestTimeout, 90 s
// by default, derived from the caller's patience). A budget of hours here is that product and
// not a ceiling anybody chose in the abstract.
//
// It is also the one class of wait in this tree that nothing else can bound: manifest's
// *Stopping* forbids cutting a live run short to find out how long it needed, and an operator
// who started a nine-hour sweep by hand is the only party entitled to end it.

// What does the WORKING reranker seat, and how similar are those seats to each other?
// (2026-08-10 directive "redo both questions", §2)
//
// The 2026-08-10 redundancy numbers were taken from the fused order and from ablation
// rows recorded before 54e7906 — orderings the judge never produced. This measures the
// seats themselves, through the shipped search tool (pkg/librarian/tools.go), with the
// judge engaged and verified (rerank calls > 0, degraded == 0 — f93b5f8's standard), and
// with the judge off in the SAME process, so the two orderings are compared rather than
// one being described alone.
//
// The chat model is deliberately absent: a scripted client issues ONE search with the
// question text and then answers, so the seats are exactly what retrieval + rerank +
// the recency slot chose, with no model-chosen queries or reads mixed in. Seats are read
// out of Result.Calls (the search tool reports its auto-reads as read calls).
//
// Similarity is the cosine between nomic embeddings of the seated documents' text
// (truncated to redundEmbedBytes so every document is embedded under one rule), against
// an unrelated-pair baseline drawn from the same corpus.
//
// INERT unless SHOKA_SEATS is set. Needs ollama (embeddings) and the cross-encoder;
// part A needs a COPY of a data directory.
//
//	SHOKA_SEATS=1 SHOKA_DIAG_DATA=/path/to/copy SHOKA_DIAG_NS=gitcote \
//	  SHOKA_DIAG_PROJ=development SHOKA_SEATS_QUERY="GitCote bare" \
//	  go test ./internal/librariansrc/ -run TestSeatDiversity -v -count=1 -timeout 60m

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/librariansrc"
	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/search"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// seatScript is a client that issues one search and then answers. It exists so the seats
// under test are retrieval's, not a model's: the shipped loop is driven, but the only
// tool call is the search whose auto-reads are the measurement.
type seatScript struct {
	query string

	mu    sync.Mutex
	calls int
}

func (s *seatScript) CreateMessage(_ context.Context, _ llm.CreateMessageParams) (llm.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	if s.calls == 1 {
		in, err := json.Marshal(map[string]any{"query": s.query, "limit": 30})
		if err != nil {
			return llm.Message{}, err
		}
		return llm.Message{Role: llm.RoleAssistant, Content: []llm.Block{{
			Type: llm.BlockToolUse, ID: "seat-search", Name: "search", Input: in,
		}}}, nil
	}
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.Block{{
		Type: llm.BlockText, Text: "The seats above are the measurement.",
	}}}, nil
}

// seatRun asks one question with the reranker in the given state and returns the seats
// (the search tool's auto-reads, in order).
//
// The judge is installed on the STORE, exactly as the server installs it
// (cmd/shoka/main.go): re-ranking is a stage of the search derivation, so an arm with the
// judge off installs none. The judge's own counters used to come back from the
// librarian's trace and no longer exist there; the endpoint probe at the top of each test
// is what proves the judge answers.
func seatRun(ctx context.Context, t *testing.T, s *storage.FSGitStorage,
	c *librariansrc.Corpus, ce llm.Ranker,
	root, question, query string, rerank bool) (seats []string) {
	t.Helper()
	if rerank {
		s.SetRerankJudge(search.Sending(ce))
	} else {
		s.SetRerankJudge(search.Sending(nil))
	}
	lib := librarian.New(&seatScript{query: query}, 4).WithLogger(slog.New(slog.DiscardHandler))
	res, err := lib.Ask(ctx, librarian.Request{
		Question: question, Root: root, IgnorePatterns: []string{".shoka*"}, Corpus: c,
	})
	require.NoError(t, err)
	// The seats are the provenance object's documents (2026-08-26), not a fresh walk of
	// the call trace.
	seats = append(seats, res.Provenance.Paths()...)
	return seats
}

// seatCosines prints the pairwise cosine among a run's seats and returns their mean.
func seatCosines(t *testing.T, embed func(string) []float64, texts map[string]string, seats []string) float64 {
	t.Helper()
	vecs := make([][]float64, 0, len(seats))
	for _, p := range seats {
		vecs = append(vecs, embed(texts[p]))
	}
	var sum float64
	var n int
	for i := 0; i < len(vecs); i++ {
		for j := i + 1; j < len(vecs); j++ {
			c := redundCos(vecs[i], vecs[j])
			sum += c
			n++
			t.Logf("      cos(seat%d, seat%d) = %.4f", i+1, j+1, c)
		}
	}
	if n == 0 {
		return 0
	}
	return sum / float64(n)
}

// seatBaseline is the corpus's own similarity level: the mean cosine over disjoint pairs
// of documents taken at a fixed stride through the sorted path list, so it is the same
// pairs on every run and is not drawn from the query's neighbourhood.
func seatBaseline(t *testing.T, embed func(string) []float64, texts map[string]string, paths []string, pairs int) float64 {
	t.Helper()
	sorted := append([]string(nil), paths...)
	sort.Strings(sorted)
	if len(sorted) < 2*pairs {
		pairs = len(sorted) / 2
	}
	require.Positive(t, pairs, "need at least two documents for a baseline")
	stride := len(sorted) / (2 * pairs)
	if stride < 1 {
		stride = 1
	}
	var sum float64
	var n int
	for i := 0; i < pairs; i++ {
		a := sorted[(2*i)*stride]
		b := sorted[(2*i+1)*stride]
		if texts[a] == "" || texts[b] == "" {
			continue
		}
		sum += redundCos(embed(texts[a]), embed(texts[b]))
		n++
	}
	if n == 0 {
		return 0
	}
	t.Logf("    unrelated-pair baseline: %.4f over %d pairs", sum/float64(n), n)
	return sum / float64(n)
}

func TestSeatDiversity(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSeatDiversity")()
	if os.Getenv("SHOKA_SEATS") == "" {
		t.Skip("SHOKA_SEATS unset — retrieval measurement, not part of the gate")
	}
	baseURL := slotEnv("SHOKA_DIAG_BASE", diagBase())
	embedModel := slotEnv("SHOKA_DIAG_EMBED", diagEmbed())
	rerankURL := slotEnv("SHOKA_SEATS_RERANK_URL", diagRerankURL())
	if os.Getenv("OPENAI_API_KEY") == "" {
		diagKey(t)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 55*time.Minute)
	defer cancel()

	emb, err := llm.NewEmbedder(llm.LLMConfig{Provider: "openai", BaseURL: baseURL, Model: embedModel})
	require.NoError(t, err)
	cache := map[string][]float64{}
	embed := func(text string) []float64 {
		if len(text) > redundEmbedBytes {
			text = text[:redundEmbedBytes]
		}
		if v, ok := cache[text]; ok {
			return v
		}
		v, verr := emb.Embed(ctx, text)
		require.NoError(t, verr)
		cache[text] = v.Values()
		return v.Values()
	}
	ce := crossEncoderService(t, rerankURL, "")

	// --- A. the pinned live-shaped set ---
	t.Run("pinned", func(t *testing.T) {
		if os.Getenv("SHOKA_DIAG_DATA") == "" {
			t.Skip("SHOKA_DIAG_DATA unset")
		}
		s, corpus, ns, proj := slotDiagCorpus(t)
		defer s.Close()
		root, rerr := s.ProjectPath(ns, proj)
		require.NoError(t, rerr)
		query := slotEnv("SHOKA_SEATS_QUERY", "GitCote bare")

		// ListFiles is not recursive, so the baseline's document list is walked from the
		// project root of the COPY and named the way the corpus names its paths.
		var paths []string
		require.NoError(t, filepath.WalkDir(root, func(p string, d fs.DirEntry, werr error) error {
			if werr != nil || d.IsDir() || !strings.HasSuffix(p, ".md") {
				return nil
			}
			rel, relErr := filepath.Rel(root, p)
			if relErr == nil && !strings.HasPrefix(rel, ".") {
				paths = append(paths, rel)
			}
			return nil
		}))
		texts := map[string]string{}
		// Directories and unreadable entries are skipped rather than fatal: the listing
		// includes both, and a missing baseline document is a smaller loss than no run.
		read := func(p string) string {
			if v, ok := texts[p]; ok {
				return v
			}
			data, rderr := corpus.Read(ctx, p, 0, 0)
			if rderr != nil {
				return ""
			}
			texts[p] = string(data)
			return texts[p]
		}

		for _, rerank := range []bool{true, false} {
			c := librariansrc.NewCorpus(s, ns, proj).WithLogger(slog.New(slog.DiscardHandler)).WithVectorSearch(s)
			seats := seatRun(ctx, t, s, c, ce, root, query, query, rerank)
			t.Logf("  rerank=%v: %d seats", rerank, len(seats))
			if rerank {
				require.NotEmpty(t, seats, "the reranked arm produced no seats")
			}
			for i, p := range seats {
				t.Logf("    seat %d: %s", i+1, p)
				read(p)
			}
			t.Logf("    mean pairwise cosine among seats: %.4f", seatCosines(t, embed, texts, seats))
		}
		readable := make([]string, 0, len(paths))
		for _, p := range paths {
			if !strings.HasSuffix(p, ".md") {
				continue
			}
			if read(p) != "" {
				readable = append(readable, p)
			}
		}
		seatBaseline(t, embed, texts, readable, 10)
	})

	// --- B. the generated corpora's Superseded questions ---
	t.Run("generated-superseded", func(t *testing.T) {
		seeds := []uint64{0x51EED01, 0x51EED02, 0x51EED03}
		if v := os.Getenv("SHOKA_SEATS_SEEDS"); v != "" {
			seeds = nil
			for _, part := range strings.Split(v, ",") {
				n, perr := strconv.ParseUint(strings.TrimSpace(part), 0, 64)
				require.NoError(t, perr)
				seeds = append(seeds, n)
			}
		}
		specFor := func(seed uint64) libbench.Spec {
			spec := libbench.DefaultSpec()
			spec.Documents = 300
			spec.Questions = 12
			spec.Seed = seed
			return spec
		}
		seatDiversityGeneratedArm(ctx, t, emb, embedModel, baseURL, ce, seeds, specFor)
	})
}

// seatDiversityGeneratedArm is the body of §B, "the generated corpora's Superseded
// questions" — extracted so a hermetic arm (TestSeatDiversity_GeneratedStandIn, open.md
// item E) can run the same pipeline against stand-ins instead of a live embedder and
// judge. It asserts nothing about retrieval QUALITY, only that the pipeline — generate,
// write, embed, index, ready, search, rerank — runs to completion and reports its
// numbers; that is what E's closing condition asks for.
func seatDiversityGeneratedArm(ctx context.Context, t *testing.T, emb llm.Embedder, embedModel, baseURL string,
	ce llm.Ranker, seeds []uint64, specFor func(seed uint64) libbench.Spec) {
	t.Helper()
	for _, seed := range seeds {
		spec := specFor(seed)
		gen, gerr := libbench.Generate(spec)
		require.NoError(t, gerr)
		texts := map[string]string{}
		paths := make([]string, 0, len(gen.Docs))
		for _, d := range gen.Docs {
			texts[d.Path] = d.Text()
			paths = append(paths, d.Path)
		}
		cache := map[string][]float64{}
		embed := func(text string) []float64 {
			if len(text) > redundEmbedBytes {
				text = text[:redundEmbedBytes]
			}
			if v, ok := cache[text]; ok {
				return v
			}
			v, verr := emb.Embed(ctx, text)
			require.NoError(t, verr)
			cache[text] = v.Values()
			return v.Values()
		}

		// The store the runner builds: write, WAL, embed, index.
		dir := t.TempDir()
		s, serr := storage.NewFSGitStorage(dir)
		require.NoError(t, serr)
		const ns, proj = "seatrun", "corpus"
		require.NoError(t, s.CreateProject(ns, proj))
		for _, d := range gen.Docs {
			_, werr := s.WriteFileVersioned(ns, proj, d.Path, d.Text(), "")
			require.NoError(t, werr)
		}
		require.True(t, s.WaitForWAL(storage.WALDrainCeilingBulk))
		caching := libbench.NewCachingEmbedder(emb, libbench.NewVectorCache())
		s.SetVectorConfig(&storage.VectorIndexConfig{
			Embedder: caching, Model: embedModel, Provider: "openai", BaseURL: baseURL,
		})
		caching.SetIdentity(s.VectorStatus().ModelIdentity)
		s.StartVectorWorker(ctx, 0)
		// The store's own per-project flag (WaitVectorReady, 9b0fbc1d), woken by the
		// sweep's broadcast: no search, no interval, nothing sent. The loop this
		// replaced ran a hybrid search every 200ms once the counter reached the corpus
		// size, and that door embeds the query — 16,500 embedding requests at worst
		// (this test's own 55min ctx / 200ms) into the endpoint the build has just
		// saturated, PER SEED, and this store is built once per seed. The bound is that
		// same ctx, which the old loop already checked on every pass.
		_, readyErr := s.WaitVectorReady(ctx, ns, proj)
		require.NoError(t, readyErr)
		root, rerr := s.ProjectPath(ns, proj)
		require.NoError(t, rerr)
		timed := libbench.NewTimedStore(s, gen.Times())

		t.Logf("\n=== seed %x", seed)
		base := seatBaseline(t, embed, texts, paths, 10)
		for _, q := range gen.Questions {
			if q.SupersededPath == "" || !q.Answerable {
				continue
			}
			t.Logf("  %s (answer %s, superseded %s)", q.ID, q.AnswerPath, q.SupersededPath)
			for _, rerank := range []bool{true, false} {
				c := librariansrc.NewCorpus(timed, ns, proj).WithLogger(slog.New(slog.DiscardHandler)).WithVectorSearch(s)
				seats := seatRun(ctx, t, s, c, ce, root, q.Text, q.Text, rerank)
				if rerank {
					require.NotEmpty(t, seats, "the reranked arm produced no seats")
				}
				notes := make([]string, 0, len(seats))
				for i, p := range seats {
					mark := ""
					switch p {
					case q.AnswerPath:
						mark = " <ANSWER>"
					case q.SupersededPath:
						mark = " <SUPERSEDED>"
					}
					notes = append(notes, fmt.Sprintf("%d:%s%s", i+1, p, mark))
				}
				t.Logf("    rerank=%v seats %s", rerank, strings.Join(notes, "  "))
				mean := seatCosines(t, embed, texts, seats)
				ansVec := embed(texts[q.AnswerPath])
				for i, p := range seats {
					t.Logf("      cos(seat%d, answer-doc) = %.4f", i+1, redundCos(embed(texts[p]), ansVec))
				}
				t.Logf("    SUMMARY seed %x %s rerank=%v mean-seat-cos %.4f baseline %.4f answer-seated %v superseded-seated %v",
					seed, q.ID, rerank, mean, base,
					seatHas(seats, q.AnswerPath), seatHas(seats, q.SupersededPath))
			}
		}
		s.Close()
	}
}

func seatHas(paths []string, want string) bool {
	for _, p := range paths {
		if p == want {
			return true
		}
	}
	return false
}

// hashRanker is a stand-in llm.Ranker: it scores each passage by its HashEmbedder
// cosine to the query, so reranking has something structured to sort by without a live
// cross-encoder. It is not a judge of RELEVANCE — HashEmbedder carries no meaning — only
// a deterministic total order the pipeline can exercise.
type hashRanker struct{}

func (hashRanker) Rerank(ctx context.Context, query string, passages []string) ([]float64, error) {
	qv, err := libbench.HashEmbedder{}.Embed(ctx, query)
	if err != nil {
		return nil, err
	}
	scores := make([]float64, len(passages))
	for i, p := range passages {
		pv, perr := libbench.HashEmbedder{}.Embed(ctx, p)
		if perr != nil {
			return nil, perr
		}
		cos, cerr := vector.Cosine(qv, pv)
		if cerr != nil {
			return nil, cerr
		}
		scores[i] = cos
	}
	return scores, nil
}

// TestSeatDiversity_GeneratedStandIn is open.md item E's other arm: seat_diversity's
// generated half (§B), run to completion with no endpoint at all — a stand-in embedder
// (the same libbench.HashEmbedder over a loopback server buildtime_diag_test.go already
// uses) and a stand-in ranker (hashRanker), one seed, a small corpus. It is not gated on
// SHOKA_SEATS: it needs nothing live to run.
func TestSeatDiversity_GeneratedStandIn(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSeatDiversity_GeneratedStandIn")()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	endpoint := &buildtimeEndpoint{}
	srv := httptest.NewServer(endpoint)
	defer srv.Close()
	emb, err := llm.NewEmbedder(llm.LLMConfig{
		Provider: llm.ProviderOpenAI, BaseURL: srv.URL, Model: libbench.HashEmbedderModel,
	})
	require.NoError(t, err)

	specFor := func(seed uint64) libbench.Spec {
		spec := libbench.DefaultSpec()
		spec.Documents = 60
		spec.Questions = 12
		spec.Seed = seed
		return spec
	}
	seatDiversityGeneratedArm(ctx, t, emb, libbench.HashEmbedderModel, srv.URL, hashRanker{},
		[]uint64{0x51EED01}, specFor)
}

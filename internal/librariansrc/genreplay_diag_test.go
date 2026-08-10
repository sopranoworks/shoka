package librariansrc_test

// Replay one generated-corpus question with the reranker off and on, and show the
// reranker's view of every search the reranked trajectory issued (2026-08-10).
//
// The ablation records what each arm READ and ANSWERED, but not the queries it searched
// or the scores that ordered the candidates — so a question the rerank arm got wrong can
// be seen to fail but not yet be explained. This replays it: the corpus is regenerated
// from its seed (generation is deterministic), the question is asked with the reranker
// off and on, and every distinct search query from the reranked run is then re-issued so
// each candidate's judged passage and cross-encoder score can be printed. The queries are
// taken from Result.Calls, whose Path for a search call is the query text.
//
// INERT unless SHOKA_REPLAY is set. Needs ollama (chat + embeddings) and the
// cross-encoder endpoint; run nothing else against them while this runs.
//
//	SHOKA_REPLAY=1 SHOKA_REPLAY_SEED=0x51EED01 SHOKA_REPLAY_Q=q011 \
//	  go test ./internal/librariansrc/ -run TestGenReplay -v -count=1 -timeout 40m

import (
	"context"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/librariansrc"
	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
)

// replayEmbed adapts llm.Embedder to the corpus chunk filter, mirroring the runner's
// unexported embedAdapter.
type replayEmbed struct{ e llm.Embedder }

func (a replayEmbed) EmbedText(ctx context.Context, text string) ([]float64, error) {
	vec, err := a.e.Embed(ctx, text)
	if err != nil {
		return nil, err
	}
	return vec.Values, nil
}

func TestGenReplay(t *testing.T) {
	if os.Getenv("SHOKA_REPLAY") == "" {
		t.Skip("SHOKA_REPLAY unset — ablation replay, not part of the gate")
	}
	seed, err := strconv.ParseUint(slotEnv("SHOKA_REPLAY_SEED", "0x51EED01"), 0, 64)
	require.NoError(t, err)
	wantQ := strings.Split(slotEnv("SHOKA_REPLAY_Q", "q011"), ",")
	rerankURL := slotEnv("SHOKA_REPLAY_RERANK_URL", "http://localhost:11444/v1/rerank")

	spec := libbench.DefaultSpec()
	spec.Documents = 300
	spec.Questions = 12
	spec.Seed = seed
	corpus, err := libbench.Generate(spec)
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 38*time.Minute)
	defer cancel()

	// --- build the store exactly as the runner does: write, WAL, embed, index ---
	dir := t.TempDir()
	s, err := storage.NewFSGitStorage(dir)
	require.NoError(t, err)
	defer s.Close()
	const ns, proj = "genrun", "corpus"
	require.NoError(t, s.CreateProject(ns, proj))
	for _, d := range corpus.Docs {
		_, werr := s.WriteFileVersioned(ns, proj, d.Path, d.Text(), "")
		require.NoError(t, werr)
	}
	require.True(t, s.WaitForWAL(20*time.Minute))

	if os.Getenv("OPENAI_API_KEY") == "" {
		t.Setenv("OPENAI_API_KEY", "replay")
	}
	cfg := libbench.DefaultConfig
	cfg.Vector = true
	cfg.EmbedModel = slotEnv("SHOKA_REPLAY_EMBED", "nomic-embed-text")

	emb, err := llm.NewEmbedder(llm.LLMConfig{Provider: cfg.Provider, BaseURL: cfg.BaseURL, Model: cfg.EmbedModel})
	require.NoError(t, err)
	caching := libbench.NewCachingEmbedder(emb, libbench.NewVectorCache())
	s.SetVectorConfig(&storage.VectorIndexConfig{
		Embedder: caching, Model: cfg.EmbedModel, Provider: cfg.Provider, BaseURL: cfg.BaseURL,
	})
	caching.SetIdentity(s.VectorStatus().ModelIdentity)
	s.StartVectorWorker(ctx, 0)
	indexStart := time.Now()
	for {
		require.NoError(t, ctx.Err())
		_, _, embedded, failed, _, _ := s.VectorCounters()
		if int(embedded+failed) >= len(corpus.Docs) {
			if res, herr := s.SearchFilesHybrid(ctx, ns, proj, "readiness probe", "content", 1); herr == nil && !res.Degraded {
				break
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Logf("indexed %d docs in %.1fs", len(corpus.Docs), time.Since(indexStart).Seconds())

	client, err := llm.NewClient(llm.LLMConfig{
		Provider: cfg.Provider, BaseURL: cfg.BaseURL, Model: cfg.Model, Temperature: cfg.Temperature,
	})
	require.NoError(t, err)
	root, err := s.ProjectPath(ns, proj)
	require.NoError(t, err)
	timed := libbench.NewTimedStore(s, corpus.Times())
	ce := librarian.NewHTTPCrossEncoder(rerankURL, "")

	for _, q := range corpus.Questions {
		if !replayHas(wantQ, q.ID) {
			continue
		}
		t.Logf("\n================ %s  answer=%s line=%d gap=%d near=%d overlap=%.2f super=%v",
			q.ID, q.AnswerPath, q.AnswerLine, q.AnswerGapLines, q.NearMisses, q.Overlap, q.SupersededPath != "")
		t.Logf("Q: %s", q.Text)

		// SHOKA_REPLAY_RUNS repeats each arm's ask N times IN THIS ONE PROCESS. It exists
		// because a single run per arm reads as "the arm caused the grade", and the
		// 2026-08-10 replays caught the same question grading differently across two
		// identical runs — so the flip RATE per arm is the measurement, not one draw.
		runs := 1
		if v := os.Getenv("SHOKA_REPLAY_RUNS"); v != "" {
			n, aerr := strconv.Atoi(v)
			require.NoError(t, aerr)
			runs = n
		}
		var rerankQueries []string
		for _, arm := range []bool{false, true} {
			right := 0
			for run := 0; run < runs; run++ {
				c := librariansrc.NewCorpus(timed, ns, proj).WithLogger(slog.New(slog.DiscardHandler))
				c.WithVectorSearch(s)
				c.WithChunkFilter(replayEmbed{caching}, q.Text)
				lib := librarian.New(client, cfg.MaxSteps).WithLogger(slog.New(slog.DiscardHandler))
				lib.SetRerank(arm)
				if arm {
					lib.SetCrossEncoder(ce)
				}
				askCtx, acancel := context.WithTimeout(ctx, 8*time.Minute)
				res, askErr := lib.Ask(askCtx, librarian.Request{
					Question: q.Text, Root: root, IgnorePatterns: []string{".shoka*"}, Corpus: c,
				})
				acancel()
				g := libbench.GradeAgainst(q, res.Answer)
				if g.Correct {
					right++
				}
				t.Logf("--- rerank=%v run %d/%d  correct=%v  err=%v  details=%v", arm, run+1, runs, g.Correct, askErr, g.Details)
				for _, call := range res.Calls {
					t.Logf("    %-6s %s", call.Tool, call.Path)
					if arm && call.Tool == "search" && !replayHas(rerankQueries, call.Path) {
						rerankQueries = append(rerankQueries, call.Path)
					}
				}
				t.Logf("    answer: %.300s", strings.ReplaceAll(res.Answer, "\n", " | "))
			}
			t.Logf("=== ARM rerank=%v: correct %d/%d", arm, right, runs)
		}

		// --- the reranker's view of each search of the reranked run ---
		for _, query := range rerankQueries {
			c := librariansrc.NewCorpus(timed, ns, proj).WithLogger(slog.New(slog.DiscardHandler))
			c.WithVectorSearch(s)
			c.WithChunkFilter(replayEmbed{caching}, q.Text)
			hits, herr := c.Search(ctx, query, 30)
			require.NoError(t, herr)
			passages := make([]string, len(hits))
			for i, h := range hits {
				at := []int{h.Offset}
				if h.ChunkOffset != nil && *h.ChunkOffset != h.Offset {
					at = append(at, *h.ChunkOffset)
				}
				// The question anchor, mirroring passageLines since 2026-08-10.
				if h.QuestionOffset != nil && *h.QuestionOffset != h.Offset {
					at = append(at, *h.QuestionOffset)
				}
				at = xrerankDistinctSorted(at)
				per := 700 / len(at)
				var parts []string
				for _, off := range at {
					if w := xrerankPassageAt(ctx, c, h, off, per); w != "" && !xrerankHas(parts, w) {
						parts = append(parts, w)
					}
				}
				passages[i] = strings.Join(parts, " … ")
			}
			scores, serr := ce.Rerank(ctx, q.Text, passages)
			require.NoError(t, serr)
			order := xrerankOrder(scores)
			// Would the value have entered the transcript? The auto-read serves the whole
			// document when it fits, else it seeks to the hit's offset — mirrored from
			// pkg/librarian/tools.go (autoReadMaxChars=1500). A candidate can be ranked
			// first and still deliver a window without the answer in it.
			served := func(h librarian.Hit) (string, bool) {
				data, rerr := c.Read(ctx, h.Path, 0, 0)
				if rerr != nil {
					return "", false
				}
				content := string(data)
				if len(content) > 1500 && h.Offset > 0 {
					if span, se := c.Read(ctx, h.Path, h.Offset, 0); se == nil && len(span) > 0 {
						content = string(span)
					}
				}
				if len(content) > 1500 {
					content = content[:1500]
				}
				val := len(q.MustContain) > 0 && strings.Contains(content, q.MustContain[0])
				return content, val
			}
			t.Logf("--- query %q: fused vs reranked (target %s, value %v)", query, q.AnswerPath, q.MustContain)
			for pos, ci := range order {
				mark := "   "
				if hits[ci].Path == q.AnswerPath {
					mark = ">> "
				}
				auto := " "
				valNote := ""
				if pos < 3 {
					auto = "A"
					if _, ok := served(hits[ci]); ok {
						valNote = " VALUE-IN-WINDOW"
					} else if hits[ci].Path == q.AnswerPath {
						valNote = " value NOT in served window"
					}
				}
				t.Logf("  %s%s %2d (fused %2d, off %3d, %8.4f)%s %-55s judged on: %.110s",
					mark, auto, pos+1, ci+1, hits[ci].Offset, scores[ci], valNote, hits[ci].Path, passages[ci])
			}
			for i := 0; i < 3 && i < len(hits); i++ {
				if hits[i].Path == q.AnswerPath {
					_, ok := served(hits[i])
					t.Logf("  fused top-3 serves the target at %d: value in window = %v (offset %d)", i+1, ok, hits[i].Offset)
				}
			}
		}
	}
}

func replayHas(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

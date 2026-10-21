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

// Which quantity differs between two processes that grade the same question differently
// at temperature 0? (2026-08-10)
//
// Three demonstrations exist of a grade flipping across processes on one tree and one
// configuration — q003 graded 0/5, 5/5 and wrong in three different processes, each
// internally deterministic. This is the capture that decides where they part: it runs a
// configurable sequence of (arm, question) asks in ONE fresh process and records, verbatim
// and in order, every request and response body on the synthesis path (CapturingClient),
// a hash of every embedding in and out (the retrieval path), and every cross-encoder
// score (the judge path). Two processes' captures can then be diffed byte by byte — the
// 8565b3a method — instead of reasoned about.
//
// The optional scrambler exists because the leading suspect is not the process but the
// backend's KV-prefix cache: the server is shared, so "a fresh process" inherits whatever
// prefix state the previous process left. Scrambling sends one long, unrelated,
// deterministic prompt before a counted ask, forcing the counted request to be evaluated
// from a known state instead of an inherited one. If the flip is cache-state, scrambled
// processes agree and unscrambled ones need not.
//
// INERT unless SHOKA_GVAR is set. Needs ollama (chat + embeddings) and the cross-encoder
// endpoint; run nothing else against them while this runs.
//
//	SHOKA_GVAR=1 SHOKA_GVAR_OUT=/tmp/gvar SHOKA_GVAR_LABEL=a \
//	  SHOKA_GVAR_SEED=0x51EED02 SHOKA_GVAR_SEQ=q003 \
//	  go test ./internal/librariansrc/ -run TestGradeVarianceCapture -v -count=1 -timeout 40m
//
// SHOKA_GVAR_SEQ is a comma list of asks, each "qNNN" or "arm:qNNN" where arm is
// "rerank" or "baseline"; unprefixed entries use SHOKA_GVAR_ARM (default rerank).
// SHOKA_GVAR_SCRAMBLE=each scrambles before every ask.

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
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

// hashEmb sits between the raw embedder and the caching one, recording a hash of every
// (input, vector) pair without changing the batch shape — a wrapper that split batches
// would itself move the quantity under investigation.
type hashEmb struct {
	inner llm.Embedder
	mu    sync.Mutex
	recs  map[string]string // sha(input) -> sha(vector)
}

func vecSha(v *vector.EvaluationVector) string {
	var b strings.Builder
	for _, f := range v.Values() {
		b.WriteString(strconv.FormatFloat(f, 'g', -1, 64))
		b.WriteByte(',')
	}
	return sha([]byte(b.String()))
}

func (h *hashEmb) record(text string, v *vector.EvaluationVector) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.recs == nil {
		h.recs = map[string]string{}
	}
	h.recs[sha([]byte(text))] = vecSha(v)
}

func (h *hashEmb) Embed(ctx context.Context, text string) (*vector.EvaluationVector, error) {
	v, err := h.inner.Embed(ctx, text)
	if err == nil && v != nil {
		h.record(text, v)
	}
	return v, err
}

func (h *hashEmb) EmbedBatch(ctx context.Context, texts []string) ([]*vector.EvaluationVector, error) {
	b, ok := h.inner.(llm.BatchEmbedder)
	if !ok {
		out := make([]*vector.EvaluationVector, len(texts))
		for i, t := range texts {
			v, err := h.Embed(ctx, t)
			if err != nil {
				return nil, err
			}
			out[i] = v
		}
		return out, nil
	}
	vs, err := b.EmbedBatch(ctx, texts)
	if err == nil {
		for i, t := range texts {
			if i < len(vs) && vs[i] != nil {
				h.record(t, vs[i])
			}
		}
	}
	return vs, err
}

func (h *hashEmb) dump(path string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	keys := make([]string, 0, len(h.recs))
	for k := range h.recs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&b, "%s %s\n", k, h.recs[k])
	}
	return os.WriteFile(path, []byte(b.String()), 0o644)
}

// recCE records every cross-encoder call: the query, each passage's hash, and the score
// it got, in call order.
type recCE struct {
	inner llm.Ranker
	mu    sync.Mutex
	lines []string
}

func (r *recCE) Rerank(ctx context.Context, query string, passages []string) ([]float64, error) {
	scores, err := r.inner.Rerank(ctx, query, passages)
	r.mu.Lock()
	defer r.mu.Unlock()
	if err != nil {
		r.lines = append(r.lines, fmt.Sprintf("q=%s n=%d ERR %v", sha([]byte(query)), len(passages), err))
		return scores, err
	}
	for i, p := range passages {
		r.lines = append(r.lines, fmt.Sprintf("q=%s p%02d=%s score=%.9f", sha([]byte(query)), i, sha([]byte(p)), scores[i]))
	}
	return scores, err
}

func (r *recCE) take() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.lines
	r.lines = nil
	return out
}

// scramble displaces the backend's KV-prefix cache so the next counted request is
// evaluated from a canonical state rather than an inherited one — the same displacement
// the runner uses (see libbench.CanonicalizeBackendState for the measurements).
func scramble(ctx context.Context, t *testing.T, cfg llm.LLMConfig) {
	t.Helper()
	require.NoError(t, libbench.CanonicalizeBackendState(ctx, llm.NewCapturingClient(cfg)))
}

// usageOf pulls the usage counters out of a captured chat response body.
func usageOf(body []byte) (prompt, completion int, ok bool) {
	var resp struct {
		Usage struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal(body, &resp) != nil {
		return 0, 0, false
	}
	return resp.Usage.PromptTokens, resp.Usage.CompletionTokens, true
}

func TestGradeVarianceCapture(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGradeVarianceCapture")()
	if os.Getenv("SHOKA_GVAR") == "" {
		t.Skip("SHOKA_GVAR unset — capture diagnostic, not part of the gate")
	}
	outRoot := os.Getenv("SHOKA_GVAR_OUT")
	require.NotEmpty(t, outRoot, "SHOKA_GVAR_OUT must name a persistent directory: the whole point is diffing captures across processes")
	label := slotEnv("SHOKA_GVAR_LABEL", fmt.Sprintf("p%d", os.Getpid()))
	outDir := filepath.Join(outRoot, label)
	require.NoError(t, os.MkdirAll(outDir, 0o755))

	seed, err := strconv.ParseUint(slotEnv("SHOKA_GVAR_SEED", "0x51EED02"), 0, 64)
	require.NoError(t, err)
	defaultArm := slotEnv("SHOKA_GVAR_ARM", "rerank")
	scrambleMode := os.Getenv("SHOKA_GVAR_SCRAMBLE")
	rerankURL := slotEnv("SHOKA_GVAR_RERANK_URL", diagRerankURL())

	type askSpec struct{ arm, qid string }
	var seq []askSpec
	for _, item := range strings.Split(slotEnv("SHOKA_GVAR_SEQ", "q003"), ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		// "probe" replicates the ablation's per-arm preflight: one shape-2 request to
		// the cross-encoder, which the 2026-08-08 report showed can lag the judge's
		// execution path by one request across a shape change.
		if item == "probe" {
			seq = append(seq, askSpec{arm: "probe"})
			continue
		}
		arm, qid := defaultArm, item
		if k := strings.IndexByte(item, ':'); k >= 0 {
			arm, qid = item[:k], item[k+1:]
		}
		require.Contains(t, []string{"rerank", "baseline"}, arm, "arm in %q", item)
		seq = append(seq, askSpec{arm: arm, qid: qid})
	}
	require.NotEmpty(t, seq)

	spec := libbench.DefaultSpec()
	spec.Documents = 300
	spec.Questions = 12
	spec.Seed = seed
	corpus, err := libbench.Generate(spec)
	require.NoError(t, err)
	byID := map[string]libbench.GenQuestion{}
	for _, q := range corpus.Questions {
		byID[q.ID] = q
	}

	ctx, cancel := context.WithTimeout(context.Background(), 38*time.Minute)
	defer cancel()

	// --- the store, exactly as the runner builds it: write, WAL, embed, index ---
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
	require.True(t, s.WaitForWAL(storage.WALDrainCeilingBulk))

	if os.Getenv("OPENAI_API_KEY") == "" {
		diagKey(t)
	}
	cfg := defaultBenchConfig(t)
	cfg.Vector = true
	cfg.EmbedModel = slotEnv("SHOKA_GVAR_EMBED", diagEmbed())

	raw, err := llm.NewEmbedder(llm.LLMConfig{Provider: cfg.EmbedderProvider(), BaseURL: cfg.EmbedderBaseURL(), Model: cfg.EmbedModel})
	require.NoError(t, err)
	hashing := &hashEmb{inner: raw}
	caching := libbench.NewCachingEmbedder(hashing, libbench.NewVectorCache())
	s.SetVectorConfig(&storage.VectorIndexConfig{
		Embedder: caching, Model: cfg.EmbedModel, Provider: cfg.Provider, BaseURL: cfg.BaseURL,
	})
	caching.SetIdentity(s.VectorStatus().ModelIdentity)
	s.StartVectorWorker(ctx, 0)
	indexStart := time.Now()
	// The store's own per-project flag (WaitVectorReady, 9b0fbc1d), woken by the sweep's
	// broadcast: no search, no interval, nothing sent. The loop this replaced ran a hybrid
	// search every 200ms once the counter reached the corpus size, and that door embeds the
	// query — 11,400 embedding requests at worst (this test's own 38min ctx / 200ms) into
	// the endpoint the build has just saturated. The bound is that same ctx, which the old
	// loop already checked on every pass.
	_, readyErr := s.WaitVectorReady(ctx, ns, proj)
	require.NoError(t, readyErr)
	t.Logf("indexed %d docs in %.1fs", len(corpus.Docs), time.Since(indexStart).Seconds())
	require.NoError(t, hashing.dump(filepath.Join(outDir, "embeds-index.txt")))

	root, err := s.ProjectPath(ns, proj)
	require.NoError(t, err)
	timed := libbench.NewTimedStore(s, corpus.Times())
	ce := &recCE{inner: crossEncoderService(t, rerankURL, "")}
	chatCfg := llm.LLMConfig{Provider: cfg.Provider, BaseURL: cfg.BaseURL, Model: cfg.Model, Temperature: cfg.Temperature}

	var summary []string
	for i, ask := range seq {
		if ask.arm == "probe" {
			probeScores, perr := ce.inner.Rerank(ctx, "probe", []string{"alpha", "beta"})
			require.NoError(t, perr)
			t.Logf("--- ask %02d probe: scores=%v", i, probeScores)
			continue
		}
		q, ok := byID[ask.qid]
		require.True(t, ok, "question %q not in seed %#x", ask.qid, seed)

		if scrambleMode == "each" {
			scramble(ctx, t, chatCfg)
		}

		cc := llm.NewCapturingClient(chatCfg)
		c := librariansrc.NewCorpus(timed, ns, proj).WithLogger(slog.New(slog.DiscardHandler))
		c.WithVectorSearch(s)
		lib := librarian.New(cc, cfg.MaxSteps).WithLogger(slog.New(slog.DiscardHandler))
		// The arm, on the STORE: re-ranking is a stage of the search derivation now.
		if ask.arm == "rerank" {
			s.SetRerankJudge(search.Sending(ce))
		} else {
			s.SetRerankJudge(nil)
		}

		start := time.Now()
		askCtx, acancel := context.WithTimeout(ctx, 8*time.Minute)
		res, askErr := lib.Ask(askCtx, librarian.Request{
			Question: q.Text, Root: root, IgnorePatterns: []string{".shoka*"}, Corpus: c,
		})
		acancel()
		g := libbench.GradeAgainst(q, res.Answer)

		askDir := filepath.Join(outDir, fmt.Sprintf("ask-%02d-%s-%s", i, ask.arm, ask.qid))
		require.NoError(t, os.MkdirAll(askDir, 0o755))
		var calls []string
		for _, call := range res.Calls {
			calls = append(calls, call.Tool+":"+call.Path)
		}
		t.Logf("--- ask %02d %s %s: correct=%v err=%v steps=%d %.1fs details=%v",
			i, ask.arm, ask.qid, g.Correct, askErr, res.Trace.Steps, time.Since(start).Seconds(), g.Details)
		for j, ex := range cc.Exchanges {
			require.NoError(t, os.WriteFile(filepath.Join(askDir, fmt.Sprintf("req-%02d.json", j)), ex.RequestBody, 0o644))
			require.NoError(t, os.WriteFile(filepath.Join(askDir, fmt.Sprintf("resp-%02d.json", j)), ex.ResponseBody, 0o644))
			require.NoError(t, os.WriteFile(filepath.Join(askDir, fmt.Sprintf("req-%02d.headers", j)),
				[]byte(renderHeader(ex.RequestHeader)), 0o644))
			pt, ct, uok := usageOf(ex.ResponseBody)
			usage := ""
			if uok {
				usage = fmt.Sprintf(" prompt_tok=%d compl_tok=%d", pt, ct)
			}
			t.Logf("    ex %02d %-40s req=%s len=%6d resp=%s%s",
				j, strings.TrimPrefix(ex.URL, cfg.BaseURL), sha(ex.RequestBody), len(ex.RequestBody), sha(ex.ResponseBody), usage)
		}
		require.NoError(t, os.WriteFile(filepath.Join(askDir, "answer.txt"), []byte(res.Answer), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(askDir, "calls.txt"), []byte(strings.Join(calls, "\n")), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(askDir, "ce.txt"), []byte(strings.Join(ce.take(), "\n")), 0o644))
		gj, _ := json.Marshal(map[string]any{
			"correct": g.Correct, "details": g.Details, "err": fmt.Sprint(askErr),
			"steps": res.Trace.Steps, "answer_sha": sha([]byte(res.Answer)), "fp_calls": sha([]byte(strings.Join(calls, "|"))),
		})
		require.NoError(t, os.WriteFile(filepath.Join(askDir, "grade.json"), gj, 0o644))
		summary = append(summary, fmt.Sprintf("%02d %s %s correct=%v answer=%s fp_calls=%s",
			i, ask.arm, ask.qid, g.Correct, sha([]byte(res.Answer)), sha([]byte(strings.Join(calls, "|")))))
	}

	require.NoError(t, hashing.dump(filepath.Join(outDir, "embeds-all.txt")))
	require.NoError(t, os.WriteFile(filepath.Join(outDir, "summary.txt"),
		[]byte(strings.Join(summary, "\n")+"\n"), 0o644))
	t.Logf("\n=== %s ===", label)
	for _, line := range summary {
		t.Logf("  %s", line)
	}
	t.Logf("captured to %s", outDir)
}

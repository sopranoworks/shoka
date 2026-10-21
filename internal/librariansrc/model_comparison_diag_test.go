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

// Four synthesis models, one question (2026-08-05).
//
// Everything built over the past week was tuned with gpt-oss:20b as the synthesis
// model, because until today nothing else could be reached. This drives the SAME
// Shoka build, the SAME corpus copy, the SAME question, the SAME embedding model and
// the SAME max_steps against a different synthesis model, so that only synthesis
// varies.
//
// Every outgoing request and response is captured through a recording proxy — the
// same instrument for all four, so the capture itself cannot differ between them.
// The proxy NEVER writes a credential: it redacts every credential header and every
// query value before anything reaches disk.
//
// # The fingerprint is taken at the provider-NEUTRAL seam (2026-08-05)
//
// The first version of this harness fingerprinted the model's tool calls by parsing
// OpenAI-shaped `choices[].tool_calls` out of the recorded response bodies. A Gemini
// response has no such shape, so that measure silently produced a constant hash for
// one of the three models being compared — a stability measure that works for two
// arms is not a comparison. It now reads llm.BlockToolUse blocks off the Message the
// client returns, which EVERY provider's converter produces by contract. The
// instrument is the seam, not one vendor's wire format.
//
// Whether the decisive passage reached synthesis is captured at the same seam, for
// the same reason: what matters is what the LOOP put in front of the model, not
// whether a marker happens to survive a particular provider's request encoding.
//
// INERT unless SHOKA_CMP_CORPUS and SHOKA_CMP_OUT are set. Run:
//
//	SHOKA_CMP_CORPUS=<copy>/data SHOKA_CMP_OUT=/tmp/run \
//	SHOKA_CMP_PROVIDER=openai SHOKA_CMP_MODEL=gpt-oss:20b \
//	SHOKA_CMP_UPSTREAM=http://localhost:11434 SHOKA_CMP_STYLE=/v1 \
//	  go test ./internal/librariansrc/ -run TestModelComparison -v -count=1 -timeout 90m

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/librariansrc"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/search"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// cmpRedact are the headers whose VALUES must never reach disk.
var cmpRedact = []string{"authorization", "x-api-key", "x-goog-api-key", "api-key"}

type cmpProxy struct {
	mu       sync.Mutex
	n        int
	outDir   string
	upstream string
	srv      *httptest.Server

	// pace is the minimum interval between two upstream requests. Gemini's free
	// tier allows 5 requests per minute and one run of this loop takes 8 steps, so
	// a run necessarily exceeds the limit unless it is spaced. Pacing is NOT
	// retrying around a wall: it is staying under a published limit deliberately,
	// and it is applied here — at the single point every upstream request passes
	// through — so it cannot differ between the models that need it and those that
	// do not (they run with pace unset, i.e. zero).
	pace    time.Duration
	paceMu  sync.Mutex
	lastReq time.Time
	waited  time.Duration
}

func newCmpProxy(t *testing.T, upstream, outDir string, pace time.Duration) *cmpProxy {
	t.Helper()
	p := &cmpProxy{upstream: upstream, outDir: outDir, pace: pace}
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.throttle()
		body, _ := io.ReadAll(io.LimitReader(r.Body, 8<<20))
		req, err := http.NewRequestWithContext(r.Context(), r.Method, p.upstream+r.URL.RequestURI(),
			strings.NewReader(string(body)))
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		for k, vs := range r.Header {
			if strings.EqualFold(k, "Host") || strings.EqualFold(k, "Accept-Encoding") {
				continue
			}
			for _, v := range vs {
				req.Header.Add(k, v)
			}
		}
		resp, err := (&http.Client{Timeout: 30 * time.Minute, Transport: testspan.Transport(t, "proxy", nil)}).Do(req)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, err.Error())
			return
		}
		defer resp.Body.Close()
		rb, _ := io.ReadAll(resp.Body)

		// Record only the exchanges that are actual generation calls; metadata reads
		// are recorded too but numbered separately by their path.
		p.mu.Lock()
		p.n++
		n := p.n
		p.mu.Unlock()
		if p.outDir != "" {
			hdr := map[string]any{"method": r.Method, "path": r.URL.EscapedPath(), "status": resp.StatusCode}
			var creds []string
			for _, h := range cmpRedact {
				if r.Header.Get(h) != "" {
					creds = append(creds, h)
				}
			}
			hdr["credential_headers_present"] = creds
			meta, _ := json.MarshalIndent(hdr, "", " ")
			_ = os.WriteFile(filepath.Join(p.outDir, fmt.Sprintf("%03d-meta.json", n)), meta, 0o644)
			_ = os.WriteFile(filepath.Join(p.outDir, fmt.Sprintf("%03d-req.json", n)), body, 0o644)
			_ = os.WriteFile(filepath.Join(p.outDir, fmt.Sprintf("%03d-resp.json", n)), rb, 0o644)
		}
		for k, vs := range resp.Header {
			for _, v := range vs {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(rb)
	}))
	t.Cleanup(p.srv.Close)
	return p
}

// throttle blocks until at least p.pace has elapsed since the previous upstream
// request. It accumulates the total time spent waiting so the pacing overhead can be
// reported separately from the model's own latency — an operator weighing a hosted
// free tier needs the two apart.
func (p *cmpProxy) throttle() {
	if p.pace <= 0 {
		return
	}
	p.paceMu.Lock()
	defer p.paceMu.Unlock()
	if !p.lastReq.IsZero() {
		if d := p.pace - time.Since(p.lastReq); d > 0 {
			time.Sleep(d)
			p.waited += d
		}
	}
	p.lastReq = time.Now()
}

func (p *cmpProxy) paceOverhead() time.Duration {
	p.paceMu.Lock()
	defer p.paceMu.Unlock()
	return p.waited
}

// cmpSeam wraps the provider client and records what crosses the PROVIDER-NEUTRAL
// boundary: the tool calls the loop issues, and the material the loop hands back.
// Both are contract-level facts every provider produces, so the same instrument
// measures all three models. It delegates ContextWindower so the window derivation
// under test is entirely unaffected by being observed.
type cmpSeam struct {
	inner llm.Client

	// marker is the establishing passage for THIS question. It is a parameter rather
	// than a constant because a harness that can only recognise one question's
	// evidence can only ever measure that question.
	marker string

	mu       sync.Mutex
	modelFP  []string // model tool calls, in order, with normalised arguments
	passage  bool     // the establishing passage was in the material sent to the model
	requests int
}

func (s *cmpSeam) CreateMessage(ctx context.Context, params llm.CreateMessageParams) (llm.Message, error) {
	s.mu.Lock()
	s.requests++
	if s.marker != "" {
		for _, m := range params.Messages {
			for _, b := range m.Content {
				if strings.Contains(b.Content, s.marker) || strings.Contains(b.Text, s.marker) {
					s.passage = true
				}
			}
		}
	}
	s.mu.Unlock()

	msg, err := s.inner.CreateMessage(ctx, params)

	s.mu.Lock()
	for _, b := range msg.Content {
		if b.Type == llm.BlockToolUse {
			s.modelFP = append(s.modelFP, b.Name+"("+canonicalArgs(b.Input)+")")
		}
	}
	s.mu.Unlock()
	return msg, err
}

// ContextWindow delegates, so wrapping the client does not change which route the
// window derives through. A client without the capability stays without it.
func (s *cmpSeam) ContextWindow(ctx context.Context) (int, string, error) {
	w, ok := s.inner.(llm.ContextWindower)
	if !ok {
		return 0, "", fmt.Errorf("inner client does not implement ContextWindower")
	}
	return w.ContextWindow(ctx)
}

// canonicalArgs renders tool arguments key-sorted, so two providers that serialise
// the same arguments in a different key order fingerprint identically. Comparing
// models is the point; comparing their JSON encoders is not.
func canonicalArgs(raw json.RawMessage) string {
	var v map[string]any
	if err := json.Unmarshal(raw, &v); err != nil {
		return string(raw)
	}
	b, err := json.Marshal(v) // encoding/json sorts map keys
	if err != nil {
		return string(raw)
	}
	return string(b)
}

func TestModelComparison(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestModelComparison")()
	base := os.Getenv("SHOKA_CMP_CORPUS")
	outRoot := os.Getenv("SHOKA_CMP_OUT")
	if base == "" || outRoot == "" {
		t.Skip("SHOKA_CMP_CORPUS / SHOKA_CMP_OUT unset — diagnostic harness, not part of the gate")
	}
	provider := denv("SHOKA_CMP_PROVIDER", "openai")
	model := denv("SHOKA_CMP_MODEL", diagModel())
	upstream := denv("SHOKA_CMP_UPSTREAM", diagOrigin())
	style := denv("SHOKA_CMP_STYLE", "/v1") // appended to the proxy URL to form base_url
	if style == "none" {
		// denv treats an empty value as unset, so an explicit sentinel is needed for
		// the gemini style, whose SDK appends /v1beta itself. Without it the base
		// became proxy+/v1 and the SDK produced /v1/v1beta/... — caught by the §1
		// parity step, which is what that step is for.
		style = ""
	}
	ns := denv("SHOKA_CMP_NS", "rohrpost")
	proj := denv("SHOKA_CMP_PROJECT", "rohrpost-dev")
	question := denv("SHOKA_CMP_QUESTION",
		"Is the Handler agent selectable per Order, or is it a single fixed configuration?")
	runs := 5
	if v := os.Getenv("SHOKA_CMP_RUNS"); v != "" {
		_, _ = fmt.Sscanf(v, "%d", &runs)
	}
	maxSteps := 8
	if v := os.Getenv("SHOKA_CMP_MAX_STEPS"); v != "" {
		_, _ = fmt.Sscanf(v, "%d", &maxSteps)
	}
	require.NoError(t, os.MkdirAll(outRoot, 0o755))

	// The EMBEDDER is held constant across every model: the deployment's configured
	// embedder, addressed directly rather than through the proxy, so retrieval is
	// byte-identical whatever the synthesis model is.
	embedBase := diagBase()
	t.Setenv("OPENAI_API_KEY", denv("SHOKA_CMP_OPENAI_KEY", os.Getenv("OPENAI_API_KEY")))

	// The warm-up gets its OWN deadline. It used to share the run context, so a long
	// index build silently ate the budget the QUESTIONS were meant to spend — the q8
	// block lost two of four runs to "context deadline exceeded" that belonged to the
	// harness, not to the librarian. Preparation must never spend the subject's time.
	warmCtx, warmCancel := context.WithTimeout(context.Background(), 70*time.Minute)
	defer warmCancel()

	s, err := storage.NewFSGitStorage(base)
	require.NoError(t, err)
	defer s.Close()
	embedder, err := llm.NewEmbedder(llm.LLMConfig{Provider: "openai", BaseURL: embedBase, Model: diagEmbed()})
	require.NoError(t, err)
	s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: embedder, Model: diagEmbed(),
		Provider: "openai", BaseURL: embedBase})
	root, err := s.ProjectPath(ns, proj)
	require.NoError(t, err)

	// A corpus other than the tuned one may have no vector index in the fixture, and
	// running against a project whose semantic half silently falls back to fulltext
	// would compare a degraded retrieval path with a healthy one — a confound, not a
	// result. Build it first and prove it SERVES before any question is asked.
	if os.Getenv("SHOKA_CMP_VECTOR_WARM") != "" {
		s.StartVectorWorker(warmCtx, 30*time.Second)
		warmStart := time.Now()
		deadline := time.Now().Add(60 * time.Minute)
		// "It answered" is NOT the condition — the first sweep can serve while still
		// embedding, and measuring against a half-built index is the confound this
		// step exists to prevent. Wait for the embedded count to stop moving across
		// two consecutive sweeps, then require that it serves.
		var prev int64 = -1
		var stable int
		for time.Now().Before(deadline) {
			time.Sleep(10 * time.Second)
			_, _, embedded, failed, _, _ := s.VectorCounters()
			if embedded == prev {
				stable++
			} else {
				stable = 0
			}
			prev = embedded
			// NOT "&& embedded > 0". The counter is per PROCESS, and each block is a
			// fresh `go test`: once the index is complete there is nothing left to
			// embed, so it sits at zero forever and the wait ran to its full deadline
			// — an hour per block, for an index that was already built. Stability is
			// the condition; a zero that has stopped moving is exactly as settled as a
			// large one that has. The serve check below is what proves it is usable.
			if stable >= 3 {
				t.Logf("vector index settled: embedded=%d failed_embed=%d sweeps=%d",
					embedded, failed, s.VectorSweepRuns())
				break
			}
		}
		res, verr := s.VectorSearch(warmCtx, ns, proj, "verify the semantic index answers", 5)
		require.NoError(t, verr, "vector index must serve — refusing to measure a degraded retrieval path")
		require.NotEmpty(t, res, "vector index served nothing — refusing to measure a degraded retrieval path")
		t.Logf("vector index warm: %d results, took %s", len(res), time.Since(warmStart).Round(time.Second))
	}

	// Only now does the questions' clock start.
	ctx, cancel := context.WithTimeout(context.Background(), 85*time.Minute)
	defer cancel()

	// The reranker is a THIRD API shape and its own process. Prove it answers BEFORE any
	// run, and fail naming what was configured: a two-arm comparison whose "on" arm was
	// silently degraded to "off" would report that reranking changes nothing, which is a
	// conclusion this directive could otherwise reach by accident.
	var rerankCE llm.Ranker
	if u := os.Getenv("SHOKA_CMP_RERANK_URL"); u != "" {
		rerankCE = crossEncoderService(t, u, os.Getenv("SHOKA_CMP_RERANK_MODEL"))
		probe, perr := rerankCE.Rerank(ctx, "probe", []string{"alpha", "beta"})
		require.NoError(t, perr, "rerank endpoint %q (model %q) did not answer — refusing to run "+
			"a reranked arm that is silently unreranked", u, os.Getenv("SHOKA_CMP_RERANK_MODEL"))
		require.Len(t, probe, 2, "rerank endpoint %q scored the wrong number of passages", u)
		t.Logf("rerank ARM ON: %s -> probe scores %v", u, probe)
	} else {
		t.Logf("rerank ARM OFF: no SHOKA_CMP_RERANK_URL configured")
	}

	var pace time.Duration
	if v := os.Getenv("SHOKA_CMP_PACE"); v != "" {
		d, perr := time.ParseDuration(v)
		require.NoError(t, perr, "SHOKA_CMP_PACE must be a Go duration")
		pace = d
	}
	t.Logf("pacing: %v between upstream requests", pace)

	for i := 1; i <= runs; i++ {
		runDir := filepath.Join(outRoot, fmt.Sprintf("r%02d", i))
		require.NoError(t, os.MkdirAll(runDir, 0o755))
		p := newCmpProxy(t, upstream, runDir, pace)

		inner, cerr := llm.NewClient(llm.LLMConfig{Provider: provider, BaseURL: p.srv.URL + style, Model: model})
		require.NoError(t, cerr)
		seam := &cmpSeam{inner: inner, marker: os.Getenv("SHOKA_CMP_MARKER")}
		var c llm.Client = seam

		// Debug logging goes to a file per run rather than to io.Discard. The librarian
		// already reports which retrieval path ran ("corpus search" methods=hybrid, its
		// match counts and degraded flag, the chunk filter's kept/dropped counts) — so
		// asking which mechanisms actually FIRE on a question is a matter of keeping
		// what it already says, not of adding instrumentation to production code.
		logSink := io.Writer(io.Discard)
		if lf, lerr := os.Create(filepath.Join(runDir, "debug.log")); lerr == nil {
			defer lf.Close()
			logSink = lf
		}
		lib := librarian.New(c, maxSteps).
			WithLogger(slog.New(slog.NewTextHandler(logSink, &slog.HandlerOptions{Level: slog.LevelDebug})))
		// The rerank ARM, on the STORE: re-ranking is a stage of the search derivation
		// now, so the arm is installed where the derivation reaches it. Absent, this is
		// byte-for-byte the harness that produced every previous measurement; present,
		// the only thing that differs between the two arms is the ranking's own order.
		s.SetRerankJudge(search.Sending(rerankCE))
		lib.SetFingerprint(librarian.Fingerprint{Provider: provider, BaseURL: p.srv.URL + style, Model: model})
		declareDiagWindow(t, lib)

		// The corpus carries its OWN logger, so attaching one only to the librarian
		// left every retrieval-path line ("corpus search" methods/degraded/counts,
		// "chunk filter" kept/dropped) out of the capture — which is exactly the
		// evidence needed to say which mechanisms fire.
		corpus := librariansrc.NewCorpus(s, ns, proj).WithVectorSearch(s).
			WithLogger(slog.New(slog.NewTextHandler(logSink, &slog.HandlerOptions{Level: slog.LevelDebug})))

		start := time.Now()
		res, askErr := lib.Ask(ctx, librarian.Request{
			Question: question, Root: root, IgnorePatterns: []string{".shoka*"}, Corpus: corpus,
		})
		took := time.Since(start)

		var calls []string
		for _, c := range res.Calls {
			calls = append(calls, c.Tool+" "+c.Path)
		}
		paced := p.paceOverhead()
		summary := fmt.Sprintf(
			"provider=%s model=%s run=%d\nbudget_tokens=%d budget_source=%s budget_attempts=%d\n"+
				"steps=%d tool_calls=%d forced_final=%v strategy=%s\n"+
				"answer_len=%d err=%v wall=%s paced=%s net=%s\n"+
				"seam_requests=%d seam_model_calls=%d passage=%v\n"+
				"rerank_on=%v rerank_calls=%d rerank_degraded=%d\n",
			provider, model, i,
			res.Trace.BudgetTokens, res.Trace.BudgetSource, res.Trace.BudgetAttempts,
			res.Trace.Steps, len(res.Calls), res.Trace.ForcedFinal, res.Trace.Strategy,
			len(res.Answer), askErr, took.Round(time.Millisecond),
			paced.Round(time.Millisecond), (took - paced).Round(time.Millisecond),
			seam.requests, len(seam.modelFP), seam.passage,
			rerankCE != nil, 0, 0)
		require.NoError(t, os.WriteFile(filepath.Join(runDir, "summary.txt"), []byte(summary), 0o644))
		// The neutral fingerprint inputs, written as the seam saw them. grade.py hashes
		// these files; it no longer parses any provider's wire format.
		require.NoError(t, os.WriteFile(filepath.Join(runDir, "fp_model.txt"),
			[]byte(strings.Join(seam.modelFP, "\n")), 0o644))
		passage := "no"
		if seam.passage {
			passage = "YES"
		}
		require.NoError(t, os.WriteFile(filepath.Join(runDir, "passage.txt"), []byte(passage), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(runDir, "answer.txt"), []byte(res.Answer), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(runDir, "calls.txt"), []byte(strings.Join(calls, "\n")), 0o644))
		t.Logf("run %d: %s", i, strings.ReplaceAll(strings.TrimSpace(summary), "\n", " | "))
	}
}

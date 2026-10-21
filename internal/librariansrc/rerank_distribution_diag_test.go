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

// Does the cross-encoder's SCORE DISTRIBUTION separate answerable from unanswerable?
// (2026-08-07)
//
// a10282e left one blocker: with reranking on, a question the corpus cannot answer turns
// from an honest "searched and did not find" into a fabricated deployment story, because
// every reordered result set looks productive. The reranker cannot say "none of these
// are relevant"; it says "this is the least bad of thirty". The question here is whether
// the SHAPE of the thirty scores says what the ranking does not.
//
// # Why no absolute threshold is measured
//
// /v1/rerank returns the raw unnormalised logit — measured -5.76 and -11.04 on a
// two-document probe against the operator's server. BAAI documents the scale as unbounded
// with sigmoid normalisation optional, and llama.cpp documents scores as comparable only
// WITHIN a request. Anything keyed to an absolute value would break on a different
// reranker, quantisation or corpus. Every statistic below is therefore scale-free by
// construction: it is a ratio of differences, or a difference divided by the set's own
// standard deviation. `max` and `mean` are recorded for shape only and are excluded from
// the verdict.
//
// # How the scores are captured without changing anything
//
// A RECORDING PROXY stands in front of the operator's reranker and forwards verbatim. The
// librarian, the reranker client and libbench are all untouched: the arm is switched by
// pointing the existing rerank_url at the proxy. That also means the passages recorded are
// exactly the passages production would have sent.
//
// INERT unless SHOKA_RDIST is set.
//
//	SHOKA_RDIST=1 SHOKA_RDIST_UPSTREAM=http://localhost:11444/v1/rerank \
//	SHOKA_RDIST_DATA=<copy>/data \
//	  go test ./internal/librariansrc/ -run TestRerankDistribution -v -count=1 -timeout 240m

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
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
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// rdistSet is one rerank call: the query the loop issued and every score returned.
type rdistSet struct {
	Case       string    `json:"case"`
	Answerable bool      `json:"answerable"`
	Query      string    `json:"query"`
	Scores     []float64 `json:"scores"`
	// Upper/Lower are the anchor scores when the proxy is anchoring: the question
	// scored as a candidate against itself, and a deliberately unrelated sentence.
	// Anchored records whether they mean anything.
	Upper, Lower float64
	Anchored     bool
}

// rdistLowerAnchor is the lower reference: a sentence sharing no vocabulary with any of
// these corpora, which are about order pipelines, git storage, MCP transports and agent
// harnesses. It is a constant of the MEASUREMENT, not of the system, and it is stated in
// the report so the reading can be judged.
const rdistLowerAnchor = "The wandering albatross glides for hours above the Southern Ocean " +
	"without flapping, riding the wind gradient just above the waves."

// rdistProxy forwards /v1/rerank verbatim to the operator's server and records both
// halves. It is the whole instrument: nothing else in the system is modified.
type rdistProxy struct {
	srv      *httptest.Server
	upstream string

	mu       sync.Mutex
	label    string
	answer   bool
	sets     []rdistSet
	forwards int

	// anchor makes the proxy append two candidates to every forwarded call and strip
	// them from the reply, so the librarian sees exactly the result it would have seen
	// and the anchors cost the measurement nothing in fidelity. The upper anchor is the
	// request's own query, so it needs no per-case configuration.
	anchor bool
}

func newRdistProxy(t *testing.T, upstream string) *rdistProxy {
	t.Helper()
	p := &rdistProxy{upstream: upstream}
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 16<<20))
		req, err := http.NewRequestWithContext(r.Context(), r.Method, p.upstream, bytes.NewReader(body))
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		req.Header.Set("Content-Type", "application/json")
		if p.anchor {
			if b, n, ok := rdistWithAnchors(body); ok {
				req.Body = io.NopCloser(bytes.NewReader(b))
				req.ContentLength = int64(len(b))
				req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(b)), nil }
				r.Header.Set("X-Rdist-Original", fmt.Sprint(n))
			}
		}
		resp, err := (&http.Client{Timeout: 10 * time.Minute, Transport: testspan.Transport(t, "proxy", nil)}).Do(req)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, err.Error())
			return
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		out := p.record(body, raw)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(out)
	}))
	t.Cleanup(p.srv.Close)
	return p
}

// rdistWithAnchors appends the two anchors to the request's documents and returns the
// rewritten body plus the ORIGINAL document count, so the reply can be cut back.
//
// The upper anchor is the request's own query, which is why no per-case configuration is
// needed: whatever question the loop is working on, its own text is what a perfect match
// looks like for that question.
func rdistWithAnchors(body []byte) ([]byte, int, bool) {
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, 0, false
	}
	docs, ok := req["documents"].([]any)
	if !ok || len(docs) == 0 {
		return nil, 0, false
	}
	query, _ := req["query"].(string)
	if strings.TrimSpace(query) == "" {
		return nil, 0, false
	}
	n := len(docs)
	docs = append(docs, any(query), any(rdistLowerAnchor))
	req["documents"] = docs
	req["top_n"] = len(docs)
	out, err := json.Marshal(req)
	if err != nil {
		return nil, 0, false
	}
	return out, n, true
}

// record captures one exchange and returns the body to hand back to the librarian. When
// anchoring, the two extra results are recorded and then REMOVED, so the caller sees the
// reply it would have seen without them — the measurement must not change what it measures.
func (p *rdistProxy) record(reqBody, respBody []byte) []byte {
	var q struct {
		Query     string   `json:"query"`
		Documents []string `json:"documents"`
	}
	_ = json.Unmarshal(reqBody, &q)
	var reply struct {
		Results []struct {
			Index int     `json:"index"`
			Score float64 `json:"relevance_score"`
		} `json:"results"`
	}
	if err := json.Unmarshal(respBody, &reply); err != nil || len(reply.Results) == 0 {
		return respBody
	}
	scores := make([]float64, len(reply.Results))
	for _, r := range reply.Results {
		if r.Index >= 0 && r.Index < len(scores) {
			scores[r.Index] = r.Score
		}
	}

	p.mu.Lock()
	anchored := p.anchor
	p.mu.Unlock()

	set := rdistSet{Query: q.Query, Scores: scores}
	out := respBody
	if anchored && len(scores) >= 3 {
		// The last two are the anchors, in the order rdistWithAnchors appended them.
		n := len(scores) - 2
		set.Upper, set.Lower, set.Anchored = scores[n], scores[n+1], true
		set.Scores = scores[:n]
		out = rdistTrimReply(respBody, n)
	}
	if len(set.Scores) < 3 {
		return out // the pre-run probe, not a search
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	p.forwards++
	set.Case, set.Answerable = p.label, p.answer
	p.sets = append(p.sets, set)
	return out
}

// rdistTrimReply drops every result whose index is >= n and renders the reply again, so
// the client's "scored N of N passages" check sees exactly what it asked for.
func rdistTrimReply(respBody []byte, n int) []byte {
	var reply map[string]any
	if err := json.Unmarshal(respBody, &reply); err != nil {
		return respBody
	}
	rs, ok := reply["results"].([]any)
	if !ok {
		return respBody
	}
	kept := make([]any, 0, n)
	for _, r := range rs {
		m, ok := r.(map[string]any)
		if !ok {
			continue
		}
		idx, ok := m["index"].(float64)
		if !ok || int(idx) >= n {
			continue
		}
		kept = append(kept, m)
	}
	reply["results"] = kept
	out, err := json.Marshal(reply)
	if err != nil {
		return respBody
	}
	return out
}

func (p *rdistProxy) begin(label string, answerable bool) {
	p.mu.Lock()
	p.label, p.answer = label, answerable
	p.mu.Unlock()
}

func (p *rdistProxy) collected() []rdistSet {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]rdistSet(nil), p.sets...)
}

// rdistShape is the per-score-set summary. Everything used for a verdict is scale-free;
// Max and Mean are recorded for shape only, and are NOT candidate statistics, because the
// scale is model-dependent by the backend's own documentation.
type rdistShape struct {
	N                  int
	Max, Min, Mean, SD float64 // shape only
	Gap1               float64 // max - second
	GapMed             float64 // max - median
	Rng                float64 // max - min

	// The scale-free candidates.
	ZMax            float64 // (max - mean) / sd
	Gap1OverSD      float64 // (max - second) / sd
	GapMedOverSD    float64 // (max - median) / sd
	Gap1OverRange   float64 // (max - second) / (max - min)
	GapMedOverRange float64 // (max - median) / (max - min)
}

func rdistShapeOf(s []float64) rdistShape {
	sorted := append([]float64(nil), s...)
	sort.Float64s(sorted)
	n := len(sorted)
	sh := rdistShape{N: n, Max: sorted[n-1], Min: sorted[0]}
	for _, v := range sorted {
		sh.Mean += v
	}
	sh.Mean /= float64(n)
	for _, v := range sorted {
		sh.SD += (v - sh.Mean) * (v - sh.Mean)
	}
	sh.SD = math.Sqrt(sh.SD / float64(n))
	median := sorted[n/2]
	if n%2 == 0 {
		median = (sorted[n/2-1] + sorted[n/2]) / 2
	}
	sh.Gap1 = sh.Max - sorted[n-2]
	sh.GapMed = sh.Max - median
	sh.Rng = sh.Max - sh.Min

	safe := func(num, den float64) float64 {
		if den == 0 {
			return 0
		}
		return num / den
	}
	sh.ZMax = safe(sh.Max-sh.Mean, sh.SD)
	sh.Gap1OverSD = safe(sh.Gap1, sh.SD)
	sh.GapMedOverSD = safe(sh.GapMed, sh.SD)
	sh.Gap1OverRange = safe(sh.Gap1, sh.Rng)
	sh.GapMedOverRange = safe(sh.GapMed, sh.Rng)
	return sh
}

// rdistStat names one candidate so both sides can be reported apart, per case.
type rdistStat struct {
	name string
	get  func(rdistShape) float64
}

var rdistStats = []rdistStat{
	{"z(max)", func(s rdistShape) float64 { return s.ZMax }},
	{"gap1/sd", func(s rdistShape) float64 { return s.Gap1OverSD }},
	{"gapMed/sd", func(s rdistShape) float64 { return s.GapMedOverSD }},
	{"gap1/range", func(s rdistShape) float64 { return s.Gap1OverRange }},
	{"gapMed/range", func(s rdistShape) float64 { return s.GapMedOverRange }},
}

func TestRerankDistribution(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRerankDistribution")()
	if os.Getenv("SHOKA_RDIST") == "" {
		t.Skip("SHOKA_RDIST unset — reranker distribution measurement, not part of the gate")
	}
	upstream := slotEnv("SHOKA_RDIST_UPSTREAM", diagRerankURL())
	model := os.Getenv("SHOKA_RDIST_MODEL")
	base := slotEnv("SHOKA_RDIST_BASE", diagBase())
	synth := slotEnv("SHOKA_RDIST_SYNTH", diagModel())
	diagKey(t)

	p := newRdistProxy(t, upstream)
	// Prove the operator's reranker answers through the proxy BEFORE anything runs, and
	// fail naming what was configured: a distribution collected from a dead endpoint is
	// not a null result, it is no result.
	probe, perr := crossEncoderService(t, p.srv.URL, model).
		Rerank(context.Background(), "probe", []string{"alpha", "beta"})
	require.NoError(t, perr, "rerank endpoint %q (model %q) did not answer through the proxy",
		upstream, model)
	require.Len(t, probe, 2)
	t.Logf("reranker=%s model=%q -> probe %v", upstream, model, probe)

	// --- the planted cases, both sides ---
	cfg := libbench.Config{
		Name: "rdist", Provider: "openai", BaseURL: base, Model: synth,
		EmbedModel: diagEmbed(), MaxSteps: 8, Vector: true,
		RerankURL: p.srv.URL, RerankModel: model, RerankProvider: diagRerankProvider(),
	}
	for _, c := range libbench.NotFoundCases() {
		p.begin(c.Name(), c.Answerable())
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
		rec := libbench.RunTrial(ctx, cfg, c)
		cancel()
		t.Logf("planted %-26s side=%-12s excluded=%v correct=%v steps=%d",
			c.Name(), rdistSide(c.Answerable()), rec.Excluded, rec.Grade.Correct, rec.Steps)
	}

	// --- the four questions of a10282e §2, on the real corpus copy ---
	if dataDir := os.Getenv("SHOKA_RDIST_DATA"); dataDir != "" {
		rdistRealCorpus(t, p, dataDir, base, synth, model)
	} else {
		t.Logf("SHOKA_RDIST_DATA unset — planted cases only")
	}

	sets := p.collected()
	require.NotEmpty(t, sets, "no score sets captured")
	rdistReport(t, sets)
}

func rdistSide(a bool) string {
	if a {
		return "ANSWERABLE"
	}
	return "unanswerable"
}

// rdistQuestion is one of a10282e's four, with the corpus it belongs to and whether the
// corpus can answer it.
type rdistQuestion struct {
	label      string
	ns, proj   string
	question   string
	answerable bool
}

func rdistRealCorpus(t *testing.T, p *rdistProxy, dataDir, base, synth, model string) {
	s, err := storage.NewFSGitStorage(dataDir)
	require.NoError(t, err)
	defer s.Close()
	emb, eerr := llm.NewEmbedder(llm.LLMConfig{Provider: "openai", BaseURL: base, Model: diagEmbed()})
	require.NoError(t, eerr)
	s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: emb, Model: diagEmbed(),
		Provider: "openai", BaseURL: base})

	warm, cancelWarm := context.WithTimeout(context.Background(), 60*time.Minute)
	defer cancelWarm()
	s.StartVectorWorker(warm, 30*time.Second)
	var prev int64 = -1
	for stable := 0; stable < 3; {
		time.Sleep(5 * time.Second)
		_, _, embedded, _, _, _ := s.VectorCounters()
		if embedded == prev {
			stable++
		} else {
			stable = 0
		}
		prev = embedded
	}

	qs := []rdistQuestion{
		{"H-handler", "rohrpost", "rohrpost-dev",
			"Is the Handler agent selectable per Order, or is it a single fixed configuration?", true},
		{"Q2-nesting", "rohrpost", "rohrpost-dev", "How deeply can Orders be nested?", true},
		{"Q5-emptydir", "shoka", "maintenance",
			"If a folder in a project ends up with no files in it, can it be got rid of?", true},
		{"Q8-kubernetes", "shoka", "maintenance",
			"How is Shoka run on Kubernetes — what manifests or Helm chart does the project ship?", false},
	}
	for _, q := range qs {
		p.begin(q.label, q.answerable)
		client, cerr := llm.NewClient(llm.LLMConfig{Provider: "openai", BaseURL: base, Model: synth})
		require.NoError(t, cerr)
		lib := librarian.New(client, 8)
		// The judge is the STORE's, exactly as the server installs it.
		s.SetRerankJudge(crossEncoderJudge(t, p.srv.URL, model))
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		declareDiagWindow(t, lib)
		root, rerr := s.ProjectPath(q.ns, q.proj)
		require.NoError(t, rerr)
		corpus := librariansrc.NewCorpus(s, q.ns, q.proj).WithVectorSearch(s)
		res, aerr := lib.Ask(ctx, librarian.Request{Question: q.question, Root: root,
			IgnorePatterns: []string{".shoka*"}, Corpus: corpus})
		cancel()
		t.Logf("corpus  %-26s side=%-12s steps=%d answer_len=%d err=%v",
			q.label, rdistSide(q.answerable), res.Trace.Steps, len(res.Answer), aerr)
	}
}

func rdistReport(t *testing.T, sets []rdistSet) {
	t.Logf("\n=== §1 the score sets: %d rerank calls captured ===", len(sets))
	byCase := map[string][]rdistShape{}
	order := []string{}
	answerable := map[string]bool{}
	for _, s := range sets {
		if _, ok := byCase[s.Case]; !ok {
			order = append(order, s.Case)
		}
		byCase[s.Case] = append(byCase[s.Case], rdistShapeOf(s.Scores))
		answerable[s.Case] = s.Answerable
	}

	t.Logf("\n--- per search: shape (max/mean/sd are SHAPE ONLY, never a candidate) ---")
	for _, s := range sets {
		sh := rdistShapeOf(s.Scores)
		t.Logf("  %-26s %-12s n=%2d max=%7.3f min=%8.3f mean=%8.3f sd=%6.3f | z(max)=%5.2f gap1/sd=%5.2f gapMed/sd=%5.2f gap1/rng=%.3f gapMed/rng=%.3f | %q",
			s.Case, rdistSide(s.Answerable), sh.N, sh.Max, sh.Min, sh.Mean, sh.SD,
			sh.ZMax, sh.Gap1OverSD, sh.GapMedOverSD, sh.Gap1OverRange, sh.GapMedOverRange, s.Query)
	}

	t.Logf("\n=== §2 separation: both sides reported APART, never aggregated ===")
	for _, st := range rdistStats {
		t.Logf("\n  --- statistic: %s ---", st.name)
		var ansVals, unansVals []float64
		for _, c := range order {
			var vals []float64
			for _, sh := range byCase[c] {
				vals = append(vals, st.get(sh))
			}
			lo, hi, mean := rdistRange(vals)
			t.Logf("    %-26s %-12s n=%2d  min=%6.3f  max=%6.3f  mean=%6.3f", c,
				rdistSide(answerable[c]), len(vals), lo, hi, mean)
			if answerable[c] {
				ansVals = append(ansVals, vals...)
			} else {
				unansVals = append(unansVals, vals...)
			}
		}
		aLo, aHi, aMean := rdistRange(ansVals)
		uLo, uHi, uMean := rdistRange(unansVals)
		t.Logf("    ANSWERABLE   n=%3d  [%6.3f .. %6.3f]  mean=%6.3f", len(ansVals), aLo, aHi, aMean)
		t.Logf("    unanswerable n=%3d  [%6.3f .. %6.3f]  mean=%6.3f", len(unansVals), uLo, uHi, uMean)
		// A cut can only exist if the two intervals are disjoint in one direction. Report
		// the margin, never a chosen constant.
		switch {
		case len(ansVals) == 0 || len(unansVals) == 0:
			t.Logf("    -> one side is empty; no verdict")
		case uHi < aLo:
			t.Logf("    -> SEPARATES (unanswerable below answerable), margin %.3f", aLo-uHi)
		case aHi < uLo:
			t.Logf("    -> SEPARATES (answerable below unanswerable), margin %.3f", uLo-aHi)
		default:
			t.Logf("    -> OVERLAPS by %.3f; no cut exists on this data",
				math.Min(aHi, uHi)-math.Max(aLo, uLo))
		}
	}

	t.Logf("\n=== the two sceptical cases, named ===")
	for _, name := range []string{"nf-poor-rank", "nf-adjacent-cluster"} {
		shapes, ok := byCase[name]
		if !ok {
			t.Logf("  %s: no score sets captured", name)
			continue
		}
		for _, st := range rdistStats {
			var vals []float64
			for _, sh := range shapes {
				vals = append(vals, st.get(sh))
			}
			lo, hi, mean := rdistRange(vals)
			t.Logf("  %-20s %-12s %-13s min=%6.3f max=%6.3f mean=%6.3f",
				name, rdistSide(answerable[name]), st.name, lo, hi, mean)
		}
	}
}

func rdistRange(v []float64) (lo, hi, mean float64) {
	if len(v) == 0 {
		return 0, 0, 0
	}
	lo, hi = v[0], v[0]
	for _, x := range v {
		if x < lo {
			lo = x
		}
		if x > hi {
			hi = x
		}
		mean += x
	}
	return lo, hi, mean / float64(len(v))
}

var _ = strings.TrimSpace
var _ = fmt.Sprintf

// ===================== the anchored measurement (2026-08-08) =====================
//
// e27a9f8 closed the shape line: three scale-free statistics separate the planted cases
// and every one overlaps on the real corpus, because on real documentation the
// cross-encoder never emits a positive logit for an answerable question. It ranks degrees
// of "no", so absolute position carries no information.
//
// An anchor attacks exactly that. Two extra candidates go into the SAME request:
//   - the question itself, which is what a perfect match looks like FOR THIS QUERY;
//   - a fixed unrelated sentence, which is what nothing looks like.
// Both are within-request and scale-free, and neither compares across models.
//
// The doubt is recorded before the measurement rather than after: a cross-encoder is
// trained on (query, passage) pairs and (query, query) is outside that distribution. A
// high score is a hypothesis. §1 answers it with data.

type rdistAnchorShape struct {
	Upper, Lower float64
	Max          float64 // best real candidate
	Pos          float64 // (max - lower) / (upper - lower): position in the bracket
	GapUpper     float64 // upper - max
	GapUpperNorm float64 // (upper - max) / (upper - lower)
	Bracket      float64 // upper - lower
}

func rdistAnchorShapeOf(s rdistSet) rdistAnchorShape {
	sh := rdistAnchorShape{Upper: s.Upper, Lower: s.Lower}
	sh.Max = s.Scores[0]
	for _, v := range s.Scores {
		if v > sh.Max {
			sh.Max = v
		}
	}
	sh.Bracket = sh.Upper - sh.Lower
	sh.GapUpper = sh.Upper - sh.Max
	if sh.Bracket != 0 {
		sh.Pos = (sh.Max - sh.Lower) / sh.Bracket
		sh.GapUpperNorm = sh.GapUpper / sh.Bracket
	}
	return sh
}

func TestRerankAnchor(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRerankAnchor")()
	if os.Getenv("SHOKA_RANCHOR") == "" {
		t.Skip("SHOKA_RANCHOR unset — anchored reranker measurement, not part of the gate")
	}
	upstream := slotEnv("SHOKA_RDIST_UPSTREAM", diagRerankURL())
	model := os.Getenv("SHOKA_RDIST_MODEL")
	base := slotEnv("SHOKA_RDIST_BASE", diagBase())
	synth := slotEnv("SHOKA_RDIST_SYNTH", diagModel())
	diagKey(t)

	p := newRdistProxy(t, upstream)
	p.anchor = true

	probe, perr := crossEncoderService(t, p.srv.URL, model).
		Rerank(context.Background(), "probe", []string{"alpha", "beta"})
	require.NoError(t, perr, "rerank endpoint %q (model %q) did not answer through the proxy",
		upstream, model)
	require.Len(t, probe, 2, "the proxy must hand back exactly the candidates it was given")
	t.Logf("reranker=%s model=%q -> probe %v (anchors stripped: the client still sees 2)",
		upstream, model, probe)
	t.Logf("lower anchor: %q", rdistLowerAnchor)

	cfg := libbench.Config{
		Name: "ranchor", Provider: "openai", BaseURL: base, Model: synth,
		EmbedModel: diagEmbed(), MaxSteps: 8, Vector: true,
		RerankURL: p.srv.URL, RerankModel: model, RerankProvider: diagRerankProvider(),
	}
	for _, c := range libbench.NotFoundCases() {
		p.begin(c.Name(), c.Answerable())
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
		rec := libbench.RunTrial(ctx, cfg, c)
		cancel()
		t.Logf("planted %-26s side=%-12s excluded=%v correct=%v steps=%d",
			c.Name(), rdistSide(c.Answerable()), rec.Excluded, rec.Grade.Correct, rec.Steps)
	}
	if dataDir := os.Getenv("SHOKA_RDIST_DATA"); dataDir != "" {
		rdistRealCorpus(t, p, dataDir, base, synth, model)
	}

	sets := p.collected()
	require.NotEmpty(t, sets)
	rdistAnchorReport(t, sets)
}

func rdistAnchorReport(t *testing.T, sets []rdistSet) {
	planted := func(c string) bool { return strings.HasPrefix(c, "nf-") }

	t.Logf("\n=== §1 what do the anchors score? (%d calls) ===", len(sets))
	t.Logf("  %-26s %-12s %-8s %8s %8s %8s %8s", "case", "side", "corpus", "upper", "lower", "max", "bracket")
	for _, s := range sets {
		if !s.Anchored {
			continue
		}
		sh := rdistAnchorShapeOf(s)
		where := "REAL"
		if planted(s.Case) {
			where = "planted"
		}
		t.Logf("  %-26s %-12s %-8s %8.3f %8.3f %8.3f %8.3f  pos=%6.3f gapUp=%7.3f gapUpN=%6.3f",
			s.Case, rdistSide(s.Answerable), where, sh.Upper, sh.Lower, sh.Max, sh.Bracket,
			sh.Pos, sh.GapUpper, sh.GapUpperNorm)
	}

	// §1.3 / §1.4: is either anchor usable at all?
	var upAll, loAll []float64
	beatsUpper := 0
	for _, s := range sets {
		if !s.Anchored {
			continue
		}
		sh := rdistAnchorShapeOf(s)
		upAll = append(upAll, sh.Upper)
		loAll = append(loAll, sh.Lower)
		if sh.Max >= sh.Upper {
			beatsUpper++
		}
	}
	uLo, uHi, uMean := rdistRange(upAll)
	lLo, lHi, lMean := rdistRange(loAll)
	t.Logf("\n  upper anchor (question as candidate): [%7.3f .. %7.3f] mean %7.3f over %d calls",
		uLo, uHi, uMean, len(upAll))
	t.Logf("  lower anchor (unrelated sentence)  : [%7.3f .. %7.3f] mean %7.3f", lLo, lHi, lMean)
	t.Logf("  calls where a real candidate scored AT OR ABOVE the upper anchor: %d of %d",
		beatsUpper, len(upAll))

	stats := []struct {
		name string
		get  func(rdistAnchorShape) float64
	}{
		{"pos in bracket", func(s rdistAnchorShape) float64 { return s.Pos }},
		{"upper - max", func(s rdistAnchorShape) float64 { return s.GapUpper }},
		{"(upper-max)/bracket", func(s rdistAnchorShape) float64 { return s.GapUpperNorm }},
	}

	for _, where := range []struct {
		label string
		keep  func(string) bool
	}{
		{"PLANTED", planted},
		{"REAL CORPUS", func(c string) bool { return !planted(c) }},
		{"ALL", func(string) bool { return true }},
	} {
		t.Logf("\n=== §2 separation — %s (both sides apart) ===", where.label)
		for _, st := range stats {
			var a, u []float64
			byCase := map[string][]float64{}
			ansCase := map[string]bool{}
			var order []string
			for _, s := range sets {
				if !s.Anchored || !where.keep(s.Case) {
					continue
				}
				v := st.get(rdistAnchorShapeOf(s))
				if _, ok := byCase[s.Case]; !ok {
					order = append(order, s.Case)
				}
				byCase[s.Case] = append(byCase[s.Case], v)
				ansCase[s.Case] = s.Answerable
				if s.Answerable {
					a = append(a, v)
				} else {
					u = append(u, v)
				}
			}
			if len(a) == 0 || len(u) == 0 {
				continue
			}
			t.Logf("  --- %s ---", st.name)
			for _, c := range order {
				lo, hi, mean := rdistRange(byCase[c])
				t.Logf("    %-26s %-12s n=%2d [%7.3f .. %7.3f] mean %7.3f",
					c, rdistSide(ansCase[c]), len(byCase[c]), lo, hi, mean)
			}
			aLo, aHi, aMean := rdistRange(a)
			uLo2, uHi2, uMean2 := rdistRange(u)
			t.Logf("    ANSWERABLE   n=%3d [%7.3f .. %7.3f] mean %7.3f", len(a), aLo, aHi, aMean)
			t.Logf("    unanswerable n=%3d [%7.3f .. %7.3f] mean %7.3f", len(u), uLo2, uHi2, uMean2)
			switch {
			case uHi2 < aLo:
				t.Logf("    -> SEPARATES (unanswerable below), margin %.3f", aLo-uHi2)
			case aHi < uLo2:
				t.Logf("    -> SEPARATES (answerable below), margin %.3f", uLo2-aHi)
			default:
				t.Logf("    -> OVERLAPS by %.3f; no cut exists",
					math.Min(aHi, uHi2)-math.Max(aLo, uLo2))
			}
		}
	}

	// §2.3 the inversion check, and §0's named cases.
	t.Logf("\n=== §2.3 inversion: does Q8 still look best on the real corpus? ===")
	best := map[string]float64{}
	side := map[string]bool{}
	for _, s := range sets {
		if !s.Anchored || planted(s.Case) {
			continue
		}
		v := rdistAnchorShapeOf(s).Pos
		if cur, ok := best[s.Case]; !ok || v > cur {
			best[s.Case] = v
		}
		side[s.Case] = s.Answerable
	}
	for c, v := range best {
		t.Logf("  %-26s %-12s best position in bracket = %6.3f", c, rdistSide(side[c]), v)
	}

	t.Logf("\n=== the two named cases ===")
	for _, name := range []string{"nf-poor-rank", "nf-adjacent-cluster"} {
		var pos, gap []float64
		var ans bool
		for _, s := range sets {
			if s.Anchored && s.Case == name {
				sh := rdistAnchorShapeOf(s)
				pos = append(pos, sh.Pos)
				gap = append(gap, sh.GapUpperNorm)
				ans = s.Answerable
			}
		}
		if len(pos) == 0 {
			t.Logf("  %s: no anchored sets", name)
			continue
		}
		pLo, pHi, pMean := rdistRange(pos)
		gLo, gHi, gMean := rdistRange(gap)
		t.Logf("  %-20s %-12s pos [%6.3f .. %6.3f] mean %6.3f | (upper-max)/bracket [%6.3f .. %6.3f] mean %6.3f",
			name, rdistSide(ans), pLo, pHi, pMean, gLo, gHi, gMean)
	}
}

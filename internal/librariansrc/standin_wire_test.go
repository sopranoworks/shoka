package librariansrc_test

// WHERE THE WAIT IN THIS FILE COMES FROM.
//
// DERIVED. Every endpoint here is an httptest server on 127.0.0.1:0 started by the test, so a
// request is answered in this process; no model is involved and nothing is dialled outside it.
// The one loop that waits (awaitEmbedded) polls the vector worker's own counter against a
// deadline of 60 s - the same ceiling the ladder row uses for the same counter - and a
// timeout here means the worker did not deliver the vectors it was handed, not a slow model.

// SHOKA'S PART OF THE THREE LADDER ROWS, in the ordinary suite.
//
// The three ladder rows (testdata/ladder.yaml) measure how particular models behave: where
// nomic's geometry puts a document, which subject moves between routes under it, what a ranking
// model says of six passages. Those are measurements and run in the live scope on the
// operator's machine. What each row ALSO checks, and is Shoka's own, is that the wires are spoken
// correctly and the answers arrive: a request is sent in the wire's shape, the reply is parsed,
// vectors reach the index and the fused route, the cross-encoder's scores become the order, a
// failure degrades and says why. Those are checked here, against a stand-in HTTP server that
// speaks the two wires, through the same clients and the same storage seams the rows use
// (llm.NewEmbedder, libbench.RankingService, storage's vector worker and hybrid search).
//
//	row 1  TestSearch_SemanticMatch_Integration
//	       Shoka's part:  TestStandInWire_EmbeddingsReachASearchSharingNoWord
//	       model's part:  that "how to bake a dessert" lands near a chocolate-cake recipe.
//	row 2  TestLibrarianGate_CrossEncoderOrderIsItsScoresOrder
//	       Shoka's part:  TestStandInWire_RerankScoresBecomeTheOrder
//	       model's part:  what the ranking model scores six passages.
//	row 3  TestLibrarianGate_SubjectReachOnTheFusedRoute
//	       Shoka's part:  TestStandInWire_TheFusedRouteIsTheWiresVectorsNotAnotherSet,
//	                      TestStandInWire_ABrokenEndpointDegradesAndSaysWhy
//	       model's part:  which subject moves between routes with nomic's geometry.
//
// The vectors and the scores below are the test's own choice, so the expected result is known.
// None of it says anything about a model.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/librariansrc"
	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/internal/storage/storagetest"
	"github.com/sopranoworks/shoka/pkg/librarian/livegate"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/search"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

const (
	wireEmbedModel  = "wire-embed-model"
	wireRerankModel = "wire-rerank-model"
)

// wireRequest is one request the stand-in received.
type wireRequest struct {
	method string
	path   string
	auth   string
	body   map[string]any
}

// embeddingsStandIn speaks POST /v1/embeddings in the OpenAI shape: {model, input: string |
// [string]} in, {data: [{index, embedding}]} out, one datum per input. The vector of a text is
// whatever vec says.
type embeddingsStandIn struct {
	srv  *httptest.Server
	mu   sync.Mutex
	reqs []wireRequest
	// status, when non-zero, is what every request is answered with instead (a body that says
	// why), so a test can make the endpoint fail.
	status int
	// hold, when set, is what a request waits on before it is answered (or until the client gives
	// up on it), so a test can have the vector worker certainly in the middle of a request. Only a
	// request carrying holdIf is held: the store probes the endpoint synchronously when it is
	// configured, and holding that would stall the configuration itself for the probe's ceiling.
	hold   chan struct{}
	holdIf string
}

func newEmbeddingsStandIn(t *testing.T, vec func(text string) []float64) *embeddingsStandIn {
	t.Helper()
	e := &embeddingsStandIn{}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/embeddings", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		e.mu.Lock()
		e.reqs = append(e.reqs, wireRequest{method: r.Method, path: r.URL.Path, auth: r.Header.Get("Authorization"), body: body})
		status, hold := e.status, e.hold
		e.mu.Unlock()
		if hold != nil && strings.Contains(fmt.Sprint(body["input"]), e.holdIf) {
			select {
			case <-hold:
			case <-r.Context().Done():
				return
			}
		}
		if status != 0 {
			http.Error(w, `{"error":{"message":"stand-in: embeddings refused"}}`, status)
			return
		}
		var inputs []string
		switch v := body["input"].(type) {
		case string:
			inputs = []string{v}
		case []any:
			for _, x := range v {
				s, _ := x.(string)
				inputs = append(inputs, s)
			}
		}
		data := make([]map[string]any, 0, len(inputs))
		for i, in := range inputs {
			data = append(data, map[string]any{"object": "embedding", "index": i, "embedding": vec(in)})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "model": body["model"], "data": data})
	})
	e.srv = httptest.NewServer(mux)
	t.Cleanup(e.srv.Close)
	return e
}

// baseURL is shaped like the configuration's base_url: the version prefix is part of it and the
// client appends /embeddings.
func (e *embeddingsStandIn) baseURL() string { return e.srv.URL + "/v1" }

func (e *embeddingsStandIn) requests() []wireRequest {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]wireRequest(nil), e.reqs...)
}

func (e *embeddingsStandIn) setStatus(s int) {
	e.mu.Lock()
	e.status = s
	e.mu.Unlock()
}

// inputs is every text that crossed the wire, in arrival order.
func (e *embeddingsStandIn) inputs() []string {
	var out []string
	for _, r := range e.requests() {
		switch v := r.body["input"].(type) {
		case string:
			out = append(out, v)
		case []any:
			for _, x := range v {
				s, _ := x.(string)
				out = append(out, s)
			}
		}
	}
	return out
}

func (e *embeddingsStandIn) embedder(t *testing.T) llm.Embedder {
	t.Helper()
	// The client needs a credential to be well-formed and a local endpoint ignores it. This
	// arranges no condition that permits a skip; it is the same placeholder the llm package's own
	// wire tests supply.
	t.Setenv("OPENAI_API_KEY", "stand-in")
	em, err := llm.NewEmbedder(llm.LLMConfig{Provider: llm.ProviderOpenAI, BaseURL: e.baseURL(), Model: wireEmbedModel})
	require.NoError(t, err)
	return em
}

// rerankStandIn speaks POST /v1/rerank in the shape the cross-encoder provider speaks:
// {query, documents, top_n, model?} in, {results: [{index, relevance_score}]} out. The score of
// a document is whatever scoreOf says of its text, looked up by text so the expectation does
// not depend on the order requests arrive in.
type rerankStandIn struct {
	srv  *httptest.Server
	mu   sync.Mutex
	reqs []wireRequest
	// scoreOf is read under mu; set it before the search that should use it.
	scoreOf map[string]float64
	status  int
}

func newRerankStandIn(t *testing.T) *rerankStandIn {
	t.Helper()
	rs := &rerankStandIn{scoreOf: map[string]float64{}}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/rerank", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		rs.mu.Lock()
		rs.reqs = append(rs.reqs, wireRequest{method: r.Method, path: r.URL.Path, auth: r.Header.Get("Authorization"), body: body})
		status := rs.status
		docs, _ := body["documents"].([]any)
		results := make([]map[string]any, 0, len(docs))
		for i, d := range docs {
			s, _ := d.(string)
			results = append(results, map[string]any{"index": i, "relevance_score": rs.scoreOf[s]})
		}
		rs.mu.Unlock()
		if status != 0 {
			http.Error(w, `{"error":"stand-in: rerank refused"}`, status)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
	})
	rs.srv = httptest.NewServer(mux)
	t.Cleanup(rs.srv.Close)
	return rs
}

// url is shaped like the configuration's rerank_url: the whole address, path included.
func (rs *rerankStandIn) url() string { return rs.srv.URL + "/v1/rerank" }

func (rs *rerankStandIn) requests() []wireRequest {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	return append([]wireRequest(nil), rs.reqs...)
}

func (rs *rerankStandIn) setScores(m map[string]float64) {
	rs.mu.Lock()
	rs.scoreOf = m
	rs.mu.Unlock()
}

func (rs *rerankStandIn) setStatus(s int) {
	rs.mu.Lock()
	rs.status = s
	rs.mu.Unlock()
}

// awaitEmbedded waits until the store's vector worker has embedded n documents' chunks.
func awaitEmbedded(t *testing.T, s *storage.FSGitStorage, n int64) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for {
		_, _, done, failed, _, _ := s.VectorCounters()
		if done >= n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timeout waiting for embeddings: embedded=%d failed=%d, wanted %d", done, failed, n)
		}
		// DERIVED. The resolution of the deadline above, not a wait: how late the loop can notice
		// the counter moved. 50 ms is a fraction of the 60 s it polls and 600 times
		// testspan.InProcessLatency, so it cannot spin and the deadline is what decides.
		time.Sleep(50 * time.Millisecond)
	}
}

func newWireStore(t *testing.T, project string) *storage.FSGitStorage {
	t.Helper()
	s, err := storage.NewFSGitStorage(t.TempDir())
	require.NoError(t, err, "NewFSGitStorage")
	t.Cleanup(func() { _ = s.Close() })
	require.NoError(t, s.CreateProject("ns", project), "CreateProject")
	return s
}

func writeDocs(t *testing.T, s *storage.FSGitStorage, project string, docs map[string]string) {
	t.Helper()
	for path, content := range docs {
		_, err := s.WriteFileVersioned("ns", project, path, content, "")
		require.NoError(t, err, path)
	}
	if !s.WaitForWAL(storage.WALDrainCeiling) {
		t.Fatal("WAL drain")
	}
}

// ---------------------------------------------------------------------------------------------
// Row 1, Shoka's part: the embeddings wire, the vector worker, the index, the corpus search.
// ---------------------------------------------------------------------------------------------

// The query shares NO word with the cooking document, so the term route cannot return it; what
// returns it is a vector that crossed the wire, was stored by the worker under the document, and
// was found by the query's vector. The stand-in puts "sweet" and the recipe in one direction and
// the other two documents in two others.
func TestStandInWire_EmbeddingsReachASearchSharingNoWord(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestStandInWire_EmbeddingsReachASearchSharingNoWord")()

	vec := func(text string) []float64 {
		l := strings.ToLower(text)
		switch {
		case strings.Contains(l, "chocolate cake"), strings.Contains(l, "sweet"):
			return []float64{1, 0, 0}
		case strings.Contains(l, "goroutines"):
			return []float64{0, 1, 0}
		default:
			return []float64{0, 0, 1}
		}
	}
	emb := newEmbeddingsStandIn(t, vec)
	embedder := emb.embedder(t)

	s := newWireStore(t, "proj")
	docs := map[string]string{
		"cooking.md":     "Recipe for chocolate cake: mix flour, sugar, cocoa, eggs, and butter. Bake at 350F for 30 minutes.",
		"programming.md": "Go's goroutines provide lightweight concurrency. Use channels for communication between goroutines.",
		"gardening.md":   "Plant tomatoes in spring after the last frost. Water regularly and provide full sunlight.",
	}
	writeDocs(t, s, "proj", docs)
	s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: embedder, Model: wireEmbedModel})
	storagetest.StartVectorWorker(t, s, 0)
	// The first writes happened before the configuration; write again so each is vectorised.
	writeDocs(t, s, "proj", docs)
	awaitEmbedded(t, s, int64(len(docs)))

	const query = "something sweet after dinner"
	corpus := librariansrc.NewCorpus(s, "ns", "proj").WithVectorSearch(s)
	hits, err := corpus.Search(context.Background(), query, 10)
	require.NoError(t, err)
	var paths []string
	for _, h := range hits {
		paths = append(paths, h.Path)
	}
	require.Contains(t, paths, "cooking.md",
		"the query shares no word with the recipe, so only a vector that crossed the embeddings wire can return it")
	require.Equal(t, "cooking.md", paths[0], "the document whose vector is nearest is first")

	// The wire's shape, as the client spoke it.
	reqs := emb.requests()
	require.NotEmpty(t, reqs, "the stand-in saw no embeddings request")
	for _, r := range reqs {
		require.Equal(t, http.MethodPost, r.method)
		require.Equal(t, "/v1/embeddings", r.path)
		require.Equal(t, wireEmbedModel, r.body["model"], "the configured model name is sent")
		require.NotEmpty(t, r.auth, "the client sends its bearer header")
	}
	in := emb.inputs()
	require.Contains(t, in, query, "the query itself was embedded")
	joined := strings.Join(in, "\n")
	for p, content := range docs {
		require.Contains(t, joined, strings.SplitN(content, ".", 2)[0], "the text of %s was embedded", p)
	}
}

// ---------------------------------------------------------------------------------------------
// Row 2, Shoka's part: the rerank wire and the scores becoming the order.
// ---------------------------------------------------------------------------------------------

func TestStandInWire_RerankScoresBecomeTheOrder(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestStandInWire_RerankScoresBecomeTheOrder")()

	rr := newRerankStandIn(t)
	ce := crossEncoderService(t, rr.url(), wireRerankModel)

	s := newWireStore(t, "rerankwire")
	docs := map[string]string{
		"notes/lunch.md":        "The cafeteria rotates its lunch menu weekly, repository of soups and layout of trays decided by the kitchen.",
		"notes/colours.md":      "The office walls are painted in bare neutral colours, stored decision from the facilities survey.",
		"notes/travel.md":       "Travel bookings are stored in the shared calendar, and the layout of the itinerary is decided per trip.",
		"notes/naming.md":       "Service naming follows the repository conventions; a bare name is rejected by the linter.",
		"notes/backup.md":       "Backups are stored nightly; the repository layout of the backup volume is decided by the operators.",
		"design/repo-layout.md": "GitCote repositories are stored bare, and that is decided in the storage layer's repository layout, documented here.",
	}
	writeDocs(t, s, "rerankwire", docs)
	s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: gateTFEmbedder{dims: 256}, Model: "gate-tf-256"})
	storagetest.StartVectorWorker(t, s, 0)
	const question = "Are GitCote repositories stored bare, and where is that decided?"

	deadline := time.Now().Add(60 * time.Second)
	var before storage.HybridSearchResult
	for {
		var err error
		before, err = s.SearchFilesHybrid(context.Background(), "ns", "rerankwire", question, "content", 10, "", "")
		require.NoError(t, err)
		if !before.Degraded {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the offline vector index did not become ready")
		}
		time.Sleep(50 * time.Millisecond) // DERIVED: the resolution of the deadline above, as in awaitEmbedded
	}
	pre := matchPaths(before.Matches)
	require.GreaterOrEqual(t, len(pre), 4, "enough rows for an order to be a subject at all")

	// The judge's verdicts, chosen: the pre-judge order REVERSED, so the last candidate is
	// scored highest. The order out of the door must then differ from retrieval's.
	byPath := map[string]string{}
	for p, c := range docs {
		byPath[p] = c
	}
	scoreByText := map[string]float64{}
	wantScores := make([]float64, len(pre))
	for i, p := range pre {
		wantScores[i] = float64(i) / 10 // later place, higher score
		scoreByText[byPath[p]] = wantScores[i]
	}
	rr.setScores(scoreByText)

	rec := &recordingCrossEncoder{ce: ce}
	s.SetRerankJudge(search.Sending(rec))
	defer s.SetRerankJudge(nil)

	after, err := s.SearchFilesHybrid(context.Background(), "ns", "rerankwire", question, "content", 10, "", "")
	require.NoError(t, err)
	got := matchPaths(after.Matches)

	require.NoError(t, rec.err)
	require.Equal(t, 1, rec.calls, "the judge was asked exactly once")
	require.Equal(t, wantScores, rec.scores,
		"the scores that reached the stage are the ones the endpoint sent, one per passage, in passage order")
	want := expectedJudgedOrder(pre, rec.scores)
	require.Equal(t, want, got, "the order out of the door is the endpoint's scores' order under the stage's rule")
	require.NotEqual(t, pre, got, "scores that reverse the candidates moved at least one of them")
	require.NotEqual(t, pre[len(pre)-1], got[len(got)-1], "the candidate scored highest left the last place")

	// The wire's shape, as the cross-encoder provider spoke it: one pair per request, with the
	// query, the passage, top_n and the configured model.
	reqs := rr.requests()
	// One request per candidate, plus the provider's own re-read of one pair to verify that a score
	// does not depend on the batch it was computed in (rank_crossencoder.go): so len(pre)+1.
	require.Len(t, reqs, len(pre)+1, "one request per candidate and one verifying re-read: the provider sends one pair at a time")
	sent := map[string]bool{}
	for _, r := range reqs {
		require.Equal(t, http.MethodPost, r.method)
		require.Equal(t, "/v1/rerank", r.path)
		require.Equal(t, question, r.body["query"])
		d, ok := r.body["documents"].([]any)
		require.True(t, ok && len(d) == 1, "documents is a list holding the one passage: %v", r.body["documents"])
		sent[d[0].(string)] = true
		require.EqualValues(t, 1, r.body["top_n"])
		require.Equal(t, wireRerankModel, r.body["model"])
	}
	for _, p := range pre {
		require.True(t, sent[docs[p]], "the passage of %s was sent to the judge", p)
	}
}

// ---------------------------------------------------------------------------------------------
// Row 3, Shoka's part: the fused route over the wire is the wire's vectors and nobody else's.
// ---------------------------------------------------------------------------------------------

// hashVec serves libbench.HashEmbedder's vector for a text, over the wire.
func hashVec(t *testing.T) func(string) []float64 {
	h := libbench.HashEmbedder{}
	return func(text string) []float64 {
		v, err := h.Embed(context.Background(), text)
		if err != nil {
			t.Errorf("hash embedder: %v", err)
			return []float64{1}
		}
		return v.Values()
	}
}

// A case is run through the reach probe twice: once with the in-process hash embedder and once
// with the SAME vectors delivered by the embeddings stand-in through llm.NewEmbedder. If the
// wire dropped, reordered, mislaid or altered a vector, the fused route's rows would differ. The
// table the live row prints is this table with a model's vectors; what is checked here is that
// the route carries what it is handed.
func TestStandInWire_TheFusedRouteIsTheWiresVectorsNotAnotherSet(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestStandInWire_TheFusedRouteIsTheWiresVectorsNotAnotherSet")()

	var c libbench.Case
	for _, name := range libbench.CaseNames() {
		cc := libbench.Cases[name]
		if cc.Tier() == libbench.TierMMLU {
			continue // needs the downloaded haystack
		}
		if r, ok := cc.(libbench.Retired); ok && r.Retired() != "" {
			continue
		}
		if len(cc.Needed()) == 0 {
			continue
		}
		c = cc
		break
	}
	require.NotNil(t, c, "no hermetic case with an answering document")

	cfg := libbench.Config{
		Name:       "wire-fused/" + c.Name(),
		Provider:   "openai",
		BaseURL:    "http://stand-in.invalid/v1",
		Model:      "stand-in-no-model",
		EmbedModel: wireEmbedModel,
		Vector:     true,
	}
	ctx := context.Background()

	direct, _, _, err := libbench.CheckSubjectsReachOnBothRoutes(ctx, cfg, c, libbench.StandIn{Embedder: libbench.HashEmbedder{}}, c.Question(), fusedReachLimit)
	require.NoError(t, err)
	require.NotEmpty(t, direct, "the case names an answering document")

	emb := newEmbeddingsStandIn(t, hashVec(t))
	over, _, _, err := libbench.CheckSubjectsReachOnBothRoutes(ctx, cfg, c, libbench.StandIn{Embedder: emb.embedder(t)}, c.Question(), fusedReachLimit)
	require.NoError(t, err)

	require.NotEmpty(t, emb.requests(), "the fused route sent nothing over the wire")
	require.Len(t, over, len(direct))
	for i := range direct {
		require.NotZero(t, over[i].Fused.Scored, "the fused route carried no scored hit over the wire: %s", over[i].Fused.DegradeCause)
		require.Equal(t, direct[i].Fused.Served, over[i].Fused.Served,
			"the rows the fused route reads are the rows it reads with the same vectors in-process")
		require.Equal(t, direct[i].Fused.Cell(), over[i].Fused.Cell())
	}
}

// ---------------------------------------------------------------------------------------------
// Failures: a configured endpoint that breaks degrades the answer and says why.
// ---------------------------------------------------------------------------------------------

func TestStandInWire_ABrokenEndpointDegradesAndSaysWhy(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestStandInWire_ABrokenEndpointDegradesAndSaysWhy")()

	t.Run("embeddings refused: the vector worker records the failure and the search is the term route's, flagged", func(t *testing.T) {
		emb := newEmbeddingsStandIn(t, func(string) []float64 { return []float64{1, 0} })
		emb.setStatus(http.StatusInternalServerError)
		embedder := emb.embedder(t)

		s := newWireStore(t, "broken")
		docs := map[string]string{"a.md": "alpha bravo charlie delta", "b.md": "echo foxtrot golf hotel"}
		writeDocs(t, s, "broken", docs)
		s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: embedder, Model: wireEmbedModel})
		storagetest.StartVectorWorker(t, s, 0)
		writeDocs(t, s, "broken", docs)

		deadline := time.Now().Add(60 * time.Second)
		for {
			_, _, _, failed, _, _ := s.VectorCounters()
			if failed > 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the worker recorded no failed embedding although every request was refused")
			}
			time.Sleep(50 * time.Millisecond) // DERIVED: resolution of the deadline above
		}
		res, err := s.SearchFilesHybrid(context.Background(), "ns", "broken", "alpha", "content", 10, "", "")
		require.NoError(t, err, "a broken embeddings endpoint costs the query its meaning half, not the query")
		require.True(t, res.Degraded, "the answer says it is degraded")
		require.NotEmpty(t, res.Notice, "and says why")
		require.Contains(t, matchPaths(res.Matches), "a.md", "the term half still answered")
	})

	t.Run("rerank refused: the order is retrieval's and the call did not fail", func(t *testing.T) {
		rr := newRerankStandIn(t)
		rr.setStatus(http.StatusInternalServerError)
		ce := crossEncoderService(t, rr.url(), wireRerankModel)

		s := newWireStore(t, "brokenrr")
		writeDocs(t, s, "brokenrr", map[string]string{
			"a.md": "repository layout decided bare", "b.md": "repository storage layout", "c.md": "decided where bare",
		})
		s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: gateTFEmbedder{dims: 256}, Model: "gate-tf-256"})
		storagetest.StartVectorWorker(t, s, 0)
		const q = "repository layout decided bare"
		deadline := time.Now().Add(60 * time.Second)
		var pre storage.HybridSearchResult
		for {
			var err error
			pre, err = s.SearchFilesHybrid(context.Background(), "ns", "brokenrr", q, "content", 10, "", "")
			require.NoError(t, err)
			if !pre.Degraded {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the offline vector index did not become ready")
			}
			time.Sleep(50 * time.Millisecond) // DERIVED: resolution of the deadline above
		}

		rec := &recordingCrossEncoder{ce: ce}
		s.SetRerankJudge(search.Sending(rec))
		defer s.SetRerankJudge(nil)
		post, err := s.SearchFilesHybrid(context.Background(), "ns", "brokenrr", q, "content", 10, "", "")
		require.NoError(t, err, "a judge that cannot answer must not fail the search")
		require.Error(t, rec.err, "the judge's own error is the endpoint's refusal")
		require.NotEmpty(t, rr.requests(), "the judge was asked")
		require.Equal(t, matchPaths(pre.Matches), matchPaths(post.Matches), "the order is retrieval's, unmoved")
	})
}

// ---------------------------------------------------------------------------------------------
// The fused row's rung order: every precondition before the first real request.
// ---------------------------------------------------------------------------------------------

// rungReporter is a livegate.Reporter that records what the row did about a missing precondition.
type rungReporter struct {
	fatal, skip []string
}

func (r *rungReporter) Helper()                   {}
func (r *rungReporter) Fatalf(f string, a ...any) { r.fatal = append(r.fatal, fmt.Sprintf(f, a...)) }
func (r *rungReporter) Skipf(f string, a ...any)  { r.skip = append(r.skip, fmt.Sprintf(f, a...)) }

// The row ran 47 minutes before it said the dataset cache was missing. With the rungs in front
// of the sweep it stops at the first one missing: here the cache, after exactly the one request
// that proves the endpoint answers - and the sweep, which is what issues the real requests, is
// behind the false the rungs return.
func TestFusedRowRungsStopAtTheFirstMissing(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestFusedRowRungsStopAtTheFirstMissing")()
	// Whether the OPERATOR declared the opt-out is read, never written (livegate's own pin,
	// TestTheOptOutIsReadAndNeverWritten): the missing-cache case below asserts the outcome the
	// invocation it runs under calls for.
	declared := livegate.Declared()

	newProbe := func(emb *embeddingsStandIn, e llm.Embedder) func() error {
		return func() error {
			_, err := e.Embed(context.Background(), "probe")
			return err
		}
	}

	t.Run("cache missing: one request, a failure that names the fetch's words, no sweep", func(t *testing.T) {
		emb := newEmbeddingsStandIn(t, func(string) []float64 { return []float64{1, 0} })
		rep := &rungReporter{}
		datasetsAsked := 0
		ok := fusedRowRungs(rep, newProbe(emb, emb.embedder(t)), func() (bool, string) {
			datasetsAsked++
			return false, "mmlu/anatomy missing (fetch: no route to huggingface.co)"
		}, "the fused reach")
		require.False(t, ok, "the rungs say the row must not go on")
		require.Equal(t, 1, datasetsAsked)
		require.Len(t, emb.requests(), 1, "exactly the probe was asked of the endpoint; the sweep never started")
		// A failure unless the operator declared the opt-out in this invocation, a skip then; either
		// way the report carries the fetch's own words and says what went unchecked.
		var report string
		if declared {
			require.Empty(t, rep.fatal)
			require.Len(t, rep.skip, 1)
			report = rep.skip[0]
		} else {
			require.Empty(t, rep.skip)
			require.Len(t, rep.fatal, 1)
			report = rep.fatal[0]
		}
		require.Contains(t, report, "no route to huggingface.co", "the fetch's own words")
		require.Contains(t, report, "NOT CHECKED", "what went unchecked is named")
	})

	t.Run("endpoint not answering: the cache is not even looked at", func(t *testing.T) {
		emb := newEmbeddingsStandIn(t, func(string) []float64 { return []float64{1, 0} })
		emb.setStatus(http.StatusInternalServerError)
		rep := &rungReporter{}
		ok := fusedRowRungs(rep, newProbe(emb, emb.embedder(t)), func() (bool, string) {
			t.Error("the cache was checked after the endpoint failed to answer")
			return true, ""
		}, "the fused reach")
		require.False(t, ok)
		require.Len(t, rep.fatal, 1)
	})

	t.Run("everything held: the row goes on", func(t *testing.T) {
		emb := newEmbeddingsStandIn(t, func(string) []float64 { return []float64{1, 0} })
		rep := &rungReporter{}
		ok := fusedRowRungs(rep, newProbe(emb, emb.embedder(t)), func() (bool, string) { return true, "whole" }, "the fused reach")
		require.True(t, ok)
		require.Empty(t, rep.fatal)
		require.Empty(t, rep.skip)
	})
}

// ---------------------------------------------------------------------------------------------
// The worker is stopped and joined before the temp dir goes.
// ---------------------------------------------------------------------------------------------

// CI's first run failed on one test with "TempDir RemoveAll cleanup: unlinkat .../ns: directory not
// empty": the store's vector worker was still writing into the test's temp dir when it was removed.
// This holds the cause without repetition. The stand-in keeps every embeddings answer back until the
// test's own cleanup releases it, so the worker is certainly in the middle of a request when the
// test returns, and is released at the moment cleanup starts, so it goes on to write into the
// directory exactly as cleanup removes it. What is asserted is the property the fix gives: when the
// test (here, the subtest) has finished, the worker's goroutine has returned.
//
// With the old teardown - the worker started on a context nothing cancels and nothing joined - the
// subtest ends with the worker alive and RemoveAll racing its write, so this fails on the assertion
// below (and, when the race lands, on the subtest's own "directory not empty").
func TestTheWorkerIsJoinedBeforeTheTempDirGoes(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheWorkerIsJoinedBeforeTheTempDirGoes")()

	hold := make(chan struct{})
	emb := newEmbeddingsStandIn(t, func(string) []float64 { return []float64{1, 0, 0} })
	emb.hold, emb.holdIf = hold, "alpha"
	embedder := emb.embedder(t)

	var s *storage.FSGitStorage
	t.Run("the test whose cleanup removes the directory", func(t *testing.T) {
		s = newWireStore(t, "join") // t.TempDir() is made here, so its removal is registered before everything below
		docs := map[string]string{"a.md": "alpha bravo charlie", "b.md": "delta echo foxtrot"}
		writeDocs(t, s, "join", docs) // before the configuration, as the other tests of this file do
		s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: embedder, Model: wireEmbedModel})
		storagetest.StartVectorWorker(t, s, 0)
		writeDocs(t, s, "join", docs) // and again, so each is enqueued for the worker

		// Wait until the worker is inside a request: the stand-in has been asked and is holding it.
		deadline := time.Now().Add(60 * time.Second)
		for len(emb.requests()) == 0 {
			if time.Now().After(deadline) {
				t.Fatal("the worker never asked the stand-in for an embedding")
			}
			time.Sleep(10 * time.Millisecond) // DERIVED: the resolution of the deadline above
		}
		// Registered AFTER the worker's cleanup, so it runs BEFORE it: the held answer is released as
		// cleanup starts, and the worker goes on to write while the teardown proceeds.
		t.Cleanup(func() { close(hold) })
	})

	ctx, cancel := context.WithTimeout(context.Background(), time.Second) // DERIVED: a hang bound on a goroutine that has already returned when the fix holds
	defer cancel()
	require.True(t, s.WaitVectorWorkerStopped(ctx),
		"the subtest is over and its vector worker is still running: the directory it writes into was removed under it")
}

package librariansrc_test

// # Why this file is in the EXTERNAL test package as of 2026-08-28
//
// Its gate's ladder head had to come off `livecfg` — the deployment's config file, which
// `manifest/never.md` forbids a test to read — and onto the repository's own test
// configuration. That reader is `testconfig_test.go`, and it CANNOT live in
// `package librariansrc`: it uses `libbench.LoadConfigs`, and `libbench` imports
// `librariansrc`, so an in-package test file importing it is an import cycle. The gate came
// to the reader, as `TestSearch_SemanticMatch_Integration` did the day before.
//
// `rerank_and_vector_movedgate_test.go` moved with it and had to: it uses
// `expectedJudgedOrder`, `recordingCrossEncoder`, `gateTFEmbedder` and `matchPaths`, all
// defined here, and `expectedJudgedOrder` exists as a shared function precisely so the live
// gate and its moved half cannot assert two different spellings of the stage's rule. Copying
// it across a package boundary would have destroyed the one thing it is for.
//
// `newStore`, `write` and `project` from `corpus_test.go` are `package librariansrc` and are
// not reachable from here either. They are four lines each over `storage`'s exported API and
// are inlined at their call sites rather than restated under their old names, so nothing
// here can drift from them unnoticed.

import (
	"context"
	"fmt"
	"math/big"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/internal/storage/storagetest"
	"github.com/sopranoworks/shoka/pkg/librarian/livecfg"
	"github.com/sopranoworks/shoka/pkg/librarian/livegate"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/search"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// The cross-encoder arm of the reranker, checked as ARITHMETIC against the live
// endpoint: the order that comes out of the door is the order of the scores the
// endpoint itself returned, under the stage's own rule. The offline side of the
// same rule — every position, the pool bound, the unscored-candidate rule — is
// held beside the stage (pkg/search/stages_arithmetic_test.go) and on
// the reranker land (libbench stages_lands_test.go); this rung is the one thing
// only the deployment can answer: that the CONFIGURED judge's verdicts reach the
// order, unmangled, through the real door.
//
// It is on the ladder: a missing precondition FAILS, naming what went unchecked
// (livegate; SHOKA_GATE_ALLOW_SKIP is the operator's declared opt-out and nothing
// here sets it). An endpoint that errors mid-check is the subject failing, not a
// precondition, and fails outright.

// gateTFEmbedder is the same offline feature-hashed term-frequency stand-in the
// libbench pins use, restated here because this package cannot import the bench's
// test files. It exists so the STORE retrieves offline — the only live surface in
// this gate is the judge.
type gateTFEmbedder struct{ dims int }

func (e gateTFEmbedder) Embed(_ context.Context, text string) (*vector.EvaluationVector, error) {
	v := make([]float64, e.dims)
	any := false
	for _, w := range strings.Fields(strings.ToLower(text)) {
		w = strings.Trim(w, ".,;:!?#*-—()[]`'\"")
		if len(w) < 3 {
			continue
		}
		h := 2166136261
		for i := 0; i < len(w); i++ {
			h ^= int(w[i])
			h *= 16777619
			h &= 0x7fffffff
		}
		v[h%e.dims]++
		any = true
	}
	if !any {
		v[0] = 1
	}
	return vector.New(v)
}

// recordingCrossEncoder wraps the real HTTP cross-encoder as the storage judge and
// records what crossed: the passages the stage showed it, and the scores the
// endpoint returned. The expected order below is computed from THIS record, so the
// check is against what the endpoint actually said, not against anything asserted
// about the model.
type recordingCrossEncoder struct {
	ce      llm.Ranker
	calls   int
	gotPass []string
	scores  []float64
	err     error
}

func (r *recordingCrossEncoder) Rerank(ctx context.Context, query string, passages []string) ([]float64, error) {
	r.calls++
	r.gotPass = append([]string{}, passages...)
	scores, err := r.ce.Rerank(ctx, query, passages)
	r.err = err
	if err == nil {
		r.scores = append([]float64{}, scores...)
	}
	return scores, err
}

func TestLibrarianGate_CrossEncoderOrderIsItsScoresOrder(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLibrarianGate_CrossEncoderOrderIsItsScoresOrder")()
	const unchecked = "that the deployment's configured cross-encoder's verdicts reach a search's " +
		"order unmangled — the order out of the door being the endpoint's own scores' order " +
		"under the stage's rule (retrieval's order plus a bonus for each place the judge raised a candidate)"

	// The REPOSITORY'S test configuration, through the same reader and the same rungs rows
	// 1-6 walk (testconfig_test.go). It was `livecfg.Resolve()` until 2026-08-28, which reads
	// the file the SERVER is started with — the live environment, which `manifest/never.md`
	// forbids a test to read.
	//
	// That reader walks the EMBEDDER's ladder: the arm names an embedder as well as a ranker, and
	// the judge is the only live surface of this gate, so it asks no chat model.
	_, source := testEmbedderBackend(t, unchecked)

	xenc := testCrossEncoder()
	if strings.TrimSpace(xenc.URL) == "" {
		livegate.Unmet(t, fmt.Sprintf(
			"%s names an empty cross_encoder rerank_url. The key is THERE and unfilled, which is a real "+
				"configuration — a nil judge and the fusion's own order, what a deployment "+
				"configuring no rerank_url ships — and it leaves this gate nothing to ask: its "+
				"subject is a CONFIGURED cross-encoder's verdicts reaching the order. Fill "+
				"rerank_url in %s (and rerank_model only for a server that needs one) and this "+
				"row runs. That file carries an address and the report it was recovered from, so "+
				"an empty key here means someone emptied it rather than that none is known "+
				"(reports/2026-08-27-the-address-was-in-a-report.md)",
			source, source), unchecked)
	}
	// The cross-encoder's own address, which is not the embedder's by construction (it is its own
	// key): the rung above dialled the embedder's. Same rung, same outcome, for the same reason
	// (testconfig_test.go, testEmbedderBackend).
	livegate.Reachable(t, livecfg.Backend{Source: source, BaseURL: xenc.URL}, unchecked)
	ce := crossEncoderService(t, xenc.URL, xenc.Model)
	require.NotNil(t, ce, "a non-empty cross_encoder rerank_url constructs the cross-encoder")

	// A small store the search retrieves from OFFLINE — the judge is this gate's
	// only live surface. Six documents on one subject; which the retrieval favours
	// is the retrieval's business, quoted below, and the check does not depend on
	// it: the subject here is the verdict-to-order arithmetic.
	// corpus_test.go's newStore/project/write, inlined (see the header).
	s, serr := storage.NewFSGitStorage(t.TempDir())
	require.NoError(t, serr, "NewFSGitStorage")
	t.Cleanup(func() { _ = s.Close() })
	require.NoError(t, s.CreateProject("ns", "rerankgate"), "CreateProject")
	docs := map[string]string{
		"notes/lunch.md":        "The cafeteria rotates its lunch menu weekly, repository of soups and layout of trays decided by the kitchen.",
		"notes/colours.md":      "The office walls are painted in bare neutral colours, stored decision from the facilities survey.",
		"notes/travel.md":       "Travel bookings are stored in the shared calendar, and the layout of the itinerary is decided per trip.",
		"notes/naming.md":       "Service naming follows the repository conventions; a bare name is rejected by the linter.",
		"notes/backup.md":       "Backups are stored nightly; the repository layout of the backup volume is decided by the operators.",
		"design/repo-layout.md": "GitCote repositories are stored bare, and that is decided in the storage layer's repository layout, documented here.",
	}
	for path, content := range docs {
		_, werr := s.WriteFileVersioned("ns", "rerankgate", path, content, "")
		require.NoError(t, werr, path)
	}
	if !s.WaitForWAL(storage.WALDrainCeiling) {
		t.Fatal("WAL drain")
	}
	s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: gateTFEmbedder{dims: 256}, Model: "gate-tf-256"})
	storagetest.StartVectorWorker(t, s, 0)
	const question = "Are GitCote repositories stored bare, and where is that decided?"
	deadline := time.Now().Add(60 * time.Second)
	var before storage.HybridSearchResult
	for {
		var err error
		before, err = s.SearchFilesHybrid(context.Background(), "ns", "rerankgate", question, "content", 10, "", "")
		require.NoError(t, err)
		if !before.Degraded {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the offline vector index did not become ready")
		}
		// DERIVED. This is the RESOLUTION of the deadline above, not a wait: it is how late
		// the loop can notice the offline vector index became ready. Two hundred
		// milliseconds is 2,469 times testspan.InProcessLatency (81µs, the worst goroutine
		// start-to-run measured in this repository under -race), so it cannot spin, and it
		// is a small fraction of the deadline it polls, so the deadline is the number that
		// decides anything.
		time.Sleep(200 * time.Millisecond)
	}
	pre := matchPaths(before.Matches)
	t.Logf("retrieval order before the judge: %v", pre)
	require.GreaterOrEqual(t, len(pre), 3, "enough rows for an order to be a subject at all")

	// The live judge, through the stage's own seam.
	rec := &recordingCrossEncoder{ce: ce}
	s.SetRerankJudge(search.Sending(rec))
	defer s.SetRerankJudge(nil)

	after, err := s.SearchFilesHybrid(context.Background(), "ns", "rerankgate", question, "content", 10, "", "")
	require.NoError(t, err)
	got := matchPaths(after.Matches)

	// The two rungs that are the SUBJECT failing rather than a missing
	// precondition: the endpoint was configured and reachable enough to be asked,
	// and then errored or mismeasured. They fail outright.
	require.Equal(t, 1, rec.calls, "the judge was asked exactly once")
	require.NoError(t, rec.err,
		"a cross-encoder that could not answer is a gate that could not run — and after resolution, that is the subject failing")
	require.Len(t, rec.scores, len(rec.gotPass), "one score per passage, in passage order")
	require.Len(t, rec.gotPass, len(pre),
		"this corpus fits the judge's pool, so the judge was shown the whole pre-judge order")

	// The expected order, computed from the endpoint's own recorded scores under
	// the stage's rule.
	want := expectedJudgedOrder(pre, rec.scores)
	for i, p := range pre {
		t.Logf("  score %+.4f  %s", rec.scores[i], p)
	}
	require.Equal(t, want, got,
		"the order out of the door is the endpoint's own scores' order under the stage's rule, at every position")
	t.Logf("order after the judge: %v", got)
}

// expectedJudgedOrder is the stage's rule, written once: retrieval's order plus a bonus of
// one mean step for each place the judge raised a candidate (pkg/search, byBonus), ties to
// the lower fused place. The pool is the candidates the judge was given; what is past it
// follows in the pre-judge order.
//
// It is a function rather than an inline computation in the live gate because the moved
// gate beside it (rerank_arith_movedgate_test.go) asserts the same arithmetic with a
// stand-in judge, and two spellings of "the order out of the door" could pass while
// disagreeing about what the door does. The scores are always the JUDGE'S OWN — the
// endpoint's for the live gate, the stand-in's for the moved one — so this never asserts
// anything about what a judge should say, only about what the stage does with what it
// said.
func expectedJudgedOrder(pre []string, scores []float64) []string {
	p := len(scores)
	if p > len(pre) {
		p = len(pre)
	}
	if p < 2 {
		return append([]string{}, pre...)
	}
	// Exact fractions, 60 written as the literal on purpose: A(x)=1/(60+x+1), s the mean
	// step over the pool, score=A(f)+s*max(0,f-r), ties to the lower fused place.
	a := func(x int) *big.Rat { return big.NewRat(1, int64(60+x+1)) }
	s := new(big.Rat).Quo(new(big.Rat).Sub(a(0), a(p-1)), big.NewRat(int64(p-1), 1))
	score := make([]*big.Rat, p)
	for f := 0; f < p; f++ {
		r := 0
		for k := 0; k < p; k++ {
			if scores[k] > scores[f] || (scores[k] == scores[f] && k < f) {
				r++
			}
		}
		score[f] = a(f)
		if d := f - r; d > 0 {
			score[f].Add(score[f], new(big.Rat).Mul(s, big.NewRat(int64(d), 1)))
		}
	}
	idx := make([]int, p)
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(x, y int) bool { return score[idx[x]].Cmp(score[idx[y]]) > 0 })
	want := make([]string, 0, len(pre))
	for _, i := range idx {
		want = append(want, pre[i])
	}
	return append(want, pre[p:]...)
}

func matchPaths(ms []storage.SearchMatch) []string {
	out := make([]string, 0, len(ms))
	for _, m := range ms {
		out = append(out, m.Path)
	}
	return out
}

// The seam's shape is the SERVICE's contract: the wrapper above stands in for a ranking
// service, so it must BE a search.Passages — the seam llm.Ranker satisfies and the one
// search.Sending turns a set of candidates into. A compile-time statement keeps that from
// drifting silently. It used to say search.Judge, when the stage's own seam and the
// service's were one shape; they are two now, and this wrapper is the service's.
var _ search.Passages = (*recordingCrossEncoder)(nil)

package librariansrc

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/internal/storage/search"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/livecfg"
	"github.com/sopranoworks/shoka/pkg/librarian/livegate"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// The cross-encoder arm of the reranker, checked as ARITHMETIC against the live
// endpoint: the order that comes out of the door is the order of the scores the
// endpoint itself returned, under the stage's own rule. The offline side of the
// same rule — every position, the pool bound, the unscored-candidate rule — is
// held beside the stage (internal/storage/search/stages_arithmetic_test.go) and on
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
	ce      librarian.CrossEncoder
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
	const unchecked = "that the deployment's configured cross-encoder's verdicts reach a search's " +
		"order unmangled — the order out of the door being the endpoint's own scores' order " +
		"under the stage's rule (top rerankPicks promoted descending, the rest in retrieval order)"

	backend, cerr := livecfg.Resolve()
	if cerr != nil {
		livegate.Unmet(t, fmt.Sprintf("no configured librarian backend (%v)", cerr), unchecked)
	}
	if strings.TrimSpace(backend.RerankURL) == "" {
		livegate.Unmet(t, fmt.Sprintf("%s configures no rerank_url", backend.Source), unchecked)
	}
	ce := librarian.NewHTTPCrossEncoder(backend.RerankURL, backend.RerankModel)
	require.NotNil(t, ce, "a non-empty rerank_url constructs the cross-encoder")

	// A small store the search retrieves from OFFLINE — the judge is this gate's
	// only live surface. Six documents on one subject; which the retrieval favours
	// is the retrieval's business, quoted below, and the check does not depend on
	// it: the subject here is the verdict-to-order arithmetic.
	s := newStore(t)
	project(t, s, "ns", "rerankgate")
	docs := map[string]string{
		"notes/lunch.md":          "The cafeteria rotates its lunch menu weekly, repository of soups and layout of trays decided by the kitchen.",
		"notes/colours.md":        "The office walls are painted in bare neutral colours, stored decision from the facilities survey.",
		"notes/travel.md":         "Travel bookings are stored in the shared calendar, and the layout of the itinerary is decided per trip.",
		"notes/naming.md":         "Service naming follows the repository conventions; a bare name is rejected by the linter.",
		"notes/backup.md":         "Backups are stored nightly; the repository layout of the backup volume is decided by the operators.",
		"design/sample-layout.md": "Harbor repositories are stored bare, and that is decided in the storage layer's repository layout, documented here.",
	}
	for path, content := range docs {
		write(t, s, "ns", "rerankgate", path, content)
	}
	if !s.WaitForWAL(30 * time.Second) {
		t.Fatal("WAL drain")
	}
	s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: gateTFEmbedder{dims: 256}, Model: "gate-tf-256"})
	s.StartVectorWorker(context.Background(), 0)
	const question = "Are Harbor repositories stored bare, and where is that decided?"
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
		time.Sleep(200 * time.Millisecond)
	}
	pre := matchPaths(before.Matches)
	t.Logf("retrieval order before the judge: %v", pre)
	require.GreaterOrEqual(t, len(pre), 3, "enough rows for an order to be a subject at all")

	// The live judge, through the stage's own seam.
	rec := &recordingCrossEncoder{ce: ce}
	s.SetRerankJudge(rec)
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

// expectedJudgedOrder is the stage's rule, written once: the top rerankPicks by score,
// descending and stable, then the rest in the pre-judge order.
//
// It is a function rather than an inline computation in the live gate because the moved
// gate beside it (rerank_arith_movedgate_test.go) asserts the same arithmetic with a
// stand-in judge, and two spellings of "the order out of the door" could pass while
// disagreeing about what the door does. The scores are always the JUDGE'S OWN — the
// endpoint's for the live gate, the stand-in's for the moved one — so this never asserts
// anything about what a judge should say, only about what the stage does with what it
// said.
func expectedJudgedOrder(pre []string, scores []float64) []string {
	idx := make([]int, len(scores))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(a, b int) bool { return scores[idx[a]] > scores[idx[b]] })
	picks := 5
	if picks > len(idx) {
		picks = len(idx)
	}
	promoted := map[string]bool{}
	want := make([]string, 0, len(pre))
	for _, i := range idx[:picks] {
		promoted[pre[i]] = true
		want = append(want, pre[i])
	}
	for _, p := range pre {
		if !promoted[p] {
			want = append(want, p)
		}
	}
	return want
}

func matchPaths(ms []storage.SearchMatch) []string {
	out := make([]string, 0, len(ms))
	for _, m := range ms {
		out = append(out, m.Path)
	}
	return out
}

// The seam's shape is the stage's contract: the wrapper above must BE a
// search.Judge, and a compile-time statement keeps that from drifting silently.
var _ search.Judge = (*recordingCrossEncoder)(nil)

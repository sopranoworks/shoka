package storage

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/document"
	"github.com/sopranoworks/shoka/pkg/search"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// What a gate can — and cannot — establish about the ranking judge from the door.
//
// It CAN establish the judge's effect on the ORDER, and TestTheJudgesChoiceIsRaisedBehindPlaceOne
// (rows_pins_test.go) already does: a document the retrieval puts last and the judge scores
// highest opens the answer. Nothing new was needed for that and nothing new was added.
//
// It CANNOT establish, from the answer alone, whether a judge was asked. That is not a
// shortcoming to be repaired with a field — it is the decision. In the judge-refused case
// and the no-judge case the answer is the same object: same documents, same order, same
// provenance, same numbers, same Degraded, same Notice. The one fact that differs, WHICH
// candidates the judge promoted, is spent inside the set (search.C.reading) before the
// answer is made, and a field carrying it out would have no reader but this file.
//
// So what a gate establishes instead is the sentence search.RerankOutcome's own doc asks
// for: the two are told apart by the LOG and by nothing in the answer. That is observable
// through the door — SetLogger is a seam the store already has — and it is what this pins.
type judgeLogRecord struct {
	Level slog.Level
	Msg   string
	Attrs map[string]string
}

// judgeLog records what the store said, at the level it said it. A text handler and a
// substring search would pass on a line that said the right words at the wrong level, and
// the level IS the claim here.
type judgeLog struct {
	mu   sync.Mutex
	recs []judgeLogRecord
}

func (l *judgeLog) Enabled(context.Context, slog.Level) bool { return true }
func (l *judgeLog) WithAttrs([]slog.Attr) slog.Handler       { return l }
func (l *judgeLog) WithGroup(string) slog.Handler            { return l }

func (l *judgeLog) Handle(_ context.Context, r slog.Record) error {
	rec := judgeLogRecord{Level: r.Level, Msg: r.Message, Attrs: map[string]string{}}
	r.Attrs(func(a slog.Attr) bool { rec.Attrs[a.Key] = a.Value.String(); return true })
	l.mu.Lock()
	defer l.mu.Unlock()
	l.recs = append(l.recs, rec)
	return nil
}

func (l *judgeLog) reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.recs = nil
}

// hybrid is what this door said, and only that: the store's other workers log commits and
// WAL drains on the same logger, and none of them is the subject.
func (l *judgeLog) hybrid() []judgeLogRecord {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]judgeLogRecord, 0, len(l.recs))
	for _, r := range l.recs {
		if strings.HasPrefix(r.Msg, "hybrid search: ") {
			out = append(out, r)
		}
	}
	return out
}

// TestAStoppedJudgeIsToldApartFromNoJudgeAtAll is the §2 decision, asserted through the
// door in all three states.
//
// BREAK AND RESTORE (2026-08-28 §3):
//
//	the Warn put back to Debug, as it shipped —
//	    --- FAIL: .../a_judge_that_refuses_is_a_Warn_and_is_not_the_answers_degrade
//	        Error: Not equal: expected: slog.Level(4) actual: slog.Level(-4)
//	        Messages: a configured judge that stopped answering is a fault
//
//	the refusal folded into HybridSearchResult.Degraded —
//	    --- FAIL: .../a_judge_that_refuses_is_a_Warn_and_is_not_the_answers_degrade
//	        Error: Should be false
//	        Messages: Degraded means a derivation did not run
//
//	the outcome reported unconditionally, so a store with no judge says so on every search —
//	    --- FAIL: .../no_judge_configured_says_nothing_and_the_answer_is_the_fusions
//	        Error: Should be empty, but was [...]
func TestAStoppedJudgeIsToldApartFromNoJudgeAtAll(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAStoppedJudgeIsToldApartFromNoJudgeAtAll")()
	const dims, docs = 10, 8
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	ctx := context.Background()

	said := &judgeLog{}
	s.SetLogger(slog.New(said))

	emb := &scriptedEmbedder{dims: dims, vec: map[string][]float64{
		pinRedundantQuery: pinConeVec(dims, 1, 1),
	}}
	s.SetVectorConfig(&VectorIndexConfig{Embedder: emb, Model: "test-model", Dimensions: dims})
	st, err := s.vectorFor("ns", "proj")
	require.NoError(t, err)
	for i := 0; i < docs; i++ {
		p := fmt.Sprintf("d%d.md", i)
		_, werr := s.Write(ctx, "sess", "ns", "proj", p, fmt.Sprintf("passage number %d, wholly its own", i), nil)
		require.NoError(t, werr)
		require.NoError(t, st.PutFileChunks(p, []byte(p),
			[]document.Chunk{mustStoredChunk(t, p, 0, document.Span{StartLine: 0, EndLine: 1},
				pinConeVec(dims, 2+i, 0.95-0.05*float64(i)))}))
	}
	s.concludeVectorPass("ns", "proj", 0, 0)
	require.True(t, s.WaitForWAL(WALDrainCeiling), "WAL drain")

	// One question, asked through the real door, with the log cleared first so every
	// record collected belongs to this search.
	run := func(t *testing.T) (HybridSearchResult, []judgeLogRecord) {
		t.Helper()
		said.reset()
		res, rerr := s.SearchFilesHybrid(ctx, "ns", "proj", pinRedundantQuery, "content", 10, "", "")
		require.NoError(t, rerr)
		return res, said.hybrid()
	}

	var noJudge, refused HybridSearchResult

	t.Run("no judge configured says nothing and the answer is the fusion's", func(t *testing.T) {
		// The shipped configuration, and the complement §3 names: with no provider and
		// no address the owner installs no judge, so this is absent rather than broken.
		s.SetRerankJudge(nil)
		require.Nil(t, s.rerankJudge(), "an empty rerank_url installs no judge")

		var lines []judgeLogRecord
		noJudge, lines = run(t)
		require.Empty(t, lines,
			"a store with no judge has no fault to report, and a line per search would "+
				"make the fault line worthless by drowning it")
		require.False(t, noJudge.Degraded)
		require.Empty(t, noJudge.Notice)
		require.Len(t, pinRows(noJudge), docs, "the fixture ranks the whole corpus")
	})

	t.Run("a judge that answers is a Debug and moves the order", func(t *testing.T) {
		// The retrieval's LAST document, scored above everything else.
		s.SetRerankJudge(search.Sending(judgeFunc(func(_ context.Context, _ string, passages []string) ([]float64, error) {
			out := make([]float64, len(passages))
			out[len(passages)-1] = 1
			return out, nil
		})))
		defer s.SetRerankJudge(nil)

		res, lines := run(t)
		require.Len(t, lines, 1, "the ask is recorded; Calls was the half of the outcome nothing read")
		require.Equal(t, slog.LevelDebug, lines[0].Level,
			"a judge that answered is routine, and routine is Debug")
		require.Equal(t, "1", lines[0].Attrs["calls"])

		rows, unjudged := pinRows(res), pinRows(noJudge)
		require.Equal(t, unjudged[0], rows[0], "retrieval's first stays first: the judge adds, it does not replace")
		require.Equal(t, unjudged[len(unjudged)-1], rows[1],
			"the judge's verdict is in the order, so the gate needs nothing beyond the rows to see it")
		require.False(t, res.Degraded)
	})

	t.Run("a judge that refuses is a Warn and is not the answer's degrade", func(t *testing.T) {
		s.SetRerankJudge(search.Sending(judgeFunc(func(context.Context, string, []string) ([]float64, error) {
			return nil, errPinJudge
		})))
		defer s.SetRerankJudge(nil)

		var lines []judgeLogRecord
		refused, lines = run(t)
		require.Len(t, lines, 1)
		require.Equal(t, slog.LevelWarn, lines[0].Level,
			"a configured judge that stopped answering is a fault, and Debug is not where a "+
				"fault goes — at Debug it was invisible in every shipped deployment")
		require.Equal(t, "1", lines[0].Attrs["degraded"])
		require.Contains(t, lines[0].Attrs["error"], errPinJudge.Error(),
			"why it refused is the whole value of the line")

		require.False(t, refused.Degraded,
			"Degraded means a derivation did not run. Folding a judge refusal into it makes "+
				"three callers wrong: search_files would tell a client 'returning exact and "+
				"term matches only' about a fused answer, librariansrc.coverageOf would "+
				"discard a term coverage that is fully known, and libbench would drop a "+
				"measurable row")
		require.Empty(t, refused.Notice)
	})

	t.Run("the two are told apart by the log and by nothing in the answer", func(t *testing.T) {
		// The sentence search.RerankOutcome's doc asks for, both halves at once. The
		// first line is why no field was added; the second is why the log had to change.
		require.Equal(t, noJudge.Answer, refused.Answer,
			"the answers are the same object — rows, order, provenance, numbers, term "+
				"coverage, truncation and spread — so a field distinguishing them would "+
				"have no reader but a test")
		require.Equal(t, noJudge.Degraded, refused.Degraded)
		require.Equal(t, noJudge.Notice, refused.Notice)
	})
}

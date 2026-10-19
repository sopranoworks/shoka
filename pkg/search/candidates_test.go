package search

import (
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// TestTheGateRejects covers every rejection the gate makes, one case each, asserting
// the SENTINEL rather than a message.
//
// # It is a different list than it was
//
// The old vector set's Add rejected a candidate with no vector and a width the set had
// fixed. Neither is here, and not because they stopped mattering: they are conditions
// under which a COSINE exists, so they are required where a cosine is computed (MMR,
// and the evaluation inside ToCvec) rather than of everything that is held. What is
// left is what the gate alone can know: the field, that the chunk names a document,
// that the key is new, and that there is a seat.
func TestTheGateRejects(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheGateRejects")()
	t.Run("no field at all", func(t *testing.T) {
		var c C
		require.ErrorIs(t, c.admit(chunkOf("a.md", 0), 1), ErrNoCorpus)
		require.Equal(t, 0, c.Len(), "a rejected candidate must not be half in")
	})

	t.Run("a chunk that names nothing", func(t *testing.T) {
		c := seatedSet(anyQ(t))
		require.ErrorIs(t, c.admit(zeroChunk(), 1), ErrUnnamedChunk)
		require.Equal(t, 0, c.Len())
	})

	t.Run("a duplicate key", func(t *testing.T) {
		c := seatedSet(anyQ(t))
		require.NoError(t, c.admit(chunkOf("a.md", 0), 1))
		require.ErrorIs(t, c.admit(chunkOf("a.md", 1), 9), ErrDuplicateKey)
		require.Equal(t, 1, c.Len(), "the set keeps the first entry and does not update it")
		require.Equal(t, 1.0, c.evaluation("a.md"))
	})

	t.Run("the seats are taken", func(t *testing.T) {
		const seats = 8
		q := askOf(t, &testCorpus{}, "a question", 0)
		c := boundedSet(q, seats)
		for i := 0; i < seats; i++ {
			require.NoError(t, c.admit(chunkOf(string(rune('a'+i))+".md", 0), 1))
		}
		require.Equal(t, seats, c.Len())
		require.ErrorIs(t, c.admit(chunkOf("one-too-many.md", 0), 1), ErrNoSeat)
		require.Equal(t, seats, c.Len(),
			"the seat limit is the gate's, not a trim performed afterwards")
	})

	t.Run("a set under no bound holds everything offered", func(t *testing.T) {
		c := seatedSet(askOf(t, &testCorpus{}, "a question", 3))
		for i := 0; i < 26; i++ {
			require.NoError(t, c.admit(chunkOf(string(rune('a'+i))+".md", 0), 1))
		}
		require.Equal(t, 26, c.Len(),
			"a ranked half is bounded by the cut that follows it, not by a width in front of it")
		require.False(t, c.Cut(), "nothing was refused, so nothing was cut")
	})
}

// TestTheZeroChunkIsRefused pins the one value another package can construct: the
// zero Chunk names no document, and the gate is where that is refused.
func TestTheZeroChunkIsRefused(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheZeroChunkIsRefused")()
	c := seatedSet(anyQ(t))
	require.ErrorIs(t, c.admit(zeroChunk(), 1), ErrUnnamedChunk)
	require.Equal(t, 0, c.Len())
}

// TestAdmissionOrderIsTheRanking is the positive case: the retrieval's order is the
// ranking, and nothing sorts.
func TestAdmissionOrderIsTheRanking(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAdmissionOrderIsTheRanking")()
	c := seated(t, at("low.md", 0.1, vec(1, 0)), at("high.md", 0.9, vec(0, 1)))
	require.Equal(t, []string{"low.md", "high.md"}, c.Keys(),
		"the retrieval's order is the ranking; the gate does not second-guess it")
}

// TestTheLimitIsTheOnlyNumber pins what the expression leaves. There is no pool factor
// and no seat count beside the caller's number: what a ranked half hands on is `limit`,
// what the answer's set may hold is PhraseSeats plus `limit`, and a caller that names no
// limit is offered the contract's own default.
//
// What stood here was TestTheSeatsAreDerivedFromTheLimit, which asserted poolPerRow times
// the limit — a derivation the expression removes.
func TestTheLimitIsTheOnlyNumber(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheLimitIsTheOnlyNumber")()
	require.Equal(t, DefaultAdditions, additions(0),
		"no limit named is the contract's default, said in one place")
	require.Equal(t, 3, additions(3))
	require.Equal(t, 500, additions(500))

	// And the ANSWER's set is bounded by the sum of what its two sides bring, which is
	// the substring walk's ceiling plus what the ranked side actually holds — not a
	// multiple of the caller's number, and not the caller's number either: the ranked
	// side is not cut before the merge, because the answer's own arrangement is where
	// `limit` is applied and it reaches past `limit` on purpose (C.arranged, C.reading).
	ranked := seatedSet(askOf(t, &testCorpus{}, "q", 3))
	require.NoError(t, ranked.admit(chunkOf("a.md", 0), 1))
	require.NoError(t, ranked.admit(chunkOf("b.md", 0), 1))
	require.Equal(t, PhraseSeats+2, ranked.answerSeats(),
		"the merge refuses nothing either side held, because the bound is their sum")
}

// TestACandidateSaysWhichFileAndWhichPart. A candidate refers to a chunk, and the
// chunk answers both halves of "what did this rank".
func TestACandidateSaysWhichFileAndWhichPart(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestACandidateSaysWhichFileAndWhichPart")()
	c := seated(t, Retrieved{At: chunkWithVec("notes/a.md", 3, vec(1, 0)), Score: 0.5})
	var got Candidate
	for cd := range c.All() {
		got = cd
	}
	require.Equal(t, "notes/a.md", got.Key())
	require.Equal(t, "notes/a.md", got.Chunk().File().Path())
	require.True(t, got.Chunk().Part().Known())
	require.Equal(t, 3, got.Chunk().Part().Ordinal())
	require.Equal(t, 0.5, got.Evaluation())
}

// TestWhatACandidateRefersToSurvivesEveryStage. MMR, RRF and the reranker re-emit
// candidates; none of them may replace what one refers to.
func TestWhatACandidateRefersToSurvivesEveryStage(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWhatACandidateRefersToSurvivesEveryStage")()
	q := anyQ(t)
	a := seatedWith(t, q, at("a.md", 0.9, unit(1, 0)), at("b.md", 0.4, unit(0, 1)))
	b := seatedWith(t, q, at("b.md", 0.8, unit(0, 1)), at("c.md", 0.3, unit(1, 1)))

	picked, err := a.MMR(0.5, 0)
	require.NoError(t, err)
	fused, err := picked.RRF(b)
	require.NoError(t, err)

	for cd := range fused.All() {
		require.Equal(t, cd.Key(), cd.Chunk().File().Path(),
			"a stage that changed what a candidate refers to would report one document's score under another's name")
		require.True(t, cd.Chunk().Resolved())
	}
}

// TestTheEvaluationIsTakenAtTheGate pins that a candidate's number is the one the
// gate was given, and that a later stage replaces it only by producing a new set.
func TestTheEvaluationIsTakenAtTheGate(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheEvaluationIsTakenAtTheGate")()
	c := seated(t, at("a.md", 4.25, vec(1, 0)))
	require.Equal(t, 4.25, c.evaluation("a.md"))
	require.Equal(t, 0.0, c.evaluation("absent.md"),
		"a key the ranking does not hold evaluates to zero, which is not a score it earned")
}

// TestCandidatesOfTwoFieldsNeverMeet. RRF is the one place two sets meet, so it is
// the one place that has to decide, and it refuses.
func TestCandidatesOfTwoFieldsNeverMeet(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCandidatesOfTwoFieldsNeverMeet")()
	one := seatedWith(t, askOf(t, &testCorpus{name: "one"}, "a question", 0), at("a.md", 1, vec(1, 0)))
	two := seatedWith(t, askOf(t, &testCorpus{name: "two"}, "a question", 0), at("b.md", 1, vec(0, 1)))

	fused, err := one.RRF(two)
	require.ErrorIs(t, err, ErrDifferentField)
	require.Equal(t, []string{"a.md"}, fused.Keys(), "the receiver comes back unchanged")

	sameCorpus := &testCorpus{name: "one"}
	otherPhrase := seatedWith(t, askOf(t, sameCorpus, "another question", 0), at("b.md", 1, vec(0, 1)))
	sameCorpusSameQ := seatedWith(t, askOf(t, sameCorpus, "a question", 0), at("a.md", 1, vec(1, 0)))
	_, err = sameCorpusSameQ.RRF(otherPhrase)
	require.ErrorIs(t, err, ErrDifferentField,
		"the same corpus asked a different question is a different field")

	// The case that distinguishes comparing the FIELD from comparing the port. These
	// are two different Corpus values — different pointers, so a comparison of the
	// implementation refuses them — naming one corpus. They are one field.
	first := &testCorpus{name: "twice"}
	second := &testCorpus{name: "twice"}
	require.NotSame(t, first, second, "the fixture must really be two implementations")
	a := seatedWith(t, askOf(t, first, "a question", 0), at("a.md", 1, vec(1, 0)))
	b := seatedWith(t, askOf(t, second, "a question", 0), at("b.md", 1, vec(0, 1)))
	fused, err = a.RRF(b)
	require.NoError(t, err,
		"one corpus asked one question through two implementations is one field")
	require.ElementsMatch(t, []string{"a.md", "b.md"}, fused.Keys())

	// And the converse, which the port comparison would also get wrong if two corpora
	// were ever reached through one value: identity decides, not the implementation.
	require.False(t, a.sameField(two), "different corpora are different fields")
	require.Equal(t, Identity{Namespace: "ns", Project: "twice", Dir: "/corpus/twice"},
		a.Q().Corpus(), "and the field can say which corpus it is out of its own contents")
}

// TestNothingOutsideCanAddToASet is the compile-time half of the boundary, asserted
// at runtime for the part a test can reach: the zero C is empty and stays empty.
// The other half — that admit is unexported and Candidate's fields are unexported —
// is enforced by the compiler and by TestAddIsTheOnlyWayIn.
func TestNothingOutsideCanAddToASet(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNothingOutsideCanAddToASet")()
	var c C
	require.Equal(t, 0, c.Len())
	require.Empty(t, c.Keys())
	for range c.All() {
		t.Fatal("the zero set holds nothing")
	}
}

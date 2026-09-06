package search

import (
	"context"
	"iter"
	"math"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/storage/document"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// testCorpus is a corpus that retrieves what a test tells it to. It is what makes
// these tests tests OF THE PATH rather than of a store: the field opens onto this,
// the derivations ask it, and nothing here reads a file.
type testCorpus struct {
	name           string
	openErr        error
	phrase         []Retrieved
	phraseErr      error
	phrasePulled   *int
	vec            *vector.EvaluationVector
	embedErr       error
	terms          []Retrieved
	meanings       []document.Chunk
	meanErr        error
	judge          Judge
	located        map[string]document.Chunk
	locateErr      error
	locateCalls    int
	compareCalls   int
	compare        map[string]int
	termCalls      int
	termsPulled    int
	meaningsPulled int

	// What the ANSWER asks of the retrievals. A test whose subject is the answer
	// writes these; one whose subject is the selection leaves them empty, and the
	// answer then reports what an unmeasured corpus reports.
	coverage      Coverage
	byTerms       map[string]float64
	byMeaning     map[string]Retrieved
	byPhrase      map[string]Retrieved
	bestPart      map[string]Retrieved
	bestPartCalls int
}

// RetrievedByTerms, RetrievedByMeaning, RetrievedByPhrase and BestPart are what an
// answer asks of the retrievals — the provenance and the two numbers a row reports,
// which no candidate carries. Here they are whatever the test wrote. The coverage is
// not among them: it comes back with the term retrieval (Terms) and rides the set.

func (c *testCorpus) RetrievedByTerms(path string) (float64, bool) {
	v, ok := c.byTerms[path]
	return v, ok
}

func (c *testCorpus) RetrievedByMeaning(path string) (Retrieved, bool) {
	r, ok := c.byMeaning[path]
	return r, ok
}

func (c *testCorpus) RetrievedByPhrase(path string) (Retrieved, bool) {
	r, ok := c.byPhrase[path]
	return r, ok
}

func (c *testCorpus) BestPart(_ Q, path string) (Retrieved, bool) {
	c.bestPartCalls++
	r, ok := c.bestPart[path]
	return r, ok
}

func (c *testCorpus) Open() (Identity, error) {
	if c.openErr != nil {
		return Identity{}, c.openErr
	}
	// The name IS the identity here: two testCorpus values with the same name are
	// one corpus, which is what lets a test raise the same field through two
	// implementations.
	return Identity{Namespace: "ns", Project: c.name, Dir: "/corpus/" + c.name}, nil
}

func (c *testCorpus) Phrase(Q) (iter.Seq[Retrieved], error) {
	if c.phraseErr != nil {
		return nil, c.phraseErr
	}
	if c.phrasePulled == nil {
		return slices.Values(c.phrase), nil
	}
	return func(yield func(Retrieved) bool) {
		for _, r := range c.phrase {
			*c.phrasePulled++
			if !yield(r) {
				return
			}
		}
	}, nil
}

func (c *testCorpus) Embedding(context.Context, Q) (*vector.EvaluationVector, error) {
	return c.vec, c.embedErr
}

func (c *testCorpus) Terms(q Q) (iter.Seq[Retrieved], Coverage) {
	c.termCalls++
	return func(yield func(Retrieved) bool) {
		for _, r := range c.terms {
			c.termsPulled++
			if !yield(r) {
				return
			}
		}
	}, c.coverage
}

func (c *testCorpus) Meanings(context.Context, Q) (iter.Seq[document.Chunk], error) {
	if c.meanErr != nil {
		return nil, c.meanErr
	}
	return func(yield func(document.Chunk) bool) {
		for _, m := range c.meanings {
			c.meaningsPulled++
			if !yield(m) {
				return
			}
		}
	}, nil
}

func (c *testCorpus) Judge() Judge { return c.judge }

// Locate is where the question is answered inside a document a derivation SELECTED.
// The default is the identity — a test whose subject is the selection does not have to
// say anything about locating — and `located` replaces the answer where the subject IS
// the locating stage.
func (c *testCorpus) Locate(_ Q, at document.Chunk) (document.Chunk, error) {
	c.locateCalls++
	if c.locateErr != nil {
		return document.Chunk{}, c.locateErr
	}
	if to, ok := c.located[at.Key()]; ok {
		return to, nil
	}
	return at, nil
}

// Compare is the fixture's stand-in for the corpus's rule about a document's time. It
// answers from the NAME only — a test corpus has no record and no store — and it counts
// its calls, so a test can measure how often the gate reaches for the rule at all.
//
// `compare` overrides it where the subject IS the rule: a fixture that wants two
// documents ordered by something a name cannot say writes the answer here, which is
// exactly what a corpus with a record does for a same-day pair.
func (c *testCorpus) Compare(a, b *document.FileRef) int {
	c.compareCalls++
	if c.compare != nil {
		if cmp, ok := c.compare[a.Path()+"|"+b.Path()]; ok {
			return cmp
		}
	}
	ad, aok := a.Date()
	bd, bok := b.Date()
	if aok != bok {
		if aok {
			return -1
		}
		return 1
	}
	if aok && ad != bd {
		if ad > bd {
			return -1
		}
		return 1
	}
	return 0
}

// askOf raises a question of a corpus, which is the only way a field opens.
func askOf(t *testing.T, corpus Corpus, phrase string, limit int) Q {
	t.Helper()
	q, err := Ask(corpus, phrase, "content", ModeHybrid, limit, "", "")
	require.NoError(t, err)
	return q
}

// anyQ is a question of an anonymous corpus, for tests whose subject is a set's
// arithmetic rather than a retrieval.
func anyQ(t *testing.T) Q {
	t.Helper()
	return askOf(t, &testCorpus{name: "any"}, "a question", 0)
}

// seatedSet opens a set under NO bound, which is what the two ranked derivations do
// under the expression: what bounds a half is the cut that follows it. A test whose
// subject IS the seat limit opens a bounded one and says the number it means.
func seatedSet(q Q) C { return q.candidates(noBound, aPool) }

// noBound is the gate's zero — a set that refuses nothing. NO set the search opens is
// built at it: both ranked halves are opened at twice what the answer offers, the
// substring half at PhraseSeats, the answer at answerSeats. It exists for instruments
// that want a set to hold everything they hand it, so that what a stage did is not
// confounded by what a bound did.
const noBound = 0

// boundedSet opens a set holding at most n candidates. It is for the tests whose subject
// is the gate's seat limit itself.
func boundedSet(q Q, n int) C { return q.candidates(n, aPool) }

// askWithin raises a question narrowed to a date range, which is a different field
// from the same question asked of everything.
func askWithin(t *testing.T, corpus Corpus, phrase, from, to string) Q {
	t.Helper()
	q, err := Ask(corpus, phrase, "content", ModeHybrid, 0, from, to)
	require.NoError(t, err)
	return q
}

// unit normalises so a test can write the cosine it means rather than a vector it
// has to trust. Every vector below is unit length, so a component IS the cosine
// against the corresponding axis.
func unit(xs ...float64) []float64 {
	var n float64
	for _, x := range xs {
		n += x * x
	}
	n = math.Sqrt(n)
	out := make([]float64, len(xs))
	for i, x := range xs {
		out[i] = x / n
	}
	return out
}

// vec is a small helper so a test reads as the case it is making rather than as a
// slice literal.
func vec(xs ...float64) []float64 { return xs }

// mustVec settles a test vector's norm, panicking on a fixture that cannot build its
// own inputs; a test that means to exercise a REFUSAL calls vector.New directly.
func mustVec(v []float64) *vector.EvaluationVector {
	e, err := vector.New(v)
	if err != nil {
		panic(err)
	}
	return e
}

// chunkOf is a RESOLVED chunk — part `ordinal`, at its start — carrying NO vector,
// with the errors turned into a panic, for tests that supply literal paths and
// literal ordinals. A genuine rejection here would be a bug in the fixture, and a
// panic is the right report for one.
func chunkOf(path string, ordinal int) document.Chunk {
	part, err := document.NewPart(ordinal)
	if err != nil {
		panic(err)
	}
	ch, err := document.NewChunk(document.NewFileRef(path), part, 0, "")
	if err != nil {
		panic(err)
	}
	return ch
}

// chunkWithVec is chunkOf carrying what its part embedded to — the state a stored
// chunk is in, built by the constructor that state belongs to.
func chunkWithVec(path string, ordinal int, v []float64) document.Chunk {
	ch, err := document.NewStoredChunk(document.NewFileRef(path), ordinal, document.Span{}, []document.Window{{Vec: mustVec(v)}}, "", false)
	if err != nil {
		panic(err)
	}
	return ch
}

// provisionalOf is the other state: a LINE in a document with no partition and no
// vector, which is what the term retrieval produces.
func provisionalOf(path string, at int) document.Chunk {
	ch, err := document.NewChunk(document.NewFileRef(path), document.Part{}, at, "")
	if err != nil {
		panic(err)
	}
	return ch
}

// seatedWith builds a set of one field by putting chunks through THE GATE — the same
// gate the derivations use, because there is no other. A test that could assemble a
// set some other way would be testing something production cannot produce.
func seatedWith(t *testing.T, q Q, entries ...Retrieved) C {
	t.Helper()
	c := seatedSet(q)
	for _, e := range entries {
		require.NoError(t, c.admit(e.At, e.Score))
	}
	return c
}

// seated is seatedWith over an anonymous field.
func seated(t *testing.T, entries ...Retrieved) C {
	t.Helper()
	return seatedWith(t, anyQ(t), entries...)
}

// at is one retrieval's finding: a resolved part carrying a vector, and the number
// the retrieval measured.
func at(key string, score float64, v []float64) Retrieved {
	return Retrieved{At: chunkWithVec(key, 0, v), Score: score}
}

// atNoVector is what the term retrieval produces: a position in a document with no
// partition and no vector.
func atNoVector(key string, score float64) Retrieved {
	return Retrieved{At: provisionalOf(key, 0), Score: score}
}

// zeroChunk is the one Chunk another package can build: the zero value, which names
// no document. It is what the gate refuses.
func zeroChunk() document.Chunk { return document.Chunk{} }

// mustSeat puts one chunk through the gate, for tests that choose an evaluation and a
// vector INDEPENDENTLY — a high score on a near-duplicate vector is the exact shape
// MMR's lambda trades against, and an evaluation computed from the vector could not
// express it. Production cannot do this either: it goes through the same gate, but
// the number it hands the gate is whatever its own instrument measured.
func mustSeat(t *testing.T, c *C, key string, eval float64, v []float64) {
	t.Helper()
	require.NoError(t, c.admit(chunkWithVec(key, 0, v), eval))
}

// mustSeatNoVector is the same, for a candidate carrying no vector — what the term
// retrieval produces.
func mustSeatNoVector(t *testing.T, c *C, key string, eval float64) {
	t.Helper()
	require.NoError(t, c.admit(provisionalOf(key, 0), eval))
}

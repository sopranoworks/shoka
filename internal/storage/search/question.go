package search

import (
	"context"
	"iter"

	"github.com/sopranoworks/shoka/internal/storage/document"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// Corpus is the other side of the field: one project, bound before the question was
// raised and resolved when the field opened.
//
// # No method takes a namespace, a project name or a directory
//
// Every one of them takes the QUESTION. What corpus a question is asked of is the
// field's answer and was settled when it opened; an implementation knows which
// project it is because it was made for that project, not because a stage keeps
// telling it. That is the whole of what "no stage takes a namespace, a project name
// or a resolved directory as an argument" means in code, and it is checkable by
// reading this interface.
//
// # What it may and may not do
//
// It RETRIEVES. It hands back what it found — a position in a document, and the
// number its own instrument measured — and it makes no candidate: a candidate is the
// question's, made at the one gate, within the field. An implementation that assembled
// a ranking of its own would be the assembly this change removes, one layer further
// down.
//
// It also REMEMBERS what it retrieved, which is what the four Retrieved* / BestPart
// methods answer. That is not a second job: provenance is the retrieval's own business —
// a candidate names no retrieval, deliberately — and an answer asks the retrievals what
// they found rather than carrying a field per retrieval beside every candidate. The
// questions are asked for the documents that reached the ANSWER, which the seats bound,
// so what they cost follows the answer and never the corpus.
//
// Every one of those four asks about ONE DOCUMENT, and now without exception: each takes
// a path and answers what a retrieval found in that document. Coverage used to sit among
// them and asked something else entirely — the QUESTION against the FIELD, a fact that is
// true of a search which found nothing at all. It is the term retrieval's second return
// value now, and it reaches the answer on the set (C.cov).
//
// # It streams, and it is never told how many are wanted
//
// Every retrieval that can find more documents than a set has seats hands them over one
// at a time. None of them reads Q.Seats, none truncates, and none sorts by anything a
// consumer asked for: a retrieval guarantees an ORDER and the set counts. That split is
// the whole mechanism — a term in one document ends because its stream ends, a term in
// every document ends because the seats fill, and there is no threshold, no stop-word
// list and no third case between them.
type Corpus interface {
	// Open resolves the corpus and says which corpus it is, or says why it cannot be
	// resolved. It is called once, by Ask, as the field opens; nothing calls it
	// again, and the identity it returns is what the field then holds as its own.
	Open() (Identity, error)
	// Phrase is what the substring walk retrieves, as a STREAM: every document that
	// contains the question's words, in walk order, each at the line the words are on
	// and carrying the words in their context. Its instrument is containment, so its
	// scale has one value on it — see Q.ToCexact.
	Phrase(q Q) (iter.Seq[Retrieved], error)
	// Embedding is what the question's phrase embeds to, or the reason it could
	// not be embedded. A nil vector with a nil error is a corpus with no embedder
	// configured, which is ordinary and is what makes the question ToClex's.
	Embedding(ctx context.Context, q Q) (*vector.EvaluationVector, error)
	// Terms is what term scoring retrieves, as a STREAM: the documents the question's
	// terms name, with the score that ranked each — and, beside it, WHICH of the
	// question's terms the corpus holds at all.
	//
	// The two come back together because they are one reading. Splitting the phrase
	// into terms and opening the corpus's statistics for them is what both need, and
	// it happens once: the coverage is read off the same term table the stream is
	// then pulled from, so nothing traverses anything twice to know it. A coverage
	// asked for separately would be a second opening of the same instrument, and it
	// would be askable of a search whose terms were never retrieved — which is a
	// fact about a derivation that did not run.
	//
	// A corpus that cannot read its statistics reports Coverage{} — no measurement,
	// which is NOT "every term is absent".
	//
	// It points at NO POSITION, and that is BM25 being honest about its own
	// instrument: a term score is a statement about a whole document and determines no
	// passage in it. Where in such a document the question is answered is a different
	// measurement, made by a different instrument, and it is asked — of Locate — for
	// the documents this retrieval's score SELECTED rather than for every document it
	// offered. That split is why this method may be pulled to exhaustion without the
	// search reading a file per document of a common term.
	Terms(q Q) (iter.Seq[Retrieved], Coverage)
	// Locate is where in a document this question is answered, and the words there.
	//
	// It is asked of a document a derivation has already SELECTED, never of one it is
	// considering, so the number of times it runs is the seats and never the corpus.
	// The answer is the part the document's own vectors say is closest to what was
	// asked; a document nothing can measure comes back at no position — its head, line
	// 0 — which is this path's one spelling of "no position was determined".
	//
	// It is NOT a candidate filling itself in later. Nothing leaves the derivation
	// unlocated: the set this is applied to is re-admitted through the gate with the
	// located chunks, so every candidate any consumer sees carries the words at the
	// position it names, exactly as one that was located when it was found does.
	Locate(q Q, at document.Chunk) (document.Chunk, error)
	// Compare orders two documents by the corpus's own rule for a document's time,
	// newest first: -1 when a is newer than b, +1 when it is older, and 0 when the
	// rule cannot separate them.
	//
	// It is a COMPARISON and not a value, and that is the point: this package must not
	// know that a document has a name, that a name may carry a date, that a commit
	// lands, or which of those answers first. It knows there is an order over documents
	// and that the corpus is what holds it. Everything the rule is — the two steps,
	// which one is free, when the second runs, what it does with what it finds — is on
	// the other side of this line, written once (storage.resolve).
	//
	// 0 is an answer, not a failure: two documents the rule cannot tell apart. What
	// breaks a genuine tie is the CALLER's business — see ranksAbove, which finishes
	// with the key so that a ranking is reproducible.
	Compare(a, b *document.FileRef) int
	// RetrievedByTerms is what the term retrieval's instrument measures for a
	// document, and whether it measures anything at all. It is the `lexical` column
	// of an answer.
	//
	// The two facts are separate on purpose: a document no query term occurs in and a
	// document scored at zero are different things about a search, and reporting them
	// alike would put a number on a document nothing measured.
	RetrievedByTerms(path string) (score float64, measured bool)
	// RetrievedByMeaning is what the cosine retrieval returned for a document, and
	// whether it returned it at all: the part it scored and that part's cosine. It is
	// an answer's `semantic` provenance and its similarity.
	RetrievedByMeaning(path string) (Retrieved, bool)
	// RetrievedByPhrase is what the substring walk found in a document, and whether
	// it walked to it at all: the line the words are on and the words in context. It
	// is an answer's `exact` provenance.
	RetrievedByPhrase(path string) (Retrieved, bool)
	// BestPart is the document's highest-scoring part against THIS question, and
	// whether the document has parts to score. It is what an answer reports as a
	// substring match's similarity — a different question from anything the
	// retrievals asked, which is why it takes the question and the three above do
	// not: those ask a retrieval what it already retrieved, and the question is
	// implied by which retrieval is being asked.
	BestPart(q Q, path string) (Retrieved, bool)
	// Meanings is what the cosine scan retrieves, as a STREAM: the parts whose
	// vectors are closest to the question's, best first, each carrying the vector it
	// was measured by and the words of the part it measured. The evaluation is not
	// returned with them because the derivation computes it — see Q.ToCvec.
	Meanings(ctx context.Context, q Q) (iter.Seq[document.Chunk], error)
	// Judge is the reranker this corpus has, or nil for one that has none.
	Judge() Judge
}

// Retrieved is one thing a retrieval found: where in a document it found it, and the
// number its own instrument measured. It is NOT a candidate — it carries no seat, no
// rank and no place in any ranking — because making candidates is the question's.
//
// Its fields are exported because a retrieval is implemented outside this package and
// has to be able to say what it found. What it cannot do with them is put anything in
// a C: the gate is unexported, and this type has no path to one.
type Retrieved struct {
	// At is what the retrieval points at: the document, the line its instrument
	// found, and the WORDS there. A line, because that is the unit every surface
	// reporting a position reports and nothing converts it, here or after; the
	// words, because a retrieval that found something had the document open to find
	// it, and taking them then is one read rather than a second one later.
	At document.Chunk
	// Score is what that retrieval measured, on its own scale.
	Score float64
}

// Q is the question, raised at the door, holding the field it opened.
//
// # Q(CTX, V)
//
// The vector is what the same phrase embedded to — a derivation of the one question,
// not a second question — and nil is ordinary: a corpus with no embedder configured,
// or one whose backend is unreachable, raises exactly the same question and derives it
// with ToClex.
//
// # The zero value is not a question
//
// Its fields are unexported and Ask is the only way to fill them, so the only Q
// another package can build is Q{} — no phrase, no corpus, no field — and every
// derivation on it refuses (ErrNoCorpus). There is nothing to construct half of.
type Q struct {
	// in is the field this question opened. Unexported, of an unexported type: it
	// cannot be named, built or read from outside this package.
	in field
	// vec is what the phrase embedded to, or nil while nothing has embedded it —
	// the same optional-pointer spelling document.Query and document.Chunk use, for
	// the same reason.
	vec *vector.EvaluationVector
}

// Ask raises a question of a corpus and opens its field: the corpus resolved, the
// defaults applied, the names validated. It is what the door does, and it is all the
// door does.
//
// It does not embed. The vector is a derivation of the question and belongs to
// ToCvec, which is where the embedder is asked and where a failure to embed means the
// question is ToClex's rather than a damaged ToCvec's.
func Ask(corpus Corpus, phrase, searchIn string, mode Mode, limit int, from, to string) (Q, error) {
	if phrase == "" {
		return Q{}, ErrNoPhrase
	}
	if corpus == nil {
		return Q{}, ErrNoCorpus
	}
	in, err := parseSearchIn(searchIn)
	if err != nil {
		return Q{}, err
	}
	// The range is validated HERE, with the rest of the field's members, and for the
	// same reason: a bound nothing checked must not reach a walk. An open end is filled
	// with the corresponding end of what a date can be, so nothing downstream branches
	// on absence.
	within, err := ParseWithin(from, to)
	if err != nil {
		return Q{}, err
	}
	id, err := corpus.Open()
	if err != nil {
		return Q{}, err
	}
	return Q{in: field{
		phrase:   phrase,
		id:       id,
		corpus:   corpus,
		searchIn: in,
		mode:     mode,
		limit:    limit,
		// The seats are DERIVED from the limit and not compared with it: the caller
		// says how many rows the answer offers, and how wide a pool each ranked half
		// needs in order to fill them follows from that (seatsFor).
		seats:    seatsFor(limit),
		verdicts: &verdicts{},
		within:   within,
	}}, nil
}

// Text is the question as it was asked. A retrieval takes the words from here and
// from nowhere else.
func (q Q) Text() string { return q.in.phrase }

// Vector is what the phrase embedded to, or nil while nothing has. It is what makes
// a Q stand on either side of document.Cosine exactly as a chunk does, boxing
// nothing.
func (q Q) Vector() *vector.EvaluationVector { return q.vec }

// Corpus is WHICH corpus this question was raised of — the field's own identity, not
// the implementation it reaches through. It is what a log line, a diagnostic or an
// error says about a search, and it is the whole of what sameField compares.
func (q Q) Corpus() Identity { return q.in.id }

// SearchIn is which side of a document this question is asked of.
func (q Q) SearchIn() SearchIn { return q.in.searchIn }

// Within is which part of the corpus this question is asked of. Every retrieval reads
// it and bounds ITS OWN walk by it — that is what "the range bounds the walk, it does
// not filter after it" means in code, and it is why this is readable at all.
func (q Q) Within() Within { return q.in.within }

// Mode is which derivation the request asked for.
func (q Q) Mode() Mode { return q.in.mode }

// Limit is how many additions the ANSWER may carry. The answer's assembly is the
// door's, so the door reads this; no stage in the derivation does.
func (q Q) Limit() int { return q.in.limit }

// Seats is how many candidates a RANKED derivation's set may hold — the pool a fusion
// needs to see.
//
// No retrieval reads it. It used to be read by two of them, to bound their own work
// before handing over a population the gate would then bound again; they stream now, so
// the bound is applied in exactly one place and the source cannot know it. What is left
// here is a reader inside this package (ToClex and ToCvec, opening their sets) and the
// tests that assert the numbers.
func (q Q) Seats() int { return q.in.seats }

// BoundingTheAnswer is this same question, asked by a caller whose `limit` bounds every
// row of the answer rather than the additions alone.
//
// It is the librarian's question and it is not the search_files tool's: see
// field.answerBound for the two readers and why one number cannot mean the same thing to
// both. Nothing else about the question changes — same corpus, same phrase, same range,
// same seats — so the two callers are ranked identically and differ only in how much of
// the ranking the answer carries.
func (q Q) BoundingTheAnswer() Q {
	out := q
	out.in.answerBound = true
	return out
}

// Reading is this same question, asked by a caller that will READ some of the answer's
// rows rather than list them all: how many places it has for reading, and which documents
// it has already put in front of its reader during this attempt.
//
// It is the second thing a caller says about what kind of caller it is (the first is
// BoundingTheAnswer), and it is said in the QUESTION for the same reason: which rows are
// read is decided from what the JUDGE promoted and what the meaning retrieval MEASURED,
// neither of which crosses the boundary, so the decision is the derivation's and the
// numbers it needs have to arrive with the question. What comes back is the outcome —
// R.Reading, positions in the rows — and the caller reads what it is told to read.
//
// A caller that reads nothing says nothing: places <= 0 leaves the answer with no read
// places at all, which is every consumer of search_files.
//
// The served paths are COPIED. A question is a value and its field is fixed when it is
// accepted; a caller that went on mutating the set it handed over would be changing the
// world a derivation had already begun in.
func (q Q) Reading(places int, alreadyRead []string) Q {
	out := q
	out.in.readPlaces = places
	if len(alreadyRead) > 0 {
		out.in.served = make(map[string]struct{}, len(alreadyRead))
		for _, p := range alreadyRead {
			out.in.served[p] = struct{}{}
		}
	}
	return out
}

// window is how many candidates a ranked half is OPENED at, and it is twice the seats.
//
// The two numbers are different things and the difference is what MMR is for. The seats
// are how many candidates the fusion is to see per half — the pool the caller's `limit`
// derives (see seatsFor). The window is how many the half retrieves so that
// SOMETHING CHOOSES which of them the fusion sees: MMR selects `seats` out of `window`,
// declining a candidate that repeats one it has already taken, so the seats can be filled
// with `seats` distinct pieces of material rather than with whatever the retrieval's own
// order happened to put first.
//
// Twice, and not more, because the cost of the window is a document read per seat in the
// term half (located) and a cosine per selected-pair in MMR. Doubling is the smallest
// window in which selection can differ from truncation at all: at 1× MMR has nothing to
// decline, which is exactly the pass-through this replaces.
//
// It is unexported and read in one function. A half that opened at the seats would make
// MMR a permutation of what it was given, and there is no caller that wants one.
func (q Q) window() int { return 2 * q.in.seats }

// embedded is the same question carrying what its phrase embedded to. It is
// unexported: the vector is ToCvec's to obtain, and a Q whose vector came from
// somewhere other than this question's own phrase would be an embedding of something
// the question does not say.
func (q Q) embedded(v *vector.EvaluationVector) Q {
	return Q{in: q.in, vec: v}
}

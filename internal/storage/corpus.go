package storage

import (
	"context"
	"iter"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/sopranoworks/shoka/internal/storage/document"
	"github.com/sopranoworks/shoka/internal/storage/search"
	"github.com/sopranoworks/shoka/internal/storage/vectorindex"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// projectCorpus is a store and a project.
//
// That is the whole of what a corpus IS here, and it is what a caller opens when it means
// to consult a project. It OUTLIVES every search made against it — a corpus is not
// something a request brings into being — and until 2026-08-22 nothing in this package
// said so: the only value wearing the corpus's name was constructed at the door, per
// search, so nothing could rest on it.
//
// # What is on it
//
// The store, the namespace, the project name, and the memo of what the judge has already
// said. Everything else a corpus HAS — the embedder, the chunk index, the term statistics,
// the judge itself — is the store's and is reached through `s`, where it is already held
// for as long as the process runs (FSGitStorage.vecStores, .indexes, .catalogs). Nothing
// is copied here that the store already keeps, and nothing here is a second home for it.
//
// # What is NOT on it
//
// What one search found. That is searchRecord's, below, and the split is the point: a
// value that remembers a question's retrievals is spent when that question is, so while
// the two were one type there was nowhere for anything longer-lived to go.
type projectCorpus struct {
	s         *FSGitStorage
	namespace string
	project   string

	// verdicts is what the judge has already said about passages of this corpus.
	//
	// It is HERE, and not in the question's field, because that is the lifetime a
	// verdict has: the judge is a function of a query and a sequence of passages, and
	// what it answered does not stop being true when the search that provoked it ends.
	// A cache in the field (0968fe8) lived exactly as long as one Ask, and the door
	// calls Ask once per search, so it saved a repeat within one search and no repeat
	// between two — which is the case that exists.
	//
	// Nothing outside can see it. It is reached only through judge(), which hands the
	// path a search.Judge that answers from here when it can; the path does not know a
	// memo exists, no accessor returns one, no configuration names it, no counter
	// counts it and search.RerankOutcome is unchanged. A consumer cannot tell a hit
	// from a call, because what it is handed is the same scores either way.
	verdicts verdictMemo
}

// corpusFor is the project's corpus, opened on first use and held for as long as the
// store is.
//
// One per project, keyed and guarded exactly as the catalog, the derivative index, the
// deleted-log and the vector store are, and for the same reason: it is what the project
// HAS, not what a request is doing. It is dropped by evictProjectHandles, which runs when
// a project is deleted, renamed or moved — the only moments at which this corpus stops
// being the corpus it was.
func (s *FSGitStorage) corpusFor(namespace, projectName string) *projectCorpus {
	key := projectKey(namespace, projectName)
	s.corpusMu.Lock()
	defer s.corpusMu.Unlock()
	if c, ok := s.corpora[key]; ok && c != nil {
		return c
	}
	c := &projectCorpus{s: s, namespace: namespace, project: projectName}
	s.corpora[key] = c
	return c
}

// forOneSearch opens the record ONE question keeps of what it retrieved. It is the
// door's, and the door's alone: nothing else in this package makes one.
func (c *projectCorpus) forOneSearch() *searchRecord { return &searchRecord{of: c} }

// judge is the reranker this deployment has, wrapped in what this corpus remembers of it,
// or nil for a deployment that has none.
//
// The wrapper is not a stage and decides no order: it returns exactly the scores the judge
// returned, and the only thing it changes is whether the judge was asked. That is why it
// can sit on this side of the port at all — the path's ranking is the judge's either way.
func (c *projectCorpus) judge() search.Judge {
	j := c.s.rerankJudge()
	if j == nil {
		// Absent, not broken: the shipped configuration until a judge is installed.
		// Wrapping nil would hand search.C.rerank a non-nil Judge that refuses, which
		// is a different thing entirely.
		return nil
	}
	return rememberedJudge{j: j, m: &c.verdicts}
}

// searchRecord is ONE question's record of what it retrieved, and it is what
// search.Corpus is implemented by.
//
// It is why no stage of the derivation takes a namespace, a project name or a resolved
// directory: this value knows which project it is because the corpus it was opened from
// was made for that project, and every method below takes only the question.
//
// # It is per search, and that is what lets it remember
//
// One is made at the door and lives exactly as long as one search. That is what lets it
// remember what its own retrievals returned — which the ANSWER asks it for, to report a
// result's provenance — without any of that travelling beside the candidates. A candidate
// names no retrieval; the retrieval remembers what it retrieved.
//
// # And it is why it is not the corpus
//
// Every member below is about ONE question: which documents it retrieved, by which
// retrieval, and what was measured of them. None of it can be reused by the next question.
// So nothing that ought to outlive a search may be kept here, and what was — the judge's
// verdicts, cached in a field opened per Ask — is on projectCorpus now.
type searchRecord struct {
	// of is the corpus this search is of. It is the WAY TO the store, the project and
	// what the corpus remembers between searches, and it is the one member here that is
	// not this question's own.
	of *projectCorpus

	// dir is where the corpus resolved to, settled once when the field opened.
	dir string
	// st is the project's chunk index, or nil for a project with nothing embedded
	// yet. Read once, when the field opens, because both retrievals and the answer
	// ask for it.
	st *vectorindex.Store

	// termSrc and qterms are the INSTRUMENT the term retrieval measured with, kept
	// from the one call that opened it. They are what the answer asks for a document's
	// `lexical` score.
	//
	// It is the instrument and not a table of results, and that is the difference that
	// matters: the retrieval now offers every document its terms name, so a map of
	// what it measured would grow with a term's document frequency — the materialised
	// population the whole shape exists to avoid. What is kept here is three numbers
	// and a df map of the query's own terms, and the score is asked for the documents
	// that reached the ANSWER, which the seats bound.
	//
	// The number is identical either way: scoreOf is a function of the query, the
	// document and the corpus statistics, and it is the same function that ranked the
	// candidate.
	termSrc termSource
	qterms  []string
	// qidfs is the inverse document frequency of each query term, which is a property
	// of the QUESTION and the corpus and of no document. It is built once, where the
	// instrument is opened, because scoring a path used to build it again — one map per
	// ask, for a map whose contents cannot change while this record lives.
	qidfs map[string]float64

	// term is what the instrument above measures for a path, by path, kept from the
	// first time anything asked.
	//
	// Same shape and the same reason as `best`. The comment above says a TABLE of what
	// the retrieval measured would grow with a term's document frequency, and that is
	// true of the STREAM, which offers every document its terms name. It is not true of
	// this: what is asked for is the documents that reached the ANSWER, which the seats
	// bound, and each of them is now asked for at least twice — once where the ordering
	// places the whole population and once more where a row it offers reports the
	// number.
	//
	// What one ask costs is a posting lookup in the term index, which is a read. Paying
	// it per ask made ordering the whole population cost a read per candidate per
	// judgement; paying it per path makes it a read per candidate, once.
	//
	// A zero is remembered as a zero, and it is the map's presence and not the value
	// that says the question was asked: a document at score 0 and a document no query
	// term occurs in are the same to a reader (both report no measurement) and different
	// here (only the second is free to recompute).
	term map[string]float64

	// phrase is what the substring walk retrieved, by path: the position it found and
	// the words there, exactly as it handed them to the gate. Same reason again — the
	// walk remembers what it walked.
	//
	// It holds what the walk YIELDED and not a result row: a row is the answer's and is
	// made from a candidate, and keeping one here would be the answer assembled on the
	// side, one retrieval at a time.
	phrase map[string]search.Retrieved

	// vec is what the question's phrase embedded to, kept from the one call the
	// derivation made. The ANSWER needs it — a substring match's reported similarity
	// is the cosine between the question and that file's best part, which is a
	// different question from anything the retrievals asked — and the question the
	// door holds is the unembedded one, because embedding is ToCvec's and happens
	// inside it. One embed per search either way.
	vec *vector.EvaluationVector

	// meaning is what the cosine retrieval returned, by path: the file's own
	// similarity and the span of the chunk that scored it.
	//
	// This is the provenance the answer's `match` field reports, and it lives here
	// because provenance is the RETRIEVAL's business. A candidate that named which
	// retrieval found it would grow a field per retrieval, which is exactly the shape
	// the path was reorganised to remove; asking the retrieval what it retrieved adds
	// nothing to a candidate and nothing travels beside the set.
	meaning map[string]search.Retrieved

	// best is what measuring a path's parts against THIS question found, by path,
	// kept from the first time anything asked.
	//
	// It is a memo of one read and not a fourth retrieval. Two things ask for the same
	// measurement and they ask at different moments: Locate, when the term derivation
	// resolves a candidate's position, and BestPart, when the answer wants the number
	// that measurement produced. Reading the path's stored records twice would decode
	// every one of its vectors twice for one answer — which is what asking a second
	// time used to cost, and is why the term-only row's cosine was measured, dropped,
	// and reported as absent.
	//
	// It is sound to memo by path alone because a record is one search: the question's
	// text is fixed when the field opens and `vec` is written once, by the one embed
	// the derivation makes, so what a path measures cannot change while this value
	// lives. A path measured before the embedding lands is remembered as not measured,
	// which is what mode:"exact" is and what it must stay.
	best map[string]pathChunkView
}

// Open resolves the corpus. A project that cannot be resolved is the one failure a
// question can have before it has retrieved anything, and it is reported here rather
// than as an empty result.
func (c *searchRecord) Open() (search.Identity, error) {
	dir, err := c.of.s.getProjectPath(c.of.namespace, c.of.project)
	if err != nil {
		return search.Identity{}, err
	}
	c.dir = dir
	c.st = c.of.s.vectorForRead(c.of.namespace, c.of.project)
	c.meaning = make(map[string]search.Retrieved)
	c.phrase = make(map[string]search.Retrieved)
	c.best = make(map[string]pathChunkView)
	c.term = make(map[string]float64)
	// What the field then holds as its own. The corpus is asked once, here, because
	// this is the moment the project was resolved; afterwards the field can say which
	// corpus it is without this value existing at all.
	return search.Identity{Namespace: c.of.namespace, Project: c.of.project, Dir: dir}, nil
}

// Embedding is what the question's phrase embeds to.
//
// A corpus with no embedder configured returns (nil, nil): not an error, and not a
// degradation of this retrieval — it is what makes the question the term
// derivation's, which is a whole derivation.
func (c *searchRecord) Embedding(ctx context.Context, q search.Q) (*vector.EvaluationVector, error) {
	if !c.of.s.VectorConfigured() {
		return nil, nil
	}
	cfg := c.of.s.currentVecConfig()
	v, err := cfg.Embedder.Embed(ctx, q.Text())
	if err != nil {
		return nil, err
	}
	if v == nil {
		// An Embedder returning (nil, nil) is permitted by the interface and done by
		// neither shipped implementation; it used to be a panic at the first
		// dereference.
		return nil, vector.ErrNilVector
	}
	c.vec = v
	return v, nil
}

// Terms is the term retrieval, as a STREAM: the documents the query's terms name, most
// informative term first and within each term newest first, each with what BM25
// measured for it.
//
// # It is not told how many are wanted
//
// It reads no seat count, truncates nothing and sorts nothing by anything a consumer
// asked for. What it yields, it yields because the postings hold it; what stops it is
// the consumer letting go — and since 5502afb's consumer keeps the BEST it is offered
// rather than the first, the consumer lets go only when the postings run out.
//
// # It points at NO POSITION, and that is BM25 being honest
//
// A term score is a statement about a WHOLE DOCUMENT. It determines no passage in it —
// this file has said so since the scoring landed — so what this retrieval hands over is
// the document and the number, at line 0, with no part and no words. Where the question
// is answered inside such a document is a different measurement made by a different
// instrument, and it is asked of Locate, for the documents this retrieval's score
// SELECTED.
//
// That split is not bookkeeping. Resolving a passage costs a read of the document and
// of its stored parts; doing it here, where every document of a common term is offered,
// would make a search read a file per document of that term — the corpus walk the
// maintained postings exist to remove. Doing it in Locate costs one read per seat.
//
// # The range bounds the walk
//
// Q.Within reaches the posting cursor as a key range (recency.Range.Bounds), so a
// document outside it is not traversed, not decoded and not scored. Nothing filters
// afterwards.
//
// # Best-effort
//
// A project whose statistics cannot be read yields nothing. A missing term retrieval
// degrades recall; it must never fail a search.
func (c *searchRecord) Terms(q search.Q) (iter.Seq[search.Retrieved], search.Coverage) {
	// The ONE split of the question's text on the term side, and the ONE opening of
	// the term table: the coverage and the stream are two readings of that one
	// instrument, taken here, before either is pulled.
	qterms := lexicalTokens(q.Text())
	src := c.of.s.termSourceFor(c.of.namespace, c.of.project, qterms)
	if src == nil {
		// No term table means no measurement — NOT "every term is absent". Reporting
		// the latter would make an unavailable index indistinguishable from a query
		// whose words the corpus does not use. An empty stream, and a coverage that
		// says it measured nothing.
		return func(func(search.Retrieved) bool) {}, search.Coverage{}
	}
	c.termSrc, c.qterms = src, qterms
	// The idfs, built once, here: they are a function of the query terms and the
	// corpus, both settled at this line, and scoring a path rebuilt them per ask.
	c.qidfs = idfsOf(src, qterms)
	// Read off the same df map the stream is about to be pulled from — no second
	// traversal, and nothing walked that the retrieval was not going to walk.
	cov := coverageOf(src, qterms)
	return func(yield func(search.Retrieved) bool) {
		for h := range termStream(src, qterms, rangeOf(q.Within())) {
			at, err := document.NewChunk(document.NewFileRef(h.Path), document.Part{}, 0, "")
			if err != nil {
				// The only way this can fail is an empty path, which the scoring
				// cannot produce. Reported rather than repaired.
				c.of.s.log().Debug("term retrieval: names nothing",
					slog.String("path", h.Path), slog.String("reason", err.Error()))
				continue
			}
			if !yield(search.Retrieved{At: at, Score: h.Score}) {
				return
			}
		}
	}, cov
}

// Locate is where in a document this question is answered, and the words there.
//
// # Which instrument answers, and why not the terms
//
// The part the document's OWN chunk vectors say is closest to what was asked — not the
// line a matched term is on. A term's position is where the WORD is, not where the
// ANSWER is: 1820fec measured a judgement being shown a document's title and tags while
// the sentence it answered with sat at line 36. So the passage is asked of the one thing
// that measures passages.
//
// # A document nothing can measure
//
// No embedder, a backend that would not answer, a document the indexer has not reached:
// it comes back at NO position — line 0, the head of the file, no part. 0 is this path's
// one spelling of "no position was determined" and it is never a claim that the answer is
// on line 0. It is never dropped, because a derivation that removed a document BM25
// ranked for want of a vector is 8cb435c.
//
// # It is bounded by the seats, not by the corpus
//
// The derivation asks this of the candidates it SEATED (search.C.located), which is at
// most the field's seats however many documents the term stream offered.
func (c *searchRecord) Locate(q search.Q, at document.Chunk) (document.Chunk, error) {
	path := at.Key()
	file := document.NewFileRef(path)
	v := c.bestChunkFor(q, path)
	if !v.Found {
		return document.NewChunk(file, document.Part{}, 0, c.headText(path))
	}
	best := v.BestChunk
	return document.NewStoredChunk(file, best.Part().Ordinal(), best.Span(), best.Vector(),
		c.chunkText(path, v.Best.StartLine, v.Best.EndLine))
}

// Compare is the corpus's own order over two documents, newest first — the port's side
// of the rule that decides when a document is.
//
// It is the ranking's tie-break asking the one function (storage.resolve) rather than
// reading a field it happens to be able to see. The gate calls it only where two
// candidates SCORED alike, and the rule itself only reaches the record where the two
// documents' names carry the same day or carry none — so what this costs follows genuine
// ties, not the corpus and not a term's document frequency.
func (c *searchRecord) Compare(a, b *document.FileRef) int {
	return c.of.s.compare(c.of.namespace, c.of.project, a, b)
}

// Meanings is the cosine retrieval, as a STREAM: the part of each file whose vector is
// closest to the question's, best first, carrying the vector it was measured by and the
// words of the part it measured.
//
// # What streaming does and does not save here
//
// It saves the per-document work after the seats fill: the record rebuilt through the
// stored-chunk constructor, and the read that takes the part's words. It does NOT save
// the scan. A cosine ranking has no first element until every stored part has been
// scored — vectorSearchChunks walks the whole store (st.ForEachChunk) because that is
// what "closest" means — so the ordering exists before the stream does. That is a
// property of the measurement and not of this seam, and it is stated rather than dressed
// up: the stream here yields an order that was computed, where the term stream yields an
// order that was stored.
//
// It returns the chunk and not a number. The evaluation is the QUESTION's, computed where
// the candidate is made, so there is no way for a retrieval to assert a similarity
// nothing measured.
func (c *searchRecord) Meanings(_ context.Context, q search.Q) (iter.Seq[document.Chunk], error) {
	if c.st == nil {
		// The project has nothing embedded yet. The backend is available, so this is
		// not a degradation — there is simply nothing to retrieve.
		return func(func(document.Chunk) bool) {}, nil
	}
	dq, err := document.NewQuery(q.Text(), q.Vector())
	if err != nil {
		return nil, err
	}
	results, err := c.of.s.vectorSearchChunks(c.st, dq)
	if err != nil {
		return nil, err
	}
	within := rangeOf(q.Within())
	return func(yield func(document.Chunk) bool) {
		for _, r := range results {
			// Outside the field's range is outside the field. The cosine scan has no
			// key order a range can bound, so this is where the range applies to it —
			// before the part is rebuilt and before its words are read, which is the
			// work a document costs here. It is the same comparison the posting
			// cursor makes, against the same two bounds, so the two halves of a
			// narrowed search are over the same documents.
			if within.Set() && !within.Holds(c.of.s.orderOf(c.of.namespace, c.of.project, r.Path)) {
				continue
			}
			v := c.of.s.chunkVecsForPath(c.st, r.Path, dq, document.Chunk{})
			if !v.Found {
				continue
			}
			// The record holds a span and a vector and no words, so the part is built
			// again with the words it spans. This is the one read a meaning candidate
			// costs, and it is paid when the candidate is yielded.
			best := v.BestChunk
			at, cerr := document.NewStoredChunk(best.File(), best.Part().Ordinal(), best.Span(),
				best.Vector(), c.chunkText(r.Path, r.StartLine, r.EndLine))
			if cerr != nil {
				c.of.s.log().Debug("meaning retrieval: part names nothing",
					slog.String("path", r.Path), slog.String("reason", cerr.Error()))
				continue
			}
			// What the retrieval RETURNED, kept as it handed it over: the part it
			// scored and the cosine it measured. The part is `at` — the same value
			// yielded to the gate — so the position the answer reports as this
			// document's best part is the position of the part the candidate refers
			// to, by construction rather than by two computations agreeing.
			c.meaning[r.Path] = search.Retrieved{At: at, Score: r.Similarity}
			if !yield(at) {
				return
			}
		}
	}, nil
}

// Phrase is the substring walk, as a STREAM: every document that contains the question's
// words, in walk order, each at the line those words are on, carrying them in context.
//
// # It reads nothing extra, and it reads no further than it is pulled
//
// The walk opens a document to decide whether it matches — that is what matching means
// here — and produces the line and the excerpt while it has it open. So what this yields
// is what the walk already made, turned into positions; and because the walk is itself a
// stream, a consumer that stops taking stops the reading. The walk's rows are remembered
// beside it because the ANSWER asks which documents it retrieved, and that is the
// retrieval's business rather than a candidate's.
//
// # A filename-only match names no position in the document
//
// Its words are in the name and not in the text, so there is no line and no excerpt:
// line 0, no words. The contract says exactly this (docs/contracts/mcp-v1.md#clause-search-exact-output),
// and it is why the phrase instrument's one value is containment rather than a
// measurement of anything.
func (c *searchRecord) Phrase(q search.Q) (iter.Seq[search.Retrieved], error) {
	dq, err := document.NewQuery(q.Text(), nil)
	if err != nil {
		return nil, err
	}
	found, err := c.of.s.walkMatches(c.of.namespace, c.of.project, dq, q.SearchIn().String(), q.Within())
	if err != nil {
		return nil, err
	}
	return func(yield func(search.Retrieved) bool) {
		for m := range found {
			at, cerr := document.NewChunk(document.NewFileRef(m.Path), document.Part{}, m.Offset, m.Snippet)
			if cerr != nil {
				c.of.s.log().Debug("phrase retrieval: position names nothing",
					slog.String("path", m.Path), slog.String("reason", cerr.Error()))
				continue
			}
			// Containment is not a measurement: the walk answers yes, and 1 is the
			// whole of what it measured. Nothing reads the number — see Q.ToCexact —
			// but WHERE the walk found the words is what the answer reports for a
			// substring match, so what is remembered is what was handed over.
			found := search.Retrieved{At: at, Score: 1}
			c.phrase[m.Path] = found
			if !yield(found) {
				return
			}
		}
	}, nil
}

// Judge is the reranker this deployment has, or nil for one that has none.
//
// It is the CORPUS's, not this record's: what it hands back answers from what the corpus
// remembers of the judge before troubling the judge itself (projectCorpus.judge). A
// verdict is a function of a query and a sequence of passages, and neither of those is
// this search's property.
func (c *searchRecord) Judge() search.Judge { return c.of.judge() }

// -- what the ANSWER asks: the port's other half ----------------------------------
//
// A candidate names no retrieval. What found a document, and what each instrument
// measured for it, is the RETRIEVAL's business, so the answer asks the retrievals — and
// this value is per search, which is what lets them remember. Each of these is asked for
// the documents that reached the answer, so what they cost follows the answer's rows and
// never the corpus.

// RetrievedByMeaning is what the cosine retrieval returned for a path, and whether it
// returned it at all: the part it scored, and that part's cosine as the score.
func (c *searchRecord) RetrievedByMeaning(path string) (search.Retrieved, bool) {
	r, ok := c.meaning[path]
	return r, ok
}

// RetrievedByTerms is what the term retrieval's instrument measures for a path, and
// whether it measures anything at all. It is the `lexical` column of the answer.
//
// The two facts are separate on purpose: a document no query term occurs in and a
// document scored at zero are different things about a search, and reporting them alike
// would put a number on a document nothing measured. A corpus whose statistics could not
// be read measures nothing, for every path.
//
// Asking the instrument rather than reading a table is what lets the retrieval offer every
// document of a common term without remembering any of them.
func (c *searchRecord) RetrievedByTerms(path string) (float64, bool) {
	// No instrument means no measurement, for every path — a property of the SEARCH,
	// settled before the first ask and unable to change while this record lives. It is
	// answered ahead of the memo for the same reason bestChunkFor answers its two ahead
	// of `best`: a memo of "nothing to measure" is a map insert per ask to reach a
	// conclusion this line states for free, and mode:"exact" is the route where that is
	// the whole population.
	if c.termSrc == nil {
		return 0, false
	}
	v, asked := c.term[path]
	if !asked {
		v = scoreWith(c.termSrc, c.qterms, c.qidfs, "", path)
		if c.term != nil {
			c.term[path] = v
		}
	}
	if v <= 0 {
		return 0, false
	}
	return v, true
}

// RetrievedByPhrase is what the substring walk found in a path, and whether it walked to
// it at all: the line the words are on, and the words in their context. It is the answer's
// `exact` provenance.
func (c *searchRecord) RetrievedByPhrase(path string) (search.Retrieved, bool) {
	r, ok := c.phrase[path]
	return r, ok
}

// BestPart is the file's highest-scoring part against the question — the similarity the
// answer reports for a substring match, and the part's own position beside it.
//
// What it measures against is what the question's phrase embedded to, kept from the one
// call the derivation made — not whatever the passed question happens to carry, because
// the question the door holds is the unembedded one. A corpus with nothing embedded, or
// one whose question was never embedded, measures nothing and says so.
func (c *searchRecord) BestPart(q search.Q, path string) (search.Retrieved, bool) {
	v := c.bestChunkFor(q, path)
	if !v.Found {
		return search.Retrieved{}, false
	}
	return search.Retrieved{At: v.BestChunk, Score: v.Best.Similarity}, true
}

// bestChunkFor is the one read behind BestPart and behind Locate, which need different
// parts of the same answer: BestPart reports the part and its score, Locate rebuilds the
// part with the words its span covers. Reading a path's records twice would decode every
// one of its vectors twice.
//
// The two callers ask at different moments — Locate while the term derivation resolves a
// candidate, BestPart while the answer makes that candidate's row — so "one read" is a
// property of the memo (c.best) and not of the call graph. Without it the second ask
// re-decoded the path's vectors; with it the number the first ask measured is the number
// the row reports, which is the whole of §1's defect.
func (c *searchRecord) bestChunkFor(q search.Q, path string) pathChunkView {
	// The two states in which NOTHING is measurable, and they are properties of the
	// SEARCH rather than of a path: a project with nothing embedded, and a question
	// that embedded to nothing. Both are settled before the first row and neither can
	// change while this record lives, so they are answered here — ahead of the memo,
	// which would otherwise hold one entry per row recording an absence these two
	// lines state for free.
	//
	// mode:"exact" never embeds, which is the route where that is the whole
	// population: its answer asks this per row, and a memo of two hundred "nothing to
	// measure"s is two hundred map inserts to reach the same answer. Measuring caught
	// it — the substring walk allocated 3.6% more with the entries in place.
	if c.st == nil || c.vec == nil {
		return pathChunkView{}
	}
	if v, asked := c.best[path]; asked {
		return v
	}
	v := c.readBestChunk(q, path)
	if c.best != nil {
		c.best[path] = v
	}
	return v
}

// readBestChunk is the read itself: decode the path's stored parts and score each against
// the question. Its caller has already established that there is something to measure.
func (c *searchRecord) readBestChunk(q search.Q, path string) pathChunkView {
	dq, err := document.NewQuery(q.Text(), c.vec)
	if err != nil {
		return pathChunkView{}
	}
	return c.of.s.chunkVecsForPath(c.st, path, dq, document.Chunk{})
}

// chunkText reads a file's [startLine,endLine) lines and returns a trimmed,
// length-capped excerpt. Best-effort: "" on any read error.
func (c *searchRecord) chunkText(rel string, startLine, endLine int) string {
	data, err := os.ReadFile(filepath.Join(c.dir, filepath.FromSlash(rel)))
	if err != nil {
		return ""
	}
	lines := strings.Split(string(data), "\n")
	if startLine < 0 {
		startLine = 0
	}
	if endLine > len(lines) {
		endLine = len(lines)
	}
	if startLine >= endLine {
		return ""
	}
	text := strings.TrimSpace(strings.Join(lines[startLine:endLine], "\n"))
	// Rune-aware: this corpus holds Japanese documents, and a byte slice at 300 would
	// cut one in half. makeSnippet is rune-aware for the same reason.
	const maxRunes = 300
	if r := []rune(text); len(r) > maxRunes {
		text = string(r[:maxRunes]) + "…"
	}
	return text
}

// headText gives a document with no determined passage something to show: its head,
// with the offset left at 0, which is truthful — no position was determined. Never
// invent a position the signal did not supply.
func (c *searchRecord) headText(rel string) string {
	data, err := os.ReadFile(filepath.Join(c.dir, filepath.FromSlash(rel)))
	if err != nil {
		return ""
	}
	text := strings.TrimSpace(string(data))
	const maxRunes = 200
	if r := []rune(text); len(r) > maxRunes {
		text = string(r[:maxRunes]) + "…"
	}
	return text
}

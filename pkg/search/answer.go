package search

import (
	"sort"

	"github.com/sopranoworks/shoka/pkg/document"
)

// The ANSWER: what a set becomes when the search is over.
//
// # Why it is here and not at the door
//
// It used to be a function beside the path — storage.answerFrom, taking a question, a
// corpus and a set, returning rows — with the door then ordering them, trimming them and
// assembling a result around them. Every one of those steps needed something the set
// already had (its order, its seats, its field's limit) or something the field already
// held (which corpus this was), so the door was re-supplying the path with the path's own
// material. A conversion that takes the set and the field as arguments is a conversion
// that belongs to the set.
//
// What it takes is nothing. C.MakeResult is the whole of it.

// Match is one row of an answer.
//
// # What a row is that a candidate is not
//
// A candidate refers to a document and holds ONE evaluation on the scale of whatever
// produced it. A row is what a READER is handed, and it carries three things no candidate
// has and cannot have:
//
//   - PROVENANCE (Match) — which retrievals found this document. A candidate names no
//     retrieval, deliberately: a candidate that did would grow a field per retrieval
//     added. The retrievals remember what they retrieved and the row asks them.
//   - TWO NUMBERS (Lexical, Similarity) — what the term instrument and the meaning
//     instrument each measured for this document, which is not one number and is not the
//     candidate's evaluation. A fused candidate's evaluation is a reciprocal-rank score;
//     no reader has a use for it and the contract promises neither of these to be it.
//   - A SECOND POSITION (ChunkOffset) — where the part that best answers the question
//     sits, which for a substring match is a different place from the matched span.
//
// What it repeats from the candidate is the path, the position and the words. Those are
// repeated because a row is what CROSSES the boundary — it is serialized to JSON and read
// by a client that holds no candidate, no chunk and no set — and the alternative is a
// consumer that must be handed the path's own types to read an answer.
//
// The json tags are the contract's wire shape (docs/contracts/mcp-v1.md) and are
// unchanged: this type moved package, not shape.
type Match struct {
	Path       string   `json:"path"`
	Snippet    string   `json:"snippet,omitempty"`
	Offset     int      `json:"offset,omitempty"`
	Match      string   `json:"match,omitempty"`
	Similarity *float64 `json:"similarity,omitempty"`
	// Lexical is the file's BM25 score for the query's terms — a THIRD signal,
	// orthogonal to both of the others. Match says whether the file contained the
	// query as one literal phrase; Similarity says how close its best passage is in
	// meaning; Lexical says how well its terms match, which is what neither of the
	// others can express for a multi-word query. Unbounded (not a 0..1 score), so it
	// is comparable only against other Lexical values for the same query. nil means
	// no query term occurs in the file, which is different from a score of 0.
	Lexical *float64 `json:"lexical,omitempty"`
	// ChunkOffset is the start line of the file's BEST part against the query — the
	// same part whose cosine is reported in Similarity. It is not a second position
	// for the reader: for a semantic or lexical hit it equals Offset, and only an
	// EXACT hit makes the two differ, because there Offset is the literal substring's
	// own line and the best part was never consulted.
	//
	// A POINTER, and for the same reason Similarity and Lexical are: nil means "no
	// chunk position was determined" (no vector half, nothing embedded yet, an
	// unreadable store), and that is not the same as line 0. Line 0 is a perfectly
	// ordinary part start — it is the OPENING part, the one a report states its
	// outcome in — so a zero sentinel would discard precisely the case this field
	// exists for.
	ChunkOffset *int `json:"chunk_offset,omitempty"`
	// WindowOffset is where, WITHIN the best part, the passage that produced Similarity
	// begins: a 0-based byte offset from the part's own start
	// (docs/contracts/mcp-v1.md#clause-search-window-offset).
	//
	// A part the embedder took whole is one window and carries 0. A part the embedder
	// would not take whole was embedded as overlapping windows; its Similarity is the
	// best of them, and this names the window that won — the chunk's own answer
	// (document.Chunk.WindowOffset), decided where the question met it and carried on
	// the candidate, never computed here. It is what lets whatever serves the part's
	// text grow it outward from the passage that matched rather than truncate it from
	// the head: document.Chunk.Excerpt grows it from exactly this index, via the
	// chunk's own rep, not by reading this field.
	//
	// A POINTER, for exactly ChunkOffset's reason: nil means no part was measured, and
	// that is not the same as offset 0, which is what every one-window part carries.
	// It is present exactly when ChunkOffset is.
	WindowOffset *int `json:"window_offset,omitempty"`
	// Resembles is how alike this row is to an EARLIER row of the same answer —
	// the largest cosine between the two rows' best parts, and the path of the
	// row it was measured against. It is a statement about THIS answer's rows,
	// never about the corpus, and it reports without judging: no threshold, no
	// verdict, nothing dropped or reordered (see spread.go for the measurements
	// this shape was settled — and, after a retraction, re-settled — on).
	//
	// nil means no earlier row could be measured against this one — the first
	// row of every answer, every row of a degraded answer (that route computes
	// no cosines), a row whose document has no stored vector — and that is not
	// a resemblance of 0.0, which would be a measurement.
	Resembles *Resemblance `json:"resembles,omitempty"`
}

// Coverage is which of a question's terms exist in the corpus at all.
//
// It is a property of the QUESTION and the corpus, so it does not vary with the limit or
// with the ordering, and it belongs to no candidate — which is why the answer asks the
// corpus for it rather than accumulating it while walking rows.
type Coverage struct {
	Present []string // query terms that occur somewhere in the corpus
	Absent  []string // query terms that occur nowhere in it
	Known   bool     // false ⇒ no measurement was possible; the slices mean nothing

	// IDFPresent is the most informative PRESENT term's idf, and IDFAbsent is the idf
	// a term this corpus does not hold at all carries. Both are the ranker's own
	// instrument (lexical.go, idfOf) — no second notion of importance is introduced —
	// and they are here because Present alone cannot answer what a reader of coverage
	// actually asks.
	//
	// # Why the term LISTS are not enough
	//
	// "Which terms does the corpus hold" and "does the corpus hold anything this
	// question is ABOUT" are different questions, and function words make them diverge:
	// measured 2026-08-28 over the eleven planted not-found corpora, five of the six
	// UNANSWERABLE questions have present terms — "the", "to", "and", "it", and one
	// content word that every document happens to carry — so a rule reading only
	// len(Present) sees them as covered. The same measurement separates cleanly on
	// informativeness: every present term of an unanswerable question sits at idf
	// 0.001–0.081, and every answerable question has one at 3.718–5.591, against an
	// absent term's 2.639–6.690.
	//
	// A caller comparing the two therefore compares a question's own terms against each
	// other, on this corpus's own scale, rather than against a constant fitted to one
	// corpus's df distribution — which is the shape QueryTermStats was written for and
	// the reason the 2026-08-08 measurement rejected an idf cut.
	//
	// IDFPresent is 0 when the corpus holds none of the terms, which is the same thing
	// the empty Present slice says and is the strongest form of the signal. Both are 0
	// when Known is false, where they mean nothing, exactly as the slices do.
	IDFPresent float64
	IDFAbsent  float64

	// IDFHalf is what a term occurring in HALF this corpus's documents would carry, on
	// the same instrument. It is the bar the informativeness rule compares IDFPresent
	// against, and it says, in the ranker's own units, "most of the corpus does not use
	// this word".
	//
	// # Why the bar is not IDFAbsent, added 2026-09-02
	//
	// It was, and that was a square-root law nobody chose. idf(d) is log((N+1)/(d+0.5)),
	// so `2*IDFPresent > IDFAbsent` is exactly `(d+0.5)^2 < (N+1)/2` — the corpus must
	// hold one of the query's terms in fewer than sqrt((N+1)/2) DOCUMENTS. Halving a
	// logarithm takes a square root of a count, and a real answering word sits at a fixed
	// FRACTION of the corpus, so the bar outruns it as the corpus grows: measured over
	// test_data's own rohrpost-dev, "What is the recommended agent harness?" is covered at
	// 5 documents and uncovered at 10, 20, 40, 80 and all 113, where `recommended` sits at
	// df 13 against a ceiling of 7.05. Below four documents nothing could clear it at all.
	//
	// IDFHalf is scale-free: it is this corpus's own median document frequency, so the
	// question it poses — is the best present term in a minority of documents — means the
	// same thing at every size. It is ALSO the reason no number appears in the consumer:
	// the producer computes it from N through idfForDFf.
	//
	// Zero means the bar was never computed — a hand-built value, an older producer, a
	// wrapper that copied the counts and not the scale — and the rule refuses to compare
	// against it, exactly as Known and IDFAbsent already require. On the real path it
	// cannot be zero for any corpus.
	IDFHalf float64

	// IDFTop is what a term in exactly ONE document would carry: the ceiling for any
	// term this corpus HOLDS. It is carried so the rule can tell an answered question
	// from an unanswerable one — on one or two documents nothing can sit in a minority,
	// so no present term could clear IDFHalf and the comparison measures nothing. That
	// is the hazard Known and IDFHalf are already carried for, arriving a third time:
	// an input that cannot produce a "yes" must not be read as a "no".
	IDFTop float64
}

// or is this coverage, or the other one when this is no measurement.
//
// It is what a set derived from two sets carries (C.Then, C.RRF). There is no
// arithmetic to do and no pair of measurements to reconcile: one retrieval measures
// coverage, at most one side of any merge in this path ever ran it, and a side that ran
// none reports Known=false. So the rule is "keep the measurement", and its whole content
// is that an unmeasured side must not overwrite a measured one.
func (cv Coverage) or(other Coverage) Coverage {
	if cv.Known {
		return cv
	}
	return other
}

// R is what an answer IS.
//
// # Three fields, and why only three
//
// Each is something the SET or its FIELD holds, which is what lets MakeResult take no
// arguments: the rows are made from the set's candidates in the set's own order, the
// terms are what the term retrieval reported when the derivation pulled it and the set
// has carried since (C.cov), and the truncation is the set's own mark.
//
// What is NOT here is the pair the door adds — whether the search DEGRADED and the notice
// that says why. Those are not facts about the answer's content; they are facts about
// which derivation ran, and only the door chose. See storage.HybridSearchResult, which is
// this plus those two, and the report's §4 for what it would take to move them in.
type R struct {
	// Matches is the answer's rows, ordered and trimmed. It is the whole of what a
	// reader reads.
	Matches []Match
	// Terms is which of the query's terms exist in the corpus at all — the answer's
	// one field that is a property of the QUESTION and the FIELD rather than of any
	// document it names. It survives an empty Matches, which is exactly when its
	// reader needs it: a search that returned nothing because the corpus uses none of
	// these words is a different answer from one that returned nothing while holding
	// every one of them.
	Terms Coverage
	// Truncated is true when a derivation had more to give than the answer has room
	// for — in practice the substring walk reaching PhraseSeats.
	//
	// It is what tells a reader that an answer STOPPED rather than ENDED, which is
	// what turns a ceiling from a silent loss into the prompt to narrow: add a term,
	// or narrow the dates. It is a boolean and not a count, because counting what was
	// passed over is the walk the seats exist to avoid.
	Truncated bool
	// Reading is which of the rows the caller is to READ — positions in Matches, in the
	// order they are to be read — and it is empty for a caller that asked to read none
	// (Q.Reading, which every consumer of search_files leaves unsaid).
	//
	// # Why a reader needs it, and why it cannot compute it
	//
	// Because two of the facts the choice turns on are not in the rows and must not be.
	// One is which documents the JUDGE promoted: a row carries what the contract says it
	// carries and "the cross-encoder moved me" is not one of those things. The other is
	// what the meaning retrieval measured for every candidate, which the answer reports
	// per row but which the rule reads across the whole answer to set its own bar.
	//
	// A consumer that chose without them chose wrongly, measurably: it could spend its
	// one recency place on a seat the judge had won by reading the query and the passage
	// together (2026-08-10, the measured q005). So the choice is made where those facts
	// are, and what crosses is the outcome.
	//
	// It is NOT a second ordering and it does not permute anything. Matches is the
	// ranking's order and stays it; these are positions in that order, and a document
	// promoted into a read place is still listed exactly where the ranking put it.
	Reading []int
	// Spread is how spread out the answer's carried resemblance values are — the
	// standard deviation of the values Matches carry in Resembles, over this one
	// answer. One figure beside the per-row values: the rows name which document
	// each restates; this says whether the values they carry spread at all. See
	// spread.go (spreadOf) for what it is a statement about and why it is the
	// standard deviation that is carried.
	//
	// nil means the answer carries no values to measure — a one-row answer, a
	// degraded answer, an answer whose rows have no stored vectors — and that is
	// absence with the same meaning the per-row absence has: not measured, which
	// is not a spread of 0.0.
	Spread *float64
}

// DefaultAdditions bounds the number of ranked additions when the caller asked for no
// limit. Substring matches are never bounded by it (docs/contracts/mcp-v1.md#clause-search-limit), so
// hybrid recall stays a strict superset of exact recall whatever this is.
//
// It is exported for the same reason PhraseSeats is: it is a number a test has to be able
// to name, and it is the contract's own default rather than this package's private taste.
const DefaultAdditions = 10

// MakeResult is the set, as an answer. It takes nothing.
//
// # A value receiver, because the conversion changes nothing
//
// It reads the set — the candidates, in the order the set holds them — and builds
// something new. Nothing is admitted, dropped, re-ordered or re-cut here, so a pointer
// receiver would advertise a power this has and must not have: the seats already bound
// what the set holds, and the gate already decided the order. It is a value receiver for
// the same reason All, Keys, Len, Cut and Then are.
//
// # What it does, in order
//
//	every candidate placed, then ordered      — the derivations decide the order, and
//	                                            they decide it over the whole set
//	`limit` of them kept, the rest left out    — the caller decides how many additions
//	one row per candidate that is left         — in the order the ordering produced
//
// The limit is the LAST step. A cut removes what an answer OFFERS; it does not change what
// the answer's ordering is a ranking OF, so every judgement the ordering makes — the tier a
// candidate falls in, whether the search has a lexical axis at all, the comparator inside a
// tier — is made over every candidate the set holds. The arrangement before it ran the
// other way round, to save the read a row pays for, and the switch between the two
// orderings changed meaning as a result. Nothing the ordering needs is a ROW's: the
// evaluation, the provenance and the rank are the candidate's, which is what makes this
// order of steps possible rather than a trade against that read.
//
// What the contract exempts — a substring match is never bounded by `limit` — is a rule
// about what the answer RECEIVES and is written where the receiving happens (C.arranged),
// not as a condition inside a loop that removes.
//
// A row that will not be offered is still never made, and now as a consequence rather than
// as the reason: rows come last, so they are made from what is left. Making one costs a
// BM25 scoring pass, a read of the document's stored parts and a read of its words.
//
// None of the three re-derives anything: the rows carry no ordering of their own, the
// ranking is the set's leading prefix (see C.rankedLen), and the limit is the field's.
//
// A set with no field — the zero C — is no answer: it names no corpus, so there is
// nothing to ask for provenance and nothing to report coverage. It answers the zero R,
// which is an answer with no rows.
func (c C) MakeResult() R {
	if c.q.in.corpus == nil {
		return R{}
	}
	held, past := c.arranged(c.q.in.limit)
	rows := c.rows(held)
	// How spread out the answer is, measured over exactly these rows — the set
	// the caller sees, after the ordering, the limit, the exemption and the
	// recency place. See spread.go for why it is these and nothing wider.
	c.resemblance(held, rows)
	return R{
		Matches: rows,
		// One figure for the whole answer: the spread of the values the rows
		// now carry. Computed from the rows and nothing wider (spread.go,
		// spreadOf), so it is made here, where the rows are, after they were.
		Spread:    spreadOf(rows),
		Terms:     c.cov,
		Truncated: c.cut || past,
		// Over the candidates the answer holds and the rows made from them, index for
		// index, so a position here is a position in Matches without anything being
		// looked up.
		Reading: c.reading(held, rows),
	}
}

// rows makes the answer's rows, one per candidate, in the order they were handed over.
//
// It is given the candidates rather than reading c.items, because both which of them the
// answer holds and what order they are in were decided a line earlier (C.arranged). The
// rows carry no ordering of their own and nothing sorts them afterwards: a row is made,
// appended, and read where it was appended.
//
// A row that will not be offered is never made, which matters because making one costs a
// BM25 scoring pass, a read of the document's stored parts and a read of its words. That
// is now a consequence of rows coming last rather than the reason the limit came first.
//
// There is no join. Every row is MADE FROM a candidate — its document, its position, its
// words — and the two numbers a row reports are asked of the retrievals that measured
// them.
//
// # Where each reported field comes from
//
//   - path, offset, snippet — the candidate. Its chunk names the document, its
//     position is the chunk's line, and its words are the chunk's own, taken by the
//     retrieval that found it from the document it had open.
//   - match — the provenance, asked of the retrievals that remember what they
//     retrieved. A candidate names no retrieval, which is what keeps adding one from
//     changing its declaration.
//   - lexical — what the TERM retrieval's instrument measures, asked of it. Present for
//     exactly the documents a query term occurs in; absent is "not measured", which is
//     not zero.
//   - similarity — the cosine, for every document one could be measured for. For a
//     document the meaning retrieval returned it is that retrieval's own number; for
//     any other row it is the file's best part against the question, which is a
//     different question and always was. Absent means no cosine was measurable — the
//     file has no stored part, or the question embedded to nothing — and never that one
//     was measured and dropped.
//   - chunk_offset — where the part that best answers sits, which for a substring match
//     is a different place from the matched span.
func (c C) rows(items []Candidate) []Match {
	corpus := c.q.in.corpus
	out := make([]Match, 0, len(items))
	for _, cd := range items {
		at := cd.chunk
		if at.Text() == "" && at.Key() != "" {
			// A candidate past what the selection had the words read for — in
			// practice the recency place's row, which the answer reaches for
			// precisely because the caller's `limit` would not have. The read
			// happens HERE, once, because this is the moment something is going to
			// be shown; nothing was opened for it while it was only a candidate.
			if located, lerr := corpus.Locate(c.q, at); lerr == nil {
				at = located
			}
		}
		m := Match{
			Path:    at.Key(),
			Offset:  at.Span().StartLine,
			Snippet: at.Text(),
			Match:   "lexical",
		}
		if score, measured := corpus.RetrievedByTerms(m.Path); measured {
			m.Lexical = &score
		}
		meant, byMeaning := corpus.RetrievedByMeaning(m.Path)
		if byMeaning {
			sim := meant.Score
			m.Match, m.Similarity = "semantic", &sim
			m.ChunkOffset = lineOfChunk(meant.At.Span().StartLine)
		}
		if walked, byPhrase := corpus.RetrievedByPhrase(m.Path); byPhrase {
			m.Match = "exact"
			if byMeaning {
				m.Match = "both" // substring AND a top cosine hit
			}
			// The candidate here may be the RANKING's — the same document retrieved
			// two ways is one candidate — so the substring's own position and words
			// are taken from the walk that found them. Offset stays the literal's
			// line: that is a real matched span and nothing moves it.
			m.Offset, m.Snippet = walked.At.Span().StartLine, walked.At.Text()
			// Score the substring hit by its file's BEST part — NO floor: a
			// low-similarity exact match (contains the words but is off-topic) must
			// remain visible. nil stays nil when the file has no parts yet.
			if best, found := corpus.BestPart(c.q, m.Path); found {
				sim := best.Score
				m.Similarity = &sim
				m.ChunkOffset = lineOfChunk(best.At.Span().StartLine)
				m.WindowOffset = windowOf(best.At)
			}
		} else if at.Resolved() {
			// A term-only hit points at the part its document's own vectors say
			// answers the question, so the part's start is both the position and the
			// chunk's.
			m.ChunkOffset = lineOfChunk(at.Span().StartLine)
			// And where in that part the passage that scored it begins — the window
			// the chunk chose when the question met it, read off the CANDIDATE's chunk:
			// the chunk the derivation admitted, measured at the door (Q.ToCvec for a
			// meaning candidate, Locate for a term candidate resolved to its best part),
			// with the representative travelling on it. A meaning row reaches here too —
			// its chunk is a stored part, so it is resolved — and this is the ONE place
			// the offset is written for it: a second write from the retrieval's memo
			// above would say the same thing and, being the same thing, hid a break in
			// this one (2026-09-02, break 07 of AH's §5, not noticed until it was removed).
			m.WindowOffset = windowOf(at)
			// And the cosine that CHOSE that part is the number this row reports.
			// Resolving the position is what measured it — the corpus reads a path's
			// stored parts once and both answers come out of that one read — so this
			// asks the retrieval for what it measured rather than measuring again.
			//
			// The row's provenance does not move. `match` says which retrieval FOUND
			// the document and the term retrieval found this one; carrying a cosine
			// is a fact about which numbers were measurable for it, and the two were
			// never the same statement.
			if best, measured := corpus.BestPart(c.q, m.Path); measured {
				sim := best.Score
				m.Similarity = &sim
			}
		}
		out = append(out, m)
	}
	return out
}

// orderByRanking orders the answer's candidates by ONE ranking — the fused, reranked
// output of the two ranked derivations — and returns their places' indices in that order.
//
// It is now the only ordering in this repository. There was a second, OrderHybrid, which
// re-derived two rankings from a merged result set's score COLUMNS; it existed for the
// librarian adapter's own merge of two halves, that merge is gone, and it went with its
// caller. The difference between them was not cosmetic. A candidate can carry a cosine the
// meaning retrieval never returned it for — a substring match is scored with no floor
// precisely so a low-similarity exact hit stays visible, and that score is not a rank any
// retrieval produced — and ranking by the derivations' own output is what keeps one from
// being asked about material it never retrieved.
//
// # It orders CANDIDATES, and it is given all of them
//
// It used to order rows, after the limit had removed some of them, and `anyLexical` — the
// switch below — was therefore read off the answer's survivors rather than off the search.
// Nothing it needs is a row's: `ranked` is where the set holds the candidate, `key` is its
// document, and the two score facts are what the instruments measured FOR the candidate.
// So it runs before any row exists, over the whole population, and C.arranged applies the
// limit to what it produced.
//
// # The ranking is the places the set ranked, and nothing looks anything up
//
// The places were made by walking one set, and that set is the ranking followed by the
// documents only the substring walk found (C.Then). So a candidate's rank IS its index
// while `ranked` holds, and the ordering is decided by comparing integers the loop
// already has.
//
// # It builds no order of its own, and that is the whole of it now
//
// There was a second comparator here: when no candidate carried a term score the scored
// tier was re-sorted by COSINE, discarding the ranking entirely. It was measured on
// 2026-08-22 (§3 of that report) — a reranked ranking of [f e d c b a] came back to a
// caller as [a b c d e f], which is to say the reranker's whole contribution was thrown
// away by the assembly that received it.
//
// It was not a special case that needed handling. A search with no term signal is a
// search whose fusion had one input, and RRF(∅, X) = X already answers it: the fused
// order IS the meaning half's order, already MMR-selected and already reranked, and it is
// carried here like any other. There is nothing left for a cosine comparator to
// contribute except to undo the two stages that ran before it.
//
// So the tiers below are the only judgement made, and none of them sorts by a number: a
// candidate the RANKING placed sorts first in ranking order; one that carries a score but
// that no derivation ranked sorts after them by path; one carrying no score at all stays
// last in walk order. Every one of those is a position the set already decided or a name.
func orderByRanking(ps []place) []int {
	// Indices into ps rather than copies of it, so the ordering below can be decided by
	// integer comparison and the result assembled once at the end.
	scored := make([]int, 0, len(ps))
	unscored := make([]int, 0)
	for i, p := range ps {
		if p.scored {
			scored = append(scored, i)
		} else {
			unscored = append(unscored, i)
		}
	}

	sort.SliceStable(scored, func(a, b int) bool {
		ia, ib := scored[a], scored[b]
		ra, rb := ps[ia].ranked, ps[ib].ranked
		if ra != rb {
			return ra
		}
		if ra {
			return ia < ib
		}
		return ps[ia].key < ps[ib].key
	})

	return append(scored, unscored...)
}

// lineOfChunk boxes a part's start line. A helper rather than an inline address-of so a
// literal can be passed at a call site without a throwaway variable.
func lineOfChunk(n int) *int { return &n }

// windowOf is the representative window's offset of a chunk that carries a vector, or
// nil for one that carries none. A chunk that carries a vector has met the question —
// that is the only way a vector-carrying chunk reaches a row — so its WindowOffset is the
// answer it gave; a chunk that carries none was never measured, and nil says so rather
// than 0, which is what a measured one-window part carries.
func windowOf(c document.Chunk) *int {
	if c.Vector() == nil {
		return nil
	}
	off := c.WindowOffset()
	return &off
}

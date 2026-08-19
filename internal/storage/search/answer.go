package search

import "sort"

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
}

// R is what an answer IS.
//
// # Three fields, and why only three
//
// Each is something the SET or its FIELD holds, which is what lets MakeResult take no
// arguments: the rows are made from the set's candidates in the set's own order, the
// terms are the field's corpus's answer about the field's question, and the truncation
// is the set's own mark.
//
// What is NOT here is the pair the door adds — whether the search DEGRADED and the notice
// that says why. Those are not facts about the answer's content; they are facts about
// which derivation ran, and only the door chose. See storage.HybridSearchResult, which is
// this plus those two, and the report's §4 for what it would take to move them in.
type R struct {
	// Matches is the answer's rows, ordered and trimmed. It is the whole of what a
	// reader reads.
	Matches []Match
	// Terms is which of the query's terms exist in the corpus at all.
	Terms Coverage
	// Truncated is true when a derivation had more to give than the answer has room
	// for — in practice the substring walk reaching PhraseSeats.
	//
	// It is what tells a reader that an answer STOPPED rather than ENDED, which is
	// what turns a ceiling from a silent loss into the prompt to narrow: add a term,
	// or narrow the dates. It is a boolean and not a count, because counting what was
	// passed over is the walk the seats exist to avoid.
	Truncated bool
}

// DefaultAdditions bounds the number of ranked additions when the caller asked for no
// limit. Substring matches are never bounded by it (docs/contracts/mcp-v1.md:484-485), so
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
//	one row per candidate, in the set's order   — the set decides which documents
//	ordered by the RANKING, not by the rows     — the derivations decide the order
//	trimmed to the field's limit                — the caller decides how many additions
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
	return R{
		Matches:   trimAdditions(orderByRanking(c.rows(), c.rankedLen()), c.q.in.limit),
		Terms:     c.q.in.corpus.Coverage(),
		Truncated: c.cut,
	}
}

// rows makes the answer's rows, one per candidate, in the set's own order.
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
//   - similarity — the cosine. For a document the meaning retrieval returned it is that
//     retrieval's own number; for a substring match it is the file's best part against
//     the question, which is a different question and always was.
//   - chunk_offset — where the part that best answers sits, which for a substring match
//     is a different place from the matched span.
func (c C) rows() []Match {
	corpus := c.q.in.corpus
	out := make([]Match, 0, len(c.items))
	for _, cd := range c.items {
		at := cd.chunk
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
			}
		} else if at.Resolved() {
			// A term-only hit points at the part its document's own vectors say
			// answers the question, so the part's start is both the position and the
			// chunk's.
			m.ChunkOffset = lineOfChunk(at.Span().StartLine)
		}
		out = append(out, m)
	}
	return out
}

// orderByRanking orders the answer's rows by ONE ranking — the fused, reranked output of
// the two ranked derivations — rather than by re-deriving two rankings from the rows'
// score columns the way OrderHybrid does.
//
// The difference is not cosmetic. A row can carry a cosine the meaning retrieval never
// returned it for: a substring match is scored with no floor precisely so a
// low-similarity exact hit stays visible, and that score is not a rank any retrieval
// produced. Ranking by the derivations' own output is what keeps one from being asked
// about material it never retrieved.
//
// # The ranking is the first `ranked` rows, and nothing looks anything up
//
// The rows were made by walking one set, and that set is the ranking followed by the
// documents only the substring walk found (C.Then). So a row's rank IS its index while
// that index is below `ranked`, and the ordering is decided by comparing integers the
// loop already has.
//
// The order is unchanged, tier for tier. A row the ranking named sorts first, in ranking
// order. A row that carries a score but that no derivation ranked sorts after them, by
// path — present, ranked by nothing, never dropped. A row carrying no score at all stays
// last in walk order.
//
// The no-lexical-signal case is delegated to the ordering OrderHybrid has always had for
// it: with only one axis there are no two rankings to fuse, and every caller that
// predates term scoring must keep seeing similarity order.
func orderByRanking(rows []Match, ranked int) []Match {
	// Indices into rows rather than copies of them, so the ordering below can be
	// decided by integer comparison and the result assembled once at the end.
	scored := make([]int, 0, len(rows))
	unscored := make([]int, 0)
	anyLexical := false
	for i, m := range rows {
		if m.Similarity != nil || m.Lexical != nil {
			scored = append(scored, i)
			if m.Lexical != nil {
				anyLexical = true
			}
		} else {
			unscored = append(unscored, i)
		}
	}

	if !anyLexical {
		sort.SliceStable(scored, func(a, b int) bool {
			return simOf(rows[scored[a]]) > simOf(rows[scored[b]])
		})
	} else {
		sort.SliceStable(scored, func(a, b int) bool {
			ia, ib := scored[a], scored[b]
			ra, rb := ia < ranked, ib < ranked
			if ra != rb {
				return ra
			}
			if ra {
				return ia < ib
			}
			return rows[ia].Path < rows[ib].Path
		})
	}

	out := make([]Match, 0, len(rows))
	for _, i := range scored {
		out = append(out, rows[i])
	}
	for _, i := range unscored {
		out = append(out, rows[i])
	}
	return out
}

// trimAdditions keeps every exact match — the documented promise that hybrid recall is a
// strict superset of exact recall — and at most `limit` of the additions the semantic and
// lexical halves contributed, in ranked order.
//
// The derivation deliberately seats a wider pool than the caller asked for (the field's
// seat count, candidateSeats), because fusing needs both retrievals' evidence for a
// document before deciding where it goes. This is where the pool becomes the answer.
func trimAdditions(ordered []Match, limit int) []Match {
	if limit <= 0 {
		limit = DefaultAdditions
	}
	out := make([]Match, 0, len(ordered))
	added := 0
	for _, m := range ordered {
		if m.Match == "exact" || m.Match == "both" || m.Match == "" {
			out = append(out, m)
			continue
		}
		if added < limit {
			out = append(out, m)
			added++
		}
	}
	return out
}

// OrderHybrid orders a merged hybrid result set: entries carrying a score first, best
// first; then entries with no score at all (exact hits whose file has no stored vector
// and no matching term) last, in their original walk order.
//
// When any entry carries a Lexical score the ordering is RECIPROCAL-RANK FUSION over the
// similarity ranking and the lexical ranking. The two are not on a comparable scale — a
// cosine lives in [0,1] and BM25 is unbounded — so they are combined by RANK, which is
// what RRF is for. When no entry carries a Lexical score the ordering is similarity
// alone, byte-identical to before, which keeps every caller that predates term scoring
// unchanged.
//
// It is exported because the librarian's corpus adapter ranks the same halves and must
// not order them differently: concatenating lexical-then-semantic and truncating is what
// discarded a semantic hit the ranker had already placed 4th (2026-08-04 recall
// diagnosis, C2/C4). One ranker, two callers.
//
// It is NOT what the path uses. This derives two rankings from a merged set's score
// COLUMNS; the path has the derivations' own output and orders by that (orderByRanking).
func OrderHybrid(merged []Match) []Match {
	scored := make([]Match, 0, len(merged))
	unscored := make([]Match, 0)
	anyLexical := false
	for _, m := range merged {
		if m.Similarity != nil || m.Lexical != nil {
			scored = append(scored, m)
			if m.Lexical != nil {
				anyLexical = true
			}
		} else {
			unscored = append(unscored, m)
		}
	}
	if !anyLexical {
		sort.SliceStable(scored, func(i, j int) bool {
			return simOf(scored[i]) > simOf(scored[j])
		})
		return append(scored, unscored...)
	}

	simOrder := rankedPaths(scored, func(m Match) (float64, bool) {
		if m.Similarity == nil {
			return 0, false
		}
		return *m.Similarity, true
	})
	lexOrder := rankedPaths(scored, func(m Match) (float64, bool) {
		if m.Lexical == nil {
			return 0, false
		}
		return *m.Lexical, true
	})
	// One fusion, and it is the path's. What this has is two ORDERS OVER PATHS, derived
	// from the merged set's two score columns — not two rankings of candidates: nothing
	// here retrieved anything, and a path in a result set names no part of a document.
	// FuseRanks is the same arithmetic — same constant, same weight, same order — over
	// what this actually holds.
	fused := FuseRanks(simOrder, lexOrder)
	// The fused output IS fused score descending, then key ascending — exactly the
	// comparison this used to make against a score map — so ordering by its position is
	// the same ordering, without asking for each score again.
	at := make(map[string]int, len(fused))
	for i, k := range fused {
		at[k] = i
	}
	sort.SliceStable(scored, func(i, j int) bool {
		pi, oki := at[scored[i].Path]
		pj, okj := at[scored[j].Path]
		if oki != okj {
			return oki
		}
		if oki && pi != pj {
			return pi < pj
		}
		return scored[i].Path < scored[j].Path
	})
	return append(scored, unscored...)
}

func simOf(m Match) float64 {
	if m.Similarity == nil {
		return 0
	}
	return *m.Similarity
}

// rankedPaths returns the paths that have a score under sel, best first.
func rankedPaths(ms []Match, sel func(Match) (float64, bool)) []string {
	type row struct {
		path string
		s    float64
	}
	rows := make([]row, 0, len(ms))
	for _, m := range ms {
		if s, ok := sel(m); ok {
			rows = append(rows, row{m.Path, s})
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].s != rows[j].s {
			return rows[i].s > rows[j].s
		}
		return rows[i].path < rows[j].path
	})
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.path
	}
	return out
}

// lineOfChunk boxes a part's start line. A helper rather than an inline address-of so a
// literal can be passed at a call site without a throwaway variable.
func lineOfChunk(n int) *int { return &n }

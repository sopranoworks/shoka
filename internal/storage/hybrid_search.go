package storage

import (
	"context"
	"errors"
	"log/slog"
	"sort"

	"github.com/sopranoworks/shoka/internal/storage/search"
)

// HybridSearchResult is the result of a hybrid (lexical + semantic) search_files
// call. Matches carries the merged, ordered results. Degraded is true when
// semantic search was requested but the embedding backend / classifier was
// unavailable — Matches are then the exact substring matches only, with no
// Similarity attached — so the tool never becomes unusable when the LLM backend is
// down. Notice is an optional human-facing hint (the degradation reason).
type HybridSearchResult struct {
	Matches  []SearchMatch
	Degraded bool
	// Terms is which of the query's terms exist in the corpus at all. It is a property
	// of the QUERY and the corpus, so it does not vary with the limit or the ordering —
	// unlike the per-document count it replaced, which varied with both.
	Terms  TermCoverage
	Notice string
	// Truncated is true when a derivation had more to give than the answer has room
	// for — in practice the substring walk reaching search.PhraseSeats.
	//
	// It is what tells a reader that an answer STOPPED rather than ENDED, which is
	// what turns a ceiling from a silent loss into the prompt to narrow: add a term,
	// or narrow the dates. It is a boolean and not a count for the reason
	// ExactSearchResult.Truncated gives — counting what was passed over is the walk
	// the seats exist to avoid.
	Truncated bool
}

// hybridSemanticDefaultLimit bounds the number of semantic-ONLY additions when the
// caller does not specify a limit. Exact substring matches are never dropped by it, and
// the substring half of a hybrid answer is the same walk with the same ceiling exact
// mode has (search.PhraseSeats), so hybrid recall is a strict superset of exact recall.
const hybridSemanticDefaultLimit = 10

// SearchFilesHybrid is the DOOR. It receives a request and raises a question; that is
// all the door does.
//
// Everything after the question is raised takes the question. No stage below takes a
// namespace, a project name or a resolved directory: the field the question opened
// holds the corpus, the corpus was bound to this project before the question existed,
// and search.Corpus is the interface that says so — read it and every method takes a Q.
//
// # The order things happen in
//
//	the door raises Q  →  Q opens its field  →  Q, within that field, selects and
//	                                            makes the candidates
//
// # The answer is made of candidates
//
// One set — the ranking, then every document only the substring walk found (C.Then) —
// walked once, one row per candidate. Each row's document, position and excerpt are the
// candidate's own, because a candidate carries the words at the position it names; each
// row's two numbers and its provenance are asked of the retrievals that measured them,
// because what a retrieval measured is the retrieval's business and a candidate holds
// one evaluation.
//
// Nothing is joined and nothing is accumulated on the side. The untruncated BM25 score
// map (`lex`), the position projected into a second map (`lexAt`), the walk's rows
// looked up in the term derivation's set by path (Holds, then Evaluation), and the map
// from path to row that the ordering consulted per comparison are all gone.
//
// # The three derivations
//
//	ToCexact : Q ⇒ C  =  Phrase(Q)
//	ToClex   : Q ⇒ C  =  BM25(Q)
//	ToCvec   : Q ⇒ C  =  RRF( MMR( Cosine(Q', D) ), MMR( Q.ToClex ) )
//
// All three are seated, and the numbers say different things: the first bounds the
// ANSWER (search.PhraseSeats — the caller's `limit` may not touch it, so the ceiling is
// the answer's own readable size, and reaching it is REPORTED), the other two bound a
// POOL, because a fusion needs to see both axes' evidence before deciding.
//
// Both return the same C. A question whose phrase could not be embedded — no embedder
// configured, or a backend that would not answer — is ToClex's, which is a whole
// derivation and not a damaged ToCvec; that distinction is the one 8cb435c lost, and
// it is now the difference between calling one function and calling the other.
//
// It DEGRADES, never fails: an absent embedder, an unreachable one and an unreadable
// index each return the term derivation's answer with Degraded=true and a Notice.
func (s *FSGitStorage) SearchFilesHybrid(ctx context.Context, namespace, projectName, query, searchIn string, limit int, from, to string) (HybridSearchResult, error) {
	// The corpus is bound here and resolved when Ask opens the field. This is the
	// last line that names a project.
	corpus := s.corpusFor(namespace, projectName)
	q, err := search.Ask(corpus, query, searchIn, search.ModeHybrid, limit, from, to)
	if err != nil {
		return HybridSearchResult{}, err
	}

	// The derivation. ToCvec contains ToClex, so on the ordinary path the term
	// retrieval runs inside it, with the question that carries its embedding.
	ranked, outcome, derr := q.ToCvec(ctx)
	degraded, notice := false, ""
	switch {
	case derr == nil:
		if outcome.Degraded > 0 {
			// Not an error the query sees: the fused order is a perfectly good answer
			// and is what the caller had a moment ago. It is logged where it can be
			// seen, because a configured judge that silently stopped answering must
			// not look identical to one that was never configured.
			s.log().Debug("hybrid search: reranker degraded, keeping the fused order",
				slog.String("query", query), slog.String("corpus", q.Corpus().String()),
				slog.String("error", outcome.Err.Error()))
		}
	case errors.Is(derr, search.ErrNotEmbedded), errors.Is(derr, search.ErrNotRetrieved):
		// The question is the term derivation's, which is a whole derivation and not
		// a damaged ToCvec. Running it here is running the other one, not repairing
		// this one.
		ranked, err = q.ToClex()
		if err != nil {
			return HybridSearchResult{}, err
		}
		degraded = true
		switch {
		case errors.Is(derr, search.ErrNotRetrieved):
			notice = "Semantic search index could not be read; returning exact and term matches only."
		case !s.VectorConfigured():
			notice = "Semantic search is not configured; returning exact and term matches only."
		default:
			notice = "Semantic search backend is unavailable; returning exact and term matches only."
		}
	default:
		return HybridSearchResult{}, derr
	}

	// The substring walk, which is a derivation like the other two and whose candidates
	// the contract bounds by nothing.
	exact, err := q.ToCexact()
	if err != nil {
		return HybridSearchResult{}, err
	}

	// One set: the ranking, then every document the walk found that it does not
	// already hold. The gate's duplicate rule is the merge, so nothing here joins two
	// lists by path — which is what the door used to do, twice, with a map of its own.
	held, err := ranked.Then(exact)
	if err != nil {
		return HybridSearchResult{}, err
	}

	res := HybridSearchResult{
		Matches: trimAdditions(orderByRanking(s.answerFrom(q, corpus, held), ranked.Len()), limit),
		Terms:   corpus.coverageOfTerms(),
		// The substring derivation's own mark, not the merged set's: a ranked half
		// filling its pool is what a pool is for, and reporting that as a cut answer
		// would make the marker mean nothing. exact.Cut() is true exactly when the
		// walk had more matching documents than PhraseSeats.
		Truncated: exact.Cut(),
		Degraded:  degraded,
		Notice:    notice,
	}
	// During migration a project's chunk index may be incomplete: results are partial
	// (whatever is built so far). Flag it so the caller knows recall is reduced;
	// mode:"exact" is unaffected and the exact matches are always full.
	if !res.Degraded && !s.vectorProjectReady(namespace, projectName) {
		res.Degraded = true
		res.Notice = "Semantic index is still building; results are partial."
	}
	return res, nil
}

// answerFrom makes the answer's rows, one per candidate, in the set's own order.
//
// There is no join. Every row is MADE FROM a candidate — its document, its position,
// its words — and the two numbers a row reports are asked of the retrievals that
// measured them. What used to be here was a walk over the substring matches that
// looked each path up in the term derivation's set (Holds, then Evaluation), a second
// walk over the ranking that looked each path up in a map of the first walk, and a
// third structure joining the ranking back to the rows for the ordering.
//
// # Where each reported field comes from
//
//   - path, offset, snippet — the candidate. Its chunk names the document, its
//     position is the chunk's line, and its words are the chunk's own, taken by the
//     retrieval that found it from the document it had open.
//   - match — the provenance, asked of the retrievals that remember what they
//     retrieved. A candidate names no retrieval, which is what keeps adding one from
//     changing its declaration.
//   - lexical — what the TERM retrieval measured, asked of it. Present for exactly the
//     documents it retrieved; absent is "not measured", which is not zero.
//   - similarity — the cosine. For a document the meaning retrieval returned it is
//     that retrieval's own number; for a substring match it is the file's best part
//     against the question, which is a different question and always was.
//   - chunk_offset — where the part that best answers sits, which for a substring match
//     is a different place from the matched span (125681f §1.3).
func (s *FSGitStorage) answerFrom(q search.Q, corpus *projectCorpus, held search.C) []SearchMatch {
	out := make([]SearchMatch, 0, held.Len())
	for cd := range held.All() {
		at := cd.Chunk()
		m := SearchMatch{
			Path:    at.Key(),
			Offset:  at.Span().StartLine,
			Snippet: at.Text(),
			Match:   "lexical",
		}
		if score, byTerms := corpus.retrievedByTerms(m.Path); byTerms {
			m.Lexical = &score
		}
		r, byMeaning := corpus.retrievedByMeaning(m.Path)
		if byMeaning {
			sim := r.Similarity
			m.Match, m.Similarity = "semantic", &sim
			m.ChunkOffset = chunkStart(r.StartLine)
		}
		if walked, byPhrase := corpus.retrievedByPhrase(m.Path); byPhrase {
			m.Match = "exact"
			if byMeaning {
				m.Match = "both" // substring AND a top cosine hit
			}
			// The candidate here may be the RANKING's — the same document retrieved
			// two ways is one candidate — so the substring's own span and excerpt are
			// taken from the walk that found them. Offset stays the literal's line:
			// that is a real matched span and nothing moves it.
			m.Offset, m.Snippet = walked.Offset, walked.Snippet
			// Score the substring hit by its file's BEST chunk — NO floor: a
			// low-similarity exact match (contains the words but is off-topic) must
			// remain visible. nil stays nil when the file has no chunks yet.
			if v := corpus.bestChunkFor(q, m.Path); v.Found {
				sim := v.Best.Similarity
				m.Similarity = &sim
				start := v.Best.StartLine
				m.ChunkOffset = &start
			}
		} else if at.Resolved() {
			// A term-only hit points at the part its document's own vectors say
			// answers the question, so the part's start is both the position and the
			// chunk's.
			m.ChunkOffset = chunkStart(at.Span().StartLine)
		}
		out = append(out, m)
	}
	return out
}

// OrderHybrid orders a merged hybrid result set: entries carrying a score first,
// best first; then entries with no score at all (exact hits whose file has no
// stored vector and no matching term) last, in their original walk order.
//
// When any entry carries a Lexical score the ordering is RECIPROCAL-RANK FUSION
// over the similarity ranking and the lexical ranking. The two are not on a
// comparable scale — a cosine lives in [0,1] and BM25 is unbounded — so they are
// combined by RANK, which is what RRF is for. When no entry carries a Lexical
// score the ordering is similarity alone, byte-identical to before, which keeps
// every caller that predates term scoring unchanged.
//
// It is exported because the librarian's corpus adapter ranks the same halves and
// must not order them differently: concatenating lexical-then-semantic and
// truncating is what discarded a semantic hit the ranker had already placed 4th
// (2026-08-04 recall diagnosis, C2/C4). One ranker, two callers.
func OrderHybrid(merged []SearchMatch) []SearchMatch {
	scored := make([]SearchMatch, 0, len(merged))
	unscored := make([]SearchMatch, 0)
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
			return sim(scored[i]) > sim(scored[j])
		})
		return append(scored, unscored...)
	}

	simOrder := rankedPaths(scored, func(m SearchMatch) (float64, bool) {
		if m.Similarity == nil {
			return 0, false
		}
		return *m.Similarity, true
	})
	lexOrder := rankedPaths(scored, func(m SearchMatch) (float64, bool) {
		if m.Lexical == nil {
			return 0, false
		}
		return *m.Lexical, true
	})
	// One fusion, and it is the path's. What this has is two ORDERS OVER
	// PATHS, derived from the merged set's two score columns — not two rankings of
	// candidates: nothing here retrieved anything, and a path in a result set names no
	// part of a document. It used to build two candidate sets out of these
	// paths, with a relevance written only to keep the set self-consistent and
	// documented as never read; that stopped being possible when a candidate had to name
	// which part of a document it refers to, and the honest reading is that this caller
	// never had candidates. search.FuseRanks is the same arithmetic — same constant,
	// same weight, same order — over what this actually holds.
	fused := search.FuseRanks(simOrder, lexOrder)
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

// orderByRanking orders the answer's rows by ONE ranking — the fused, reranked output
// of the two ranked derivations — rather than by re-deriving two rankings from the
// rows' score columns the way OrderHybrid does.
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
// loop already has. What used to be here was ranked.Keys() into a map[string]int, a
// second map from path to row, and a lookup per comparison.
//
// The order is unchanged, tier for tier. A row the ranking named sorts first, in
// ranking order. A row that carries a score but that no derivation ranked sorts after
// them, by path — present, ranked by nothing, never dropped. A row carrying no score at
// all stays last in walk order.
//
// The no-lexical-signal case is delegated to the ordering OrderHybrid has always had
// for it: with only one axis there are no two rankings to fuse, and every caller that
// predates term scoring must keep seeing similarity order.
func orderByRanking(rows []SearchMatch, ranked int) []SearchMatch {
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
			return sim(rows[scored[a]]) > sim(rows[scored[b]])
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

	out := make([]SearchMatch, 0, len(rows))
	for _, i := range scored {
		out = append(out, rows[i])
	}
	for _, i := range unscored {
		out = append(out, rows[i])
	}
	return out
}

// trimAdditions keeps every exact match — the documented promise that hybrid
// recall is a strict superset of exact recall — and at most `limit` of the
// additions the semantic and lexical halves contributed, in ranked order.
//
// The derivation deliberately seats a wider pool than the caller asked for (the
// field's seat count, search.candidateSeats), because fusing needs both retrievals'
// evidence for a document before deciding where it goes. This is where the pool
// becomes the answer.
func trimAdditions(ordered []SearchMatch, limit int) []SearchMatch {
	if limit <= 0 {
		limit = hybridSemanticDefaultLimit
	}
	out := make([]SearchMatch, 0, len(ordered))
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

func sim(m SearchMatch) float64 {
	if m.Similarity == nil {
		return 0
	}
	return *m.Similarity
}

// rankedPaths returns the paths that have a score under sel, best first.
func rankedPaths(ms []SearchMatch, sel func(SearchMatch) (float64, bool)) []string {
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

// chunkStart boxes a chunk's start line. A helper rather than an inline address-of so a
// literal can be passed at a call site without a throwaway variable.
func chunkStart(n int) *int { return &n }

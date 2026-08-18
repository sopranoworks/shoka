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
}

// hybridSemanticDefaultLimit bounds the number of semantic-ONLY additions when the
// caller does not specify a limit. Exact substring matches are always returned in
// full (unbounded), so hybrid recall is a strict superset of exact recall.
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
// # What the answer is made of, and why that is not the same question
//
// The candidates are search.C. The ANSWER is a []SearchMatch, and assembling one is
// this function's business rather than the path's: the contract's fields — the
// provenance, the two reported scores, the excerpt, the trim to the caller's limit —
// are the answer's shape and not a candidate's. What changed is where each of them
// comes from. A result's term score is the TERM DERIVATION's evaluation of that
// document, read from its candidates; its provenance is what the retrieval remembers
// retrieving, asked of the retrieval; and the order is the derivation's, walked.
//
// Nothing is accumulated on the side to make any of it. The untruncated BM25 score map
// (`lex`), the position projected into a second map (`lexAt`), the provisional chunk
// the caller built and the conversion it applied afterwards are gone — see the report
// for what each of them cost and what it is replaced by.
//
// # The two derivations
//
//	ToClex : Q ⇒ C  =  BM25(Q)
//	ToCvec : Q ⇒ C  =  RRF( MMR( Cosine(Q', D) ), MMR( Q.ToClex ) )
//
// Both return the same C. A question whose phrase could not be embedded — no embedder
// configured, or a backend that would not answer — is ToClex's, which is a whole
// derivation and not a damaged ToCvec; that distinction is the one 8cb435c lost, and
// it is now the difference between calling one function and calling the other.
//
// It DEGRADES, never fails: an absent embedder, an unreachable one and an unreadable
// index each return the term derivation's answer with Degraded=true and a Notice.
func (s *FSGitStorage) SearchFilesHybrid(ctx context.Context, namespace, projectName, query, searchIn string, limit int) (HybridSearchResult, error) {
	// The corpus is bound here and resolved when Ask opens the field. This is the
	// last line that names a project.
	corpus := s.corpusFor(namespace, projectName)
	q, err := search.Ask(corpus, query, searchIn, search.ModeHybrid, limit)
	if err != nil {
		return HybridSearchResult{}, err
	}

	// The substring walk. It is the ANSWER's material, not a derivation: the two
	// derivations are BM25 and the cosine, and the contract promises that a substring
	// match reaches the answer whatever the ranking does with it.
	exact, err := corpus.substrings(q)
	if err != nil {
		return HybridSearchResult{}, err
	}

	// The term derivation, run once. Its evaluation is what the answer reports as a
	// document's `lexical` score, and on every degraded path it IS the answer's
	// ranking. ToCvec contains it; the retrieval behind it is computed once per search
	// (projectCorpus.Terms), so naming it here costs the admission loop and no scan.
	cLex, err := q.ToClex()
	if err != nil {
		return HybridSearchResult{}, err
	}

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
				slog.String("query", query), slog.String("error", outcome.Err.Error()))
		}
	case errors.Is(derr, search.ErrNotEmbedded):
		ranked, degraded = cLex, true
		notice = "Semantic search backend is unavailable; returning exact and term matches only."
		if !s.VectorConfigured() {
			notice = "Semantic search is not configured; returning exact and term matches only."
		}
	case errors.Is(derr, search.ErrNotRetrieved):
		ranked, degraded = cLex, true
		notice = "Semantic search index could not be read; returning exact and term matches only."
	default:
		return HybridSearchResult{}, derr
	}

	merged, byPath := s.answerFrom(q, corpus, exact, ranked, cLex)

	res := HybridSearchResult{
		Matches:  trimAdditions(orderByRanking(merged, byPath, ranked), limit),
		Terms:    corpus.coverageOfTerms(),
		Degraded: degraded,
		Notice:   notice,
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

// answerFrom assembles the answer: the substring matches in walk order, then every
// candidate the derivation held that is not already among them.
//
// It reads the candidates and changes none of them. Nothing here trims, sorts or
// re-ranks the set — the trim that happens is over the ANSWER's rows, against the
// caller's limit, and the order comes from walking the derivation's own output.
//
// # Where each reported field comes from
//
//   - match — the provenance, asked of the retrieval that remembers what it
//     retrieved (projectCorpus.retrievedByMeaning). A candidate names no retrieval,
//     which is what keeps adding one from changing its declaration.
//   - similarity — the file's own cosine, from the cosine retrieval for a document it
//     returned, and from the file's best chunk for a substring match, which is a
//     different question and always was.
//   - lexical — the TERM derivation's evaluation of the document. It is therefore
//     present for exactly the documents that derivation seated, which is the change
//     the seat limit makes visible: see the report.
//   - offset, chunk_offset, snippet — the part the answer points the reader at.
func (s *FSGitStorage) answerFrom(q search.Q, corpus *projectCorpus, exact []SearchMatch, ranked, cLex search.C) ([]SearchMatch, map[string]int) {
	byPath := make(map[string]int, len(exact))
	merged := make([]SearchMatch, 0, len(exact)+ranked.Len())

	for _, m := range exact {
		m.Match = "exact"
		if _, byMeaning := corpus.retrievedByMeaning(m.Path); byMeaning {
			m.Match = "both" // substring AND a top cosine hit
		}
		// Score the substring hit by its file's BEST chunk — NO floor: a
		// low-similarity exact match (contains the words but is off-topic) must remain
		// visible. nil stays nil when the file has no chunks yet.
		if v := corpus.bestChunkFor(q, m.Path); v.Found {
			sim := v.Best.Similarity
			m.Similarity = &sim
			// Offset stays the literal substring's line — that is a real matched span
			// and nothing here moves it. The best chunk's line is kept BESIDE it,
			// because for a substring hit the two are different places and a judge
			// needs the second one (125681f §1.3).
			start := v.Best.StartLine
			m.ChunkOffset = &start
		}
		if cLex.Holds(m.Path) {
			score := cLex.Evaluation(m.Path)
			m.Lexical = &score
		}
		byPath[m.Path] = len(merged)
		merged = append(merged, m)
	}

	// The additions, walked in the derivation's own order. Each candidate carries the
	// document and the position, so the loop reads what it holds rather than a
	// parallel map.
	for cd := range ranked.All() {
		path := cd.Key()
		if _, ok := byPath[path]; ok {
			continue
		}
		m := SearchMatch{Path: path, Match: "lexical"}
		if cLex.Holds(path) {
			score := cLex.Evaluation(path)
			m.Lexical = &score
		}
		if r, byMeaning := corpus.retrievedByMeaning(path); byMeaning {
			// Show WHICH section matched: the best chunk's span (offset) and an
			// excerpt (snippet).
			sim := r.Similarity
			m.Match, m.Similarity = "semantic", &sim
			m.Offset = r.StartLine
			m.ChunkOffset = chunkStart(r.StartLine)
			m.Snippet = corpus.chunkText(path, r.StartLine, r.EndLine)
		} else if v := corpus.bestChunkFor(q, path); v.Found {
			// A term-only hit has no matched span — BM25 scores a whole document, not
			// a passage — so the document's own chunk vectors answer the right
			// question: which part of this file is closest to what was asked. This is
			// the mechanism 1900d7b gave the cosine path, applied to the derivation
			// that was left behind (1820fec measured the model being handed a
			// document's title where its answer sat at line 36).
			m.Offset = v.Best.StartLine
			start := v.Best.StartLine
			m.ChunkOffset = &start
			m.Snippet = corpus.chunkText(path, v.Best.StartLine, v.Best.EndLine)
		} else {
			// No cosine retrieval, no index yet, a document the worker has not
			// reached, or an unreadable store: offset 0 and the head excerpt. A
			// position is never invented — offset 0 has always meant "no position was
			// determined" here.
			m.Snippet = corpus.headText(path)
		}
		byPath[path] = len(merged)
		merged = append(merged, m)
	}
	return merged, byPath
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

// orderByRanking orders the merged result set by ONE ranking — the fused, reranked
// output of the two halves — rather than by re-deriving two rankings from the merged
// set's score columns the way OrderHybrid does.
//
// The difference is not cosmetic. A merged entry can carry a cosine the semantic scan
// never returned it for: an exact match is scored with no floor precisely so a
// low-similarity exact hit stays visible, and that score is not a rank the semantic
// half produced. Ranking by the halves' own output is what keeps a half from being
// asked about material it never retrieved.
//
// # It walks the ranking rather than reconciling with it
//
// It used to take ranked.Keys() — a fresh []string — build pos := map[string]int from
// it, and sort the results by looking each path up in that map. Two structures per
// search whose only job was to join a ranking back to a result set by string.
//
// Now the candidates say which file they refer to, so the ranking is WALKED, once:
// each candidate names its file, byPath (which exists anyway, to build the merged set)
// gives that file's position in the result set, and an []int records the rank. The
// sort then compares integers. The join happens len(ranking) times instead of twice
// per comparison, and the structure it needs is an int per result rather than a string
// map of them.
//
// The order is unchanged, tier for tier. An entry named by the ranking sorts first, in
// ranking order. An entry that carries a score but is in no half's output sorts after
// them, by path — present, ranked by nothing, never dropped. An entry carrying no
// score at all stays last in walk order.
//
// The no-lexical-signal case is delegated to the ordering OrderHybrid has always had
// for it: with only one axis there are no two rankings to fuse, and every caller that
// predates term scoring must keep seeing similarity order.
func orderByRanking(merged []SearchMatch, byPath map[string]int, ranked search.C) []SearchMatch {
	// Indices into merged rather than copies of it, so the ordering below can be
	// decided by integer comparison and the result assembled once at the end.
	scored := make([]int, 0, len(merged))
	unscored := make([]int, 0)
	anyLexical := false
	for i, m := range merged {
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
			return sim(merged[scored[a]]) > sim(merged[scored[b]])
		})
	} else {
		// The join, done ONCE, by walking the ranking: each candidate says which file
		// it is, byPath — which exists anyway, to build the merged set — says where
		// that file's result is, and rank records the position. What used to be here
		// was ranked.Keys() into a second map[string]int, consulted again for every
		// comparison the sort made.
		rank := make([]int, len(merged))
		for i := range rank {
			rank[i] = -1
		}
		next := 0
		for cd := range ranked.All() {
			if i, ok := byPath[cd.Key()]; ok && rank[i] < 0 {
				rank[i] = next
				next++
			}
		}
		sort.SliceStable(scored, func(a, b int) bool {
			ra, rb := rank[scored[a]], rank[scored[b]]
			if (ra >= 0) != (rb >= 0) {
				return ra >= 0
			}
			if ra >= 0 && ra != rb {
				return ra < rb
			}
			return merged[scored[a]].Path < merged[scored[b]].Path
		})
	}

	out := make([]SearchMatch, 0, len(merged))
	for _, i := range scored {
		out = append(out, merged[i])
	}
	for _, i := range unscored {
		out = append(out, merged[i])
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

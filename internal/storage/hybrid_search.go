package storage

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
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

// hybridCandidatePool is how many entries EACH half contributes to the ranking
// before the result is trimmed to the caller's limit. It is not the result size.
//
// Fusing has to see a wide pool or it cannot do its job: the answering document in
// the 2026-08-04 measurement sat at cosine rank 13-29 and BM25 rank 3-5 for the
// same query, so a pool of 10 per half admitted it on one axis only and threw away
// the other axis's evidence for it. Ranking over 30 per half and trimming
// afterwards is what reproduces the measured effect, and 30 is the number the
// design measured with.
const hybridCandidatePool = 30

// SearchFilesHybrid runs the exact substring search (unbounded, byte-identical to
// SearchFiles) and augments it with semantically similar files from the existing
// per-project vector index — no second embedding mechanism.
//
// It embeds the query EXACTLY ONCE and reuses that vector for both (a) the semantic
// top-K scan (via vectorSearchVec) and (b) scoring each exact-hit path
// (vectorindex.Get + the shared cosine helper). Every returned result therefore
// carries two orthogonal signals:
//   - Match provenance: "exact" (contained the substring), "semantic" (surfaced
//     only by vector similarity), or "both".
//   - Similarity: the file's REAL cosine to the query, attached to EVERY result
//     including exact matches — never a fake 1.0. It is nil when the file has no
//     stored vector yet (e.g. just written, not yet embedded), so "no vector"
//     is never confused with a genuine 0.0. Exact matches are scored with NO
//     similarity floor, so a low-similarity exact hit (contains the words but is
//     off-topic) stays visible — the whole point of the two-axis design.
//
// limit bounds the semantic-only additions (0 → hybridSemanticDefaultLimit); exact
// matches are never dropped. Ordering: results with a similarity, descending; then
// any exact hits without a stored vector, in their original walk order.
//
// It DEGRADES, never fails: when the vector index is not configured or the query
// embed errors, it returns the exact matches with Degraded=true and a Notice,
// omitting all Similarity.
//
// # The shape of the flow
//
//	BM25 → candidates → MMR over the candidates → LexR[]
//	cos  → candidates → MMR over the candidates → CosR[]
//	                  → RRF(LexR, CosR) → CombR[] → trimAdditions
//
// Each half is de-duplicated on its OWN scale before the fusion sees it, because
// redundancy carried into RRF is redundancy the fusion ranks twice (mmr.go). The
// reranker, where one is attached, runs after all of this on the settled set; it
// modifies a candidate list, it does not select one.
func (s *FSGitStorage) SearchFilesHybrid(ctx context.Context, namespace, projectName, query, searchIn string, limit int) (HybridSearchResult, error) {
	exact, err := s.SearchFiles(namespace, projectName, query, searchIn)
	if err != nil {
		return HybridSearchResult{}, err
	}
	if limit <= 0 {
		limit = hybridSemanticDefaultLimit
	}

	// Term-level lexical scoring. The substring half above answers "does this file
	// contain the query as one literal phrase", which for a multi-word query is
	// almost always no; BM25 answers "how well do this file's terms match", which is
	// the signal the C5 design measured as missing.
	//
	// It runs BEFORE the semantic checks and independently of them, because it needs
	// no backend at all. When the embedder is down, degrading to substring-only would
	// mean multi-word queries find nothing; degrading to term scoring means they
	// still find what they should. Best-effort: a walk error leaves the lexical half
	// empty and the search proceeds on whatever other signals it has.
	pool := limit
	if pool < hybridCandidatePool {
		pool = hybridCandidatePool
	}
	lex, lexOrder, termCov := s.lexicalHalf(namespace, projectName, query, pool)

	// Degrade (never fail) when semantic search is not configured. Exact matches
	// and term scores are still real signals, so they are still returned and still
	// ranked against each other.
	// The vector of the chunk the search selected for a path, filled in as each half
	// identifies it and consumed by the per-half MMR at the end of this function.
	chunkVecs := make(map[string][]float64)
	mmr := defaultMMRParams()

	// The routes that return BEFORE the query is embedded have no vectors, so there is
	// no redundancy to resolve and nothing for MMR to compute over. They order by score
	// alone, which is what OrderHybrid has always done.
	if !s.VectorConfigured() {
		return HybridSearchResult{
			Matches:  trimAdditions(OrderHybrid(withLexical(exact, lex, lexOrder)), limit),
			Degraded: true,
			Terms:    termCov,
			Notice:   "Semantic search is not configured; returning exact and term matches only.",
		}, nil
	}

	// Embed the query ONCE; reused for the semantic scan and per-exact-path scoring.
	cfg := s.currentVecConfig()
	queryVec, embErr := cfg.Embedder.Embed(ctx, query)
	if embErr != nil {
		return HybridSearchResult{
			Matches:  trimAdditions(OrderHybrid(withLexical(exact, lex, lexOrder)), limit),
			Degraded: true,
			Terms:    termCov,
			Notice:   "Semantic search backend is unavailable; returning exact and term matches only.",
		}, nil
	}

	// st == nil means the project simply has no vector index yet (nothing embedded).
	// The backend IS available, so this is NOT a degradation — semantic additions
	// are empty and exact matches carry a nil Similarity (the not-yet-embedded case).
	st := s.vectorForRead(namespace, projectName)

	byPath := make(map[string]int, len(exact))
	merged := make([]SearchMatch, 0, len(exact)+2*limit)
	for _, m := range exact {
		m.Match = "exact"
		if st != nil {
			// Score the exact hit by its file's BEST chunk — NO floor: a
			// low-similarity exact match (contains the words but is off-topic) must
			// remain visible. nil stays nil when the file has no chunks yet.
			if best, vec, found := s.bestChunkVecForPath(st, m.Path, queryVec.Values); found {
				sim := best.Similarity
				m.Similarity = &sim
				chunkVecs[m.Path] = vec
				// Offset stays the literal substring's line — that is a real matched
				// span and nothing here moves it. The best chunk's line is kept
				// BESIDE it, because for an exact hit the two are different places
				// and a judge needs the second one (125681f §1.3).
				start := best.StartLine
				m.ChunkOffset = &start
			}
		}
		if l, ok := lex[m.Path]; ok {
			score := l
			m.Lexical = &score
		}
		byPath[m.Path] = len(merged)
		merged = append(merged, m)
	}

	if st != nil {
		sem, semVecs, serr := s.vectorSearchChunksVecs(st, queryVec.Values, pool)
		if serr != nil {
			// A store read error is non-fatal here too: keep the exact matches. The
			// semantic half never ran, so there is no second ranking to fuse and no
			// half that could carry redundancy into one; order by score alone.
			return HybridSearchResult{
				Matches:  OrderHybrid(merged),
				Degraded: true,
				Terms:    termCov,
				Notice:   "Semantic search index could not be read; returning exact matches.",
			}, nil
		}
		for _, r := range sem {
			if v, ok := semVecs[r.Path]; ok {
				if _, have := chunkVecs[r.Path]; !have {
					chunkVecs[r.Path] = v
				}
			}
			if idx, ok := byPath[r.Path]; ok {
				merged[idx].Match = "both" // exact AND a top semantic hit
				continue
			}
			sim := r.Similarity
			m := SearchMatch{
				Path:       r.Path,
				Match:      "semantic",
				Similarity: &sim,
				// Show WHICH section matched: the best chunk's span (offset) and an
				// excerpt (snippet). Reuses the existing fields, empty until now for
				// semantic hits.
				Snippet:     s.chunkSnippet(namespace, projectName, r.Path, r.StartLine, r.EndLine),
				Offset:      r.StartLine,
				ChunkOffset: chunkStart(r.StartLine),
			}
			if l, ok := lex[r.Path]; ok {
				score := l
				m.Lexical = &score
			}
			byPath[r.Path] = len(merged)
			merged = append(merged, m)
		}
	}

	// Lexical-only additions: a file whose TERMS match well but which contains
	// neither the literal phrase nor a top-scoring chunk. This is the recall the
	// substring half could never produce.
	//
	// # Where the excerpt comes from
	//
	// BM25 ranks whole documents and determines no span, so until 2026-08-08 a lexical
	// hit carried offset 0 and the head of the file — which for this corpus is the YAML
	// frontmatter, i.e. title, summary and tags. That was honest (no position had been
	// determined) and useless: 1820fec measured the model being handed a document's
	// title where its answer sat at line 36, and the read tool's description tells the
	// model to use the offset, so the lexical half was making a promise it did not keep.
	//
	// The position is NOT found by looking for where the query's terms occur. A term's
	// position is where the WORD is, not where the answer is, and a document that
	// mentions Order-ID ten times has one place that settles it. The document's own
	// chunk vectors already answer the right question — which part of this file is
	// closest to what was asked — and they are already built and stored. This is the
	// same mechanism 1900d7b gave the semantic path, where it moved targeted reads from
	// 0 of 9 to 6 of 6, applied to the half that was left behind.
	for _, h := range lexOrder {
		if _, ok := byPath[h.Path]; ok {
			continue
		}
		score := h.Score
		m := SearchMatch{
			Path:    h.Path,
			Match:   "lexical",
			Lexical: &score,
			Snippet: s.lexicalSnippet(namespace, projectName, h.Path),
		}
		// Every degrade path leaves st nil or the document unchunked, and each falls
		// back to offset 0 and the head excerpt — today's behaviour. A position is
		// never invented: no vector half, no index yet, a document the worker has not
		// reached, or an unreadable store all mean "no position was determined", which
		// is what offset 0 has always meant here.
		if st != nil {
			if best, vec, found := s.bestChunkVecForPath(st, h.Path, queryVec.Values); found {
				m.Offset = best.StartLine
				start := best.StartLine
				m.ChunkOffset = &start
				m.Snippet = s.chunkSnippet(namespace, projectName, h.Path, best.StartLine, best.EndLine)
				chunkVecs[h.Path] = vec
			}
		}
		byPath[h.Path] = len(merged)
		merged = append(merged, m)
	}

	res := HybridSearchResult{Matches: trimAdditions(orderHybridMMR(merged, chunkVecs, mmr), limit), Terms: termCov}
	// During migration a project's chunk index may be incomplete: results are
	// partial (whatever is built so far). Flag it so the caller knows recall is
	// reduced; mode:"exact" is unaffected and the exact matches are always full.
	if !s.vectorProjectReady(namespace, projectName) {
		res.Degraded = true
		res.Notice = "Semantic index is still building; results are partial."
	}
	return res, nil
}

// chunkSnippet reads a file's [startLine,endLine) lines and returns a trimmed,
// length-capped excerpt for display alongside a semantic hit. Best-effort: returns
// "" on any read error.
func (s *FSGitStorage) chunkSnippet(namespace, projectName, rel string, startLine, endLine int) string {
	projectPath, err := s.getProjectPath(namespace, projectName)
	if err != nil {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(projectPath, filepath.FromSlash(rel)))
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
	// Rune-aware: this corpus holds Japanese documents, and a byte slice at 300
	// would cut one in half. makeSnippet is rune-aware for the same reason.
	const maxRunes = 300
	if r := []rune(text); len(r) > maxRunes {
		text = string(r[:maxRunes]) + "…"
	}
	return text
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
//
// The rankings it fuses are derived from the scores of the merged set. The hybrid
// search path instead fuses the rankings each half PRODUCES, which is where MMR now
// sits — see orderHybridMMR. At the shipped MMR defaults the two agree.
func OrderHybrid(merged []SearchMatch) []SearchMatch {
	scored, unscored, anyLexical := splitScored(merged)
	if !anyLexical {
		return orderBySimilarityOnly(scored, unscored)
	}
	return fuseHalves(scored, unscored,
		rankedPaths(scored, similarityOf), rankedPaths(scored, lexicalOf))
}

// orderHybridMMR is OrderHybrid with MMR run INSIDE each half before the halves are
// fused: the semantic half's ranking and the lexical half's ranking are each produced
// by a greedy MMR selection over that half's own candidates and that half's own
// scale, and RRF then combines the two selections (mmr.go).
//
// vecs supplies the vector of the chunk the search selected for a path, which is what
// redundancy is measured between. It is only called on the route where the semantic
// half ran; the routes that return before it does order by score alone.
//
// At the shipped defaults (λ = 1, no cap, select everything) each half's MMR order is
// its relevance order, which is exactly what rankedPaths produces, so this is the
// same ordering OrderHybrid returns. That identity is asserted, not argued: see
// TestMMR_LambdaOneReproducesTodaysOrdering.
func orderHybridMMR(merged []SearchMatch, vecs map[string][]float64, p MMRParams) []SearchMatch {
	scored, unscored, anyLexical := splitScored(merged)
	if !anyLexical {
		// No lexical signal at all: there is no fusion here, so the semantic half's
		// ranking IS the result order. MMR still runs on the half, over the same
		// ordering this branch has always used (similarity, stable on merge order for
		// ties). Candidates it does not select follow the picks rather than vanishing:
		// this branch's output is a result set, and MMR ranks, it does not exclude.
		cands := make([]mmrCandidate, 0, len(scored))
		for _, m := range scored {
			cands = append(cands, mmrCandidate{Key: m.Path, Relevance: sim(m), Vector: vecs[m.Path]})
		}
		sort.SliceStable(cands, func(i, j int) bool { return cands[i].Relevance > cands[j].Relevance })
		picks, rest := mmrSelect(cands, p)
		return append(byKeyOrder(scored, append(mmrKeys(picks), mmrKeys(rest)...)), unscored...)
	}
	semPicks, _ := mmrSelect(halfCandidates(scored, similarityOf, vecs), p)
	lexPicks, _ := mmrSelect(halfCandidates(scored, lexicalOf, vecs), p)
	return fuseHalves(scored, unscored, mmrKeys(semPicks), mmrKeys(lexPicks))
}

// splitScored separates entries carrying either score from entries carrying neither,
// and reports whether any lexical score is present at all.
func splitScored(merged []SearchMatch) (scored, unscored []SearchMatch, anyLexical bool) {
	scored = make([]SearchMatch, 0, len(merged))
	unscored = make([]SearchMatch, 0)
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
	return scored, unscored, anyLexical
}

// orderBySimilarityOnly is the no-lexical-signal ordering: similarity alone,
// byte-identical to what every caller that predates term scoring saw.
func orderBySimilarityOnly(scored, unscored []SearchMatch) []SearchMatch {
	sort.SliceStable(scored, func(i, j int) bool {
		return sim(scored[i]) > sim(scored[j])
	})
	return append(scored, unscored...)
}

// fuseHalves is the fusion seam: RRF over the two halves' rankings, given as ordered
// path lists. A path in neither ranking fuses to 0 and sorts after the ranked ones,
// still present.
func fuseHalves(scored, unscored []SearchMatch, simOrder, lexOrder []string) []SearchMatch {
	fused := fuseRRF(simOrder, lexOrder)
	sort.SliceStable(scored, func(i, j int) bool {
		fi, fj := fused[scored[i].Path], fused[scored[j].Path]
		if fi != fj {
			return fi > fj
		}
		return scored[i].Path < scored[j].Path
	})
	return append(scored, unscored...)
}

func similarityOf(m SearchMatch) (float64, bool) {
	if m.Similarity == nil {
		return 0, false
	}
	return *m.Similarity, true
}

func lexicalOf(m SearchMatch) (float64, bool) {
	if m.Lexical == nil {
		return 0, false
	}
	return *m.Lexical, true
}

// halfCandidates builds one half's candidate list: every entry carrying that half's
// score, in that half's own ranking, each with the vector of the chunk the search
// selected for it (nil when there is none).
//
// The ordering is score descending, path ascending — deliberately the same order
// rankedPaths produces, because that is the ranking this half handed the fusion
// before MMR existed, and λ = 1 has to reproduce it exactly.
func halfCandidates(ms []SearchMatch, sel func(SearchMatch) (float64, bool), vecs map[string][]float64) []mmrCandidate {
	out := make([]mmrCandidate, 0, len(ms))
	for _, m := range ms {
		if s, ok := sel(m); ok {
			out = append(out, mmrCandidate{Key: m.Path, Relevance: s, Vector: vecs[m.Path]})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Relevance != out[j].Relevance {
			return out[i].Relevance > out[j].Relevance
		}
		return out[i].Key < out[j].Key
	})
	return out
}

// byKeyOrder reorders matches to follow a ranking of paths. A match whose path is not
// in the ranking keeps its relative position at the end rather than being dropped.
func byKeyOrder(ms []SearchMatch, keys []string) []SearchMatch {
	rank := make(map[string]int, len(keys))
	for i, k := range keys {
		if _, dup := rank[k]; !dup {
			rank[k] = i
		}
	}
	at := func(m SearchMatch) int {
		if r, ok := rank[m.Path]; ok {
			return r
		}
		return len(keys)
	}
	out := append([]SearchMatch(nil), ms...)
	sort.SliceStable(out, func(i, j int) bool { return at(out[i]) < at(out[j]) })
	return out
}

// withLexical is the degraded-path merge: exact matches carrying their term score,
// plus the lexical-only additions. It is what a search still returns when the
// embedding backend is absent.
func withLexical(exact []SearchMatch, lex map[string]float64, lexOrder []lexicalHit) []SearchMatch {
	seen := make(map[string]bool, len(exact))
	out := make([]SearchMatch, 0, len(exact)+len(lexOrder))
	for _, m := range exact {
		m.Match = "exact"
		if l, ok := lex[m.Path]; ok {
			score := l
			m.Lexical = &score
		}
		seen[m.Path] = true
		out = append(out, m)
	}
	for _, h := range lexOrder {
		if seen[h.Path] {
			continue
		}
		score := h.Score
		out = append(out, SearchMatch{Path: h.Path, Match: "lexical", Lexical: &score})
	}
	return out
}

// trimAdditions keeps every exact match — the documented promise that hybrid
// recall is a strict superset of exact recall — and at most `limit` of the
// additions the semantic and lexical halves contributed, in ranked order.
//
// The ranking above deliberately runs over a wider pool than the caller asked for
// (hybridCandidatePool), because fusing needs both halves' evidence for a document
// before deciding where it goes. This is where the pool becomes the answer.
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

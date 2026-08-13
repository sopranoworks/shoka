package storage

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/sopranoworks/shoka/internal/storage/ranking"
	"github.com/sopranoworks/shoka/internal/storage/vectorindex"
)

// The MMR parameters this search ships with.
//
// NEITHER IS DERIVED FROM MEASUREMENT. No sweep was run for them, no corpus was
// built, and neither value is claimed to retrieve better than another — they are
// arguments to ranking.MMR precisely so that measuring them later needs data, not
// an edit here.
//
// What they preserve: lambda = 1 collapses MMR's score to the half's own relevance,
// so each half's selection is its own ranking and the fusion sees exactly what it
// saw before this stage existed; n = 0 selects every candidate, so nothing is
// dropped for resembling something else. The pipeline changes shape and the
// ordering does not.
//
// What that costs: the redundancy this stage exists to resolve is not resolved. A
// half whose top is three documents saying the same thing still hands the fusion
// three ranks for one piece of material. It costs nothing at runtime — ranking.MMR
// does not evaluate a penalty term multiplied by zero — so the price is entirely
// that the mechanism is present and idle until somebody measures a better lambda.
const (
	hybridMMRLambda = 1.0
	hybridMMRN      = 0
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
// # The shape of the ranking
//
//	cos  → semantic half ─────────────────→ MMR → ┐
//	                                              ├→ RRF → Rerank → order the merged set
//	BM25 → lexical half → FromLexicalSearch… → MMR ┘
//
// The semantic half is a ranking.VectorSearchCandidates from the start: a cosine scan
// cannot return a file it has no vector for, so holding one is what made the file a
// candidate. The lexical half is a ranking.LexicalSearchCandidates, which promises
// nothing about vectors because BM25 determines none, and it is CONVERTED — once, in
// rankableLexicalHalf — because what comes next is MMR, RRF and a reranker.
//
// MMR, RRF and Rerank each take and return the vector type, so the guarantee is
// established at exactly two places — the semantic half's Add loop and that one
// conversion — and no later stage re-checks it.
//
// When no embedding model is configured the search returns before any of this, on
// the lexical ranking alone. There is no vector arithmetic on that path, so no vector
// rule is applied to it anywhere — which is the distinction 8cb435c lost.
//
// Add's refusals are NOT an admission rule over the search. The substring and BM25
// halves still read the working tree, so a file written seconds ago is still found
// by both, and it still reaches the caller — it is simply ranked by nothing and
// sorts after the ranked material, which is what "no position was determined" has
// always meant here.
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

	// BM25 runs once and yields the lexical set. It carries the half on BOTH paths:
	// on the two degraded ones below it IS the result, and on the live path it is what
	// FromLexicalSearchCandidates converts. Nothing that can be done with this value
	// reads a vector, which is what makes "no vector rule is applied on the
	// no-embedding path" a property of the type rather than a promise about the code.
	lexHalf := lexicalHalfCandidates(lexOrder, s.log())

	// Degrade (never fail) when semantic search is not configured. Exact matches
	// and term scores are still real signals, so they are still returned and still
	// ranked against each other.
	if !s.VectorConfigured() {
		return HybridSearchResult{
			Matches:  trimAdditions(OrderHybrid(withLexical(exact, lex, lexHalf)), limit),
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
			Matches:  trimAdditions(OrderHybrid(withLexical(exact, lex, lexHalf)), limit),
			Degraded: true,
			Terms:    termCov,
			Notice:   "Semantic search backend is unavailable; returning exact and term matches only.",
		}, nil
	}

	// st == nil means the project simply has no vector index yet (nothing embedded).
	// The backend IS available, so this is NOT a degradation — semantic additions
	// are empty and exact matches carry a nil Similarity (the not-yet-embedded case).
	st := s.vectorForRead(namespace, projectName)

	// THE CONVERSION FROM BYTES TO LINES, and the only place it happens.
	//
	// The lexical half hands out byte offsets, because that is what a scan of a document
	// produces without a counter running over the whole corpus. Turning one into a line
	// needs the document, and this is where that is paid: once per lexical candidate the
	// index actually holds a partition for, and never at all on a path that got here
	// without an index — the two degrade branches above have already returned.
	lexLines := s.resolveLexicalLines(st, namespace, projectName, lexOrder)

	// chunks holds the chunk this search selected for a path: its vector, and the
	// ordinal that names it within the file. BM25 determines neither, so the lexical
	// half's candidates take both from the lookup the flow already did while placing
	// that hit's offset and snippet — no second scan, and never a re-embedding.
	chunks := make(map[string]chunkRef)

	byPath := make(map[string]int, len(exact))
	merged := make([]SearchMatch, 0, len(exact)+2*limit)
	for _, m := range exact {
		m.Match = "exact"
		if st != nil {
			// Score the exact hit by its file's BEST chunk — NO floor: a
			// low-similarity exact match (contains the words but is off-topic) must
			// remain visible. nil stays nil when the file has no chunks yet.
			if v := s.chunkVecsForPath(st, m.Path, queryVec.Values, lineOf(lexLines, m.Path)); v.Found {
				sim := v.Best.Similarity
				m.Similarity = &sim
				if v.Resolved {
					if part, ok := resolvedChunkAt(m.Path, v.AtLine, lexLines[m.Path], s.log()); ok {
						chunks[m.Path] = chunkRef{Vector: v.AtLine.Vector, Chunk: part}
					}
				}
				// Offset stays the literal substring's line — that is a real matched
				// span and nothing here moves it. The best chunk's line is kept
				// BESIDE it, because for an exact hit the two are different places
				// and a judge needs the second one (125681f §1.3).
				start := v.Best.StartLine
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

	// semHalf is the SEMANTIC half's own retrieval output. It is not the merged set
	// and must not be: a half's candidates are what THAT half retrieved, and the
	// semantic half retrieved by cosine, so every candidate it produced holds the
	// vector that scored it. lexOrder above is the LEXICAL half's own output,
	// already ranked by BM25.
	var semHalf ranking.VectorSearchCandidates

	if st != nil {
		sem, semChunks, semAtLine, serr := s.vectorSearchChunksVecs(st, queryVec.Values, pool, lexLines)
		if serr != nil {
			// A store read error is non-fatal here too: keep the exact matches.
			return HybridSearchResult{
				Matches:  OrderHybrid(merged),
				Degraded: true,
				Terms:    termCov,
				Notice:   "Semantic search index could not be read; returning exact matches.",
			}, nil
		}
		// The semantic half's candidate list IS its retrieval output, in the order it
		// produced: floored, best-chunk-per-file, truncated to the pool, each entry
		// carrying the vector that scored it. Every Add here succeeds — a cosine
		// search has nothing to rank a file without a vector by, so holding one is
		// what made the file a candidate — and the error is still handled, because
		// "cannot happen" is a claim about this loop's input, not a property of Add.
		semHalf = semanticHalfCandidates(sem, semChunks, queryVec.Values, s.log())

		for _, r := range sem {
			if c, ok := semAtLine[r.Path]; ok {
				if _, have := chunks[r.Path]; !have {
					if part, named := resolvedChunkAt(r.Path, c, lexLines[r.Path], s.log()); named {
						chunks[r.Path] = chunkRef{Vector: c.Vector, Chunk: part}
					}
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
			if v := s.chunkVecsForPath(st, h.Path, queryVec.Values, lineOf(lexLines, h.Path)); v.Found {
				m.Offset = v.Best.StartLine
				start := v.Best.StartLine
				m.ChunkOffset = &start
				m.Snippet = s.chunkSnippet(namespace, projectName, h.Path, v.Best.StartLine, v.Best.EndLine)
				if v.Resolved {
					if part, ok := resolvedChunkAt(h.Path, v.AtLine, lexLines[h.Path], s.log()); ok {
						chunks[h.Path] = chunkRef{Vector: v.AtLine.Vector, Chunk: part}
					}
				}
			}
		}
		byPath[h.Path] = len(merged)
		merged = append(merged, m)
	}

	// Each half de-duplicates itself on its OWN scale, then RRF combines two rankings
	// of distinct material, then the judge — if one is configured — gets the last
	// word. Neither half was handed the merged set, so neither ranks an entry it did
	// not retrieve, and no stage between here and the result asks whether a candidate
	// has a vector.
	semPicks, err := semHalf.MMR(hybridMMRLambda, hybridMMRN)
	if err != nil {
		return HybridSearchResult{}, err
	}
	lexPicks, err := rankableLexicalHalf(lexHalf, chunks, s.log()).MMR(hybridMMRLambda, hybridMMRN)
	if err != nil {
		return HybridSearchResult{}, err
	}
	ranked, rr := semPicks.RRF(lexPicks).Rerank(ctx, s.rerankJudge(), query,
		func(cd ranking.Candidate) string {
			// The judge is shown the RESULT's excerpt for this file, which is
			// provenance and not ranking: for an exact hit it is the substring that
			// matched, which is a different span from the chunk that scored it. The
			// candidate says which file that is; what the reader would have seen for
			// that file is the result set's to answer.
			if i, ok := byPath[cd.Key()]; ok {
				return merged[i].Snippet
			}
			return ""
		})
	if rr.Degraded > 0 {
		// Not an error the query sees: the retrieval order is a perfectly good answer
		// and is what the caller had a moment ago. It is counted where it can be seen,
		// because a configured judge that silently stopped answering must not look
		// identical to one that was never configured.
		s.log().Debug("hybrid search: reranker degraded, keeping the fused order",
			slog.String("query", query), slog.String("error", rr.Err.Error()))
	}

	res := HybridSearchResult{Matches: trimAdditions(orderByRanking(merged, byPath, ranked), limit), Terms: termCov}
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
	// One fusion, and it is the ranking package's. What this has is two ORDERS OVER
	// PATHS, derived from the merged set's two score columns — not two rankings of
	// candidates: nothing here retrieved anything, and a path in a result set names no
	// part of a document. It used to build two LexicalSearchCandidates out of these
	// paths, with a relevance written only to keep the set self-consistent and
	// documented as never read; that stopped being possible when a candidate had to name
	// which part of a document it refers to, and the honest reading is that this caller
	// never had candidates. ranking.FuseRanks is the same arithmetic — same constant,
	// same weight, same order — over what this actually holds.
	fused := ranking.FuseRanks(simOrder, lexOrder)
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

// semanticHalfCandidates is the semantic half's own retrieval output as a ranking
// set: one entry per file the cosine scan returned, in the order it returned them,
// each carrying the vector of the chunk that scored it.
//
// # Each candidate is the result of its own computation
//
// ranking.CalcRelevanceBetween recomputes the cosine between the query vector and the
// chunk vector that scored this path, rather than the set being handed r.Similarity to
// hold. The number is the same one — vectorSearchChunksVecs returns the best chunk's
// similarity and that same chunk's vector, and the two cosine loops are the same
// arithmetic in the same order — so this changes no ordering and no similarity the
// caller sees. What it changes is that the ranking's relevance is a value the ranking
// computed from the two vectors it holds, instead of a number a caller asserted, and
// there is no longer a way to build a vector candidate that asserts one.
//
// r.Similarity remains what the RESULT reports (merged[i].Similarity), because that is
// the scan's own measurement of the file and is what the caller asked about.
//
// No candidate here is expected to be refused — a cosine search has nothing to rank a
// file without a vector by, so holding one is what made the file a candidate — and
// every refusal is still handled, because "cannot fail" is a claim about this loop's
// input and not a property of the type.
func semanticHalfCandidates(sem []VectorSearchResult, chunks map[string]vectorindex.ChunkVec, queryVec []float64, log *slog.Logger) ranking.VectorSearchCandidates {
	var out ranking.VectorSearchCandidates
	for _, r := range sem {
		ch := chunks[r.Path]
		// The chunk that scored the file, and no finer position than it: the cosine was
		// computed over the whole part, so the part's start is where the measurement is.
		part, named := resolvedChunkAt(r.Path, ch, lexPosition{Line: ch.StartLine}, log)
		if !named {
			continue
		}
		cd, err := ranking.CalcRelevanceBetween(queryVec, ch.Vector, part)
		if err == nil {
			err = out.Add(cd)
		}
		if err != nil {
			log.Debug("hybrid search: semantic candidate not ranked",
				slog.String("path", r.Path), slog.String("reason", err.Error()))
		}
	}
	return out
}

// lexicalHalfCandidates is the lexical half's own retrieval output as a ranking
// set: the BM25 ranking, in its own order, bounded where lexicalHalf bounded it.
//
// It is a ranking.LexicalSearchCandidates and carries NO vectors — BM25 ranks whole
// documents by their terms and determines none — which is not a gap to be filled
// here but the type's definition. Nothing that can be done with this value reads a
// vector, so there is no rule about vectors for this function to apply, and the
// no-embedding path can carry this set to the caller untouched.
//
// The rejections possible are a duplicate key, which lexicalRank cannot produce (it
// ranks a map of documents), and a part that names nothing, which lexicalHalf cannot
// produce (termOffset returns a byte offset the scan recorded, or 0). Both are handled
// anyway, because "cannot happen" is a claim about this loop's input and not a property
// of the type.
//
// A candidate dropped here WOULD be lost on the no-embedding path, where withLexical
// builds the lexical additions from this set. That is why the two conditions above are
// ruled out at their sources rather than merely logged here: an unnamable part must be
// impossible to produce, not merely rare, because this is the one place in the search
// where dropping one would cost a result.
func lexicalHalfCandidates(lexOrder []lexicalHit, log *slog.Logger) ranking.LexicalSearchCandidates {
	var out ranking.LexicalSearchCandidates
	for _, h := range lexOrder {
		// The part and the score that ranked it. The part is the one lexicalHalf
		// attributed the score to — where the query's terms are concentrated — and NOT a
		// vector's chunk, because BM25 determines no vector. Where the fused ranking
		// needs a vector, ranking.FromLexicalSearchCandidates asks for it and brings the
		// chunk that vector is of with it.
		part, named := provisionalChunk(h.Path, h.At, log)
		if !named {
			continue
		}
		if err := out.Add(part, h.Score); err != nil {
			log.Debug("hybrid search: lexical candidate not ranked",
				slog.String("path", h.Path), slog.String("reason", err.Error()))
		}
	}
	return out
}

// rankableLexicalHalf converts the lexical half for the fused ranking, and is the
// ONLY place in the search where the vector constraint meets a lexical candidate.
//
// Redundancy is measured between chunk vectors, so a candidate MMR and RRF are going
// to rank has to have one; vecs supplies the vector the flow already looked up for
// the path while placing that hit's offset and snippet, which is why the lookup is
// a closure over what the search already holds rather than a second index scan.
//
// THIS is where a file the vector index does not hold leaves the RANKING, and it is
// the only place in the search where that happens. The file is not removed from the
// search — it is already in `merged`, it still reaches the caller, and orderByRanking
// puts it after the ranked material. What it stops being is a document MMR pretends
// to have computed a redundancy for. The conversion hands back exactly those files
// as a lexical set, which is how they can be counted here without a second mechanism.
func rankableLexicalHalf(lex ranking.LexicalSearchCandidates, chunks map[string]chunkRef, log *slog.Logger) ranking.VectorSearchCandidates {
	ranked, unranked := ranking.FromLexicalSearchCandidates(lex, func(provisional ranking.Chunk) ([]float64, ranking.Chunk) {
		// The resolution happened where the record was read; this hands back what that
		// read produced. A path with no entry yields the zero chunk, which is not
		// resolved, which is what the conversion refuses.
		c := chunks[provisional.Key()]
		return c.Vector, c.Chunk
	})
	if n := unranked.Len(); n > 0 {
		log.Debug("hybrid search: lexical candidates not ranked",
			slog.Int("count", n), slog.Any("paths", unranked.Keys()),
			slog.String("reason", "no usable vector for the path"))
	}
	return ranked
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
func orderByRanking(merged []SearchMatch, byPath map[string]int, ranked ranking.VectorSearchCandidates) []SearchMatch {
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

// withLexical is the degraded-path merge: exact matches carrying their term score,
// plus the lexical-only additions. It is what a search still returns when the
// embedding backend is absent.
func withLexical(exact []SearchMatch, lex map[string]float64, lexHalf ranking.LexicalSearchCandidates) []SearchMatch {
	seen := make(map[string]bool, len(exact))
	out := make([]SearchMatch, 0, len(exact)+lexHalf.Len())
	for _, m := range exact {
		m.Match = "exact"
		if l, ok := lex[m.Path]; ok {
			score := l
			m.Lexical = &score
		}
		seen[m.Path] = true
		out = append(out, m)
	}
	// The lexical SET is what this path carries, in its own order, which is BM25's:
	// the set preserves admission order and admission order is the order lexicalHalf
	// ranked them in. Nothing here asks a candidate about a vector, and the type it is
	// holding has nothing that could.
	for cd := range lexHalf.All() {
		if seen[cd.Key()] {
			continue
		}
		score := cd.Relevance()
		out = append(out, SearchMatch{Path: cd.Key(), Match: "lexical", Lexical: &score})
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

// chunkRef is what the RANKING needs from the chunk a search selected for a path: the
// vector that scored it, and the chunk that vector is of. Those two travel together
// because they are one fact — a vector is what some part of a file embedded to — and a
// candidate holding one without the other could not say what it had been measured on.
//
// # Why the part is a ranking.Chunk and no longer a bare ordinal
//
// Because the check belongs where the value is made. ranking.NewChunk is the one place
// a part is checked to name something, and it can fail; a struct holding an int would
// have deferred that failure to the ranking boundary, where the lookup closure has no
// way to report it. Building the chunk HERE, at the site that read the record, means
// the one place that knows the path, the ordinal and the logger is the place that
// handles it.
//
// It is not vectorindex.ChunkVec. That record also carries the chunk's line span,
// which the ranking never reads: the span the RESULT reports comes from the
// VectorSearchResult, where it is provenance. ChunkVec stays exactly as it is — it is
// the store's on-disk record and its span is what the store is for — and this is the
// per-search projection of it the ranking path actually consults.
type chunkRef struct {
	Vector []float64
	Chunk  ranking.Chunk
}

// resolveLexicalLines converts each lexical candidate's BYTE OFFSET into a line, which
// is the one thing the stored partition cannot do for itself: vectorindex.ChunkVec
// carries StartLine and EndLine and nothing byte-addressed, so the document is what
// answers "which line is byte 812 on".
//
// # What it reads, and what that costs
//
// Per candidate: one cheap index lookup (st.FileHash) to learn whether the index holds
// the file at all, and — only then — one os.ReadFile of the document plus a newline count
// over the bytes before the offset. No chunk vector is decoded here; the parts are read
// where they were already being read, for the similarity and the snippet.
//
// # Why no file is read twice
//
// Because a ranking holds a key once. lexOrder comes from lexicalRank, which ranks a map
// of documents, so every path in it is distinct — and this is the ONLY call site, a
// single loop over that slice. There is no cache to keep coherent and no memo to
// invalidate: the structure is what makes the guarantee, not bookkeeping.
//
// # What is NOT converted
//
// Everything the conversion will not use. A search with no embedder never reaches this
// function — both degrade branches have returned above — a candidate whose file the
// index does not hold is skipped before its document is opened, and a corpus of five
// hundred documents pays for the thirty that are candidates.
func (s *FSGitStorage) resolveLexicalLines(st *vectorindex.Store, namespace, projectName string, lexOrder []lexicalHit) map[string]lexPosition {
	if st == nil || len(lexOrder) == 0 {
		return nil
	}
	projectPath, err := s.getProjectPath(namespace, projectName)
	if err != nil {
		return nil
	}
	out := make(map[string]lexPosition, len(lexOrder))
	for _, h := range lexOrder {
		if _, held, ferr := st.FileHash(h.Path); ferr != nil || !held {
			// No stored partition for this file, so nothing to resolve against and no
			// reason to open it. The candidate reaches the conversion provisional and is
			// refused there, which is what it would have been anyway.
			continue
		}
		data, rerr := os.ReadFile(filepath.Join(projectPath, filepath.FromSlash(h.Path)))
		if rerr != nil {
			continue
		}
		at := h.At
		if at > len(data) {
			// The file changed between the walk and here. Clamping keeps the count
			// defined; the resolution that follows will simply land on the last part, or
			// on none, and a candidate that resolves to none is refused.
			at = len(data)
		}
		out[h.Path] = lexPosition{At: h.At, Line: bytes.Count(data[:at], newline)}
	}
	return out
}

// lineOf is the line a path's lexical position converted to, or -1 for a path that has
// none — one the lexical half did not rank, or one whose document the index does not
// hold. -1 is not a position and resolves to nothing; it is the argument shape for
// "there is nothing to resolve here", which every non-lexical caller passes.
func lineOf(pos map[string]lexPosition, path string) int {
	if p, ok := pos[path]; ok {
		return p.Line
	}
	return -1
}

// lexPosition is one lexical candidate's position in both units: the byte offset the
// scan produced, and the line it converts to. Both, because the resolved chunk keeps the
// byte offset — it is still where the term is — while the part it lands in is expressed
// in lines.
type lexPosition struct {
	At   int
	Line int
}

// newline is the separator the line count is over. A package-level value so the count
// does not allocate a one-byte slice per candidate.
var newline = []byte{'\n'}

// provisionalChunk names where the lexical half found a document's terms: the document,
// the byte offset, and no partition — because this side has none, and on the
// no-embedding path there is none to have.
//
// It reports rather than repairs. The only way it can fail is a path that is empty or an
// offset below zero, neither of which lexicalHalf can produce, and a candidate it refuses
// would be LOST on the no-embedding path, where withLexical builds the lexical additions
// from the set. That is why the conditions are ruled out at their source rather than
// merely logged here.
func provisionalChunk(path string, at int, log *slog.Logger) (ranking.Chunk, bool) {
	ch, err := ranking.NewChunk(ranking.FileRef{Path: path}, ranking.Part{}, at)
	if err != nil {
		log.Debug("hybrid search: lexical position names nothing",
			slog.String("path", path), slog.Int("byte_offset", at),
			slog.String("reason", err.Error()))
		return ranking.Chunk{}, false
	}
	return ch, true
}

// resolvedChunkAt names the part a line fell in, with the line's offset INSIDE that
// part. It is the search's one way of producing a resolved chunk, and every caller has
// the record in hand when it calls: resolution is a fact about a stored part, so it is
// made where that part was read.
//
// The chunk keeps the BYTE offset it always had; what resolution adds is the part and
// the line within it. A line before the part's start cannot occur — the part was chosen
// because it contains the line — and is clamped rather than turned into a negative,
// which NewPart would refuse. A caller with no finer position than the part passes the
// part's own start line and gets line 0, which is what "somewhere in this part" means.
func resolvedChunkAt(path string, c vectorindex.ChunkVec, pos lexPosition, log *slog.Logger) (ranking.Chunk, bool) {
	within := pos.Line - c.StartLine
	if within < 0 {
		within = 0
	}
	part, err := ranking.NewPart(c.Ordinal, within)
	if err == nil {
		var ch ranking.Chunk
		ch, err = ranking.NewChunk(ranking.FileRef{Path: path}, part, pos.At)
		if err == nil {
			return ch, true
		}
	}
	log.Debug("hybrid search: stored part names nothing",
		slog.String("path", path), slog.Int("ordinal", c.Ordinal),
		slog.String("reason", err.Error()))
	return ranking.Chunk{}, false
}

// chunkStart boxes a chunk's start line. A helper rather than an inline address-of so a
// literal can be passed at a call site without a throwaway variable.
func chunkStart(n int) *int { return &n }

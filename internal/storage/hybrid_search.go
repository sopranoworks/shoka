package storage

import (
	"context"
	"sort"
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
	Notice   string
}

// hybridSemanticDefaultLimit bounds the number of semantic-ONLY additions when the
// caller does not specify a limit. Exact substring matches are always returned in
// full (unbounded), so hybrid recall is a strict superset of exact recall.
const hybridSemanticDefaultLimit = 10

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
func (s *FSGitStorage) SearchFilesHybrid(ctx context.Context, namespace, projectName, query, searchIn string, limit int) (HybridSearchResult, error) {
	exact, err := s.SearchFiles(namespace, projectName, query, searchIn)
	if err != nil {
		return HybridSearchResult{}, err
	}
	if limit <= 0 {
		limit = hybridSemanticDefaultLimit
	}

	// Degrade (never fail) when semantic search is not configured.
	if !s.VectorConfigured() {
		return HybridSearchResult{
			Matches:  exact,
			Degraded: true,
			Notice:   "Semantic search is not configured; returning exact matches only.",
		}, nil
	}

	// Embed the query ONCE; reused for the semantic scan and per-exact-path scoring.
	cfg := s.currentVecConfig()
	queryVec, embErr := cfg.Embedder.Embed(ctx, query)
	if embErr != nil {
		return HybridSearchResult{
			Matches:  exact,
			Degraded: true,
			Notice:   "Semantic search backend is unavailable; returning exact matches only.",
		}, nil
	}

	// st == nil means the project simply has no vector index yet (nothing embedded).
	// The backend IS available, so this is NOT a degradation — semantic additions
	// are empty and exact matches carry a nil Similarity (the not-yet-embedded case).
	st := s.vectorForRead(namespace, projectName)

	byPath := make(map[string]int, len(exact))
	merged := make([]SearchMatch, 0, len(exact)+limit)
	for _, m := range exact {
		m.Match = "exact"
		if st != nil {
			// Score the exact hit against the query — NO floor: a low-similarity
			// exact match must remain visible. nil stays nil when unembedded.
			if vec, found, gerr := st.Get(m.Path); gerr == nil && found {
				sim := cosineSimilarity(queryVec.Values, vec)
				m.Similarity = &sim
			}
		}
		byPath[m.Path] = len(merged)
		merged = append(merged, m)
	}

	if st != nil {
		sem, serr := s.vectorSearchVec(st, queryVec.Values, limit)
		if serr != nil {
			// A store read error is non-fatal here too: keep the exact matches.
			return HybridSearchResult{
				Matches:  orderHybrid(merged),
				Degraded: true,
				Notice:   "Semantic search index could not be read; returning exact matches.",
			}, nil
		}
		for _, r := range sem {
			if idx, ok := byPath[r.Path]; ok {
				merged[idx].Match = "both" // exact AND a top semantic hit
				continue
			}
			sim := r.Similarity
			merged = append(merged, SearchMatch{
				Path:       r.Path,
				Match:      "semantic",
				Similarity: &sim,
			})
		}
	}

	return HybridSearchResult{Matches: orderHybrid(merged)}, nil
}

// orderHybrid orders a merged hybrid result set: entries with a similarity first,
// descending by similarity (stable, so equal scores keep insertion order); then
// entries without a similarity (exact hits whose file has no stored vector yet)
// last, in their original walk order.
func orderHybrid(merged []SearchMatch) []SearchMatch {
	scored := make([]SearchMatch, 0, len(merged))
	unscored := make([]SearchMatch, 0)
	for _, m := range merged {
		if m.Similarity != nil {
			scored = append(scored, m)
		} else {
			unscored = append(unscored, m)
		}
	}
	sort.SliceStable(scored, func(i, j int) bool {
		return *scored[i].Similarity > *scored[j].Similarity
	})
	return append(scored, unscored...)
}

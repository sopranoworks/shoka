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
			// Score the exact hit by its file's BEST chunk — NO floor: a
			// low-similarity exact match (contains the words but is off-topic) must
			// remain visible. nil stays nil when the file has no chunks yet.
			if best, found := s.bestChunkForPath(st, m.Path, queryVec.Values); found {
				sim := best.Similarity
				m.Similarity = &sim
			}
		}
		byPath[m.Path] = len(merged)
		merged = append(merged, m)
	}

	if st != nil {
		sem, serr := s.vectorSearchChunks(st, queryVec.Values, limit)
		if serr != nil {
			// A store read error is non-fatal here too: keep the exact matches.
			return HybridSearchResult{
				Matches:  OrderHybrid(merged),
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
				// Show WHICH section matched: the best chunk's span (offset) and an
				// excerpt (snippet). Reuses the existing fields, empty until now for
				// semantic hits.
				Snippet: s.chunkSnippet(namespace, projectName, r.Path, r.StartLine, r.EndLine),
				Offset:  r.StartLine,
			})
		}
	}

	res := HybridSearchResult{Matches: OrderHybrid(merged)}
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

// OrderHybrid orders a merged hybrid result set: entries with a similarity first,
// descending by similarity (stable, so equal scores keep insertion order); then
// entries without a similarity (exact hits whose file has no stored vector yet)
// last, in their original walk order.
//
// It is exported because the librarian's corpus adapter ranks the same two halves
// and must not order them differently: concatenating lexical-then-semantic and
// truncating is what discarded a semantic hit the ranker had already placed 4th
// (2026-08-04 recall diagnosis, C2/C4). One ranker, two callers.
func OrderHybrid(merged []SearchMatch) []SearchMatch {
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

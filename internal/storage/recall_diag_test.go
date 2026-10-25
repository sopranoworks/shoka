package storage

// Diagnostic harness for the 2026-08-04 recall investigation. It answers §2
// directly and DETERMINISTICALLY (no model in the loop): for each query the
// composing model actually issued (that model is since removed), what does each half of
// the ask_the_librarian search return,
// where does the target document rank, and what outranks it.
//
// It is INERT unless SHOKA_RECALL_CORPUS points at a copy of a Shoka data
// directory. Run:
//
//	SHOKA_RECALL_CORPUS=<copy>/data OPENAI_API_KEY=ollama \
//	  go test ./internal/storage/ -run TestRecallDiag -v -count=1 -timeout 1800s

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/document"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

func recallEnv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// TestRecallDiag_RankAndScore is §2.1/§2.2/§2.4: the FULL per-file ranking by
// best-chunk cosine with NO floor and NO truncation, so the target's true rank
// and score are visible even when the production floor would have dropped it.
func TestRecallDiag_RankAndScore(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRecallDiag_RankAndScore")()
	base := os.Getenv("SHOKA_RECALL_CORPUS")
	if base == "" {
		t.Skip("SHOKA_RECALL_CORPUS unset — diagnostic harness, not part of the gate")
	}
	ns := recallEnv("SHOKA_RECALL_NS", "rohrpost")
	proj := recallEnv("SHOKA_RECALL_PROJECT", "rohrpost-dev")
	target := recallEnv("SHOKA_RECALL_TARGET", "reports/2026-07-17-initial-vertical-slice-complete.md")
	baseURL := recallEnv("SHOKA_RECALL_BASE_URL", diagBase())
	embedModel := recallEnv("SHOKA_RECALL_EMBED_MODEL", diagEmbed())
	queries := strings.Split(os.Getenv("SHOKA_RECALL_QUERIES"), "|")
	if len(queries) == 0 || queries[0] == "" {
		t.Skip("SHOKA_RECALL_QUERIES unset")
	}
	diagKey(t)

	s, err := NewFSGitStorage(base)
	require.NoError(t, err)
	defer s.Close()

	embedder, err := llm.NewEmbedder(llm.LLMConfig{Provider: "openai", BaseURL: baseURL, Model: embedModel})
	require.NoError(t, err)
	s.SetVectorConfig(&VectorIndexConfig{Embedder: embedder, Model: embedModel, Provider: "openai", BaseURL: baseURL})

	st := s.vectorForRead(ns, proj)
	require.NotNil(t, st, "vector index must be present in the copy under test")

	// §3.5 — is the target indexed at all, and where are its chunks?
	chunks, cerr := st.FileChunks(target)
	require.NoError(t, cerr)
	total, terr := st.ChunkCount()
	require.NoError(t, terr)
	paths, perr := st.FilePaths()
	require.NoError(t, perr)
	t.Logf("=== INDEX ===")
	t.Logf("  files=%d chunks=%d (no floor: the band is the caller's, 2026-09-04)", len(paths), total)
	t.Logf("  target=%s chunks=%d", target, len(chunks))
	for _, c := range chunks {
		t.Logf("    chunk[%02d] lines %d-%d dims=%d", c.Part().Ordinal(), c.Span().StartLine, c.Span().EndLine, c.Vector().Width())
	}

	ctx := context.Background()
	for _, q := range queries {
		q = strings.TrimSpace(q)
		if q == "" {
			continue
		}
		qv, eerr := embedder.Embed(ctx, q)
		require.NoError(t, eerr)

		// FULL ranking: every file's best chunk, no floor, no truncation.
		best := map[string]VectorSearchResult{}
		require.NoError(t, st.ForEachChunk(func(c document.Chunk) {
			sim := diagCosine(qv.Values(), c.Vector().Values())
			if b, ok := best[c.Key()]; !ok || sim > b.Similarity {
				best[c.Key()] = VectorSearchResult{Path: c.Key(), Similarity: sim, StartLine: c.Span().StartLine, EndLine: c.Span().EndLine}
			}
		}))
		all := make([]VectorSearchResult, 0, len(best))
		for _, r := range best {
			all = append(all, r)
		}
		sort.Slice(all, func(i, j int) bool {
			if all[i].Similarity != all[j].Similarity {
				return all[i].Similarity > all[j].Similarity
			}
			return all[i].Path < all[j].Path
		})
		rank, score, span := -1, 0.0, ""
		for i, r := range all {
			if r.Path == target {
				rank, score = i+1, r.Similarity
				span = fmt.Sprintf("lines %d-%d", r.StartLine, r.EndLine)
				break
			}
		}

		// The exact (substring) half, in walk order — what the search merges FIRST.
		ftm, ferr := exactSearch(s, ns, proj, textQuery(t, q), "content")
		require.NoError(t, ferr)

		// What production actually returned to the search's caller then: floored, top-5.
		prod, verr := s.VectorSearch(ctx, ns, proj, q, vectorDiagLimit)
		require.NoError(t, verr)

		t.Logf("")
		t.Logf("=== QUERY %q ===", q)
		t.Logf("  exact(substring, walk order): %d matches", len(ftm))
		for i, m := range ftm {
			if i >= 12 {
				t.Logf("    … and %d more", len(ftm)-12)
				break
			}
			t.Logf("    ft[%02d] %s (offset %d)", i, m.Path, m.Offset)
		}
		ftRank := -1
		for i, m := range ftm {
			if m.Path == target {
				ftRank = i + 1
			}
		}
		t.Logf("  target position in the exact walk-order list: %d of %d (fulltext keeps the first %d)", ftRank, len(ftm), 10)
		t.Logf("  target rank=%v score=%.4f %s   (production returns top-%d)",
			rank, score, span, vectorDiagLimit)
		t.Logf("  production VectorSearch returned %d:", len(prod))
		for i, r := range prod {
			t.Logf("    vec[%02d] %.4f  %s  lines %d-%d", i, r.Similarity, r.Path, r.StartLine, r.EndLine)
		}
		t.Logf("  full ranking, top 12 (no floor, no truncation):")
		for i, r := range all {
			if i >= 12 {
				break
			}
			mark := "  "
			if r.Path == target {
				mark = "->"
			}
			t.Logf("  %s all[%02d] %.4f  %s  lines %d-%d", mark, i+1, r.Similarity, r.Path, r.StartLine, r.EndLine)
		}
	}
}

// vectorDiagLimit is the cap the librarian's corpus adapter USED to put on the
// semantic half before it had seen anything else (C1). It is kept here as the
// historical baseline the recall diagnosis measured against; the adapter now asks
// for the caller's limit and bounds the MERGED, ranked list instead.
const vectorDiagLimit = 5

// TestRecallDiag_HybridComparison is §1.2: does search_files' hybrid path do
// better on the same queries than the librarian's own merge?
func TestRecallDiag_HybridComparison(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRecallDiag_HybridComparison")()
	base := os.Getenv("SHOKA_RECALL_CORPUS")
	if base == "" {
		t.Skip("SHOKA_RECALL_CORPUS unset — diagnostic harness, not part of the gate")
	}
	ns := recallEnv("SHOKA_RECALL_NS", "rohrpost")
	proj := recallEnv("SHOKA_RECALL_PROJECT", "rohrpost-dev")
	target := recallEnv("SHOKA_RECALL_TARGET", "reports/2026-07-17-initial-vertical-slice-complete.md")
	baseURL := recallEnv("SHOKA_RECALL_BASE_URL", diagBase())
	embedModel := recallEnv("SHOKA_RECALL_EMBED_MODEL", diagEmbed())
	queries := strings.Split(os.Getenv("SHOKA_RECALL_QUERIES"), "|")
	if len(queries) == 0 || queries[0] == "" {
		t.Skip("SHOKA_RECALL_QUERIES unset")
	}
	diagKey(t)

	s, err := NewFSGitStorage(base)
	require.NoError(t, err)
	defer s.Close()
	embedder, err := llm.NewEmbedder(llm.LLMConfig{Provider: "openai", BaseURL: baseURL, Model: embedModel})
	require.NoError(t, err)
	s.SetVectorConfig(&VectorIndexConfig{Embedder: embedder, Model: embedModel, Provider: "openai", BaseURL: baseURL})

	ctx := context.Background()
	for _, q := range queries {
		q = strings.TrimSpace(q)
		if q == "" {
			continue
		}
		res, herr := s.SearchFilesHybrid(ctx, ns, proj, q, "content", 10, "", "")
		require.NoError(t, herr)
		t.Logf("")
		t.Logf("=== HYBRID %q (degraded=%v) -> %d matches", q, res.Degraded, len(res.Matches))
		rank := -1
		for i, m := range res.Matches {
			sim := "nil"
			if m.Similarity != nil {
				sim = fmt.Sprintf("%.4f", *m.Similarity)
			}
			if m.Path == target {
				rank = i + 1
			}
			if i < 12 {
				mark := "  "
				if m.Path == target {
					mark = "->"
				}
				t.Logf("  %s [%02d] %-9s sim=%-7s %s", mark, i+1, m.Match, sim, m.Path)
			}
		}
		t.Logf("  target rank in hybrid: %v", rank)
	}
}

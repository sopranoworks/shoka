package librariansrc_test

// What does the reranker do to the corrective, and on what text? (2026-08-08)
//
// The storage-side stages are in internal/storage/rank_stages_diag_test.go. This picks up
// where they stop: the librarian's view of the ranked list, the passage each candidate is
// judged on, the cross-encoder's score for it, the order that produces, and the recency
// slot's decision. No chat model — the cross-encoder is part of the retrieval path, not a
// synthesis step.
//
// The passage construction is MIRRORED from pkg/librarian/rerank.go (a read of
// rerankPassageLines at the hit's offset, whitespace folded, cut to rerankPassageChars),
// because those constants are unexported and this directive forbids changing production
// code. The mirrored values are printed so a drift is visible rather than silent.
//
// INERT unless SHOKA_LAND is set. It reads a COPY of a data directory.
//
//	SHOKA_LAND=1 SHOKA_DIAG_DATA=/copy/data SHOKA_DIAG_NS=gitcote SHOKA_DIAG_PROJ=development \
//	  SHOKA_LAND_RERANK_URL=http://localhost:11444/v1/rerank \
//	  go test ./internal/librariansrc/ -run TestRerankLandingDiag -v -count=1 -timeout 25m

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/librariansrc"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
)

// Mirrored from pkg/librarian: the candidate pool the reranker judges, how many it puts
// first, the read window each passage is built from, and its character cap. Printed in the
// output so a change on the other side shows up as a discrepancy rather than a wrong
// conclusion.
const (
	landCandidates   = 30
	landPicks        = 5
	landPassageLines = 30
	landPassageChars = 700
	landAutoReadN    = 3
	landResultWidth  = 10
)

// landPassage is pkg/librarian's (*reranker).passage, mirrored.
func landPassage(ctx context.Context, c *librariansrc.Corpus, h librarian.Hit) string {
	return landPassageAt(ctx, c, h, h.Offset)
}

// landPassageAt is landPassage at an arbitrary line — the second window.
func landPassageAt(ctx context.Context, c *librariansrc.Corpus, h librarian.Hit, offset int) string {
	text := h.Snippet
	if data, err := c.Read(ctx, h.Path, offset, landPassageLines); err == nil && len(data) > 0 {
		text = string(data)
	}
	text = strings.Join(strings.Fields(text), " ")
	if trimmed, dropped := librarian.TruncateToChars(text, landPassageChars); dropped > 0 {
		return trimmed + "…"
	}
	return text
}

func TestRerankLandingDiag(t *testing.T) {
	if os.Getenv("SHOKA_LAND") == "" {
		t.Skip("SHOKA_LAND unset — retrieval diagnostic, not part of the gate")
	}
	dataDir := os.Getenv("SHOKA_DIAG_DATA")
	require.NotEmpty(t, dataDir, "SHOKA_DIAG_DATA must point at a COPY of a data directory")
	ns := slotEnv("SHOKA_DIAG_NS", "gitcote")
	proj := slotEnv("SHOKA_DIAG_PROJ", "development")
	baseURL := slotEnv("SHOKA_DIAG_BASE", "http://localhost:11434/v1")
	embedModel := slotEnv("SHOKA_DIAG_EMBED", "nomic-embed-text")
	rerankURL := os.Getenv("SHOKA_LAND_RERANK_URL")
	require.NotEmpty(t, rerankURL, "SHOKA_LAND_RERANK_URL must address the cross-encoder")
	rerankModel := slotEnv("SHOKA_LAND_RERANK_MODEL", "")
	// The reranker judges (QUESTION, passage) pairs — the user's question, not the
	// search query. That is the whole point of the contrast below: two queries, one
	// question, and the same document judged on different text.
	question := slotEnv("SHOKA_LAND_QUESTION", "Are GitCote's repositories bare?")
	queries := strings.Split(slotEnv("SHOKA_LAND_QUERIES", "CreateRepo bare|GitCote bare"), "|")
	target := slotEnv("SHOKA_LAND_TARGET", "reports/2026-07-22-convert-to-bare-repos-complete.md")
	t.Setenv("OPENAI_API_KEY", "ollama")

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()

	s, err := storage.NewFSGitStorage(dataDir)
	require.NoError(t, err)
	defer s.Close()
	emb, eerr := llm.NewEmbedder(llm.LLMConfig{Provider: "openai", BaseURL: baseURL, Model: embedModel})
	require.NoError(t, eerr)
	s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: emb, Model: embedModel,
		Provider: "openai", BaseURL: baseURL})

	ce := librarian.NewHTTPCrossEncoder(rerankURL, rerankModel)
	require.NotNil(t, ce, "the cross-encoder client must be configured")
	probe, perr := ce.Rerank(ctx, "probe", []string{"alpha", "beta"})
	require.NoError(t, perr, "the cross-encoder at %s did not answer — nothing is substituted for it", rerankURL)
	require.Len(t, probe, 2)
	t.Logf("cross-encoder answers: probe %v", probe)
	t.Logf("question: %q   target: %s", question, target)
	t.Logf("mirrored constants: candidates=%d picks=%d passage_lines=%d passage_chars=%d auto_read=%d",
		landCandidates, landPicks, landPassageLines, landPassageChars, landAutoReadN)

	for _, q := range queries {
		t.Logf("\n=============================== query %q ===============================", q)
		corpus := librariansrc.NewCorpus(s, ns, proj).WithVectorSearch(s)
		hits, herr := corpus.Search(ctx, q, landCandidates)
		require.NoError(t, herr)

		rankIn := func(hs []librarian.Hit) string {
			for i, h := range hs {
				if h.Path == target {
					return fmt.Sprintf("%d", i+1)
				}
			}
			return "ABSENT"
		}
		t.Logf("  [4] AFTER the corpus adapter (fusion + recency-preserving truncate) — %d hits; target rank %s",
			len(hits), rankIn(hits))

		// --- the passages, exactly as the reranker builds them ---
		pool := hits
		if len(pool) > landCandidates {
			pool = pool[:landCandidates]
		}
		// Two windows where the corpus determined two positions, reduced by max —
		// mirroring the shipped reranker (2026-08-08).
		passages := make([]string, 0, len(pool)*2)
		owner := make([]int, 0, len(pool)*2)
		for i, h := range pool {
			primary := landPassage(ctx, corpus, h)
			passages = append(passages, primary)
			owner = append(owner, i)
			// The extra window, mirroring (*reranker).extraWindowLines: the document's
			// best chunk, when the corpus determined a different place from the hit's.
			if h.ChunkOffset == nil || *h.ChunkOffset == h.Offset {
				continue
			}
			extra := landPassageAt(ctx, corpus, h, *h.ChunkOffset)
			if extra == "" || extra == primary {
				continue
			}
			passages = append(passages, extra)
			owner = append(owner, i)
		}
		raw, serr := ce.Rerank(ctx, question, passages)
		require.NoError(t, serr)
		require.Len(t, raw, len(passages))
		t.Logf("      windows scored: %d for %d candidates", len(passages), len(pool))
		scores := make([]float64, len(pool))
		seenScore := make([]bool, len(pool))
		for i, s := range raw {
			o := owner[i]
			if !seenScore[o] || s > scores[o] {
				scores[o], seenScore[o] = s, true
			}
		}

		idx := make([]int, len(pool))
		for i := range idx {
			idx[i] = i
		}
		sort.SliceStable(idx, func(a, b int) bool { return scores[idx[a]] > scores[idx[b]] })

		t.Logf("\n  [5] AFTER the cross-encoder — scored on the QUESTION, best first")
		var reranked []string
		for pos, i := range idx {
			reranked = append(reranked, pool[i].Path)
			mark := "  "
			if pool[i].Path == target {
				mark = "->"
			}
			pick := " "
			if pos < landPicks {
				pick = "*"
			}
			if pos < 12 || pool[i].Path == target {
				t.Logf("      %s%s %2d  score=%-10.4f (was %2d, offset %-4d)  %s",
					mark, pick, pos+1, scores[i], i+1, pool[i].Offset, pool[i].Path)
			}
		}
		t.Logf("      target rerank rank: %s   (* = among the %d picks moved to the front)",
			rankIn(hitsOf(reranked)), landPicks)

		// --- the order the search tool then trims and reads from ---
		picked := make([]string, 0, landPicks)
		for _, i := range idx[:landPickCount(len(idx))] {
			picked = append(picked, pool[i].Path)
		}
		ordered := applyPicksLocal(hits, picked)
		ordered = librarian.TruncatePreservingRecency(ordered, landResultWidth)
		t.Logf("\n  [6] AFTER picks + recency-preserving truncate to %d — target rank %s",
			landResultWidth, rankIn(ordered))

		// --- the recency slot ---
		readN := landAutoReadN
		if readN > len(ordered) {
			readN = len(ordered)
		}
		top, measured := librarian.SlotSimilarityTop(ordered)
		best := -1
		for i := readN; i < len(ordered); i++ {
			if !librarian.SlotEligible(ordered[i], top, measured) {
				continue
			}
			if best < 0 || librarian.HitLater(ordered[i], ordered[best]) {
				best = i
			}
		}
		bar := 0
		for i := 1; i < readN; i++ {
			if librarian.HitLater(ordered[i], ordered[bar]) {
				bar = i
			}
		}
		switch {
		case best < 0:
			t.Logf("  [7] RECENCY SLOT: declines — no eligible dated candidate outside the top %d", readN)
		case !librarian.HitLater(ordered[best], ordered[bar]):
			t.Logf("  [7] RECENCY SLOT: declines — best candidate %s (rank %d) is not later than "+
				"the newest already inside the top %d (%s)",
				ordered[best].Path, best+1, readN, ordered[bar].Path)
		default:
			t.Logf("  [7] RECENCY SLOT: promotes %s (rank %d), evicting seat %d",
				ordered[best].Path, best+1, librarian.SlotEvictee(ordered, readN)+1)
		}
		// Eligibility of the target specifically, whatever the slot decides.
		for i, h := range ordered {
			if h.Path != target {
				continue
			}
			t.Logf("      target at rank %d: dated %q eligible=%v",
				i+1, librarian.DateLabel(h), librarian.SlotEligible(h, top, measured))
		}

		t.Logf("\n  [8] AUTO-READ SET (top %d):", readN)
		for i := 0; i < readN; i++ {
			mark := "  "
			if ordered[i].Path == target {
				mark = "->"
			}
			t.Logf("      %s %d  %s", mark, i+1, ordered[i].Path)
		}

		// --- and the text the target was actually judged on ---
		for i, h := range pool {
			if h.Path != target {
				continue
			}
			t.Logf("\n  THE PASSAGE THE TARGET WAS JUDGED ON (offset %d, %d lines, score %.4f):\n      %s",
				h.Offset, landPassageLines, scores[i], passages[i])
		}
	}
}

// landPickCount is how many of the reranked candidates are moved to the front.
func landPickCount(n int) int {
	if n < landPicks {
		return n
	}
	return landPicks
}

func hitsOf(paths []string) []librarian.Hit {
	out := make([]librarian.Hit, 0, len(paths))
	for _, p := range paths {
		out = append(out, librarian.Hit{Path: p})
	}
	return out
}

// applyPicksLocal mirrors pkg/librarian's applyPicks: the picks first, then everything
// else in its existing order.
func applyPicksLocal(hits []librarian.Hit, picked []string) []librarian.Hit {
	byPath := make(map[string]librarian.Hit, len(hits))
	for _, h := range hits {
		byPath[h.Path] = h
	}
	out := make([]librarian.Hit, 0, len(hits))
	taken := make(map[string]bool, len(picked))
	for _, p := range picked {
		if h, ok := byPath[p]; ok && !taken[p] {
			taken[p] = true
			out = append(out, h)
		}
	}
	for _, h := range hits {
		if !taken[h.Path] {
			out = append(out, h)
		}
	}
	return out
}

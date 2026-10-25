package storage

// WHERE THE WAITS IN THIS FILE COME FROM.
//
// DERIVED from the campaign, not from a request. This is an OPT-IN DIAGNOSTIC: no scope runs
// it, it is started by hand with its own build tag or -run pattern, and what it drives is a
// live model over many trials rather than one call. So its budget is the product of two
// things the file itself states — how many trials it runs, and what one trial is bounded by,
// which is `librarian.request_timeout` (pkg/librarian/livecfg's DefaultRequestTimeout, 90 s
// by default, derived from the caller's patience). A budget of hours here is that product and
// not a ceiling anybody chose in the abstract.
//
// It is also the one class of wait in this tree that nothing else can bound: manifest's
// *Stopping* forbids cutting a live run short to find out how long it needed, and an operator
// who started a nine-hour sweep by hand is the only party entitled to end it.

// Where does a document land at each retrieval stage? (2026-08-08)
//
// Three consecutive directives named the same residue — on `CreateRepo bare` the
// corrective is not in the auto-read set — and each fixed a different mechanism that
// turned out not to own it. This reports the ranked list at every stage inside storage,
// deterministically and with no model in the loop, so "it falls out at fusion" and "it
// falls out at the reranker" can be told apart with numbers.
//
// It reimplements nothing: the lexical and semantic halves are the shipped functions, and
// the fused order is read from SearchFilesHybrid itself at the two widths set
// below.
//
// INERT unless SHOKA_STAGES is set. It reads a COPY of a data directory.
//
//	SHOKA_STAGES=1 SHOKA_DIAG_DATA=/copy/data SHOKA_STAGES_NS=gitcote \
//	  SHOKA_STAGES_PROJ=development SHOKA_STAGES_QUERIES="CreateRepo bare|GitCote bare" \
//	  SHOKA_STAGES_TARGET=reports/2026-07-22-convert-to-bare-repos-complete.md \
//	  go test ./internal/storage/ -run TestRankStagesDiag -v -count=1 -timeout 20m

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// stagesFetchWidth is the wide candidate pool this diagnostic asks retrieval for, and
// stagesResultWidth is what it trims back to. They once mirrored pkg/librarian's
// rerankCandidates and the search tool's default limit; rerankCandidates is gone (the
// judge is now shown exactly the answer's own limit, pkg/search/rerank.go), so these are
// this diagnostic's own numbers. Both are reported in the output.
const (
	stagesFetchWidth  = 30
	stagesResultWidth = 10
)

func TestRankStagesDiag(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRankStagesDiag")()
	if os.Getenv("SHOKA_STAGES") == "" {
		t.Skip("SHOKA_STAGES unset — retrieval diagnostic, not part of the gate")
	}
	dataDir := os.Getenv("SHOKA_DIAG_DATA")
	require.NotEmpty(t, dataDir, "SHOKA_DIAG_DATA must point at a COPY of a data directory")
	ns := chunkEnv("SHOKA_STAGES_NS", "gitcote")
	proj := chunkEnv("SHOKA_STAGES_PROJ", "development")
	baseURL := chunkEnv("SHOKA_STAGES_BASE", diagBase())
	embedModel := chunkEnv("SHOKA_STAGES_EMBED", diagEmbed())
	queries := strings.Split(chunkEnv("SHOKA_STAGES_QUERIES", "CreateRepo bare|GitCote bare"), "|")
	target := chunkEnv("SHOKA_STAGES_TARGET", "reports/2026-07-22-convert-to-bare-repos-complete.md")
	diagKey(t)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()

	s, err := NewFSGitStorage(dataDir)
	require.NoError(t, err)
	defer s.Close()
	emb, eerr := llm.NewEmbedder(llm.LLMConfig{Provider: "openai", BaseURL: baseURL, Model: embedModel})
	require.NoError(t, eerr)
	s.SetVectorConfig(&VectorIndexConfig{Embedder: emb, Model: embedModel,
		Provider: "openai", BaseURL: baseURL})
	st := s.vectorForRead(ns, proj)
	require.NotNil(t, st, "the copy must carry a vector index, or this measures nothing")

	t.Logf("target: %s   (fetch width %d, result width %d)", target, stagesFetchWidth, stagesResultWidth)

	rankOf := func(paths []string) string {
		for i, p := range paths {
			if p == target {
				return fmt.Sprintf("%d", i+1)
			}
		}
		return "ABSENT"
	}

	for _, q := range queries {
		t.Logf("\n================================ query %q ================================", q)
		qv, qerr := emb.Embed(ctx, q)
		require.NoError(t, qerr)

		// --- stage 1: the term derivation, exactly as the door raises it ---
		question, _ := askProject(t, s, ns, proj, q, stagesFetchWidth)
		lexHalf, lerr := question.ToClex()
		require.NoError(t, lerr)
		termCov := lexHalf.MakeResult().Terms
		var lexPaths []string
		t.Logf("\n  [1] LEXICAL half (BM25) — %d hits, terms present=%v absent=%v known=%v",
			lexHalf.Len(), termCov.Present, termCov.Absent, termCov.Known)
		for i, path := range lexHalf.Keys() {
			lexPaths = append(lexPaths, path)
			mark := "  "
			if path == target {
				mark = "->"
			}
			if i < 12 || path == target {
				t.Logf("      %s %2d  bm25=%-7.2f %s", mark, i+1, evaluationOf(lexHalf, path), path)
			}
		}
		t.Logf("      target lexical rank: %s", rankOf(lexPaths))

		// --- stage 2: the semantic half, exactly as SearchFilesHybrid calls it ---
		qe, qerr := queryEmbedding(q, qv)
		if qerr != nil {
			t.Fatalf("query embedding: %v", qerr)
		}
		sem, serr := s.vectorSearchChunks(st, qe)
		require.NoError(t, serr)
		var semPaths []string
		t.Logf("\n  [2] SEMANTIC half (best chunk per file) — %d hits", len(sem))
		for i, r := range sem {
			semPaths = append(semPaths, r.Path)
			mark := "  "
			if r.Path == target {
				mark = "->"
			}
			if i < 12 || r.Path == target {
				t.Logf("      %s %2d  sim=%-7.4f lines %d-%d  %s", mark, i+1, r.Similarity, r.StartLine, r.EndLine, r.Path)
			}
		}
		t.Logf("      target semantic rank: %s", rankOf(semPaths))

		// --- stage 3/4: RRF fusion, at both widths the librarian uses ---
		for _, width := range []int{stagesFetchWidth, stagesResultWidth} {
			res, herr := s.SearchFilesHybrid(ctx, ns, proj, q, "both", width, "", "")
			require.NoError(t, herr)
			var paths []string
			t.Logf("\n  [3] FUSED (RRF) at width %d — %d matches%s", width, len(res.Matches),
				map[bool]string{true: " DEGRADED", false: ""}[res.Degraded])
			for i, m := range res.Matches {
				paths = append(paths, m.Path)
				mark := "  "
				if m.Path == target {
					mark = "->"
				}
				lexs, sims := "-", "-"
				if m.Lexical != nil {
					lexs = fmt.Sprintf("%.2f", *m.Lexical)
				}
				if m.Similarity != nil {
					sims = fmt.Sprintf("%.4f", *m.Similarity)
				}
				if i < 12 || m.Path == target {
					t.Logf("      %s %2d  %-8s bm25=%-7s sim=%-8s off=%-4d %s",
						mark, i+1, m.Match, lexs, sims, m.Offset, m.Path)
				}
			}
			t.Logf("      target fused rank at width %d: %s", width, rankOf(paths))
		}
	}
}

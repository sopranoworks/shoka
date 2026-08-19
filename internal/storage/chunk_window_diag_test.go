package storage

// Which chunk does a hit point at, and where does the statement sit? (2026-08-08)
//
// c59fe0d made a lexical hit excerpt from its nearest chunk. 5ce0601 §5 then measured the
// consequence on a long corrective: the auto-read seeks to that offset and what arrives is
// the document's tail. This reports, deterministically and with no model in the loop, every
// chunk of a document with its cosine to the query, which one wins, and where a named
// passage sits relative to it — so "the chunk is wrong" and "the window around it is wrong"
// can be told apart instead of guessed between.
//
// INERT unless SHOKA_CHUNKWIN is set. It reads a COPY of a data directory.
//
//	SHOKA_CHUNKWIN=1 SHOKA_DIAG_DATA=/copy/data SHOKA_CHUNKWIN_NS=gitcote \
//	  SHOKA_CHUNKWIN_PROJ=development SHOKA_CHUNKWIN_QUERY="GitCote bare" \
//	  go test ./internal/storage/ -run TestChunkWindowDiag -v -count=1 -timeout 20m

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
)

func chunkEnv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func TestChunkWindowDiag(t *testing.T) {
	if os.Getenv("SHOKA_CHUNKWIN") == "" {
		t.Skip("SHOKA_CHUNKWIN unset — retrieval diagnostic, not part of the gate")
	}
	dataDir := os.Getenv("SHOKA_DIAG_DATA")
	require.NotEmpty(t, dataDir, "SHOKA_DIAG_DATA must point at a COPY of a data directory")
	ns := chunkEnv("SHOKA_CHUNKWIN_NS", "gitcote")
	proj := chunkEnv("SHOKA_CHUNKWIN_PROJ", "development")
	baseURL := chunkEnv("SHOKA_CHUNKWIN_BASE", "http://localhost:11434/v1")
	embedModel := chunkEnv("SHOKA_CHUNKWIN_EMBED", "nomic-embed-text")
	queries := strings.Split(chunkEnv("SHOKA_CHUNKWIN_QUERY", "GitCote bare|CreateRepo bare"), "|")
	// Passages whose position matters: the statement of the current value, and the
	// superseded one. Given as substrings so nothing about this corpus is compiled in.
	marks := strings.Split(chunkEnv("SHOKA_CHUNKWIN_MARKS",
		"PlainInit(projPath,true)|PlainInit(projPath, true)|PlainInit(projPath, false)"), "|")
	// Paths to detail whatever their rank — the document under investigation is often
	// outside the auto-read set, which is the whole point.
	detail := map[string]bool{}
	for _, p := range strings.Split(os.Getenv("SHOKA_CHUNKWIN_PATHS"), "|") {
		if p != "" {
			detail[p] = true
		}
	}
	t.Setenv("OPENAI_API_KEY", "ollama")

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()

	s, err := NewFSGitStorage(dataDir)
	require.NoError(t, err)
	defer s.Close()
	emb, eerr := llm.NewEmbedder(llm.LLMConfig{Provider: "openai", BaseURL: baseURL, Model: embedModel})
	require.NoError(t, eerr)
	s.SetVectorConfig(&VectorIndexConfig{Embedder: emb, Model: embedModel,
		Provider: "openai", BaseURL: baseURL})

	st, verr := s.vectorFor(ns, proj)
	require.NoError(t, verr)
	require.NotNil(t, st, "the copy must carry a vector index, or this measures nothing")

	for _, q := range queries {
		qv, qerr := emb.Embed(ctx, q)
		require.NoError(t, qerr)
		res, serr := s.SearchFilesHybrid(ctx, ns, proj, q, "both", 10, "", "")
		require.NoError(t, serr)
		t.Logf("\n================ query %q — %d matches ================", q, len(res.Matches))
		for i, m := range res.Matches {
			data, rerr := s.ReadFile(ns, proj, m.Path)
			body := ""
			if rerr == nil {
				body = string(data)
			}
			lines := strings.Split(body, "\n")
			t.Logf("  %2d %-6s offset=%-4d doc=%dc/%dl  %s",
				i+1, m.Match, m.Offset, len(body), len(lines), m.Path)
			if i >= autoReadLike && !detail[m.Path] {
				continue // the auto-read set is what the model is handed
			}
			chunks, cerr := st.FileChunks(m.Path)
			if cerr != nil || len(chunks) == 0 {
				t.Logf("       (no stored chunks)")
				continue
			}
			bestIdx, bestSim := -1, 0.0
			for ci, c := range chunks {
				sim := diagCosine(qv.Values(), c.Vector().Values())
				if bestIdx < 0 || sim > bestSim {
					bestIdx, bestSim = ci, sim
				}
			}
			for ci, c := range chunks {
				sim := diagCosine(qv.Values(), c.Vector().Values())
				mark := "  "
				if ci == bestIdx {
					mark = "->"
				}
				t.Logf("       %s chunk %2d lines %4d-%-4d sim=%.4f", mark, ci, c.Span().StartLine, c.Span().EndLine, sim)
			}
			for _, mk := range marks {
				if mk == "" {
					continue
				}
				if idx := strings.Index(body, mk); idx >= 0 {
					t.Logf("       MARK %q at char %d (line %d)", mk, idx, strings.Count(body[:idx], "\n")+1)
				}
			}
		}
	}
}

// autoReadLike is the number of results the librarian auto-reads. It is duplicated here
// rather than imported because pkg/librarian does not depend on internal/storage and must
// not start; the diagnostic only uses it to decide how much detail to print.
const autoReadLike = 3

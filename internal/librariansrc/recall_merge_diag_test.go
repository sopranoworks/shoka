package librariansrc_test

// Diagnostic harness for the 2026-08-04 recall investigation, librarian side:
// what does Corpus.Search actually hand the model, in what order, and which
// three entries does the search tool auto-read?
//
// INERT unless SHOKA_RECALL_CORPUS is set. Run:
//
//	SHOKA_RECALL_CORPUS=<copy>/data OPENAI_API_KEY=ollama \
//	  go test ./internal/librariansrc/ -run TestRecallMergeDiag -v -count=1 -timeout 1800s

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/librariansrc"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

func renv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func TestRecallMergeDiag(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRecallMergeDiag")()
	base := os.Getenv("SHOKA_RECALL_CORPUS")
	if base == "" {
		t.Skip("SHOKA_RECALL_CORPUS unset — diagnostic harness, not part of the gate")
	}
	ns := renv("SHOKA_RECALL_NS", "rohrpost")
	proj := renv("SHOKA_RECALL_PROJECT", "rohrpost-dev")
	target := renv("SHOKA_RECALL_TARGET", "reports/2026-07-17-initial-vertical-slice-complete.md")
	baseURL := renv("SHOKA_RECALL_BASE_URL", diagBase())
	embedModel := renv("SHOKA_RECALL_EMBED_MODEL", diagEmbed())
	queries := strings.Split(os.Getenv("SHOKA_RECALL_QUERIES"), "|")
	if len(queries) == 0 || queries[0] == "" {
		t.Skip("SHOKA_RECALL_QUERIES unset")
	}
	diagKey(t)

	s, err := storage.NewFSGitStorage(base)
	require.NoError(t, err)
	defer s.Close()
	embedder, err := llm.NewEmbedder(llm.LLMConfig{Provider: "openai", BaseURL: baseURL, Model: embedModel})
	require.NoError(t, err)
	s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: embedder, Model: embedModel, Provider: "openai", BaseURL: baseURL})

	corpus := librariansrc.NewCorpus(s, ns, proj).WithVectorSearch(s)

	ctx := context.Background()
	for _, q := range queries {
		q = strings.TrimSpace(q)
		if q == "" {
			continue
		}
		hits, herr := corpus.Search(ctx, q, 10)
		require.NoError(t, herr)
		t.Logf("")
		t.Logf("=== MERGED %q -> %d hits (limit 10) ===", q, len(hits))
		rank := -1
		for i, h := range hits {
			if h.Path == target {
				rank = i + 1
			}
			mark := "   "
			if i < 3 {
				mark = "RD " // auto-read slot
			}
			if h.Path == target {
				mark += "->"
			}
			snip := strings.Join(strings.Fields(h.Snippet), " ")
			if len(snip) > 60 {
				snip = snip[:60] + "…"
			}
			t.Logf("  %s[%02d] offset=%-5d %-62s %s", mark, i+1, h.Offset, h.Path, snip)
		}
		t.Logf("  target in merged list: rank=%v  (auto-read covers ranks 1-3)", rank)
	}
}

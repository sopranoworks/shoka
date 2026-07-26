package storage

import (
	"context"
	"fmt"
	"os"
	"testing"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/stretchr/testify/require"
)

// TestSearchFilesHybrid_LiveNomic is the §1.4/§2.2 real-embedding demonstration:
// against a corpus reproducing the gitcote "bare repositories" fact, a
// natural-language paraphrase that returns ZERO exact substring matches must
// return the relevant file WITH a similarity score under mode:"hybrid".
//
// It uses the real ollama embedding model (nomic-embed-text), so it is gated
// behind SHOKA_HYBRID_LIVE=1 to keep the hermetic -race gate free of an LLM-backend
// dependency. Run explicitly:
//
//	SHOKA_HYBRID_LIVE=1 OPENAI_API_KEY=ollama \
//	  go test ./internal/storage/ -run TestSearchFilesHybrid_LiveNomic -v -count=1
func TestSearchFilesHybrid_LiveNomic(t *testing.T) {
	if os.Getenv("SHOKA_HYBRID_LIVE") != "1" {
		t.Skip("set SHOKA_HYBRID_LIVE=1 (and OPENAI_API_KEY=ollama) to run the live embedding demo")
	}
	if os.Getenv("OPENAI_API_KEY") == "" {
		t.Setenv("OPENAI_API_KEY", "ollama")
	}

	embedder, err := llm.NewEmbedder(llm.LLMConfig{
		Provider: "openai",
		BaseURL:  "http://localhost:11434/v1",
		Model:    "nomic-embed-text:latest",
	})
	require.NoError(t, err)

	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("gitcote", "development"))

	docs := map[string]string{
		"design/bare-layout.md": "GitCote stores its hosted repositories as bare git " +
			"repositories on disk, created with PlainInit(path, true) and no working tree.",
		"design/auth.md":     "Authentication uses OAuth device flow and per-project tokens.",
		"design/pr-model.md": "Pull requests are approve/reject gates; review commentary lives in Shoka.",
		"journal.md":         "Daily notes about the project's progress and decisions.",
	}
	for path, content := range docs {
		_, werr := s.Write(context.Background(), "sess", "gitcote", "development", path, content, nil)
		require.NoError(t, werr)
	}

	s.SetVectorConfig(&VectorIndexConfig{Embedder: embedder, Model: "nomic-embed-text:latest"})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.StartVectorWorker(ctx, 0)
	waitForVectorEmbedded(t, s, len(docs))

	for _, q := range []string{
		"how are repositories stored on disk",
		"on-disk repository storage layout without a working tree",
	} {
		exact, err := s.SearchFiles("gitcote", "development", q, "content")
		require.NoError(t, err)
		t.Logf("EXACT  %-56q -> %d matches", q, len(exact))

		res, err := s.SearchFilesHybrid(context.Background(), "gitcote", "development", q, "content", 5)
		require.NoError(t, err)
		require.False(t, res.Degraded, "backend is up; must not degrade")
		var lines string
		for _, m := range res.Matches {
			sim := "nil"
			if m.Similarity != nil {
				sim = fmt.Sprintf("%.3f", *m.Similarity)
			}
			lines += fmt.Sprintf("\n    %-24s match=%-8s similarity=%s", m.Path, m.Match, sim)
		}
		t.Logf("HYBRID %-56q -> %d matches%s", q, len(res.Matches), lines)

		require.NotEmpty(t, res.Matches, "hybrid must surface the semantically relevant file")
		found := false
		for _, m := range res.Matches {
			if m.Path == "design/bare-layout.md" && m.Similarity != nil {
				found = true
			}
		}
		require.True(t, found, "the bare-repositories doc must be returned with a similarity score")
	}
}

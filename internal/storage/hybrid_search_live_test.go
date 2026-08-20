package storage

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/librarian/livecfg"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/stretchr/testify/require"
)

// TestSearchFilesHybrid_LiveNomic is the real-embedding check of heading-level chunk
// indexes: with one built over a REAL repository-documentation corpus (copied read-only
// into a temp project), mode:"hybrid" on "how are repositories stored on disk" must
// surface the document about converting to bare repositories — a document whose
// whole-file score buries it, but whose best heading section scores well.
//
// Gated behind SHOKA_HYBRID_LIVE=1, so the hermetic -race gate stays LLM-free. The
// embedder is the one the DEPLOYMENT configures under librarian.classifier, read
// from the server's own config file, so nothing is written down here that could
// stop matching. Run explicitly:
//
//	SHOKA_HYBRID_LIVE=1 SHOKA_HYBRID_LIVE_CORPUS=<corpus dir> SHOKA_CONFIG=<the server's config> OPENAI_API_KEY=… \
//	  go test ./internal/storage/ -run TestSearchFilesHybrid_LiveNomic -v -count=1 -timeout 900s
func TestSearchFilesHybrid_LiveNomic(t *testing.T) {
	if os.Getenv("SHOKA_HYBRID_LIVE") != "1" {
		t.Skip("set SHOKA_HYBRID_LIVE=1 to run the live embedding demo")
	}
	backend, cerr := livecfg.Resolve()
	if cerr != nil {
		t.Skipf("no configured librarian backend: %v", cerr)
	}
	emb := backend.Classifier
	if emb.Model == "" || emb.BaseURL == "" {
		t.Skipf("%s configures no classifier embedding model/endpoint", backend.Source)
	}
	if present, names := (livecfg.Backend{Provider: emb.Provider}).KeyPresent(); !present {
		t.Skipf("no credential in the environment for provider %q (the SDK reads %s)", emb.Provider, strings.Join(names, " or "))
	}
	{
		rctx, rcancel := context.WithTimeout(context.Background(), 10*time.Second)
		loaded, known, perr := livecfg.Resident(rctx, emb.BaseURL, emb.Model)
		rcancel()
		if perr != nil {
			t.Skipf("configured embedder endpoint %s not reachable: %v", livecfg.Origin(emb.BaseURL), perr)
		}
		if known && !loaded {
			t.Skipf("configured embedder %q is not resident at %s; this test does not load a model", emb.Model, livecfg.Origin(emb.BaseURL))
		}
	}

	srcDir := os.Getenv("SHOKA_HYBRID_LIVE_CORPUS")
	if srcDir == "" {
		t.Skip("set SHOKA_HYBRID_LIVE_CORPUS to the corpus directory to run the live embedding demo")
	}
	const target = "reports/2026-07-22-sample-00081.md"

	embedder, err := llm.NewEmbedder(llm.LLMConfig{
		Provider: emb.Provider, BaseURL: emb.BaseURL, Model: emb.Model,
	})
	require.NoError(t, err)

	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("harbor", "development"))

	// Copy the real target + a set of real distractors (read-only) into the temp
	// project so the rank is meaningful.
	copyIn := func(rel string) bool {
		data, rerr := os.ReadFile(filepath.Join(srcDir, rel))
		if rerr != nil {
			return false
		}
		_, werr := s.Write(context.Background(), "sess", "harbor", "development", rel, string(data), nil)
		require.NoError(t, werr)
		return true
	}
	require.True(t, copyIn(target), "target doc must be readable")
	// Distractors: the other top-level document directories of the corpus (docs
	// adjacent to the topic).
	n := 0
	for _, sub := range []string{"reports", "directives", "design"} {
		entries, _ := os.ReadDir(filepath.Join(srcDir, sub))
		for _, e := range entries {
			if e.IsDir() || n >= 40 {
				continue
			}
			if copyIn(sub + "/" + e.Name()) {
				n++
			}
		}
	}
	t.Logf("indexed %d docs (target + %d distractors)", n+1, n)

	s.SetVectorConfig(&VectorIndexConfig{
		Embedder: embedder, Model: emb.Model,
		Provider: emb.Provider, BaseURL: emb.BaseURL,
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.StartVectorWorker(ctx, 0)
	require.Eventually(t, func() bool { return s.vectorProjectReady("harbor", "development") },
		600*time.Second, 100*time.Millisecond, "chunk index build must complete")

	q := "how are repositories stored on disk"
	exact, err := exactSearch(s, "harbor", "development", textQuery(t, q), "content")
	require.NoError(t, err)
	res, err := s.SearchFilesHybrid(context.Background(), "harbor", "development", q, "content", 10, "", "")
	require.NoError(t, err)
	require.False(t, res.Degraded)

	sort.SliceStable(res.Matches, func(i, j int) bool {
		si, sj := 0.0, 0.0
		if res.Matches[i].Similarity != nil {
			si = *res.Matches[i].Similarity
		}
		if res.Matches[j].Similarity != nil {
			sj = *res.Matches[j].Similarity
		}
		return si > sj
	})
	t.Logf("EXACT  %q -> %d matches", q, len(exact))
	t.Logf("HYBRID %q -> %d matches:", q, len(res.Matches))
	var targetSim float64
	var targetRank int
	for i, m := range res.Matches {
		sim := 0.0
		if m.Similarity != nil {
			sim = *m.Similarity
		}
		t.Logf("   #%d %-24s match=%-8s similarity=%.4f", i+1, m.Path, m.Match, sim)
		if m.Path == target {
			targetSim = sim
			targetRank = i + 1
		}
	}
	require.NotZero(t, targetRank, "target must be surfaced by hybrid chunk search")
	t.Logf("TARGET %q surfaced at hybrid rank %d with best-chunk similarity %.4f "+
		"(whole-file was 0.5063 / rank 17)", target, targetRank, targetSim)
	require.Greater(t, targetSim, 0.55, "best-chunk score must clear the old 0.516-0.537 whole-file band")
}

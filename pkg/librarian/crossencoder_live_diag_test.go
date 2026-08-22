package librarian

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Does the cross-encoder the PRODUCTION path installs actually reorder? (2026-08-22)
//
// cmd/shoka/main.go:1128 installs it on the librarian —
// `lib.SetCrossEncoder(librarian.NewHTTPCrossEncoder(cfg.Librarian.RerankURL, ...))` —
// and it is reached at ONE call site, tools.go:596, `approved = rr.order(...)`, whenever
// `rr != nil`, which is `crossEncoder != nil || rerankOn` (librarian.go:573, :946).
// `rr.order` is what this drives, with the real endpoint, so what is observed is the
// production function called with the production judge. No generation: the reranker's
// cross-encoder arm never touches the chat client.
//
// The fixture is six one-line documents whose RETRIEVAL order is deliberately wrong for
// the query: the document that answers it is last. If the stage works, it does not stay
// last.
//
// INERT unless SHOKA_CE_LIVE is set. It adds no fixture beyond the six lines below.
//
//	SHOKA_CE_LIVE=1 SHOKA_CE_URL=http://localhost:11444/v1/rerank \
//	  go test ./librarian/ -run TestCrossEncoderLiveDiag -v -count=1
func TestCrossEncoderLiveDiag(t *testing.T) {
	if os.Getenv("SHOKA_CE_LIVE") == "" {
		t.Skip("SHOKA_CE_LIVE unset — live reranker diagnostic, not part of the gate")
	}
	url := os.Getenv("SHOKA_CE_URL")
	require.NotEmpty(t, url, "SHOKA_CE_URL must name the configured rerank endpoint")

	const question = "Are GitCote repositories stored bare, and where is that decided?"
	docs := []struct{ path, text string }{
		{"notes/lunch.md", "The team agreed to move the Thursday lunch to the second floor."},
		{"notes/colours.md", "The dashboard palette was changed from blue to a warmer grey."},
		{"notes/travel.md", "Expense claims for the conference are due at the end of the month."},
		{"notes/naming.md", "Repository names are lowercase and hyphenated, with no trailing .git."},
		{"notes/backup.md", "Nightly backups copy the data directory to the secondary host."},
		{"design/repo-layout.md", "GitCote creates every repository BARE: PlainInit(path, true) in repo.go is the decision point, and no working tree is ever checked out."},
	}
	hits := make([]Hit, 0, len(docs))
	for _, d := range docs {
		hits = append(hits, Hit{Path: d.path, Snippet: d.text, Offset: 1})
	}
	read := func(_ context.Context, path string, _, _ int) ([]byte, error) {
		for _, d := range docs {
			if d.path == path {
				return []byte(d.text), nil
			}
		}
		return nil, fmt.Errorf("no such document: %s", path)
	}

	ce := NewHTTPCrossEncoder(url, os.Getenv("SHOKA_CE_MODEL"))
	require.NotNil(t, ce, "NewHTTPCrossEncoder returned nil — an empty URL is an absent reranker")

	// The capture. It forwards to the real endpoint and records both ends, so the scores
	// reported below are the ones the output order was computed from.
	rec := &recordingCE{inner: ce}

	for round := 1; round <= 2; round++ {
		// A fresh reranker per round: the production object caches per query, and a
		// cache hit would make the second round a measurement of the cache.
		rr := newCrossEncoderReranker(rec, question, slog.New(slog.DiscardHandler))
		rec.reset()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		out := rr.order(ctx, "bare repositories", hits, read)
		cancel()

		t.Logf("\n--- round %d ---", round)
		t.Logf("  question          : %q", question)
		t.Logf("  order IN          : %v", pathsOfHits(hits))
		t.Logf("  passages sent     : %d, first 40 chars each:", len(rec.passages))
		for i, p := range rec.passages {
			t.Logf("      [%d] %s", i, truncate40(p))
		}
		t.Logf("  scores returned   : %v", rec.scores)
		t.Logf("  order OUT         : %v", pathsOfHits(out))
		t.Logf("  out == in         : %v", strings.Join(pathsOfHits(out), "|") == strings.Join(pathsOfHits(hits), "|"))
		t.Logf("  rerank calls=%d degraded=%d", rr.calls, rr.degraded)
	}
}

// TestSearchTrimDiag is §3's other half at the librarian's end: after tools.go:596
// reranks, tools.go:607 trims with TruncatePreservingRecency. Whether that is a cut or a
// reorder is the question, and the answer is neither exactly — it is a cut with ONE
// substitution, and this shows it. Hermetic; no endpoint.
func TestSearchTrimDiag(t *testing.T) {
	if os.Getenv("SHOKA_CE_LIVE") == "" {
		t.Skip("SHOKA_CE_LIVE unset — trim diagnostic, not part of the gate")
	}
	hits := []Hit{
		{Path: "reports/2026-01-02-first.md", Offset: 1},
		{Path: "reports/2026-02-03-second.md", Offset: 1},
		{Path: "reports/2026-03-04-third.md", Offset: 1},
		{Path: "reports/2026-08-20-newest.md", Offset: 1},
	}
	for _, limit := range []int{3, 4} {
		out := TruncatePreservingRecency(hits, limit)
		t.Logf("  limit=%d  in=%v", limit, pathsOfHits(hits))
		t.Logf("           out=%v", pathsOfHits(out))
		t.Logf("           out is the ranking's prefix: %v",
			strings.Join(pathsOfHits(out), "|") ==
				strings.Join(pathsOfHits(hits[:min(limit, len(hits))]), "|"))
	}
}

type recordingCE struct {
	inner     CrossEncoder
	passages  []string
	scores    []float64
	callCount int
}

func (r *recordingCE) reset() { r.passages, r.scores, r.callCount = nil, nil, 0 }

func (r *recordingCE) Rerank(ctx context.Context, query string, passages []string) ([]float64, error) {
	r.callCount++
	r.passages = append([]string(nil), passages...)
	scores, err := r.inner.Rerank(ctx, query, passages)
	r.scores = scores
	return scores, err
}

func pathsOfHits(hits []Hit) []string {
	out := make([]string, 0, len(hits))
	for _, h := range hits {
		out = append(out, h.Path)
	}
	return out
}

func truncate40(s string) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) <= 60 {
		return s
	}
	return s[:60] + "…"
}

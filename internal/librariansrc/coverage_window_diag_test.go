package librariansrc_test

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

// Does the FETCH WIDTH change lexical coverage for the same query? (2026-08-07)
//
// a10282e recorded the not-found detector reaching uncovered_run=2 unreranked and never
// exceeding 1 reranked, and attributed it to reranking. The coverage is read BEFORE the
// rerank call, so reordering cannot be the cause. What else differs is that enabling a
// reranker widens the corpus search from the caller's limit to 30 — and coverage counts
// how many of the RETURNED documents carry a BM25 score, which a wider return changes.
//
// This asks the corpus directly, with no model in the loop: the same queries, at both
// widths, and the coverage each reports.
//
// The verdict column went on 2026-09-09 with the predicate it named (`UNCOVERED` / `covered`
// per query). What it printed was a rule reading these counts; the counts are what the
// diagnostic was ever able to establish, and they are still printed.
//
//	SHOKA_COVWIN=1 SHOKA_DIAG_DATA=<copy>/data SHOKA_DIAG_NS=shoka SHOKA_DIAG_PROJ=maintenance \
//	  go test ./internal/librariansrc/ -run TestCoverageWindowDiag -v -count=1 -timeout 20m

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/librariansrc"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

func TestCoverageWindowDiag(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCoverageWindowDiag")()
	if os.Getenv("SHOKA_COVWIN") == "" {
		t.Skip("SHOKA_COVWIN unset — retrieval diagnostic, not part of the gate")
	}
	// Built the way the measurement harness builds it — Provider and BaseURL included.
	// Without them the vector config is treated as mismatched, the lexical half reports
	// DEGRADED, and every coverage comes back "unmeasurable": absent input, not a result.
	dataDir := os.Getenv("SHOKA_DIAG_DATA")
	require.NotEmpty(t, dataDir, "SHOKA_DIAG_DATA must point at a COPY of a data directory")
	ns := slotEnv("SHOKA_DIAG_NS", "rohrpost")
	proj := slotEnv("SHOKA_DIAG_PROJ", "rohrpost-dev")
	baseURL := slotEnv("SHOKA_DIAG_BASE", diagBase())
	embedModel := slotEnv("SHOKA_DIAG_EMBED", diagEmbed())
	diagKey(t)

	s, err := storage.NewFSGitStorage(dataDir)
	require.NoError(t, err)
	defer s.Close()
	emb, eerr := llm.NewEmbedder(llm.LLMConfig{Provider: "openai", BaseURL: baseURL, Model: embedModel})
	require.NoError(t, eerr, "embedder %q at %s unavailable", embedModel, baseURL)
	s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: emb, Model: embedModel,
		Provider: "openai", BaseURL: baseURL})
	// The lexical half reports DEGRADED — and therefore unmeasurable coverage — until the
	// project's vector index is marked ready, which the worker does. Measuring against a
	// degraded half would report "no measurement was possible" for every query and prove
	// nothing at all.
	warm, warmCancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer warmCancel()
	s.StartVectorWorker(warm, 30*time.Second)
	var prev int64 = -1
	for stable := 0; stable < 3; {
		time.Sleep(5 * time.Second)
		_, _, embedded, _, _, _ := s.VectorCounters()
		if embedded == prev {
			stable++
		} else {
			stable = 0
		}
		prev = embedded
	}
	vres, verr := s.VectorSearch(warm, ns, proj, "verify the semantic index answers", 5)
	require.NoError(t, verr)
	require.NotEmpty(t, vres, "vector index served nothing")

	corpus := librariansrc.NewCorpus(s, ns, proj).WithVectorSearch(s)

	// The queries the unreranked arm of a10282e actually issued on the not-in-corpus
	// question, plus the reranked arm's extra rephrasings.
	queries := []string{"Shoka", "kubernetes", "helm", "Helm Shoka", "Helm chart shoka",
		"helm shoka", "kubernetes shoka helm"}
	if v := os.Getenv("SHOKA_COVWIN_QUERIES"); v != "" {
		queries = strings.Split(v, "|")
	}
	t.Logf("corpus=%s/%s", ns, proj)
	t.Logf("  %-24s %-34s %-34s", "query", "limit=10", "limit=30")
	for _, q := range queries {
		var got [2]librarian.SearchCoverage
		for i, lim := range []int{10, 30} {
			_, serr := corpus.Search(context.Background(), q, lim)
			require.NoError(t, serr)
			got[i] = corpus.CoverageOfLastSearch()
		}
		render := func(c librarian.SearchCoverage) string {
			if !c.Known {
				return "unmeasurable"
			}
			out := itoa(c.Covered) + "/" + itoa(c.Total)
			if len(c.Absent) > 0 {
				out += " absent=" + strings.Join(c.Absent, ",")
			}
			return strings.TrimSpace(out)
		}
		t.Logf("  %-24q %-34s %-34s", q, render(got[0]), render(got[1]))
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

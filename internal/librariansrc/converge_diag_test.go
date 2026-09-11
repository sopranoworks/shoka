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

// Does a different route reach the same documents? (2026-08-07)
//
// The 33dc070 captures show two trials whose first four requests are byte-identical and
// which then part on the model's own choice of the next query: "rohrpost Order ID format"
// against "rohrpost Order ID". The question this answers, without a model in the loop, is
// what those queries actually RETRIEVE — because if near-paraphrases return the same
// documents, a loop that stops when retrieval stops moving converges regardless of which
// query it started from, and the answer stops depending on the route.
//
// It replays the exact query sequences from trial-01 and trial-02 against a COPY of the
// corpus and prints, per search, the ranked paths and how many were NEW.
//
// INERT unless SHOKA_CONVERGE is set.
//
//	SHOKA_CONVERGE=1 SHOKA_DIAG_DATA=/path/to/copy \
//	  go test ./internal/librariansrc/ -run TestConvergeDiag -v -count=1 -timeout 30m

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
	"github.com/sopranoworks/shoka/pkg/search"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// The two observed routes, verbatim from the captured response bodies.
var (
	routeTrial01 = []string{
		"rohrpost Order ID format",
		"Order-ID",
		"internal/web/id.go",
		"rohrpost Order ID format",
		"Order-ID",
		"investigate-m1-order-id-minting-complete.md",
		"rohrpost Order ID",
		"Order-ID mint",
	}
	routeTrial02 = []string{
		"rohrpost Order ID format",
		"Order-ID",
		"internal/web/id.go",
		"rohrpost Order ID",
		"Order-ID mint",
		"Order-ID minting internal/orderid",
		"Order ID",
		"rohrpost Order ID",
	}
)

func TestConvergeDiag(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestConvergeDiag")()
	if os.Getenv("SHOKA_CONVERGE") == "" {
		t.Skip("SHOKA_CONVERGE unset — retrieval diagnostic, not part of the gate")
	}
	dataDir := os.Getenv("SHOKA_DIAG_DATA")
	require.NotEmpty(t, dataDir, "SHOKA_DIAG_DATA must point at a COPY of a data directory")

	ns := slotEnv("SHOKA_DIAG_NS", "rohrpost")
	proj := slotEnv("SHOKA_DIAG_PROJ", "rohrpost-dev")
	baseURL := slotEnv("SHOKA_DIAG_BASE", diagBase())
	embedModel := slotEnv("SHOKA_DIAG_EMBED", diagEmbed())
	diagKey(t)

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Minute)
	defer cancel()

	s, err := storage.NewFSGitStorage(dataDir)
	require.NoError(t, err)
	defer s.Close()

	emb, err := llm.NewEmbedder(llm.LLMConfig{Provider: "openai", BaseURL: baseURL, Model: embedModel})
	require.NoError(t, err)
	_, err = emb.Embed(ctx, "probe")
	require.NoError(t, err)
	s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: emb, Model: embedModel,
		Provider: "openai", BaseURL: baseURL})

	c := librariansrc.NewCorpus(s, ns, proj).WithVectorSearch(s)

	// autoRead reproduces what the search tool actually puts in front of the model: the
	// top three after the relevance-constrained recency slot has had its say.
	autoRead := func(hits []librarian.Hit) []string {
		n := 3
		if n > len(hits) {
			n = len(hits)
		}
		top, measured := search.SlotSimilarityTop(slotRows(hits))
		best := -1
		for i := n; i < len(hits); i++ {
			if !search.SlotEligible(slotRow(hits[i]), top, measured) {
				continue
			}
			if best < 0 || librarian.HitLater(hits[i], hits[best]) {
				best = i
			}
		}
		topBest := 0
		for i := 1; i < n; i++ {
			if librarian.HitLater(hits[i], hits[topBest]) {
				topBest = i
			}
		}
		out := make([]string, 0, n)
		for i := 0; i < n; i++ {
			p := hits[i].Path
			if best >= 0 && librarian.HitLater(hits[best], hits[topBest]) && i == n-1 {
				p = hits[best].Path
			}
			out = append(out, p)
		}
		return out
	}

	run := func(name string, route []string) (map[string]bool, map[string]bool) {
		t.Logf("\n===== %s =====", name)
		union := map[string]bool{}
		readUnion := map[string]bool{}
		barren := 0
		for i, q := range route {
			hits, serr := c.Search(ctx, q, 10)
			require.NoError(t, serr)
			var paths []string
			novel := 0
			for _, h := range hits {
				paths = append(paths, h.Path)
				if !union[h.Path] {
					union[h.Path] = true
					novel++
				}
			}
			ar := autoRead(hits)
			novelRead := 0
			for _, p := range ar {
				if !readUnion[p] {
					readUnion[p] = true
					novelRead++
				}
			}
			if novel == 0 {
				barren++
			} else {
				barren = 0
			}
			t.Logf("  %d %-46q hits=%2d new=%d barren_run=%d auto_read_new=%d",
				i, q, len(hits), novel, barren, novelRead)
			t.Logf("      ranked: %s", strings.Join(paths, " | "))
			t.Logf("      autoread: %s", strings.Join(ar, " | "))
		}
		return union, readUnion
	}

	u1, r1 := run("trial-01 route", routeTrial01)
	u2, r2 := run("trial-02 route", routeTrial02)

	diff := func(label string, a, b map[string]bool) {
		var onlyA, onlyB []string
		for p := range a {
			if !b[p] {
				onlyA = append(onlyA, p)
			}
		}
		for p := range b {
			if !a[p] {
				onlyB = append(onlyB, p)
			}
		}
		t.Logf("\n=== %s: |t1|=%d |t2|=%d  only-in-t1=%v  only-in-t2=%v",
			label, len(a), len(b), onlyA, onlyB)
	}
	diff("retrieved union", u1, u2)
	diff("auto-read union", r1, r2)

	// The prefix the two trials SHARE — the searches issued before they parted.
	shared := routeTrial01[:3]
	t.Logf("\n=== shared prefix (%d searches, issued identically by both trials) ===", len(shared))
	su := map[string]bool{}
	for _, q := range shared {
		hits, serr := c.Search(ctx, q, 10)
		require.NoError(t, serr)
		for _, h := range hits {
			su[h.Path] = true
		}
	}
	t.Logf("  union after the shared prefix: %d documents", len(su))
	var missedByPrefix []string
	for p := range u1 {
		if !su[p] {
			missedByPrefix = append(missedByPrefix, p)
		}
	}
	for p := range u2 {
		if !su[p] && !u1[p] {
			missedByPrefix = append(missedByPrefix, p)
		}
	}
	t.Logf("  documents the LATER (divergent) searches added: %v", missedByPrefix)
}

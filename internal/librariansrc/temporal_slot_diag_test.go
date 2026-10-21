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

// What should the recency slot be allowed to promote? (2026-08-06)
//
// The 2026-08-06 bisection found the slot is awarded to the newest document in the result
// set with no reference to whether that document is about the question, so every
// improvement to retrieval makes it worse — off-query promotions went 4 -> 8 -> 8 -> 8
// across 12 real queries as the candidate pool widened. This harness is the instrument
// that measured it, extended to compare the candidate CONSTRAINTS against each other
// before one is chosen.
//
// Retrieval-only: no model in the loop, so the ranked list for a query is deterministic
// and a rule can be evaluated in milliseconds instead of minutes.
//
// INERT unless SHOKA_SLOT_DIAG is set. It reads a COPY of a data directory and must never
// be pointed at a live one.
//
//	SHOKA_SLOT_DIAG=1 SHOKA_DIAG_DATA=/path/to/copy \
//	  go test ./internal/librariansrc/ -run TestSlotConstraintDiag -v -count=1

import (
	"context"
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/librariansrc"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/document"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/search"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// slotAutoReadN was `const slotAutoReadN = 3`, with the comment "mirrors pkg/librarian's
// autoReadCount" — a copy that said it was a copy. It is the one declaration now
// (2026-08-28); librarian.AutoReadPlaces exists so that a check and the loop cannot disagree
// about how many rows are served.
var slotAutoReadN = librarian.AutoReadPlaces()

func slotEnv(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

// eligibility decides which hits outside the top-N may win the slot. Each rule under
// evaluation is one of these.
type eligibility func(hits []librarian.Hit, cov librarian.SearchCoverage, i int) bool

// ruleGlobal is the behaviour being replaced: any dated hit is a candidate.
func ruleGlobal(hits []librarian.Hit, _ librarian.SearchCoverage, i int) bool {
	return librarian.DateLabel(hits[i]) != ""
}

// ruleLexical requires a BM25 term hit. This was the first choice and the measurement
// rejected it — kept in the comparison so the rejection stays visible.
func ruleLexical(hits []librarian.Hit, _ librarian.SearchCoverage, i int) bool {
	return librarian.DateLabel(hits[i]) != "" && hits[i].Lexical != nil
}

// ruleBand requires a cosine within a fixed distance of the best cosine in the set — the
// relative-band option, which has f68a162's measured spread behind it (0.0966 on a working
// query against 0.0246 on a failing one) where an absolute threshold would not.
func ruleBand(band float64) eligibility {
	return func(hits []librarian.Hit, _ librarian.SearchCoverage, i int) bool {
		if librarian.DateLabel(hits[i]) == "" {
			return false
		}
		if hits[i].Similarity == nil {
			return false
		}
		top := 0.0
		any := false
		for _, h := range hits {
			if h.Similarity != nil && (!any || *h.Similarity > top) {
				top, any = *h.Similarity, true
			}
		}
		if !any {
			return true
		}
		return *hits[i].Similarity >= top-band
	}
}

// promotes replays recencySlotSwap under a given eligibility rule: the newest ELIGIBLE hit
// outside the top readN, promoted only when strictly later than the newest hit inside it.
func promotes(hits []librarian.Hit, cov librarian.SearchCoverage, readN int, ok eligibility) int {
	if readN <= 0 || readN >= len(hits) {
		return -1
	}
	topBest := 0
	for i := 1; i < readN; i++ {
		if librarian.HitLater(hits[i], hits[topBest]) {
			topBest = i
		}
	}
	best := -1
	for i := readN; i < len(hits); i++ {
		if !ok(hits, cov, i) {
			continue
		}
		if best < 0 || librarian.HitLater(hits[i], hits[best]) {
			best = i
		}
	}
	if best < 0 || !librarian.HitLater(hits[best], hits[topBest]) {
		return -1
	}
	return best
}

func slotDiagCorpus(t *testing.T) (*storage.FSGitStorage, *librariansrc.Corpus, string, string) {
	t.Helper()
	dataDir := os.Getenv("SHOKA_DIAG_DATA")
	require.NotEmpty(t, dataDir, "SHOKA_DIAG_DATA must point at a COPY of a data directory")
	ns := slotEnv("SHOKA_DIAG_NS", "rohrpost")
	proj := slotEnv("SHOKA_DIAG_PROJ", "rohrpost-dev")

	s, err := storage.NewFSGitStorage(dataDir)
	require.NoError(t, err)

	if os.Getenv("SHOKA_DIAG_NOVEC") == "" {
		e, eerr := llm.NewEmbedder(llm.LLMConfig{Provider: "openai",
			BaseURL: slotEnv("SHOKA_DIAG_BASE", diagBase()),
			Model:   slotEnv("SHOKA_DIAG_EMBED", diagEmbed())})
		if eerr == nil {
			s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: e,
				Model: slotEnv("SHOKA_DIAG_EMBED", diagEmbed())})
		} else {
			t.Logf("embedder unavailable: %v", eerr)
		}
	}
	return s, librariansrc.NewCorpus(s, ns, proj).WithVectorSearch(s), ns, proj
}

// slotQueries is the twelve-query set the bisection measured, so before/after numbers are
// comparable to the report's 4 -> 8 -> 8 -> 8, plus the two reproduction-pair queries.
var slotQueries = []string{
	"requeue", "timeline", "bearer", "confirm decline",
	"switch agent retry", "merge conflict", "how are agent failures recovered",
	"what happens when a handler fails", "auto-confirm", "vendoring",
	"message consumption tracking", "usual agent marker",
}

func TestSlotConstraintDiag(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSlotConstraintDiag")()
	if os.Getenv("SHOKA_SLOT_DIAG") == "" {
		t.Skip("SHOKA_SLOT_DIAG unset — retrieval-only diagnostic, not part of the gate")
	}
	s, c, ns, proj := slotDiagCorpus(t)
	defer s.Close()

	limit := 10
	if v := os.Getenv("SHOKA_DIAG_LIMIT"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
		}
	}
	queries := slotQueries
	if v := os.Getenv("SHOKA_DIAG_QUERIES"); v != "" {
		queries = strings.Split(v, ",")
	}

	rules := []struct {
		name string
		ok   eligibility
	}{
		{"global(old)", ruleGlobal},
		{"lexical", ruleLexical},
		{"production", func(h []librarian.Hit, _ librarian.SearchCoverage, i int) bool {
			top, measured := search.SlotSimilarityTop(slotRows(h))
			return search.SlotEligible(slotRow(h[i]), top, measured)
		}},
		{"band.02", ruleBand(0.02)},
		{"band.05", ruleBand(0.05)},
		{"band.08", ruleBand(0.08)},
		{"band.10", ruleBand(0.10)},
		{"band.15", ruleBand(0.15)},
		{"band.20", ruleBand(0.20)},
	}
	// on/off counts per rule. "on-query" means the promoted document is one the exact
	// substring search would also have returned — the same proxy the bisection used, so
	// the numbers are comparable to its table.
	on := make([]int, len(rules))
	off := make([]int, len(rules))
	declined := make([]int, len(rules))

	for _, q := range queries {
		q = strings.TrimSpace(q)
		if q == "" {
			continue
		}
		exact := map[string]bool{}
		if res, err := s.SearchFiles(ns, proj, q, "content", "", ""); err == nil {
			ms := res.Matches
			for _, m := range ms {
				exact[m.Path] = true
			}
		}
		hits, err := c.Search(context.Background(), q, limit)
		if err != nil {
			t.Logf("query %q -> ERROR %v", q, err)
			continue
		}
		cov := c.CoverageOfLastSearch()
		readN := slotAutoReadN
		if readN > len(hits) {
			readN = len(hits)
		}

		t.Logf("\nquery %q -> %d hits, coverage %d/%d known=%v",
			q, len(hits), cov.Covered, cov.Total, cov.Known)
		for i, r := range rules {
			p := promotes(hits, cov, readN, r.ok)
			verdict, path := "declines", "-"
			switch {
			case p < 0:
				declined[i]++
			case exact[hits[p].Path]:
				on[i]++
				verdict, path = "on-query ", hits[p].Path
			default:
				off[i]++
				verdict, path = "OFF-QUERY", hits[p].Path
			}
			t.Logf("   %-12s %-9s %s", r.name, verdict, path)
		}
	}

	t.Logf("\n=== totals over %d queries (limit %d) ===", len(queries), limit)
	t.Logf("   %-12s %-10s %-10s %s", "rule", "on-query", "OFF-QUERY", "declined")
	for i, r := range rules {
		t.Logf("   %-12s %-10d %-10d %d", r.name, on[i], off[i], declined[i])
	}
}

// TestSlotReproductionDiag reports the ranked list and the auto-read set for the
// reproduction pair, under the production code as it stands. It is the before/after
// instrument for the one pair whose correct outcome is known.
func TestSlotReproductionDiag(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSlotReproductionDiag")()
	if os.Getenv("SHOKA_SLOT_DIAG") == "" {
		t.Skip("SHOKA_SLOT_DIAG unset — retrieval-only diagnostic, not part of the gate")
	}
	s, c, _, _ := slotDiagCorpus(t)
	defer s.Close()

	const corrective = "reports/2026-07-22-unify-order-id-minting-complete.md"
	queries := []string{
		"how are order ids minted and are collisions handled",
		"order ID minting",
	}
	if v := os.Getenv("SHOKA_DIAG_QUERIES"); v != "" {
		queries = strings.Split(v, ",")
	}
	for _, q := range queries {
		hits, err := c.Search(context.Background(), q, 10)
		require.NoError(t, err)
		cov := c.CoverageOfLastSearch()
		readN := slotAutoReadN
		if readN > len(hits) {
			readN = len(hits)
		}
		t.Logf("\nquery %q -> %d hits, coverage %d/%d known=%v",
			q, len(hits), cov.Covered, cov.Total, cov.Known)
		t.Logf("   %-4s %-9s %-6s %-6s %-24s %s", "rank", "date", "lex", "sim", "commit-time", "path")
		for i, h := range hits {
			lex, sim := "-", "-"
			if h.Lexical != nil {
				lex = strconv.FormatFloat(*h.Lexical, 'f', 2, 64)
			}
			if h.Similarity != nil {
				sim = strconv.FormatFloat(*h.Similarity, 'f', 3, 64)
			}
			ct := "-"
			if !h.Modified.IsZero() {
				ct = h.Modified.Format(time.RFC3339)
			}
			t.Logf("   %-4d %-9s %-6s %-6s %-24s %s", i+1, librarian.DateLabel(h), lex, sim, ct, h.Path)
		}

		// Every rule under evaluation, against the one pair whose right answer is known:
		// the corrective must end up in the auto-read set, as it was at 9887848.
		for _, r := range []struct {
			name string
			ok   eligibility
		}{
			{"global(old)", ruleGlobal},
			{"lexical", ruleLexical},
			{"band.05", ruleBand(0.05)},
			{"band.10", ruleBand(0.10)},
			{"band.15", ruleBand(0.15)},
			{"production", func(h []librarian.Hit, _ librarian.SearchCoverage, i int) bool {
				top, measured := search.SlotSimilarityTop(slotRows(h))
				return search.SlotEligible(slotRow(h[i]), top, measured)
			}},
		} {
			promoted := promotes(hits, cov, readN, r.ok)
			reads := make([]string, 0, readN)
			for i := 0; i < readN; i++ {
				p := hits[i].Path
				if promoted >= 0 && i == readN-1 {
					p = hits[promoted].Path
				}
				reads = append(reads, p)
			}
			sort.Strings(reads)
			found := "NO  <-- corrective NOT auto-read"
			for _, p := range reads {
				if p == corrective {
					found = "YES"
				}
			}
			t.Logf("   %-12s promoted=%-3d %-34s %s", r.name, promoted, found, strings.Join(reads, " | "))
		}
	}
}

// TestSlotAskDiag is the behavioural half of the verification: put the reproduction
// question to the real loop against a COPY and record what it answered and what it read.
//
//	SHOKA_SLOT_ASK=1 SHOKA_DIAG_DATA=/path/to/copy \
//	  go test ./internal/librariansrc/ -run TestSlotAskDiag -v -count=1 -timeout 40m
func TestSlotAskDiag(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSlotAskDiag")()
	if os.Getenv("SHOKA_SLOT_ASK") == "" {
		t.Skip("SHOKA_SLOT_ASK unset — behavioural diagnostic, not part of the gate")
	}
	dataDir := os.Getenv("SHOKA_DIAG_DATA")
	require.NotEmpty(t, dataDir)
	ns := slotEnv("SHOKA_DIAG_NS", "rohrpost")
	proj := slotEnv("SHOKA_DIAG_PROJ", "rohrpost-dev")
	baseURL := slotEnv("SHOKA_DIAG_BASE", diagBase())
	model := slotEnv("SHOKA_DIAG_MODEL", diagModel())
	embedModel := slotEnv("SHOKA_DIAG_EMBED", diagEmbed())
	question := slotEnv("SHOKA_DIAG_QUESTION",
		"What format does a rohrpost Order ID have, and does the minter handle collisions?")
	diagKey(t)

	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Minute)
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

	corpus := librariansrc.NewCorpus(s, ns, proj).WithVectorSearch(s)
	c, err := llm.NewClient(llm.LLMConfig{Provider: "openai", BaseURL: baseURL, Model: model})
	require.NoError(t, err)
	lib := librarian.New(c, 8)
	lib.SetFingerprint(librarian.Fingerprint{Provider: "openai", BaseURL: baseURL, Model: model})
	declareDiagWindow(t, lib)

	runs := 3
	if v := os.Getenv("SHOKA_DIAG_RUNS"); v != "" {
		if n, cerr := strconv.Atoi(v); cerr == nil && n > 0 {
			runs = n
		}
	}
	for r := 1; r <= runs; r++ {
		start := time.Now()
		res, aerr := lib.Ask(ctx, librarian.Request{Question: question, Root: ".", Corpus: corpus})
		t.Logf("\n########## run %d (%.1fs, steps=%d, err=%v) ##########",
			r, time.Since(start).Seconds(), res.Trace.Steps, aerr)
		// The ORDERED call list, not just the source set: an auto-read is recorded as a
		// "read" immediately following the "search" that produced it, so this shows which
		// documents the search handed over (and therefore what the slot did) as distinct
		// from what the model went and fetched itself.
		for _, cl := range res.Calls {
			t.Logf("   CALL %-7s %s", cl.Tool, cl.Path)
		}
		t.Logf("ANSWER:\n%s", res.Answer)
	}
}

// diagQuery names the diagnostic's query text as a Query, vectorless — the same door
// every production caller of SearchFiles goes through now.
func diagQuery(tb testing.TB, text string) document.Query {
	tb.Helper()
	q, err := document.NewQuery(text, nil)
	if err != nil {
		tb.Fatalf("diag query: %v", err)
	}
	return q
}

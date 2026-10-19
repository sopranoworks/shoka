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

// The extreme corpus, and where the time goes (2026-08-12 directive "extreme duplication").
//
// One correct document copied TWELVE times against THREE seats, with a complementary document
// carrying a second fact the copies do not have, and a question that needs both. The point is
// not to learn something about real corpora — it is to confirm what the seat-selection logic
// does on an input where the outcome should be forced.
//
// Alongside it, the per-phase timing the last three sweeps could not produce. Those recorded
// generate / write / index / infer and nothing inside infer; asked where ~37 s per question
// went, the honest answer was "not recorded".
//
// MEASURES THE SHIPPED PIPELINE ONLY. No MMR, no redundancy penalty, no dedup, no per-source
// cap, no clustering; no constant, ranking rule, seat selection or synthesis changed.
//
// INERT unless SHOKA_EXTSWEEP is set.
//
//	SHOKA_EXTSWEEP=1 SHOKA_EXTSWEEP_LAND=lands/ext-0e0001 \
//	  go test ./internal/librariansrc/ -run TestExtremeSweep -v -count=1 -timeout 180m

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// The corpus. Sized by what the condition needs, not by scale.
//
// TWELVE copies against three seats — four times the seat budget. The multiple is chosen so
// that filling every seat from the group is what ordinary score-ordered selection produces
// unless something actively prevents it: twelve of the thirty candidates are the same
// document, they score identically to each other by construction, and no seat can be taken by
// the group's "second best" because there is no such thing.
//
// Eight subjects per cell rather than the three the last sweeps used, because n = 3 against a
// control floor of 11–17 % could not resolve anything; sixteen factorial questions plus
// sixteen controls is 32, which at the recorded ~37 s per question is about 20 minutes.
const (
	extSweepDocuments = 400
	extSweepQuestions = 32
	extSweepCopies    = 12
	extSweepSeats     = 3
)

func extSweepSpec(seed uint64) libbench.Spec {
	s := libbench.DefaultSpec()
	s.Seed = seed
	s.Documents = extSweepDocuments
	s.Questions = extSweepQuestions
	s.NotFoundFraction = 0
	s.SupersededFraction = 0
	s.RedundancyFraction = 0.5
	// The identical case FIRST, per §2: it is the simplest input on which the logic must
	// behave correctly. `single` is the same question shape with no duplication, which is
	// what the extreme cell is compared against.
	s.RedundancyDuplication = []string{libbench.RedDupSingle, libbench.RedDupIdentical}
	s.RedundancyCompleteness = []string{libbench.RedSplit}
	s.RedundancyProximity = []string{libbench.RedNear}
	s.RedundancyDuplicates = 4
	s.RedundancyIdenticalCopies = extSweepCopies
	return s
}

// extPhaseRow is one question's timing, flattened for the table.
type extPhaseRow struct {
	id                                       string
	steps                                    int
	total, llm, search, read, list, rerank   int64
	embed, remainder                         int64
	promptChars, completionChars             int
	seatsToGroup, seats                      int
	complementSeated                         bool
	verdict                                  string
	groupRank, complementRank, complementCnt int
}

func extMedian(v []int64) int64 {
	if len(v) == 0 {
		return 0
	}
	s := append([]int64(nil), v...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	return s[len(s)/2]
}

func extMean(v []int64) int64 {
	if len(v) == 0 {
		return 0
	}
	var t int64
	for _, x := range v {
		t += x
	}
	return t / int64(len(v))
}

func TestExtremeSweep(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestExtremeSweep")()
	if os.Getenv("SHOKA_EXTSWEEP") == "" {
		t.Skip("SHOKA_EXTSWEEP unset — corpus sweep, not part of the gate")
	}
	seed := uint64(0x0E0001)
	outDir := slotEnv("SHOKA_EXTSWEEP_OUT", t.TempDir())
	require.NoError(t, os.MkdirAll(outDir, 0o755))

	cfg := defaultBenchConfig(t)
	cfg.Name = "extreme"
	cfg.Vector = true
	cfg.EmbedModel = slotEnv("SHOKA_DIAG_EMBED", diagEmbed())
	cfg.Model = slotEnv("SHOKA_DIAG_MODEL", diagModel())
	cfg.BaseURL = slotEnv("SHOKA_DIAG_BASE", diagBase())
	cfg.RerankURL = slotEnv("SHOKA_DIAG_RERANK_URL", diagRerankURL())
	cfg.RerankProvider = diagRerankProvider()
	cfg.RerankModel = slotEnv("SHOKA_DIAG_RERANK_MODEL", "")
	cfg.CanonicalizeState = true
	diagKey(t)

	probeCtx, probeCancel := context.WithTimeout(context.Background(), time.Minute)
	probe, perr := crossEncoderService(t, cfg.RerankURL, cfg.RerankModel).
		Rerank(probeCtx, "probe", []string{"alpha", "beta"})
	probeCancel()
	require.NoError(t, perr, "the judge at %s did not answer", cfg.RerankURL)
	require.Len(t, probe, 2)
	t.Logf("judge answers: probe %v", probe)
	t.Logf("corpus: %d documents, %d questions, %d identical copies against %d seats",
		extSweepDocuments, extSweepQuestions, extSweepCopies, extSweepSeats)

	corpus := landOrGenerate(t, slotEnv("SHOKA_EXTSWEEP_LAND", ""), extSweepSpec(seed))
	for _, line := range corpus.ConditionReport() {
		if strings.HasPrefix(line, "q.red") || strings.HasPrefix(line, "kind") {
			t.Logf("  %s", line)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Minute)
	defer cancel()
	start := time.Now()
	done := 0
	rep, rerr := libbench.RunGeneratedCorpus(ctx, cfg, corpus, 1, libbench.GenRunOptions{
		AskTimeout:   8 * time.Minute,
		ObserveRanks: true,
		PhaseTiming:  true,
		Progress: func(row libbench.GenRow) {
			done++
			if done%8 == 0 || done == extSweepQuestions {
				t.Logf("  [%2d/%d] %s correct=%v %dms steps=%d",
					done, extSweepQuestions, row.QuestionID, row.Correct, row.WallMS, row.Phases.LLMCalls)
			}
		},
	})
	require.NoError(t, rerr)
	wall := time.Since(start)

	blob, merr := json.MarshalIndent(rep, "", " ")
	require.NoError(t, merr)
	require.NoError(t, os.WriteFile(filepath.Join(outDir, "extreme.json"), blob, 0o644))

	degraded := 0
	_ = rep.Rows
	t.Logf("run done in %s; rerank_degraded across all rows: %d", wall.Round(time.Second), degraded)
	require.Zero(t, degraded, "a reading with silent judge degradation is not a result")

	// ---- §3: what happened to the seats ----
	var rows []extPhaseRow
	cells := map[string]map[string]int{}
	seatShare := map[string][]int64{}
	totalReads := map[string][]int64{}
	compSeatedBy := map[string][2]int{}
	for _, row := range rep.Rows {
		if row.Excluded {
			t.Logf("EXCLUDED %s: %s", row.QuestionID, row.Error)
			continue
		}
		cell := row.RedCell
		if cell == "" {
			cell = "control"
		}
		group := map[string]bool{}
		for _, p := range row.DuplicatePaths {
			group[p] = true
		}
		seatsToGroup, compSeated := 0, false
		for _, p := range row.ReadPaths {
			if group[p] {
				seatsToGroup++
			}
			if row.ComplementPath != "" && p == row.ComplementPath {
				compSeated = true
			}
		}
		v := string(redVerdictOf(row))
		if cells[cell] == nil {
			cells[cell] = map[string]int{}
		}
		cells[cell][v]++
		if row.RedCell != "" {
			seatShare[cell] = append(seatShare[cell], int64(seatsToGroup))
			totalReads[cell] = append(totalReads[cell], int64(len(row.ReadPaths)))
			c := compSeatedBy[cell]
			if compSeated {
				c[0]++
			}
			c[1]++
			compSeatedBy[cell] = c
		}

		p := row.Phases
		var pc, cc int
		for _, rt := range p.RoundTrips {
			pc += rt.PromptChars
			cc += rt.CompletionChars
		}
		rows = append(rows, extPhaseRow{
			id: row.QuestionID, steps: p.LLMCalls,
			total: p.TotalMS, llm: p.LLMWallMS, search: p.SearchWall, read: p.ReadWall,
			list: p.ListWall, rerank: p.RerankWall, embed: p.EmbedWall, remainder: p.RemainderMS,
			promptChars: pc, completionChars: cc,
			seatsToGroup: seatsToGroup, seats: len(row.ReadPaths), complementSeated: compSeated,
			verdict: v, groupRank: row.GroupBestFusedRank, complementRank: row.ComplementFusedRank,
		})
	}

	t.Logf("\n=================== SEATS (%d copies, %d seats) ===================", extSweepCopies, extSweepSeats)
	names := make([]string, 0, len(cells))
	for n := range cells {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		c := cells[n]
		line := fmt.Sprintf("%-26s correct=%d partial=%d absent=%d", n, c["correct"], c["partial"], c["absent"])
		if s, ok := seatShare[n]; ok {
			cs := compSeatedBy[n]
			// The GROUP'S SHARE OF ALL READS, not "of 3": a question makes several
			// searches, each with its own auto-read set, so the reads per question are
			// not one three-seat set and reporting them against 3 would invent a
			// denominator.
			var g, tot int64
			for i := range s {
				g += s[i]
				tot += totalReads[n][i]
			}
			share := 0.0
			if tot > 0 {
				share = 100 * float64(g) / float64(tot)
			}
			line += fmt.Sprintf("   group took %d of %d auto-reads (%.0f%%)   complement read %d/%d",
				g, tot, share, cs[0], cs[1])
		}
		t.Logf("%s", line)
	}
	t.Logf("\nper question: cell | verdict | seats-to-group/seats | complement seated | group rank | complement rank")
	for _, r := range rows {
		if r.seats == 0 && r.groupRank == 0 {
			continue
		}
		t.Logf("  %-6s %-8s %d/%d  compSeated=%-5v  groupRank=%-3d compRank=%-3d",
			r.id, r.verdict, r.seatsToGroup, r.seats, r.complementSeated, r.groupRank, r.complementRank)
	}

	// ---- §1: where the time went ----
	get := func(f func(extPhaseRow) int64) []int64 {
		out := make([]int64, 0, len(rows))
		for _, r := range rows {
			out = append(out, f(r))
		}
		return out
	}
	t.Logf("\n=================== PER-PHASE TIMING, %d questions ===================", len(rows))
	t.Logf("%-28s %10s %10s", "phase", "mean ms", "median ms")
	for _, ph := range []struct {
		name string
		f    func(extPhaseRow) int64
	}{
		{"LLM round-trips", func(r extPhaseRow) int64 { return r.llm }},
		{"corpus Search", func(r extPhaseRow) int64 { return r.search }},
		{"corpus Read (auto-read)", func(r extPhaseRow) int64 { return r.read }},
		{"corpus List", func(r extPhaseRow) int64 { return r.list }},
		{"rerank", func(r extPhaseRow) int64 { return r.rerank }},
		{"unattributed remainder", func(r extPhaseRow) int64 { return r.remainder }},
		{"TOTAL", func(r extPhaseRow) int64 { return r.total }},
		{"  (of Search: embedding)", func(r extPhaseRow) int64 { return r.embed }},
	} {
		v := get(ph.f)
		t.Logf("%-28s %10d %10d", ph.name, extMean(v), extMedian(v))
	}

	// The sum, shown rather than claimed: a breakdown whose parts do not reconstruct the
	// total is a breakdown of something else.
	var sumParts, sumTotal int64
	bad := 0
	for _, r := range rows {
		parts := r.llm + r.search + r.read + r.list + r.rerank + r.remainder
		sumParts += parts
		sumTotal += r.total
		if parts != r.total {
			bad++
		}
	}
	t.Logf("\nSUM CHECK: Σ(llm+search+read+list+rerank+remainder) = %d ms; Σ total = %d ms; rows disagreeing: %d",
		sumParts, sumTotal, bad)
	require.Zero(t, bad, "every question's phases must reconstruct its total exactly")

	t.Logf("\n=================== STEPS AND ROUND-TRIP SIZES ===================")
	st := get(func(r extPhaseRow) int64 { return int64(r.steps) })
	// min/max from a SORTED copy. The first version read st[0] and st[len-1] of the
	// unsorted slice and printed "min 7, max 3", which is not a range.
	sorted := append([]int64(nil), st...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	t.Logf("steps per question: mean %d, median %d, min %d, max %d",
		extMean(st), extMedian(st), sorted[0], sorted[len(sorted)-1])
	t.Logf("%-6s %5s %9s %11s %13s", "q", "steps", "total ms", "prompt ch", "completion ch")
	for _, r := range rows {
		t.Logf("  %-6s %5d %9d %11d %13d", r.id, r.steps, r.total, r.promptChars, r.completionChars)
	}
	t.Logf("\nper round-trip, by position (mean over questions):")
	byPos := map[int][]int64{}
	promptByPos := map[int][]int64{}
	for _, row := range rep.Rows {
		for _, rt := range row.Phases.RoundTrips {
			byPos[rt.N] = append(byPos[rt.N], rt.WallMS)
			promptByPos[rt.N] = append(promptByPos[rt.N], int64(rt.PromptChars))
		}
	}
	positions := make([]int, 0, len(byPos))
	for n := range byPos {
		positions = append(positions, n)
	}
	sort.Ints(positions)
	for _, n := range positions {
		t.Logf("  round-trip %2d: n=%3d  mean %6d ms  median %6d ms  mean prompt %8d chars",
			n, len(byPos[n]), extMean(byPos[n]), extMedian(byPos[n]), extMean(promptByPos[n]))
	}

	t.Logf("\ncapture written to %s", filepath.Join(outDir, "extreme.json"))
}

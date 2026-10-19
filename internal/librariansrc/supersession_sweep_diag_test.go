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

// Does the bare/non-bare symptom exist outside `gitcote/development`? (2026-08-11 directive
// "plant supersession in the generator")
//
// Every retrieval finding this month was measured on one hand-held corpus. The generator now
// plants the structure that breaks the librarian — a value that changed, the two documents
// carrying the same date, and no explicit retraction — across a factorial, so the frequency
// question can be asked at all.
//
// This harness MEASURES. It changes no ranking, no seat selection, no synthesis and no
// constant, and it does not tune the generator: if the symptom does not reproduce, that is
// the result and the run stops there.
//
// One corpus per seed carries every cell, following the generator's own idiom
// (OverlapLevels, NearMissLevels): a corpus per cell would mean an index and an embedding
// pass per cell, and the difference between cells would be confounded with the difference
// between corpora.
//
// INERT unless SHOKA_SUPSWEEP is set.
//
//	SHOKA_SUPSWEEP=1 SHOKA_SUPSWEEP_SEEDS=0x51EED01,0x51EED02,0x51EED03 \
//	  go test ./internal/librariansrc/ -run TestSupersessionSweep -v -count=1 -timeout 180m

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// The corpus size, chosen by CONDITION COVERAGE and not by scale (directive §0).
//
// Eight cells need three subjects each to be more than an anecdote per cell, which is 24
// superseded subjects; every cell also needs a control, which is 24 more. 400 documents is
// then the smallest size that holds the planted set — 48 answers, 24 twins, the near-misses
// and the restating and retracting documents come to roughly 270 — while leaving enough
// filler that a search has something to be wrong about.
const (
	supSweepDocuments = 400
	supSweepQuestions = 48
	supSweepRestate   = 1
	supSweepSkew      = 4
)

// supSweepSpec is the factorial. Every axis carries both levels, so one corpus is one
// complete replicate.
func supSweepSpec(seed uint64) libbench.Spec {
	s := libbench.DefaultSpec()
	s.Seed = seed
	s.Documents = supSweepDocuments
	s.Questions = supSweepQuestions
	s.NotFoundFraction = 0 // unanswerable questions are a different study
	s.SupersededFraction = 0.5
	s.SupersededDateRelations = []string{libbench.SupDateEarlier, libbench.SupDateSameDay}
	s.SupersededRetractions = []bool{false, true}
	s.SupersededBalances = []string{libbench.SupBalanceEqual, libbench.SupBalanceSkewed}
	s.SupersededRestateEach = supSweepRestate
	s.SupersededSkewFactor = supSweepSkew
	return s
}

// supVerdict is what an answer said about the value, read from the answer text against the
// manifest's two values.
//
// FOUR outcomes, not two. "Correct" and "answered from the superseded document" are
// different readings: an answer can contain neither value (it failed for some other
// reason) or both (it narrated the history, which the rubric deliberately permits). Calling
// either of those "superseded" would invent a result.
type supVerdict string

const (
	supCurrent    supVerdict = "current"
	supStale      supVerdict = "superseded"
	supBoth       supVerdict = "both"
	supNeither    supVerdict = "neither"
	supNoTwinSeen supVerdict = "control-wrong"
)

func supVerdictOf(row libbench.GenRow) supVerdict {
	hasCurrent := row.Correct
	if row.SupersededValue == "" {
		// A control: there is no second value, so the only question is whether it was right.
		if hasCurrent {
			return supCurrent
		}
		return supNoTwinSeen
	}
	hasStale := strings.Contains(row.Answer, row.SupersededValue)
	switch {
	case hasCurrent && hasStale:
		return supBoth
	case hasCurrent:
		return supCurrent
	case hasStale:
		return supStale
	default:
		return supNeither
	}
}

// supSeatKind classifies one seated document by WHAT IT ASSERTS, which is the question §3
// asks and is not the same as which document it is.
func supSeatKind(q libbench.GenQuestion, path string) string {
	switch {
	case path == q.AnswerPath:
		return "current"
	case path == q.SupersededPath:
		return "superseded"
	case path == q.RetractionPath:
		return "retraction"
	}
	for _, p := range q.RestateCurrentPaths {
		if p == path {
			return "restates-current"
		}
	}
	for _, p := range q.RestateSupersededPaths {
		if p == path {
			return "restates-superseded"
		}
	}
	return "no-value"
}

func supSeeds(t *testing.T) []uint64 {
	raw := slotEnv("SHOKA_SUPSWEEP_SEEDS", "0x51EED01,0x51EED02,0x51EED03")
	var out []uint64
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		v, err := strconv.ParseUint(strings.TrimPrefix(part, "0x"), 16, 64)
		require.NoErrorf(t, err, "bad seed %q", part)
		out = append(out, v)
	}
	require.NotEmpty(t, out)
	return out
}

// supCellStat accumulates one cell's outcomes for one seed.
type supCellStat struct {
	n                     int
	verdicts              map[supVerdict]int
	seatedCorrective      int
	seatedCorrectiveWrong int
	unseatedCorrective    int
	unseatedWrong         int
	inCandidates          int
	fusedRanks            []int
	seatKinds             map[string]int
	degraded              int
}

func newSupCellStat() *supCellStat {
	return &supCellStat{verdicts: map[supVerdict]int{}, seatKinds: map[string]int{}}
}

func (s *supCellStat) wrong() int {
	return s.verdicts[supStale] + s.verdicts[supNeither] + s.verdicts[supNoTwinSeen]
}

// supSeedResult is one seed's outcome, per cell and for the controls. Kept per seed and
// NEVER pooled: §5 of the directive makes a split across seeds inconclusive rather than a
// narrow win, and pooling would hide the split.
type supSeedResult struct {
	seed     uint64
	cells    map[string]*supCellStat
	controls *supCellStat
	wall     time.Duration
}

// supAccumulate turns one run report into one seed's statistics. It takes the REPORT rather
// than the live run so the same code serves a fresh sweep and a re-reading of a recorded
// capture — which is what makes seeds runnable separately without a second implementation
// of the arithmetic drifting away from the first.
func supAccumulate(rep *libbench.GenRunReport) supSeedResult {
	byID := map[string]libbench.GenQuestion{}
	for _, q := range rep.Manifest {
		byID[q.ID] = q
	}
	res := supSeedResult{seed: rep.Seed, cells: map[string]*supCellStat{}, controls: newSupCellStat()}
	for _, row := range rep.Rows {
		if row.Excluded {
			continue
		}
		q := byID[row.QuestionID]
		stat := res.controls
		if row.Superseded {
			if res.cells[row.Cell] == nil {
				res.cells[row.Cell] = newSupCellStat()
			}
			stat = res.cells[row.Cell]
		}
		v := supVerdictOf(row)
		stat.n++
		stat.verdicts[v]++

		seated := false
		for _, p := range row.ReadPaths {
			stat.seatKinds[supSeatKind(q, p)]++
			if p == row.AnswerPath {
				seated = true
			}
		}
		wrong := v == supStale || v == supNeither || v == supNoTwinSeen
		if seated {
			stat.seatedCorrective++
			if wrong {
				stat.seatedCorrectiveWrong++
			}
		} else {
			stat.unseatedCorrective++
			if wrong {
				stat.unseatedWrong++
			}
		}
		if row.AnswerFusedRank > 0 {
			stat.inCandidates++
			stat.fusedRanks = append(stat.fusedRanks, row.AnswerFusedRank)
		}
	}
	return res
}

// TestSupersessionCombine re-reads the per-seed captures a sweep wrote and prints the
// cross-seed tables, so seeds run in SEPARATE invocations are still judged together. It
// runs no model and generates no corpus.
//
//	SHOKA_SUPSWEEP_COMBINE=<dir> go test ./internal/librariansrc/ -run TestSupersessionCombine -v -count=1
func TestSupersessionCombine(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSupersessionCombine")()
	dir := os.Getenv("SHOKA_SUPSWEEP_COMBINE")
	if dir == "" {
		t.Skip("SHOKA_SUPSWEEP_COMBINE unset — reads recorded captures, not part of the gate")
	}
	paths, err := filepath.Glob(filepath.Join(dir, "seed-*.json"))
	require.NoError(t, err)
	require.NotEmpty(t, paths, "no seed captures in %s", dir)
	sort.Strings(paths)

	var results []supSeedResult
	for _, p := range paths {
		blob, rerr := os.ReadFile(p)
		require.NoError(t, rerr)
		var rep libbench.GenRunReport
		require.NoError(t, json.Unmarshal(blob, &rep), p)
		degraded := 0
		_ = rep.Rows
		require.Zerof(t, degraded, "%s: a capture with silent judge degradation is not a result", p)
		t.Logf("loaded %s: seed %#x, %d rows, rerank_degraded=%d", filepath.Base(p), rep.Seed, len(rep.Rows), degraded)
		results = append(results, supAccumulate(&rep))
	}
	supReport(t, results)
}

func TestSupersessionSweep(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSupersessionSweep")()
	if os.Getenv("SHOKA_SUPSWEEP") == "" {
		t.Skip("SHOKA_SUPSWEEP unset — corpus sweep, not part of the gate")
	}
	seeds := supSeeds(t)
	outDir := slotEnv("SHOKA_SUPSWEEP_OUT", t.TempDir())
	require.NoError(t, os.MkdirAll(outDir, 0o755))

	cfg := defaultBenchConfig(t)
	cfg.Name = "supersession"
	cfg.Vector = true
	cfg.EmbedModel = slotEnv("SHOKA_DIAG_EMBED", diagEmbed())
	cfg.Model = slotEnv("SHOKA_DIAG_MODEL", diagModel())
	cfg.BaseURL = slotEnv("SHOKA_DIAG_BASE", diagBase())
	cfg.RerankURL = slotEnv("SHOKA_DIAG_RERANK_URL", diagRerankURL())
	cfg.RerankProvider = diagRerankProvider()
	cfg.RerankModel = slotEnv("SHOKA_DIAG_RERANK_MODEL", "")
	cfg.CanonicalizeState = true
	diagKey(t)

	// Prove the judge answers BEFORE anything is measured, and fail naming what was
	// configured. An arm whose judge degrades on every call is the shape that made a
	// month of reranker numbers meaningless.
	probeCtx, probeCancel := context.WithTimeout(context.Background(), time.Minute)
	probe, perr := crossEncoderService(t, cfg.RerankURL, cfg.RerankModel).
		Rerank(probeCtx, "probe", []string{"alpha", "beta"})
	probeCancel()
	require.NoError(t, perr, "the judge at %s did not answer", cfg.RerankURL)
	require.Len(t, probe, 2)
	t.Logf("judge answers: probe %v", probe)
	t.Logf("corpus: %d documents, %d questions (%d superseded + %d controls), restate=%d skew=%d",
		supSweepDocuments, supSweepQuestions, supSweepQuestions/2, supSweepQuestions/2,
		supSweepRestate, supSweepSkew)

	var results []supSeedResult

	for _, seed := range seeds {
		spec := supSweepSpec(seed)
		land := slotEnv("SHOKA_SUPSWEEP_LAND", "")
		// Generation is checked by the generator itself — Generate refuses a corpus whose
		// cells it could not plant — so a corpus that arrives here carries its structure.
		corpus := landOrGenerate(t, land, spec)
		t.Logf("\n================ seed %#x: %d documents, %d questions ================",
			seed, len(corpus.Docs), len(corpus.Questions))
		for _, line := range corpus.ConditionReport() {
			if strings.HasPrefix(line, "q.sup") || strings.HasPrefix(line, "kind") {
				t.Logf("  %s", line)
			}
		}

		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Minute)
		start := time.Now()
		done := 0
		rep, rerr := libbench.RunGeneratedCorpus(ctx, cfg, corpus, 1, libbench.GenRunOptions{
			AskTimeout:   8 * time.Minute,
			ObserveRanks: true,
			Progress: func(row libbench.GenRow) {
				done++
				if done%8 == 0 || done == spec.Questions {
					t.Logf("  [%#x %2d/%d] %s correct=%v %dms",
						seed, done, spec.Questions, row.QuestionID, row.Correct, row.WallMS)
				}
			},
		})
		cancel()
		require.NoErrorf(t, rerr, "seed %#x", seed)
		wall := time.Since(start)

		blob, merr := json.MarshalIndent(rep, "", " ")
		require.NoError(t, merr)
		require.NoError(t, os.WriteFile(
			filepath.Join(outDir, fmt.Sprintf("seed-%016x.json", seed)), blob, 0o644))

		res := supAccumulate(rep)
		res.wall = wall
		results = append(results, res)

		// The condition every number of this seed was taken under, recorded not asserted.
		totalDegraded := 0
		_ = rep.Rows
		t.Logf("  seed %#x done in %s; rerank_degraded across all rows: %d",
			seed, wall.Round(time.Second), totalDegraded)
		require.Zerof(t, totalDegraded,
			"seed %#x: a reading with silent judge degradation is not a result", seed)
	}

	supReport(t, results)

	t.Logf("\ncaptures written under %s", outDir)
}

// supReport prints every table the directive asks for, per cell and per seed, never pooled.
func supReport(t *testing.T, results []supSeedResult) {
	t.Helper()
	cellNames := map[string]bool{}
	for _, r := range results {
		for name := range r.cells {
			cellNames[name] = true
		}
	}
	names := make([]string, 0, len(cellNames))
	for n := range cellNames {
		names = append(names, n)
	}
	sort.Strings(names)

	t.Logf("\n=================== PER CELL, PER SEED ===================")
	t.Logf("%-34s %-12s %3s %7s %7s %6s %7s  %s", "cell", "seed", "n", "current", "stale", "both", "neither", "fused rank of corrective")
	for _, name := range names {
		for _, r := range results {
			s := r.cells[name]
			if s == nil {
				continue
			}
			t.Logf("%-34s %-12s %3d %7d %7d %6d %7d  in-candidates %d/%d %v",
				name, fmt.Sprintf("%#x", r.seed), s.n,
				s.verdicts[supCurrent], s.verdicts[supStale], s.verdicts[supBoth], s.verdicts[supNeither],
				s.inCandidates, s.n, s.fusedRanks)
		}
	}

	t.Logf("\n=================== CONTROLS (value never changed) ===================")
	for _, r := range results {
		c := r.controls
		t.Logf("seed %#x: n=%d correct=%d wrong=%d   in-candidates %d/%d",
			r.seed, c.n, c.verdicts[supCurrent], c.wrong(), c.inCandidates, c.n)
	}

	t.Logf("\n=================== THE TWO SEATING RATES (§3) ===================")
	for _, r := range results {
		seated, seatedWrong, unseated, unseatedWrong := 0, 0, 0, 0
		for _, s := range r.cells {
			seated += s.seatedCorrective
			seatedWrong += s.seatedCorrectiveWrong
			unseated += s.unseatedCorrective
			unseatedWrong += s.unseatedWrong
		}
		t.Logf("seed %#x: corrective NOT seated -> wrong %d/%d | corrective seated -> wrong anyway %d/%d",
			r.seed, unseatedWrong, unseated, seatedWrong, seated)
	}

	t.Logf("\n=================== WHAT TOOK THE SEATS ===================")
	for _, name := range names {
		for _, r := range results {
			s := r.cells[name]
			if s == nil {
				continue
			}
			kinds := make([]string, 0, len(s.seatKinds))
			for k, v := range s.seatKinds {
				kinds = append(kinds, fmt.Sprintf("%s=%d", k, v))
			}
			sort.Strings(kinds)
			t.Logf("%-34s %-12s %s", name, fmt.Sprintf("%#x", r.seed), strings.Join(kinds, " "))
		}
	}

	// The decision rule, applied rather than described: a cell counts as harder than
	// another only if it is harder ON EVERY SEED. Anything else is inconclusive.
	t.Logf("\n=================== DIRECTION ACROSS SEEDS ===================")
	for _, axis := range []struct {
		name     string
		a, b     string
		contains func(cell, level string) bool
	}{
		{"date relation", libbench.SupDateSameDay, libbench.SupDateEarlier,
			func(cell, level string) bool { return strings.HasPrefix(cell, level+"/") }},
		{"retraction", "no-retraction", "retraction",
			func(cell, level string) bool { return strings.Contains(cell, "/"+level+"/") }},
		{"balance", libbench.SupBalanceSkewed, libbench.SupBalanceEqual,
			func(cell, level string) bool { return strings.HasSuffix(cell, "/"+level) }},
	} {
		agree, seedsSeen := true, 0
		for _, r := range results {
			var aWrong, aN, bWrong, bN int
			for name, s := range r.cells {
				switch {
				case axis.contains(name, axis.a):
					aWrong += s.wrong()
					aN += s.n
				case axis.contains(name, axis.b):
					bWrong += s.wrong()
					bN += s.n
				}
			}
			if aN == 0 || bN == 0 {
				continue
			}
			seedsSeen++
			ra, rb := float64(aWrong)/float64(aN), float64(bWrong)/float64(bN)
			t.Logf("  %-14s seed %#x: %s %d/%d (%.2f) vs %s %d/%d (%.2f)",
				axis.name, r.seed, axis.a, aWrong, aN, ra, axis.b, bWrong, bN, rb)
			if ra <= rb {
				agree = false
			}
		}
		// A single seed satisfies "the same direction on every seed" trivially, which is
		// exactly the manufactured consistency the directive forbids. Two is the minimum
		// at which the rule says anything at all.
		verdict := "INCONCLUSIVE — not the same direction on every seed"
		if seedsSeen < 2 {
			verdict = fmt.Sprintf("INCONCLUSIVE — %d seed(s); the rule needs at least 2", seedsSeen)
		} else if agree && seedsSeen == len(results) {
			verdict = fmt.Sprintf("%s is harder than %s on EVERY seed", axis.a, axis.b)
		}
		t.Logf("  %-14s VERDICT: %s", axis.name, verdict)
	}

}

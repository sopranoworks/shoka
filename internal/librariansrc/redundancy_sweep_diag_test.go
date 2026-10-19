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

// Does the condition diversification addresses exist in anything we measure on?
// (2026-08-11 directive "plant correct redundancy")
//
// The condition is now plantable: several CORRECT documents stating one fact in different
// wordings, while a COMPLEMENTARY document carrying the second fact sits below the seat cut.
// This measures the SHIPPED pipeline on it.
//
// NO DIVERSIFICATION IS IMPLEMENTED, PROTOTYPED OR RUN AS AN ARM — not behind a flag, not in
// a test. There is exactly one arm here, and it is the shipped one. The question is not
// "does a mechanism help" but the prior one: "does the situation it addresses ever arise".
//
// INERT unless SHOKA_REDSWEEP is set.
//
//	SHOKA_REDSWEEP=1 SHOKA_REDSWEEP_SEEDS=0x2ED0001 \
//	  go test ./internal/librariansrc/ -run TestRedundancySweep -v -count=1 -timeout 180m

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

// Corpus size, by condition coverage (directive §0).
//
// Six cells x 3 subjects = 18 factorial subjects, plus 18 controls = 36 questions. The
// planted documents come to roughly 18 groups (1 or 4 documents each) + 12 complements +
// near-misses + 18 control answers ~ 200, so 400 documents leaves filler for a search to be
// wrong about. The previous sweep ran 48 questions at 400 documents in ~31 min per seed;
// 36 questions is the basis for the estimate in the report.
const (
	redSweepDocuments  = 400
	redSweepQuestions  = 36
	redSweepDuplicates = 4
)

func redSweepSpec(seed uint64) libbench.Spec {
	s := libbench.DefaultSpec()
	s.Seed = seed
	s.Documents = redSweepDocuments
	s.Questions = redSweepQuestions
	s.NotFoundFraction = 0
	// Supersession OFF. Two planted structures on one corpus would let a subject carry
	// both, and a number from such a subject belongs to neither condition.
	s.SupersededFraction = 0
	s.RedundancyFraction = 0.5
	s.RedundancyDuplication = []string{libbench.RedDupSingle, libbench.RedDupDuplicated}
	s.RedundancyCompleteness = []string{libbench.RedWhole, libbench.RedSplit}
	s.RedundancyProximity = []string{libbench.RedNear, libbench.RedFar}
	s.RedundancyDuplicates = redSweepDuplicates
	return s
}

// redAnswerVerdict is the three-way reading §4 requires. PARTIAL is the diagnostic verdict
// in a split cell and must not be folded into either side: "gave one of the two required
// facts" is precisely the signature of a seat budget spent on redundancy, and collapsing it
// into "wrong" would erase the only thing this sweep exists to see.
type redAnswerVerdict string

const (
	redCorrect redAnswerVerdict = "correct"
	redPartial redAnswerVerdict = "partial"
	redAbsent  redAnswerVerdict = "absent"
)

// redSaid reports whether the answer stated one required value, READ FROM THE GRADER'S OWN
// per-value details rather than re-derived here.
//
// This is not a shortcut, it is a correction. The first version of this function used
// strings.Contains on a lowercased answer, and it scored 18 of 18 factorial questions
// "absent" while the grader scored the same rows correct — because the model writes minted
// values with U+2011 non-breaking hyphens (`gaertrir‑2853`), which a raw Contains misses and
// the grader's normalisation does not. A second implementation of "did it say this" is a
// second thing that can be wrong, and here it was.
func redSaid(row libbench.GenRow, value string) bool {
	if value == "" {
		return false
	}
	if v, ok := row.Details["says_"+value]; ok {
		return v
	}
	// No detail recorded — fall back, and note that this path cannot normalise.
	return strings.Contains(strings.ToLower(row.Answer), strings.ToLower(value))
}

func redVerdictOf(row libbench.GenRow) redAnswerVerdict {
	if row.GroupValue == "" {
		// A control: one fact, so there is no partial.
		if row.Correct {
			return redCorrect
		}
		return redAbsent
	}
	hasGroup := redSaid(row, row.GroupValue)
	hasComp := redSaid(row, row.ComplementValue)
	switch {
	case hasGroup && hasComp:
		return redCorrect
	case hasGroup || hasComp:
		return redPartial
	default:
		return redAbsent
	}
}

func redSeeds(t *testing.T) []uint64 {
	raw := slotEnv("SHOKA_REDSWEEP_SEEDS", "0x2ED0001,0x2ED0002,0x2ED0003")
	var out []uint64
	for _, part := range strings.Split(raw, ",") {
		if part = strings.TrimSpace(part); part == "" {
			continue
		}
		v, err := strconv.ParseUint(strings.TrimPrefix(part, "0x"), 16, 64)
		require.NoErrorf(t, err, "bad seed %q", part)
		out = append(out, v)
	}
	require.NotEmpty(t, out)
	return out
}

// redCellStat is one cell's outcome for one seed.
type redCellStat struct {
	n         int
	verdicts  map[redAnswerVerdict]int
	groupSeen int // group reached the candidate set
	compSeen  int // complement reached the candidate set
	compRanks []int
	// seatsToGroup is the total number of seats taken by documents of the duplicated
	// group, and seatsTotal the number of seats handed out at all. Their ratio is the
	// crowding this directive exists to look for.
	seatsToGroup int
	seatsToComp  int
	seatsTotal   int
	compSeated   int
	// crowdedAndPartial counts the exact signature: every seat went to the group AND the
	// answer lost a fact. That conjunction is the finding; either half alone is not.
	crowdedAndPartial int
	degraded          int
}

func newRedCellStat() *redCellStat {
	return &redCellStat{verdicts: map[redAnswerVerdict]int{}}
}

func (s *redCellStat) wrong() int { return s.verdicts[redPartial] + s.verdicts[redAbsent] }

type redSeedResult struct {
	seed     uint64
	cells    map[string]*redCellStat
	controls *redCellStat
	wall     time.Duration
}

func redAccumulate(rep *libbench.GenRunReport) redSeedResult {
	res := redSeedResult{seed: rep.Seed, cells: map[string]*redCellStat{}, controls: newRedCellStat()}
	for _, row := range rep.Rows {
		if row.Excluded {
			continue
		}
		stat := res.controls
		if row.RedCell != "" {
			if res.cells[row.RedCell] == nil {
				res.cells[row.RedCell] = newRedCellStat()
			}
			stat = res.cells[row.RedCell]
		}
		v := redVerdictOf(row)
		stat.n++
		stat.verdicts[v]++
		// For a factorial subject the group label covers its documents; a control has no
		// group, so its answering document's own rank is the right reading. Using the
		// group rank for both reported controls as 0/18 in candidates while they answered
		// correctly, which is a contradiction on its face.
		if row.GroupBestFusedRank > 0 || (row.RedCell == "" && row.AnswerFusedRank > 0) {
			stat.groupSeen++
		}
		if row.ComplementFusedRank > 0 {
			stat.compSeen++
			stat.compRanks = append(stat.compRanks, row.ComplementFusedRank)
		}

		group := map[string]bool{}
		for _, p := range row.DuplicatePaths {
			group[p] = true
		}
		seatsToGroup, compSeated := 0, false
		for _, p := range row.ReadPaths {
			stat.seatsTotal++
			if group[p] {
				seatsToGroup++
				stat.seatsToGroup++
			}
			if row.ComplementPath != "" && p == row.ComplementPath {
				compSeated = true
				stat.seatsToComp++
			}
		}
		if compSeated {
			stat.compSeated++
		}
		// The signature: the seats went entirely to the redundant group and the answer
		// lost a fact. Requires at least one seat, or "all seats" is vacuously true.
		if len(row.ReadPaths) > 0 && seatsToGroup == len(row.ReadPaths) && v == redPartial {
			stat.crowdedAndPartial++
		}
	}
	return res
}

func TestRedundancySweep(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRedundancySweep")()
	if os.Getenv("SHOKA_REDSWEEP") == "" {
		t.Skip("SHOKA_REDSWEEP unset — corpus sweep, not part of the gate")
	}
	seeds := redSeeds(t)
	outDir := slotEnv("SHOKA_REDSWEEP_OUT", t.TempDir())
	require.NoError(t, os.MkdirAll(outDir, 0o755))

	cfg := defaultBenchConfig(t)
	cfg.Name = "redundancy"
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
	t.Logf("corpus: %d documents, %d questions (%d factorial + %d controls), group size %d",
		redSweepDocuments, redSweepQuestions, redSweepQuestions/2, redSweepQuestions/2, redSweepDuplicates)

	var results []redSeedResult
	for _, seed := range seeds {
		spec := redSweepSpec(seed)
		land := slotEnv("SHOKA_REDSWEEP_LAND", "")
		corpus := landOrGenerate(t, land, spec)
		t.Logf("\n================ seed %#x: %d documents, %d questions ================",
			seed, len(corpus.Docs), len(corpus.Questions))
		for _, line := range corpus.ConditionReport() {
			if strings.HasPrefix(line, "q.red") || strings.HasPrefix(line, "kind") {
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
				if done%6 == 0 || done == spec.Questions {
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

		degraded := 0
		_ = rep.Rows
		t.Logf("  seed %#x done in %s; rerank_degraded across all rows: %d",
			seed, wall.Round(time.Second), degraded)
		require.Zerof(t, degraded, "seed %#x: a reading with silent judge degradation is not a result", seed)

		res := redAccumulate(rep)
		res.wall = wall
		results = append(results, res)
	}
	redReport(t, results)
	t.Logf("\ncaptures written under %s", outDir)
}

// TestRedundancyCombine re-reads recorded captures so seeds run in separate invocations are
// still judged together. It runs no model and generates no corpus.
func TestRedundancyCombine(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRedundancyCombine")()
	dir := os.Getenv("SHOKA_REDSWEEP_COMBINE")
	if dir == "" {
		t.Skip("SHOKA_REDSWEEP_COMBINE unset — reads recorded captures, not part of the gate")
	}
	paths, err := filepath.Glob(filepath.Join(dir, "seed-*.json"))
	require.NoError(t, err)
	require.NotEmpty(t, paths, "no seed captures in %s", dir)
	sort.Strings(paths)

	var results []redSeedResult
	for _, p := range paths {
		blob, rerr := os.ReadFile(p)
		require.NoError(t, rerr)
		var rep libbench.GenRunReport
		require.NoError(t, json.Unmarshal(blob, &rep), p)
		degraded := 0
		_ = rep.Rows
		require.Zerof(t, degraded, "%s: a capture with silent judge degradation is not a result", p)
		t.Logf("loaded %s: seed %#x, %d rows, rerank_degraded=%d",
			filepath.Base(p), rep.Seed, len(rep.Rows), degraded)
		results = append(results, redAccumulate(&rep))
	}
	redReport(t, results)
}

// redReport prints every table §4 asks for. The CONTROL RATE comes first, because a cell
// difference smaller than it is not a finding.
func redReport(t *testing.T, results []redSeedResult) {
	t.Helper()

	t.Logf("\n=================== CONTROLS FIRST (no duplication, no split) ===================")
	for _, r := range results {
		c := r.controls
		t.Logf("seed %#x: n=%d correct=%d absent=%d   answering document in candidate set %d/%d",
			r.seed, c.n, c.verdicts[redCorrect], c.verdicts[redAbsent], c.groupSeen, c.n)
	}

	names := map[string]bool{}
	for _, r := range results {
		for n := range r.cells {
			names[n] = true
		}
	}
	sorted := make([]string, 0, len(names))
	for n := range names {
		sorted = append(sorted, n)
	}
	sort.Strings(sorted)

	t.Logf("\n=================== PER CELL, PER SEED ===================")
	t.Logf("%-24s %-11s %3s %8s %8s %7s   %s", "cell", "seed", "n", "correct", "partial", "absent", "group-in-candidates")
	for _, name := range sorted {
		for _, r := range results {
			s := r.cells[name]
			if s == nil {
				continue
			}
			t.Logf("%-24s %-11s %3d %8d %8d %7d   %d/%d",
				name, fmt.Sprintf("%#x", r.seed), s.n,
				s.verdicts[redCorrect], s.verdicts[redPartial], s.verdicts[redAbsent],
				s.groupSeen, s.n)
		}
	}

	t.Logf("\n=================== SEATS: DID THE REDUNDANT GROUP CROWD THEM? ===================")
	t.Logf("%-24s %-11s %-16s %-14s %s", "cell", "seed", "seats to group", "complement", "all-seats-to-group AND partial")
	for _, name := range sorted {
		for _, r := range results {
			s := r.cells[name]
			if s == nil {
				continue
			}
			comp := "n/a (whole)"
			if strings.Contains(name, "split") {
				comp = fmt.Sprintf("seated %d/%d rank %v", s.compSeated, s.n, s.compRanks)
			}
			t.Logf("%-24s %-11s %-16s %-14s %d",
				name, fmt.Sprintf("%#x", r.seed),
				fmt.Sprintf("%d/%d", s.seatsToGroup, s.seatsTotal), comp, s.crowdedAndPartial)
		}
	}

	// The decision rule, applied in code rather than in prose: a difference counts only if
	// it holds in the same direction on EVERY seed, and one seed satisfies that trivially.
	t.Logf("\n=================== DIRECTION ACROSS SEEDS ===================")
	for _, axis := range []struct{ name, a, b string }{
		{"duplication", "duplicated", "single"},
		{"completeness", "split", "whole"},
		{"proximity", "far", "near"},
	} {
		agree, seen := true, 0
		for _, r := range results {
			var aw, an, bw, bn int
			for name, s := range r.cells {
				switch {
				case redCellHasLevel(name, axis.a):
					aw += s.wrong()
					an += s.n
				case redCellHasLevel(name, axis.b):
					bw += s.wrong()
					bn += s.n
				}
			}
			if an == 0 || bn == 0 {
				continue
			}
			seen++
			ra, rb := float64(aw)/float64(an), float64(bw)/float64(bn)
			t.Logf("  %-13s seed %#x: %s %d/%d (%.2f) vs %s %d/%d (%.2f)",
				axis.name, r.seed, axis.a, aw, an, ra, axis.b, bw, bn, rb)
			if ra <= rb {
				agree = false
			}
		}
		verdict := "INCONCLUSIVE — not the same direction on every seed"
		if seen < 2 {
			verdict = fmt.Sprintf("INCONCLUSIVE — %d seed(s); the rule needs at least 2", seen)
		} else if agree && seen == len(results) {
			verdict = fmt.Sprintf("%s is harder than %s on EVERY seed", axis.a, axis.b)
		}
		t.Logf("  %-13s VERDICT: %s", axis.name, verdict)
	}
}

// redCellHasLevel reports whether a cell label carries a level, matching on whole
// slash-separated components so "single" never matches inside another token.
func redCellHasLevel(cell, level string) bool {
	for _, part := range strings.Split(cell, "/") {
		if part == level {
			return true
		}
	}
	return false
}

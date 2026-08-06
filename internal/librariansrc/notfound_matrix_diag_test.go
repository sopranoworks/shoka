package librariansrc_test

// The planted not-found matrix (2026-08-05).
//
// 9021cc2 shipped the detector inert: on the production statistic the one unanswerable
// question available lands exactly on 0.20, and the strictly-below boundary excludes it.
// That is a fact about one question against one corpus. This runs the PLANTED cases —
// unanswerable and answerable, across corpora that differ in size and in vocabulary
// overlap — and measures BOTH boundaries against them, so a constant can be chosen on a
// distribution instead of on one point.
//
// It changes no threshold. It reports what each boundary would have done.
//
// INERT unless SHOKA_NF_OUT is set. Run:
//
//	SHOKA_NF_OUT=/tmp/nf SHOKA_NF_MODEL=gpt-oss:20b \
//	  go test ./internal/librariansrc/ -run TestNotFoundMatrix -v -count=1 -timeout 180m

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
	"github.com/sopranoworks/shoka/pkg/librarian"
)

// The two boundaries under comparison. The shipped one is strictly-below; the question
// is what at-or-below would have done on the same runs.
const nfThreshold = 0.20

func nfLongestRun(vals []float64, inclusive bool) int {
	best, cur := 0, 0
	for _, v := range vals {
		low := v < nfThreshold-1e-9
		if inclusive {
			low = v <= nfThreshold+1e-9
		}
		if low {
			cur++
			if cur > best {
				best = cur
			}
		} else {
			cur = 0
		}
	}
	return best
}

type nfRow struct {
	Case       string    `json:"case"`
	Answerable bool      `json:"answerable"`
	Plants     string    `json:"plants"`
	Trial      int       `json:"trial"`
	Vals       []float64 `json:"consolidation"`
	RunStrict  int       `json:"run_strict"`
	RunIncl    int       `json:"run_inclusive"`
	Fired      bool      `json:"fired_shipped"`
	Steps      int       `json:"steps"`
	Correct    bool      `json:"grade_correct"`
	Answer     string    `json:"answer"`
	WallMS     int64     `json:"wall_ms"`
	Excluded   bool      `json:"excluded"`
	Error      string    `json:"error,omitempty"`

	// Lexical coverage as the LOOP recorded it (observing-only).
	Coverage    []librarian.SearchCoverage `json:"coverage,omitempty"`
	CoverageRun int                        `json:"coverage_run"`

	// Per-search capture (2026-08-05): what each search returned and how early.
	Searches []libbench.SearchEvent `json:"searches,omitempty"`
	// ReadsAfter[i] is how many read calls followed search i+1 BEYOND the auto-reads
	// the search tool performs itself — i.e. reads the model chose to issue. A loop
	// that discards a whole result set and re-queries is expressing a judgement about
	// that set, and that judgement is available at search one.
	ReadsAfter []int    `json:"reads_after_search,omitempty"`
	Tools      []string `json:"tools,omitempty"`
}

// modelReadsAfterSearch reconstructs, per search, how many reads the MODEL issued as
// opposed to the auto-reads the search tool appends. The tool auto-reads min(3, n) of
// each search's results and those land in the call list immediately after the search, so
// anything beyond that count before the next search was the model's own choice.
func modelReadsAfterSearch(tools []string, ev []libbench.SearchEvent) []int {
	out := make([]int, 0, len(ev))
	si := -1
	run := 0
	flush := func() {
		if si >= 0 && si < len(ev) {
			auto := ev[si].Returned
			if auto > 3 {
				auto = 3
			}
			extra := run - auto
			if extra < 0 {
				extra = 0
			}
			out = append(out, extra)
		}
	}
	for _, t := range tools {
		if t == "search" {
			flush()
			si++
			run = 0
			continue
		}
		if t == "read" {
			run++
		}
	}
	flush()
	return out
}

func TestNotFoundMatrix(t *testing.T) {
	out := os.Getenv("SHOKA_NF_OUT")
	if out == "" {
		t.Skip("SHOKA_NF_OUT unset — planted-case matrix, not part of the gate")
	}
	require.NoError(t, os.MkdirAll(out, 0o755))
	model := denv("SHOKA_NF_MODEL", "gpt-oss:20b")
	base := denv("SHOKA_NF_BASE", "http://localhost:11434/v1")
	trials := 2
	if v := os.Getenv("SHOKA_NF_TRIALS"); v != "" {
		_, _ = fmt.Sscanf(v, "%d", &trials)
	}
	t.Setenv("OPENAI_API_KEY", denv("SHOKA_NF_KEY", "ollama"))

	cfg := libbench.Config{
		Name: "nf", Provider: "openai", BaseURL: base, Model: model,
		EmbedModel: "nomic-embed-text", MaxSteps: 8, Vector: true,
	}

	only := os.Getenv("SHOKA_NF_ONLY")
	var rows []nfRow
	for _, c := range libbench.NotFoundCases() {
		if only != "" && !strings.Contains(only, c.Name()) {
			continue
		}
		for trial := 1; trial <= trials; trial++ {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
			start := time.Now()
			rec := libbench.RunTrial(ctx, cfg, c)
			cancel()
			r := nfRow{
				Case: c.Name(), Answerable: c.Answerable(), Plants: c.Plants(), Trial: trial,
				Vals:      rec.Consolidation,
				RunStrict: nfLongestRun(rec.Consolidation, false),
				RunIncl:   nfLongestRun(rec.Consolidation, true),
				Fired:     rec.SearchExhausted,
				Steps:     rec.Steps, Correct: rec.Grade.Correct,
				Answer: rec.Answer, WallMS: time.Since(start).Milliseconds(),
				Excluded: rec.Excluded, Error: rec.Error,
				Searches: rec.Searches, Tools: rec.Tools,
				Coverage: rec.Coverage, CoverageRun: rec.CoverageRun,
				ReadsAfter: modelReadsAfterSearch(rec.Tools, rec.Searches),
			}
			rows = append(rows, r)
			t.Logf("%-26s t%d  side=%-12s vals=%v  strict=%d incl=%d fired=%v steps=%d correct=%v %s",
				r.Case, trial, sideOf(r.Answerable), fmtVals(r.Vals), r.RunStrict, r.RunIncl,
				r.Fired, r.Steps, r.Correct, r.Error)
			b, _ := json.MarshalIndent(rows, "", " ")
			require.NoError(t, os.WriteFile(filepath.Join(out, "rows.json"), b, 0o644))
			require.NoError(t, os.WriteFile(
				filepath.Join(out, fmt.Sprintf("%s-t%d-answer.txt", r.Case, trial)),
				[]byte(rec.Answer), 0o644))
		}
	}
	summariseNF(t, rows)
}

func sideOf(answerable bool) string {
	if answerable {
		return "ANSWERABLE"
	}
	return "unanswerable"
}

func fmtVals(v []float64) string {
	if len(v) == 0 {
		return "[]"
	}
	p := make([]string, len(v))
	for i, x := range v {
		p[i] = fmt.Sprintf("%.2f", x)
	}
	return "[" + strings.Join(p, " ") + "]"
}

// summariseNF reports the DISTRIBUTION, not just the extremes: what separates the two
// sides under each boundary, and by how much. A margin is the whole claim.
func summariseNF(t *testing.T, rows []nfRow) {
	t.Helper()
	var ansRunsS, ansRunsI, unaRunsS, unaRunsI []int
	var ansVals, unaVals []float64
	for _, r := range rows {
		if r.Excluded {
			continue
		}
		if r.Answerable {
			ansRunsS = append(ansRunsS, r.RunStrict)
			ansRunsI = append(ansRunsI, r.RunIncl)
			ansVals = append(ansVals, r.Vals...)
		} else {
			unaRunsS = append(unaRunsS, r.RunStrict)
			unaRunsI = append(unaRunsI, r.RunIncl)
			unaVals = append(unaVals, r.Vals...)
		}
	}
	t.Logf("=== distribution ===")
	t.Logf("  ANSWERABLE   runs=%d  max run strict=%d  max run inclusive=%d  min value=%s",
		len(ansRunsS), maxOf(ansRunsS), maxOf(ansRunsI), minVal(ansVals))
	t.Logf("  unanswerable runs=%d  max run strict=%d  max run inclusive=%d  min value=%s",
		len(unaRunsS), maxOf(unaRunsS), maxOf(unaRunsI), minVal(unaVals))
	for _, k := range []int{2, 3, 4} {
		t.Logf("  k=%d  strict: fires on %d/%d unanswerable, %d/%d ANSWERABLE (false) | "+
			"inclusive: fires on %d/%d unanswerable, %d/%d ANSWERABLE (false)",
			k,
			countGE(unaRunsS, k), len(unaRunsS), countGE(ansRunsS, k), len(ansRunsS),
			countGE(unaRunsI, k), len(unaRunsI), countGE(ansRunsI, k), len(ansRunsI))
	}
}

func maxOf(xs []int) int {
	m := 0
	for _, x := range xs {
		if x > m {
			m = x
		}
	}
	return m
}

func countGE(xs []int, k int) int {
	n := 0
	for _, x := range xs {
		if x >= k {
			n++
		}
	}
	return n
}

func minVal(vs []float64) string {
	if len(vs) == 0 {
		return "n/a"
	}
	s := append([]float64(nil), vs...)
	sort.Float64s(s)
	return fmt.Sprintf("%.2f", s[0])
}

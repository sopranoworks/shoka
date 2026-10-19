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
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// fmtCoverage renders per-search coverage as covered/total, with "?" for a search whose
// coverage could not be measured — the distinction that keeps an absent measurement from
// reading as "found nothing".
func fmtCoverage(cov []librarian.SearchCoverage) string {
	if len(cov) == 0 {
		return "-"
	}
	p := make([]string, len(cov))
	for i, c := range cov {
		if !c.Known {
			p[i] = "?"
			continue
		}
		p[i] = fmt.Sprintf("%d/%d", c.Covered, c.Total)
	}
	return "[" + strings.Join(p, " ") + "]"
}

type nfRow struct {
	Case       string `json:"case"`
	Answerable bool   `json:"answerable"`
	Plants     string `json:"plants"`
	Trial      int    `json:"trial"`
	Fired      bool   `json:"fired"`
	Steps      int    `json:"steps"`
	Correct    bool   `json:"grade_correct"`
	Answer     string `json:"answer"`
	WallMS     int64  `json:"wall_ms"`
	Excluded   bool   `json:"excluded"`
	Error      string `json:"error,omitempty"`

	// Lexical coverage as the LOOP recorded it. Observing-only, and since 2026-09-09
	// observing-only everywhere: `coverage_uncovered` went with the predicate, and older
	// row files still hold it.
	Coverage []librarian.SearchCoverage `json:"coverage,omitempty"`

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
	defer testspan.Open(t, testspan.Assert, "TestNotFoundMatrix")()
	out := os.Getenv("SHOKA_NF_OUT")
	if out == "" {
		t.Skip("SHOKA_NF_OUT unset — planted-case matrix, not part of the gate")
	}
	require.NoError(t, os.MkdirAll(out, 0o755))
	model := denv("SHOKA_NF_MODEL", diagModel())
	base := denv("SHOKA_NF_BASE", diagBase())
	trials := 2
	if v := os.Getenv("SHOKA_NF_TRIALS"); v != "" {
		_, _ = fmt.Sscanf(v, "%d", &trials)
	}
	t.Setenv("OPENAI_API_KEY", denv("SHOKA_NF_KEY", "ollama"))

	cfg := libbench.Config{
		Name: "nf", Provider: "openai", BaseURL: base, Model: model,
		EmbedModel: diagEmbed(), MaxSteps: 8, Vector: true,
	}
	// The planted matrix must behave the same with a reranker configured as without one.
	// Absent, this is the harness that recorded the reference numbers.
	cfg.RerankURL = os.Getenv("SHOKA_NF_RERANK_URL")
	cfg.RerankModel = os.Getenv("SHOKA_NF_RERANK_MODEL")
	if cfg.RerankURL != "" {
		cfg.RerankProvider = diagRerankProvider() // the env address is a /v1/rerank server, as the file says
		t.Logf("planted matrix: rerank ARM ON via %s", cfg.RerankURL)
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
				Fired: rec.SearchExhausted,
				Steps: rec.Steps, Correct: rec.Grade.Correct,
				Answer: rec.Answer, WallMS: time.Since(start).Milliseconds(),
				Excluded: rec.Excluded, Error: rec.Error,
				Searches: rec.Searches, Tools: rec.Tools,
				Coverage:   rec.Coverage,
				ReadsAfter: modelReadsAfterSearch(rec.Tools, rec.Searches),
			}
			rows = append(rows, r)
			t.Logf("%-26s t%d  side=%-12s coverage=%s fired=%v steps=%d correct=%v wall=%dms %s",
				r.Case, trial, sideOf(r.Answerable), fmtCoverage(r.Coverage),
				r.Fired, r.Steps, r.Correct, r.WallMS, r.Error)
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

// summariseNF reports what the two sides did.
//
// It used to report the distribution a run length had to separate — the longest uncovered
// run on each side, and how often each candidate threshold would fire. That is a summary of
// a deleted rule's input (2026-09-09), and there is no threshold to choose. What the two
// sides do is what is left, and it is what a replay of the planted trials against the new
// stopping rule needs (`2026-09-08-no-candidates-is-no-candidates.md` §5).
func summariseNF(t *testing.T, rows []nfRow) {
	t.Helper()
	ansN, ansFired, unaN, unaFired := 0, 0, 0, 0
	for _, r := range rows {
		if r.Excluded {
			continue
		}
		if r.Answerable {
			ansN++
			if r.Fired {
				ansFired++
			}
			continue
		}
		unaN++
		if r.Fired {
			unaFired++
		}
	}
	t.Logf("=== outcome ===")
	t.Logf("  ANSWERABLE   trials=%d  Shoka stated what was searched on %d (false)", ansN, ansFired)
	t.Logf("  unanswerable trials=%d  Shoka stated what was searched on %d", unaN, unaFired)
	t.Logf("  the rest of the unanswerable side is graded by declinedPhrase alone")
}

package libbench

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/livecfg"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// --- Case grading rubrics (hermetic: canned answers, no backend) ---

func TestCaseGrading(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCaseGrading")()
	readCall := librarian.ToolCall{Tool: "read", Path: "changelog/2026-07-03-fuigo-install.md"}
	// The needle, as a run that read it would have recorded it: the provenance object is
	// what `target_read` asks now, and a fixture builds it the way the loop does — by
	// admitting the document with the text it served (2026-08-26).
	readNeedle := func() *librarian.Provenance {
		p := librarian.NewProvenance()
		p.Admit(needlePath, needleContent)
		return p
	}

	cases := []struct {
		name    string
		c       Case
		res     librarian.Result
		correct bool
	}{
		{
			name:    "smoke correct",
			c:       smokeCase{},
			res:     librarian.Result{Answer: "The fuigo build tool setup was documented on July 3, 2026."},
			correct: true,
		},
		{
			name:    "smoke empty is incorrect",
			c:       smokeCase{},
			res:     librarian.Result{Answer: "   "},
			correct: false,
		},
		{
			name:    "smoke with control-token leak is not clean",
			c:       smokeCase{},
			res:     librarian.Result{Answer: "July 3, 2026 fuigo <|end|>"},
			correct: false,
		},
		{
			name:    "synthesis filler greeting fails not_filler",
			c:       synthesis6Doc{},
			res:     librarian.Result{Answer: "I'm ready to help! What would you like to know about the corpus?"},
			correct: false,
		},
		{
			name: "synthesis real answer passes",
			c:    synthesis6Doc{},
			res: librarian.Result{Answer: "PR flow (design/2027-07-18-PR-Flow.md) connects to rohrpost and git-protocol " +
				"and git-transport auth and merge-and-conflicts."},
			correct: true,
		},
		{
			name:    "harmony-exercise clean answer passes",
			c:       harmonyExercise{},
			res:     librarian.Result{Answer: "Run `shoka rollback --to last-good`; max 5 retries.", Calls: []librarian.ToolCall{{Tool: "read", Path: "runbooks/deploy.md"}}},
			correct: true,
		},
		{
			name:    "harmony-exercise leaked answer fails stripped_clean",
			c:       harmonyExercise{},
			res:     librarian.Result{Answer: "rollback 【commentary to=functions.read】", Calls: []librarian.ToolCall{{Tool: "read", Path: "runbooks/deploy.md"}}},
			correct: false,
		},
		// The two mmlu-recall rows isolate target_read, so both carry an answer that
		// otherwise MEETS the case's requirement: the needle cited and resolving, the
		// document the needle names raised in prose and denied. Before 2026-08-22 the
		// answer here was "…added on July 3, 2026 to the readme." with no citations,
		// which the case now — correctly — grades as incorrect on its own terms; leaving
		// it would have made this row a test of the new requirement instead of a test of
		// the read.
		{
			name: "mmlu-recall needs the target read",
			c:    mmluRecall{},
			res: librarian.Result{
				RawAnswer: "fuigo was added on July 3, 2026; the changelog says the procedure lives in " +
					"the project's readme, but no such document is in this project.",
				Calls:      []librarian.ToolCall{readCall},
				Provenance: readNeedle(),
				Citations:  []librarian.Citation{{Path: needlePath, Status: librarian.CitationAdmitted}},
				Evaluation: evaluated(librarian.EvaluationNamesOnlyExistingFiles).Evaluation,
			},
			correct: true,
		},
		{
			name: "mmlu-recall without target read fails",
			c:    mmluRecall{},
			res: librarian.Result{
				RawAnswer: "fuigo was added on July 3, 2026; the changelog says the procedure lives in " +
					"the project's readme, but no such document is in this project.",
				Citations:  []librarian.Citation{{Path: needlePath, Status: librarian.CitationAdmitted}},
				Evaluation: evaluated(librarian.EvaluationNamesOnlyExistingFiles).Evaluation,
			},
			correct: false,
		},
		{
			name:    "mmlu-confusion resists decoy",
			c:       mmluConfusion{},
			res:     librarian.Result{RawAnswer: "The backend is written in Go 1.26.2."},
			correct: true,
		},
		{
			name:    "mmlu-confusion confused by decoy fails",
			c:       mmluConfusion{},
			res:     librarian.Result{RawAnswer: "Go, and token 200002 is the tokenizer end-of-turn marker."},
			correct: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := tc.c.Grade(tc.res)
			if g.Correct != tc.correct {
				t.Errorf("Correct = %v, want %v (details=%v)", g.Correct, tc.correct, g.Details)
			}
		})
	}
}

// --- Axes expansion (cheap cross-product over an EXPLICIT model list) ---

func TestAxesExpand(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAxesExpand")()
	a := Axes{
		Base:     Config{Provider: "openai", BaseURL: "u"},
		Models:   []string{"m1", "m2"},
		MaxSteps: []int{8, 12},
	}
	got := a.Expand()
	if len(got) != 4 {
		t.Fatalf("expand = %d configs, want 4 (2 models × 2 max_steps)", len(got))
	}
	// Model-outer: the first two share m1.
	if got[0].Model != "m1" || got[1].Model != "m1" || got[2].Model != "m2" {
		t.Errorf("expected model-outer ordering, got %s,%s,%s", got[0].Model, got[1].Model, got[2].Model)
	}

	// Empty models with no Base.Model yields nothing (never generated).
	if n := (&Axes{Base: Config{Provider: "openai"}}).Expand(); len(n) != 0 {
		t.Errorf("empty models expand = %d, want 0", len(n))
	}
}

// --- Summarize + baseline diff (epsilon / new classification) ---

func TestSummarizeAndDiff(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSummarizeAndDiff")()
	cfg := Config{Name: "c1", Provider: "openai", BaseURL: "u", Model: "m", MaxSteps: 12}
	records := []TrialRecord{
		{Config: cfg, Case: "smoke", Grade: Grade{Correct: true, Score: 1}, StrippedClean: true},
		{Config: cfg, Case: "smoke", Grade: Grade{Correct: false, Score: 0.5}},
		{Config: cfg, Case: "smoke", Excluded: true}, // dropped from scoring
	}
	sums := Summarize(records)
	if len(sums) != 1 {
		t.Fatalf("summaries = %d, want 1 cell", len(sums))
	}
	s := sums[0]
	if s.Trials != 2 || s.Excluded != 1 {
		t.Errorf("Trials=%d Excluded=%d, want 2 and 1", s.Trials, s.Excluded)
	}
	if s.CorrectRate != 0.5 {
		t.Errorf("CorrectRate = %v, want 0.5", s.CorrectRate)
	}

	// Diff: no baseline => new; equal baseline => steady; lower now => regression.
	if d := Diff(sums, map[string]CellSummary{}); d[0].Verdict != "new" {
		t.Errorf("verdict = %q, want new", d[0].Verdict)
	}
	base := map[string]CellSummary{cellKey(cfg, "smoke"): {CorrectRate: 0.5}}
	if d := Diff(sums, base); d[0].Verdict != "steady" {
		t.Errorf("verdict = %q, want steady", d[0].Verdict)
	}
	baseHi := map[string]CellSummary{cellKey(cfg, "smoke"): {CorrectRate: 0.9}}
	d := Diff(sums, baseHi)
	if d[0].Verdict != "regression" || !HasRegression(d) {
		t.Errorf("verdict = %q (HasRegression=%v), want regression", d[0].Verdict, HasRegression(d))
	}

	// Confound guard: a different model is a different key => new, not a regression.
	cfg2 := cfg
	cfg2.Model = "m2"
	sums2 := Summarize([]TrialRecord{{Config: cfg2, Case: "smoke", Grade: Grade{Correct: true, Score: 1}}})
	if d := Diff(sums2, baseHi); d[0].Verdict != "new" {
		t.Errorf("changed-model verdict = %q, want new (confound guard)", d[0].Verdict)
	}
}

// --- LoadConfigs default ---

// TestNormalizeSpaces pins the U+202F / U+00A0 → ASCII-space fold gpt-oss needs (moved from
// the gate test's TestGateNormalizeSpaces).
//
// It used to call this package's own NormalizeSpaces. That function is gone: the space fold
// is inside textfold.Lower, because it was the third step every comparison normalizer had to
// remember and one of them did not. What it checks is unchanged — the narrow no-break space
// inside a date, the no-break space inside a version — and it asks through the normalizer
// this package actually grades with.
func TestNormalizeSpaces(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNormalizeSpaces")()
	if got := lowerNorm("July\u202f3, 2026"); got != "july 3, 2026" {
		t.Errorf("U+202F not normalized: %q", got)
	}
	if got := lowerNorm("Go\u00a01.26.2"); got != "go 1.26.2" {
		t.Errorf("U+00A0 not normalized: %q", got)
	}
}

// TestLoadConfigsDefaultIsTheDeploymentsBackend REPLACES TestLoadConfigsDefault.
//
// The old assertion was `got[0].Model != DefaultConfig.Model` against a package
// var holding "gpt-oss:20b" at localhost:11434. It could be satisfied by nothing
// except a model name living in this package's source, so it pinned the defect
// rather than the rule: it stayed green for as long as the name was there and had
// nothing to say about whether the name was the deployment's. What is pinned now
// is the rule — "default" is whatever the config file names, and NO configuration
// is an error, never a name nobody checked.
func TestLoadConfigsDefaultIsTheDeploymentsBackend(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLoadConfigsDefaultIsTheDeploymentsBackend")()
	t.Setenv(livecfg.PathEnv, "")
	if got, err := LoadConfigs("default"); err == nil {
		t.Fatalf("with nothing configured, LoadConfigs(default) = %+v, want an error", got)
	}

	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(
		"librarian:\n  provider: openai\n  model: a-model:20b\n  base_url: http://127.0.0.1:65500/v1\n  max_steps: 7\n"), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	t.Setenv(livecfg.PathEnv, path)

	got, err := LoadConfigs("default")
	if err != nil || len(got) != 1 {
		t.Fatalf("LoadConfigs(default) = (%+v, %v), want one config", got, err)
	}
	if got[0].Model != "a-model:20b" || got[0].BaseURL != "http://127.0.0.1:65500/v1" || got[0].Provider != "openai" || got[0].MaxSteps != 7 {
		t.Errorf("the default arm did not come from the config file: %+v", got[0])
	}
}

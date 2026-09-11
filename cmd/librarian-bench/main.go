// Command librarian-bench runs the librarian configuration-matrix bench against a
// LIVE backend and prints a side-by-side comparison. It is a standalone,
// operator-run tool — NOT part of the test suite — so it refuses to run without an
// explicit acknowledgement flag, and it preflights model presence and refuses
// (never pulls) if any configured model is absent (design §2.6).
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/sopranoworks/shoka/internal/librariansrc/backendprobe"
	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
)

func main() {
	os.Exit(run())
}

func run() int {
	configsPath := flag.String("configs", "default", "config matrix: a YAML file, or \"default\" for the single live config")
	casesCSV := flag.String("cases", "smoke", "comma-separated case names (see -list-cases)")
	trials := flag.Int("trials", 3, "trials per (config × case) cell")
	outPath := flag.String("out", "", "write the full JSON report to this path")
	failOnRegression := flag.Bool("fail-on-regression", false, "exit non-zero if any cell regresses vs the baseline")
	listCases := flag.Bool("list-cases", false, "print the available case names and exit")
	// §10 of principles/gate-test-acceptance.md: a question that failed is recorded so
	// subsequent runs ask it again. The directory holds libbench's testdata/, and the
	// default is the package's own so a run from the repository root records into the
	// file the suite loads.
	regressionDir := flag.String("regressions", "internal/librariansrc/libbench",
		"directory holding "+libbench.RegressionFile+"; a question that fails is recorded there and "+
			"loaded as an additional test case on subsequent runs. Empty disables recording.")
	recordedOn := flag.String("regression-date", "", "the date to stamp on a newly recorded failure "+
		"(YYYY-MM-DD). Required when -regressions is set: a clock reading is not a fact this "+
		"program knows better than its operator.")
	ack := flag.Bool("i-understand-this-hits-a-live-backend", false, "required: this launches real inference against a live backend")
	flag.Parse()

	if *listCases {
		names := libbench.CaseNames()
		sort.Strings(names)
		for _, n := range names {
			fmt.Println(n)
		}
		return 0
	}

	// Refusal 1: the explicit acknowledgement.
	if !*ack {
		fmt.Fprintln(os.Stderr, "refusing to run: this hits a live LLM backend and can be slow.")
		fmt.Fprintln(os.Stderr, "re-run with --i-understand-this-hits-a-live-backend once you have a backend up.")
		return 2
	}

	configs, err := libbench.LoadConfigs(*configsPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "config error:", err)
		return 1
	}
	cases, err := resolveCases(*casesCSV)
	if err != nil {
		fmt.Fprintln(os.Stderr, "case error:", err)
		return 1
	}

	ctx := context.Background()

	// Refusal 2: model-presence preflight — never pulls.
	if code := preflight(ctx, configs); code != 0 {
		return code
	}

	// Refusal 3: no bearer token. The SDK reads it from the environment, Shoka
	// never handles one, and this bench no longer INVENTS one — it used to set
	// OPENAI_API_KEY="bench" over whatever the operator had exported, which is a
	// value written into source that reaches a live request.
	//
	// It sits AFTER the presence preflight deliberately: the preflight only lists a
	// backend's models, which needs no token, and the absent-model refusal (exit 3)
	// is the more specific answer when both are true. Exit 4 is its own code so a
	// caller can tell the two apart.
	if os.Getenv("OPENAI_API_KEY") == "" {
		fmt.Fprintln(os.Stderr, "refusing to run: OPENAI_API_KEY is unset.")
		fmt.Fprintln(os.Stderr, "the SDK reads the key from the environment; export a real key, or the placeholder your local backend ignores.")
		return 4
	}

	// Probe the effective context window once per distinct model, and stamp it onto
	// every config that uses that model.
	probeEffectiveCtx(ctx, configs)

	// The regression file's date is the operator's, and it is demanded here rather than
	// at flag time so that the refusals above — an absent model, a missing token — keep
	// their own exit codes and are reported for what they are.
	if *regressionDir != "" && strings.TrimSpace(*recordedOn) == "" {
		fmt.Fprintln(os.Stderr, "-regression-date is required when -regressions is set: a recorded "+
			"failure carries the day it was seen, and a clock reading is not a fact this program "+
			"knows better than its operator. Pass -regression-date=YYYY-MM-DD, or -regressions= to "+
			"run without recording.")
		return 1
	}

	// Run the matrix (model-outer ordering comes from LoadConfigs/Axes.Expand).
	var records []libbench.TrialRecord
	for _, cfg := range configs {
		for _, c := range cases {
			for i := 0; i < *trials; i++ {
				fmt.Fprintf(os.Stderr, "run: %s × %s trial %d/%d\n", cfg.Name, c.Name(), i+1, *trials)
				rec := libbench.RunTrial(ctx, cfg, c)
				rec.Trial = i
				// State the fixture this trial actually ran on, per trial: how many
				// documents were written and a hash over their contents. A result whose
				// corpus is not stated is not interpretable, and until the 2026-08-21
				// directive the mixed corpus could come back 20 documents short without
				// anything saying so.
				fmt.Fprintf(os.Stderr, "    %s excluded=%v\n", rec.Corpus, rec.Excluded)
				// The question this trial asked, and the seed it was drawn with, so the
				// run says what it asked rather than what the case is called.
				fmt.Fprintf(os.Stderr, "    asked %q (seed %d from %s)\n",
					rec.Question, rec.QuestionSeed, rec.QuestionSeedFrom)
				// A question that failed becomes a permanent member of its case's
				// family. Only a trial that RAN counts: an excluded trial says nothing
				// about the question, and recording it would fill the file with the
				// backend's bad afternoons.
				if *regressionDir != "" && !rec.Excluded && !rec.Grade.Correct {
					f := libbench.FailedQuestion{
						Case: c.Name(), Question: rec.Question, Seed: rec.QuestionSeed,
						FirstSeen: *recordedOn, Failed: libbench.FailedElements(rec.Grade),
					}
					added, rErr := libbench.RecordRegression(*regressionDir, f)
					switch {
					case rErr != nil:
						fmt.Fprintln(os.Stderr, "    regression file:", rErr)
					case added:
						fmt.Fprintf(os.Stderr, "    RECORDED as a regression test case: %v\n", f.Failed)
					}
				}
				records = append(records, rec)
			}
		}
	}

	summaries := libbench.Summarize(records)
	baseline, err := libbench.LoadBaseline()
	if err != nil {
		fmt.Fprintln(os.Stderr, "baseline error:", err)
		return 1
	}
	diff := libbench.Diff(summaries, baseline)

	fmt.Print("\n## Summary\n\n")
	fmt.Println(libbench.RenderSummary(summaries))
	fmt.Print("\n## Baseline diff\n\n")
	fmt.Println(libbench.RenderDiff(diff))

	if *outPath != "" {
		report := libbench.Report{Summaries: summaries, Diff: diff, Trials: records}
		data, _ := json.MarshalIndent(report, "", "  ")
		if err := os.WriteFile(*outPath, data, 0o644); err != nil {
			fmt.Fprintln(os.Stderr, "write out:", err)
			return 1
		}
		fmt.Fprintln(os.Stderr, "wrote", *outPath)
	}

	if *failOnRegression && libbench.HasRegression(diff) {
		fmt.Fprintln(os.Stderr, "regression detected vs baseline")
		return 4
	}
	return 0
}

func resolveCases(csv string) ([]libbench.Case, error) {
	var out []libbench.Case
	for _, name := range strings.Split(csv, ",") {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		c, ok := libbench.Cases[name]
		if !ok {
			return nil, fmt.Errorf("unknown case %q (see -list-cases)", name)
		}
		out = append(out, c)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no cases selected")
	}
	return out, nil
}

// preflight confirms every distinct chat model (and any embed model) is already
// present on its backend. It NEVER pulls; an absent model is a loud refusal (3).
func preflight(ctx context.Context, configs []libbench.Config) int {
	// DERIVED. This asks each backend to LIST what it already holds — a catalogue read, not
	// a generation — so it is bounded by the round trip and not by a model. The slowest HTTP
	// round trip ever measured against a live Shoka server on this machine is 35.363ms
	// (2026-09-11, 51 trips); ten seconds is 283 times it, and it is deliberately far below
	// one model round trip's own ceiling (pkg/librarian/livecfg's DefaultRequestTimeout,
	// 90s) because a backend that cannot answer a list in ten seconds will not answer a
	// question in ninety, and the refusal should be loud and early.
	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	var missing []string
	checked := map[string]bool{}
	check := func(baseURL, model string) {
		if model == "" {
			return
		}
		key := baseURL + "|" + model
		if checked[key] {
			return
		}
		checked[key] = true
		present, err := backendprobe.ModelPresent(pctx, baseURL, model)
		if err != nil {
			missing = append(missing, fmt.Sprintf("%s @ %s (backend error: %v)", model, baseURL, err))
			return
		}
		if !present {
			missing = append(missing, fmt.Sprintf("%s @ %s", model, baseURL))
		}
	}
	for _, c := range configs {
		check(c.BaseURL, c.Model)
		if c.Vector {
			check(c.BaseURL, c.EmbedModel)
		}
	}
	if len(missing) > 0 {
		fmt.Fprintln(os.Stderr, "refusing to run: these models are not present on the backend (the bench never pulls):")
		for _, m := range missing {
			fmt.Fprintln(os.Stderr, "  -", m)
		}
		fmt.Fprintln(os.Stderr, "pull/load them yourself, or adjust --configs.")
		return 3
	}
	return 0
}

// probeEffectiveCtx measures the effective context window once per distinct model
// and records it on every config that uses that model.
func probeEffectiveCtx(ctx context.Context, configs []libbench.Config) {
	// DERIVED from the per-request ceiling. Probing an effective context window sends real
	// prompts to a real model, so each probe is bounded by what one model round trip is
	// bounded by: `librarian.request_timeout`, resolved to pkg/librarian/livecfg's
	// DefaultRequestTimeout (90s). Sixty seconds is two thirds of one ceiling, which is
	// deliberate — the probe is a preflight and must not be able to spend longer than a real
	// question would before it gives up and leaves the window unmeasured.
	pctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	cache := map[string]int{}
	for i := range configs {
		key := configs[i].BaseURL + "|" + configs[i].Model
		if v, ok := cache[key]; ok {
			configs[i].EffectiveCtx = v
			continue
		}
		probe, err := backendprobe.ProbeContextWindow(pctx, configs[i].BaseURL, configs[i].Model)
		v := 0
		if err == nil {
			v = probe.ReportedPromptTokens
		}
		cache[key] = v
		configs[i].EffectiveCtx = v
	}
}

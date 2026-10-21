// gate-reliability runs the existing gate/E2E tests across all LM Studio
// models with automated load/unload, multiple repetitions, and multiple rounds.
//
// For each round × model: load model, run each test N times (separate processes
// to bypass the atomic.Bool once-per-process guard), record pass/fail + raw
// control token leak status, unload model. Print per-model and per-test tables.
package main

// WHERE THE WAIT IN THIS FILE COMES FROM.
//
// DERIVED from the per-request ceiling, counted in ceilings. One model round trip is capped
// by `librarian.request_timeout`, resolved to pkg/librarian/livecfg's DefaultRequestTimeout
// (90 s — derived from the caller's patience, not the model's speed). This gate's budget is
// a small multiple of that: a run that has spent several consecutive full ceilings is not a
// slow model but one that has stopped answering, and manifest/never.md's *Stopping* forbids
// raising a gate's budget to find out which.

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const (
	repsPerRun = 5
	rounds     = 10
)

// lmsBaseURL addresses the LM Studio server this program DRIVES. It is a flag
// rather than a constant, but it is deliberately NOT read from the deployment's
// librarian config: livecfg names the ONE backend the product uses, and this
// program's whole purpose is to point the gates at a series of OTHER models,
// loading and unloading each. The address here is the address of the tool being
// driven, not a claim about what the deployment runs.
var lmsBaseURL = flag.String("lms", "http://localhost:1234", "LM Studio REST address (this program drives its load/unload API)")

type testSpec struct {
	Name    string
	Package string
}

// tests is the sweep's table. Every name in it MUST exist: preflight refuses to
// start otherwise, and each individual run must additionally produce evidence
// that the named test executed (see readRun).
//
// A third row stood here until 2026-08-20: TestLibrarianGate_Scale, the 820-file
// MMLU-scale production-path gate added in 28454ab (2026-07-08) and DELETED in
// 4f8e585 (2026-07-25) when the three harnesses were folded into libbench — its
// corpus became bench cases driven by cmd/librarian-bench, not a Go test. The row
// was never updated. `go test -run` on a pattern that matches nothing exits 0, and
// this driver read any zero exit as a pass, so a third of every sweep since
// 2026-07-25 was recorded as PASSED having executed nothing.
//
// The row is removed rather than repointed: no test at that scale exists, and
// inventing one to match a name is how a table gets to lie in the other direction.
// (The 41-category corpus it used survives, unreferenced, at
// internal/librariansrc/libbench/corpus.go:29 — the only trace left.)
var tests = []testSpec{
	{"TestLibrarianGate_ProductionPath", "./internal/librariansrc/"},
	{"TestLibrarianE2E_MCP", "./tests/"},
}

type lmsModel struct {
	Key          string   `json:"key"`
	Type         string   `json:"type"`
	DisplayName  string   `json:"display_name"`
	Capabilities *lmsCaps `json:"capabilities"`
}

type lmsCaps struct {
	TrainedForToolUse bool `json:"trained_for_tool_use"`
}

type lmsModelsResponse struct {
	Models []lmsModel `json:"models"`
}

type runResult struct {
	Round    int
	Rep      int
	Model    string
	Test     string
	Passed   bool
	Skipped  bool
	NoRun    bool
	RawLeak  bool
	Duration time.Duration
	Detail   string
}

// ackLoads is the acknowledgement this program demands. It loads and unloads models on the LM
// Studio server it is pointed at - evicting whatever that server was holding - so it does not
// run on a default address by accident.
var ackLoads = flag.Bool("i-understand-this-loads-and-unloads-models", false,
	"required: this program lists, loads and unloads models on the LM Studio server at -lms")

// ackRefusal is what the program says when the acknowledgement is missing, empty when given.
func ackRefusal(ack bool) string {
	if ack {
		return ""
	}
	return "refusing to run: this lists, loads and unloads models on the LM Studio server at -lms, " +
		"which evicts whatever it was holding. Re-run with -i-understand-this-loads-and-unloads-models " +
		"once that server is yours to sweep."
}

func main() {
	flag.Parse()
	if msg := ackRefusal(*ackLoads); msg != "" {
		fmt.Fprintln(os.Stderr, msg)
		os.Exit(2)
	}

	// open.md item GJ: listModels/loadModel/unloadModel talk to LM Studio's control API
	// with no context at all — not bounded by a duration (a models/load legitimately
	// takes minutes, and no number here is derived from anything measured) but at least
	// reachable by an operator's own interrupt, which nothing reached before this ctx
	// existed. SIGINT/SIGTERM now cancel an in-flight control-API request cleanly
	// instead of leaving the process deaf to everything but SIGKILL.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Preflight: every name in the table must exist. This is the structural half
	// of the 2026-08-20 defect — a row naming a deleted test — and it is caught
	// once, before the sweep, rather than 3000 invocations later in a summary that
	// looked green.
	if err := preflightTests(tests); err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		os.Exit(5)
	}

	models, err := listModels(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to query LM Studio: %v\n", err)
		os.Exit(1)
	}

	var candidates []lmsModel
	for _, m := range models {
		if m.Type != "llm" && m.Type != "" {
			if m.Type == "embedding" {
				continue
			}
		}
		if m.Type == "embedding" {
			continue
		}
		if m.Capabilities == nil || !m.Capabilities.TrainedForToolUse {
			continue
		}
		candidates = append(candidates, m)
	}

	if len(candidates) == 0 {
		fmt.Fprintln(os.Stderr, "No tool-use-capable LLM models found")
		os.Exit(1)
	}

	fmt.Printf("Models: %d | Tests: %d | Reps/run: %d | Rounds: %d\n", len(candidates), len(tests), repsPerRun, rounds)
	fmt.Printf("Total test invocations: %d\n\n", len(candidates)*len(tests)*repsPerRun*rounds)
	for _, m := range candidates {
		fmt.Printf("  - %s\n", m.Key)
	}
	for _, t := range tests {
		fmt.Printf("  - %s (%s)\n", t.Name, t.Package)
	}
	fmt.Println()

	var allResults []runResult

	for round := 1; round <= rounds; round++ {
		fmt.Printf("══════ Round %d/%d ══════\n", round, rounds)

		for _, m := range candidates {
			fmt.Printf("  ▸ %s: loading...", m.Key)
			if err := loadModel(ctx, m.Key); err != nil {
				fmt.Printf(" FAILED: %v\n", err)
				for _, t := range tests {
					for rep := 1; rep <= repsPerRun; rep++ {
						allResults = append(allResults, runResult{
							Round: round, Rep: rep, Model: m.Key, Test: t.Name,
							Detail: fmt.Sprintf("load failed: %v", err),
						})
					}
				}
				continue
			}
			fmt.Print(" OK, warming up...")
			if err := warmupModel(m.Key); err != nil {
				fmt.Printf(" WARN: %v\n", err)
			} else {
				fmt.Print(" ready\n")
			}

			for _, t := range tests {
				for rep := 1; rep <= repsPerRun; rep++ {
					r := runTest(round, rep, m.Key, t)
					allResults = append(allResults, r)

					mark := "✓"
					switch {
					case r.NoRun:
						mark = "‼"
					case r.Skipped:
						mark = "⊘"
					case !r.Passed:
						mark = "✗"
					}
					leak := ""
					if r.RawLeak {
						leak = " LEAK"
					}
					fmt.Printf("    %s r%d.%d %s %s%s\n", mark, round, rep, t.Name, r.Duration.Round(time.Millisecond), leak)
				}
			}

			fmt.Printf("  ▸ %s: unloading...", m.Key)
			if err := unloadModel(ctx, m.Key); err != nil {
				fmt.Printf(" WARN: %v\n", err)
			} else {
				fmt.Print(" OK\n")
			}
		}
		fmt.Println()
	}

	printSummary(allResults, candidates)
}

// writeSweepConfig writes a throwaway Shoka config naming the model this round is
// sweeping, and returns its path. It is the only place in this program that
// composes a librarian block, and it composes it in the config file's own shape so
// the subprocess resolves it exactly as the server would.
func writeSweepConfig(model string) (string, error) {
	dir, err := os.MkdirTemp("", "gate-reliability-")
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, "config.yaml")
	body := fmt.Sprintf("librarian:\n  provider: openai\n  base_url: %q\n  model: %q\n  max_steps: 12\n", *lmsBaseURL+"/v1", model)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	return path, nil
}

func runTest(round, rep int, model string, t testSpec) runResult {
	r := runResult{
		Round: round,
		Rep:   rep,
		Model: model,
		Test:  t.Name,
	}

	start := time.Now()

	// The gates read provider, endpoint and model out of a config FILE, so the
	// sweep hands each subprocess a config file naming the model of this round
	// rather than a pair of per-field environment variables. That is the same one
	// knob the deployment uses; there is no second way in.
	//
	// The API key still comes from the inherited environment: Shoka never handles a
	// key, so neither does this.
	cfgPath, cerr := writeSweepConfig(model)
	if cerr != nil {
		r.Passed = false
		r.Detail = "write sweep config: " + cerr.Error()
		return r
	}
	defer func() { _ = os.RemoveAll(filepath.Dir(cfgPath)) }()

	// BOUNDED. DERIVED from the two costs this command actually has: the child's own
	// -timeout below is 600s, and the build in front of it was measured at 16.38 s against an
	// empty GOCACHE on 2026-09-11 (bounded at two minutes everywhere else in this tree). The
	// parent's bound is the sum and must exceed it, or it would kill the child before the
	// child's own timeout could print the goroutine dump that says WHERE it hung — which is
	// the whole reason the child carries one.
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "test", t.Package,
		"-run", "^"+t.Name+"$",
		"-v", "-count=1", "-timeout=600s")
	cmd.Env = append(os.Environ(), "SHOKA_CONFIG="+cfgPath)

	out, err := cmd.CombinedOutput()
	r.Duration = time.Since(start)
	output := string(out)

	if strings.Contains(output, "GATE_RAW_LEAK=true") {
		r.RawLeak = true
	}

	v := readRun(t.Name, output, err == nil)
	r.Passed, r.Skipped, r.NoRun, r.Detail = v.Passed, v.Skipped, v.NoRun, v.Detail
	return r
}

// runVerdict is the reading of ONE `go test -v -run ^Name$ pkg` invocation.
//
// Exactly one of Passed / Skipped / NoRun / (none of them = failed) holds.
type runVerdict struct {
	Passed  bool
	Skipped bool
	// NoRun means the process exited 0 and the named test never executed. This is
	// not a pass and it is not a skip: it is the absence of a measurement, and
	// before 2026-08-20 it was silently the first of those.
	NoRun  bool
	Detail string
}

// readRun interprets a `go test -v` run of a single named test.
//
// # Why an exit code is not enough
//
// `go test -run` on a pattern that matches nothing prints "no tests to run" and
// exits 0. Every zero exit therefore has two meanings — "the test passed" and
// "there was no test" — and this driver spent from 2026-07-25 to 2026-08-20
// reading the second as the first for one of its three rows. Under -v the
// distinction is deterministic: the testing package emits a "--- PASS/FAIL/SKIP:
// <Name>" line at column 0 for the top-level test it ran, and emits nothing at
// all when it ran nothing. That line IS the evidence, and its absence with a zero
// exit is NoRun.
//
// A SKIP is reported as a skip, never folded into Passed: this whole program
// exists to count what was confirmed, and a skip confirms nothing.
func readRun(name, output string, exitOK bool) runVerdict {
	// Top-level result lines are at column 0; subtests are indented, so a prefix
	// match on a line start distinguishes "--- PASS: TestX" from
	// "    --- PASS: TestX/Sub".
	result := ""
	for _, line := range strings.Split(output, "\n") {
		for _, kind := range []string{"PASS", "FAIL", "SKIP"} {
			if strings.HasPrefix(line, "--- "+kind+": "+name+" ") || line == "--- "+kind+": "+name {
				result = kind
			}
		}
	}

	switch {
	case result == "SKIP":
		return runVerdict{Skipped: true, Detail: firstLineContaining(output, "--- SKIP: "+name)}
	case result == "PASS" && exitOK:
		return runVerdict{Passed: true}
	case result == "":
		if exitOK {
			return runVerdict{NoRun: true, Detail: "NO EVIDENCE THE TEST RAN: `go test -v -run ^" + name +
				"$` exited 0 without emitting a result line for it (unmatched -run pattern, or a test that " +
				"no longer exists)"}
		}
		return runVerdict{Detail: failDetail(output)}
	default:
		return runVerdict{Detail: failDetail(output)}
	}
}

func failDetail(output string) string {
	lines := strings.Split(strings.TrimSpace(output), "\n")
	for _, line := range lines {
		if strings.Contains(line, "GATE FAIL") || strings.Contains(line, "FAIL") {
			return strings.TrimSpace(line)
		}
	}
	if len(lines) > 0 {
		return lines[len(lines)-1]
	}
	return ""
}

func firstLineContaining(output, needle string) string {
	for _, line := range strings.Split(output, "\n") {
		if strings.Contains(line, needle) {
			return strings.TrimSpace(line)
		}
	}
	return ""
}

// preflightTests refuses to start a sweep whose table names a test that does not
// exist. `go test -list` compiles the package's test binary and prints the test
// names it contains, running none of them.
func preflightTests(specs []testSpec) error {
	byPkg := map[string][]string{}
	for _, s := range specs {
		byPkg[s.Package] = append(byPkg[s.Package], s.Name)
	}
	for pkg, want := range byPkg {
		// BOUNDED. -list compiles the package and runs nothing, so its cost is a build's:
		// 16.38 s measured against an empty GOCACHE on this machine on 2026-09-11, four times
		// that is 65.5 s, and the constant is the next whole minute above it.
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		out, err := exec.CommandContext(ctx, "go", "test", pkg, "-list", ".*").CombinedOutput()
		cancel()
		if err != nil {
			return fmt.Errorf("preflight: go test %s -list: %v\n%s", pkg, err, out)
		}
		have := map[string]bool{}
		for _, n := range namesFromList(string(out)) {
			have[n] = true
		}
		for _, n := range want {
			if !have[n] {
				return fmt.Errorf("preflight: %s names %s, which does not exist in %s.\n"+
					"A `go test -run` pattern that matches nothing exits 0, so this row would be recorded as "+
					"PASSED having executed nothing. Point the row at a real test or remove it; do not add a "+
					"test to match the name.", "the sweep table", n, pkg)
			}
		}
	}
	return nil
}

// namesFromList extracts test names from `go test -list` output, which prints one
// name per line followed by the usual "ok <pkg> <time>" summary.
func namesFromList(output string) []string {
	var names []string
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "ok ") || strings.HasPrefix(line, "?") ||
			strings.HasPrefix(line, "FAIL") || strings.HasPrefix(line, "---") {
			continue
		}
		if strings.HasPrefix(line, "Test") || strings.HasPrefix(line, "Benchmark") ||
			strings.HasPrefix(line, "Example") || strings.HasPrefix(line, "Fuzz") {
			names = append(names, line)
		}
	}
	return names
}

func printSummary(results []runResult, models []lmsModel) {
	fmt.Println("\n╔═══════════════════════════════════════════════════════════════════════════════════════════════╗")
	fmt.Println("║                              RELIABILITY SUMMARY                                            ║")
	fmt.Println("╚═══════════════════════════════════════════════════════════════════════════════════════════════╝")
	fmt.Println()

	type modelTestKey struct {
		Model, Test string
	}
	type stats struct {
		Total, Passed, Failed, Skipped, NoRun, Leaked int
	}

	byModelTest := make(map[modelTestKey]*stats)
	byModel := make(map[string]*stats)

	for _, r := range results {
		mt := modelTestKey{r.Model, r.Test}
		if byModelTest[mt] == nil {
			byModelTest[mt] = &stats{}
		}
		if byModel[r.Model] == nil {
			byModel[r.Model] = &stats{}
		}
		s := byModelTest[mt]
		ms := byModel[r.Model]
		s.Total++
		ms.Total++
		switch {
		case r.NoRun:
			// Counted as a failure of the ROUND, and counted separately as well: a
			// sweep that measured nothing must not be able to report a percentage.
			s.NoRun++
			ms.NoRun++
			s.Failed++
			ms.Failed++
		case r.Skipped:
			s.Skipped++
			ms.Skipped++
		case r.Passed:
			s.Passed++
			ms.Passed++
		default:
			s.Failed++
			ms.Failed++
		}
		if r.RawLeak {
			s.Leaked++
			ms.Leaked++
		}
	}

	// Per-model × test table
	fmt.Println("Per model × test:")
	fmt.Println("┌──────────────────────────────────────────────┬────────────────────────────────────┬──────┬──────┬──────┬──────┐")
	fmt.Println("│ Model                                        │ Test                               │ Pass │ Fail │ Skip │ Leak │")
	fmt.Println("├──────────────────────────────────────────────┼────────────────────────────────────┼──────┼──────┼──────┼──────┤")

	for _, m := range models {
		for _, t := range tests {
			s := byModelTest[modelTestKey{m.Key, t.Name}]
			if s == nil {
				continue
			}
			mName := m.Key
			if len(mName) > 44 {
				mName = mName[:41] + "..."
			}
			tName := t.Name
			if len(tName) > 34 {
				tName = tName[:31] + "..."
			}
			fmt.Printf("│ %-44s │ %-34s │ %4d │ %4d │ %4d │ %4d │\n",
				mName, tName, s.Passed, s.Failed, s.Skipped, s.Leaked)
		}
	}
	fmt.Println("└──────────────────────────────────────────────┴────────────────────────────────────┴──────┴──────┴──────┴──────┘")

	// Per-model aggregate
	fmt.Println("\nPer model (aggregate):")
	fmt.Println("┌──────────────────────────────────────────────┬───────┬──────┬──────┬──────┬──────┬──────────┐")
	fmt.Println("│ Model                                        │ Total │ Pass │ Fail │ Skip │ Leak │ Pass %   │")
	fmt.Println("├──────────────────────────────────────────────┼───────┼──────┼──────┼──────┼──────┼──────────┤")

	for _, m := range models {
		s := byModel[m.Key]
		if s == nil {
			continue
		}
		mName := m.Key
		if len(mName) > 44 {
			mName = mName[:41] + "..."
		}
		effective := s.Passed + s.Failed
		pct := 0.0
		if effective > 0 {
			pct = float64(s.Passed) / float64(effective) * 100
		}
		fmt.Printf("│ %-44s │ %5d │ %4d │ %4d │ %4d │ %4d │ %6.1f%%  │\n",
			mName, s.Total, s.Passed, s.Failed, s.Skipped, s.Leaked, pct)
	}
	fmt.Println("└──────────────────────────────────────────────┴───────┴──────┴──────┴──────┴──────┴──────────┘")

	// Runs that measured nothing. This is printed BEFORE the failures and with its
	// own banner because it is a defect in the sweep rather than in a model: a row
	// that produces these is not testing what its name says.
	var norun []runResult
	for _, r := range results {
		if r.NoRun {
			norun = append(norun, r)
		}
	}
	if len(norun) > 0 {
		fmt.Printf("\n‼ RUNS THAT EXECUTED NOTHING (%d) — these are NOT passes:\n", len(norun))
		seen := map[string]bool{}
		for _, r := range norun {
			if seen[r.Test] {
				continue
			}
			seen[r.Test] = true
			fmt.Printf("  %-34s %s\n", r.Test, r.Detail)
		}
	}

	// Failures detail
	var failures []runResult
	for _, r := range results {
		if !r.Passed && !r.Skipped {
			failures = append(failures, r)
		}
	}
	if len(failures) > 0 {
		fmt.Printf("\nFailures (%d, including the %d that executed nothing):\n", len(failures), len(norun))
		for _, f := range failures {
			detail := f.Detail
			if len(detail) > 100 {
				detail = detail[:100] + "..."
			}
			fmt.Printf("  r%d.%d %-40s %-34s %s\n", f.Round, f.Rep, f.Model, f.Test, detail)
		}
	}

	// Leaks detail
	var leaks []runResult
	for _, r := range results {
		if r.RawLeak {
			leaks = append(leaks, r)
		}
	}
	if len(leaks) > 0 {
		fmt.Printf("\nRaw control token leaks (%d):\n", len(leaks))
		for _, l := range leaks {
			fmt.Printf("  r%d.%d %-40s %s\n", l.Round, l.Rep, l.Model, l.Test)
		}
	} else {
		fmt.Println("\nNo raw control token leaks detected.")
	}
}

// --- LM Studio API ---

func listModels(ctx context.Context) ([]lmsModel, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, *lmsBaseURL+"/api/v1/models", nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	var data lmsModelsResponse
	if err := json.Unmarshal(body, &data); err != nil {
		return nil, err
	}
	return data.Models, nil
}

func warmupModel(key string) error {
	payload, _ := json.Marshal(map[string]any{
		"model":                 key,
		"messages":              []map[string]string{{"role": "user", "content": "Say hello."}},
		"max_completion_tokens": 16,
	})
	client := &http.Client{Timeout: 60 * time.Second}
	resp, err := client.Post(*lmsBaseURL+"/v1/chat/completions", "application/json", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}

func loadModel(ctx context.Context, key string) error {
	payload, _ := json.Marshal(map[string]string{"model": key})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, *lmsBaseURL+"/api/v1/models/load", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(body))
	}
	var result struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return fmt.Errorf("parse: %w", err)
	}
	if result.Status != "loaded" {
		return fmt.Errorf("status: %s", result.Status)
	}
	return nil
}

func unloadModel(ctx context.Context, key string) error {
	payload, _ := json.Marshal(map[string]string{"instance_id": key})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, *lmsBaseURL+"/api/v1/models/unload", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(body))
	}
	return nil
}

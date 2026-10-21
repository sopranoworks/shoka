// gate-multimodel automates multi-model gate testing via LM Studio's load/unload API.
//
// For each tool-use-capable LLM in LM Studio, it: loads the model, runs all
// gate assertions (non-empty answer, no control tokens, target file found),
// records pass/fail, and unloads. Outputs a summary table.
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
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"

	"github.com/sopranoworks/shoka/pkg/librarian/chatleak"
)

const gateQuestion = "When was the build tool's setup procedure added to the project documentation?"

// lmsBaseURL addresses the LM Studio server this program DRIVES. As in
// gate-reliability it is a flag and is deliberately not read from the deployment's
// librarian config: this program exists to load and sweep models OTHER than the
// configured one, so the deployment's backend is not its subject.
var lmsBaseURL = flag.String("lms", "http://localhost:1234", "LM Studio REST address (this program drives its load/unload API)")

func openaiBase() string { return *lmsBaseURL + "/v1" }

// The control-token question is chatleak's. This file declared its own copy of the
// regexp — a third one, after loop.go's and libbench's — and it survived the 2026-08-28
// sweep that removed the second, because that sweep looked in the packages it was already
// editing. It is asked, not spelled, now.

// lmsModel is a model entry from the LM Studio /api/v1/models response.
type lmsModel struct {
	Key             string   `json:"key"`
	Type            string   `json:"type"`
	DisplayName     string   `json:"display_name"`
	LoadedInstances []any    `json:"loaded_instances"`
	Capabilities    *lmsCaps `json:"capabilities"`
}

type lmsCaps struct {
	TrainedForToolUse bool `json:"trained_for_tool_use"`
}

type lmsModelsResponse struct {
	Models []lmsModel `json:"models"`
}

// gateResult records the outcome for one model.
type gateResult struct {
	Model         string
	DisplayName   string
	NonEmpty      bool
	NoCtrlTokens  bool // post-strip answer has no control tokens (always true after strip)
	RawLeak       bool // raw answer contained control tokens before stripping
	TargetFound   bool
	Error         string
	AnswerPreview string
	Duration      time.Duration
}

func (r gateResult) pass() bool {
	return r.Error == "" && r.NonEmpty && r.NoCtrlTokens && r.TargetFound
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
	if os.Getenv("OPENAI_API_KEY") == "" {
		fmt.Fprintln(os.Stderr, "refusing to run: OPENAI_API_KEY is unset.")
		fmt.Fprintln(os.Stderr, "the SDK reads the key from the environment; export a real key, or the placeholder your local backend ignores.")
		os.Exit(2)
	}
	models, err := listModels(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to query LM Studio: %v\n", err)
		os.Exit(1)
	}

	var candidates []lmsModel
	for _, m := range models {
		if m.Type != "llm" {
			continue
		}
		if m.Capabilities == nil || !m.Capabilities.TrainedForToolUse {
			continue
		}
		candidates = append(candidates, m)
	}

	if len(candidates) == 0 {
		fmt.Fprintln(os.Stderr, "No tool-use-capable LLM models found in LM Studio")
		os.Exit(1)
	}

	fmt.Printf("Found %d tool-use-capable models:\n", len(candidates))
	for _, m := range candidates {
		fmt.Printf("  - %s (%s)\n", m.Key, m.DisplayName)
	}
	fmt.Println()

	root, err := os.MkdirTemp("", "gate-multimodel-*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to create temp dir: %v\n", err)
		os.Exit(1)
	}
	defer os.RemoveAll(root)

	fmt.Print("Downloading MMLU corpus...")
	count, err := downloadMMLUCorpus(root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "\nFailed to download corpus: %v\n", err)
		os.Exit(1)
	}

	targetPath := "changelog/2026-07-03-fuigo-install.md"
	if err := os.MkdirAll(filepath.Join(root, "changelog"), 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "mkdir changelog: %v\n", err)
		os.Exit(1)
	}
	if err := os.WriteFile(filepath.Join(root, targetPath),
		[]byte("# Build Tool Installation\n\n"+
			"fuigo installation was added to README.md on July 3, 2026.\n\n"+
			"The setup procedure for the build tool is now documented in the\n"+
			"project's main README file, including prerequisites, installation\n"+
			"steps, and configuration options.\n"), 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "write target: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf(" %d files + 1 target ready.\n\n", count)

	var results []gateResult

	for i, m := range candidates {
		fmt.Printf("━━━ [%d/%d] %s (%s) ━━━\n", i+1, len(candidates), m.Key, m.DisplayName)

		fmt.Printf("  Loading model...")
		if err := loadModel(ctx, m.Key); err != nil {
			fmt.Printf(" FAILED: %v\n\n", err)
			results = append(results, gateResult{
				Model:       m.Key,
				DisplayName: m.DisplayName,
				Error:       fmt.Sprintf("load failed: %v", err),
			})
			continue
		}
		fmt.Println(" OK")

		fmt.Printf("  Running gate test...")
		result := runGate(root, m.Key, m.DisplayName)
		results = append(results, result)

		if result.Error != "" {
			fmt.Printf(" ERROR: %s\n", result.Error)
		} else if result.pass() {
			fmt.Printf(" PASS (%s)\n", result.Duration.Round(time.Millisecond))
		} else {
			fmt.Printf(" FAIL (%s)\n", result.Duration.Round(time.Millisecond))
			if !result.NonEmpty {
				fmt.Println("    ✗ empty answer")
			}
			if !result.NoCtrlTokens {
				fmt.Println("    ✗ control tokens in stripped answer")
			}
			if !result.TargetFound {
				fmt.Println("    ✗ target file not found")
			}
		}
		if result.RawLeak {
			fmt.Println("  ⚠ raw answer contained control tokens (stripped before final answer)")
		}
		if result.AnswerPreview != "" {
			fmt.Printf("  Answer: %s\n", result.AnswerPreview)
		}

		fmt.Printf("  Unloading model...")
		if err := unloadModel(ctx, m.Key); err != nil {
			fmt.Printf(" WARN: %v\n", err)
		} else {
			fmt.Println(" OK")
		}
		fmt.Println()
	}

	printSummary(results)
}

func runGate(root, modelKey, displayName string) gateResult {
	start := time.Now()
	r := gateResult{
		Model:       modelKey,
		DisplayName: displayName,
	}

	client, err := llm.NewClient(llm.LLMConfig{
		Provider: llm.ProviderOpenAI,
		BaseURL:  openaiBase(),
		Model:    modelKey,
	})
	if err != nil {
		r.Error = fmt.Sprintf("NewClient: %v", err)
		r.Duration = time.Since(start)
		return r
	}

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	lib := librarian.New(client, 0).WithLogger(logger)

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Second)
	defer cancel()

	res, err := lib.Ask(ctx, librarian.Request{
		Question: gateQuestion,
		Root:     root,
	})
	r.Duration = time.Since(start)
	// An empty answer is a MEASUREMENT, not an aborted run: r.NonEmpty below is one
	// of the criteria this gate scores, so it must be allowed to record false rather
	// than short-circuit into r.Error and vanish from the results (2026-07-31, when
	// the empty answer became an error instead of a silent success).
	if err != nil && !errors.Is(err, librarian.ErrEmptySynthesis) {
		r.Error = fmt.Sprintf("Ask: %v", err)
		return r
	}

	// This program is a BINARY driven over whatever models LM Studio reports
	// loadable — the whole point is sweeping a set nothing here names in advance
	// — so neither ladder.yaml (rows are single test functions with a declared
	// endpoint) nor calibration.yaml (entries are single-model-pinned test
	// functions or rubric elements) can register it: there is no single "the
	// model" for either registry's schema to hold (open.md item BF; see
	// calibration.yaml's own header for the same statement, so a reader finds
	// it from either side). What IS fixed, and worth naming, is the PATTERN
	// catalogue this leak column reads: chatleak.In matches gpt-oss's harmony
	// control-token forms, the same catalogue calibration.yaml's
	// control-token-leak rows declare against "gpt-oss:20b" — against a model
	// that does not use harmony, this column is calibrated to find nothing.
	r.RawLeak = chatleak.In(res.RawAnswer).ControlToken()

	answer := strings.TrimSpace(res.Answer)
	r.NonEmpty = answer != ""
	r.NoCtrlTokens = !chatleak.In(res.Answer).ControlToken()

	// Did the needle reach the model? The librarian's provenance object says so
	// (2026-08-26); this used to walk the call trace and decide for itself, which is a
	// sixth copy of one rule in a sixth package.
	for _, p := range res.Provenance.Paths() {
		if strings.Contains(p, "fuigo") {
			r.TargetFound = true
			break
		}
	}

	if len(answer) > 120 {
		r.AnswerPreview = answer[:120] + "..."
	} else {
		r.AnswerPreview = answer
	}

	return r
}

func printSummary(results []gateResult) {
	fmt.Println("╔══════════════════════════════════════════════════╦══════════╦══════════╦══════════════╦══════════╦══════════╗")
	fmt.Println("║ Model                                            ║ Overall  ║ Raw leak ║ Answer valid ║ Target   ║ Duration ║")
	fmt.Println("╠══════════════════════════════════════════════════╬══════════╬══════════╬══════════════╬══════════╬══════════╣")

	passCount := 0
	leakCount := 0
	for _, r := range results {
		model := r.Model
		if len(model) > 50 {
			model = model[:47] + "..."
		}

		overall := "FAIL"
		if r.Error != "" {
			overall = "ERROR"
		} else if r.pass() {
			overall = "PASS"
			passCount++
		}

		rawLeak := "-"
		answerValid := "-"
		if r.Error == "" {
			if r.RawLeak {
				rawLeak = "YES"
				leakCount++
			} else {
				rawLeak = "no"
			}
			if r.NonEmpty && r.NoCtrlTokens {
				answerValid = "PASS"
			} else {
				answerValid = "FAIL"
			}
		}

		dur := "-"
		if r.Duration > 0 {
			dur = r.Duration.Round(time.Second).String()
		}

		fmt.Printf("║ %-48s ║ %-8s ║ %-8s ║ %-12s ║ %-8s ║ %8s ║\n",
			model,
			overall,
			rawLeak,
			answerValid,
			boolMark(r.TargetFound, r.Error != ""),
			dur,
		)
	}

	fmt.Println("╚══════════════════════════════════════════════════╩══════════╩══════════╩══════════════╩══════════╩══════════╝")
	fmt.Printf("\n%d/%d models passed all gate checks.\n", passCount, len(results))
	if leakCount > 0 {
		fmt.Printf("%d/%d models leaked raw control tokens (recovered by stripping).\n", leakCount, len(results))
	} else {
		fmt.Println("No models leaked raw control tokens.")
	}
}

func boolMark(val bool, isErr bool) string {
	if isErr {
		return "-"
	}
	if val {
		return "PASS"
	}
	return "FAIL"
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
		return fmt.Errorf("parse response: %w", err)
	}
	if result.Status != "loaded" {
		return fmt.Errorf("unexpected status: %s", result.Status)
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

// --- MMLU corpus download (reused from gate test) ---

var mmluCategories = [...]string{
	"abstract_algebra", "anatomy", "astronomy", "business_ethics",
	"clinical_knowledge", "college_biology", "college_chemistry",
	"college_computer_science", "college_mathematics", "college_medicine",
	"college_physics", "computer_security", "conceptual_physics",
	"econometrics", "electrical_engineering", "elementary_mathematics",
	"formal_logic", "global_facts", "high_school_biology",
	"high_school_chemistry", "high_school_computer_science",
	"high_school_european_history", "high_school_geography",
	"high_school_government_and_politics", "high_school_macroeconomics",
	"high_school_mathematics", "high_school_microeconomics",
	"high_school_physics", "high_school_psychology",
	"high_school_statistics", "high_school_us_history",
	"high_school_world_history", "human_aging", "human_sexuality",
	"international_law", "jurisprudence", "logical_fallacies",
	"machine_learning", "management", "marketing",
	"medical_genetics",
}

type mmluRow struct {
	Question string   `json:"question"`
	Subject  string   `json:"subject"`
	Choices  []string `json:"choices"`
	Answer   int      `json:"answer"`
}

type mmluAPIResponse struct {
	Rows []struct {
		Row mmluRow `json:"row"`
	} `json:"rows"`
}

func downloadMMLUCorpus(root string) (int, error) {
	httpClient := &http.Client{Timeout: 30 * time.Second}

	type catResult struct {
		cat  string
		rows []mmluRow
		err  error
	}
	results := make([]catResult, len(mmluCategories))

	var wg sync.WaitGroup
	sem := make(chan struct{}, 10)
	for i, cat := range mmluCategories {
		wg.Add(1)
		go func(idx int, category string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			rows, err := fetchMMLUCategory(httpClient, category)
			results[idx] = catResult{cat: category, rows: rows, err: err}
		}(i, cat)
	}
	wg.Wait()

	for _, r := range results {
		if r.err != nil {
			return 0, fmt.Errorf("%s: %w", r.cat, r.err)
		}
	}

	count := 0
	for _, r := range results {
		dir := filepath.Join(root, "benchmark", r.cat)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return 0, fmt.Errorf("mkdir %s: %w", dir, err)
		}
		for i, row := range r.rows {
			content := mmluDocFromRow(r.cat, i+1, row)
			path := filepath.Join(dir, fmt.Sprintf("q%03d.md", i+1))
			if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
				return 0, fmt.Errorf("write %s: %w", path, err)
			}
			count++
		}
	}
	return count, nil
}

func fetchMMLUCategory(client *http.Client, category string) ([]mmluRow, error) {
	url := fmt.Sprintf(
		"https://datasets-server.huggingface.co/rows?dataset=cais/mmlu&config=%s&split=test&offset=0&length=20",
		category,
	)
	resp, err := client.Get(url)
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", category, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: HTTP %d", category, resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", category, err)
	}

	var data mmluAPIResponse
	if err := json.Unmarshal(body, &data); err != nil {
		return nil, fmt.Errorf("parse %s: %w", category, err)
	}

	rows := make([]mmluRow, 0, len(data.Rows))
	for _, r := range data.Rows {
		rows = append(rows, r.Row)
	}
	return rows, nil
}

var answerLetters = [...]string{"A", "B", "C", "D"}

func mmluDocFromRow(category string, num int, row mmluRow) string {
	title := strings.ReplaceAll(category, "_", " ")

	var b strings.Builder
	fmt.Fprintf(&b, "# %s — Question %d\n\n", title, num)
	fmt.Fprintf(&b, "%s\n\n", row.Question)
	for i, choice := range row.Choices {
		if i < 4 {
			fmt.Fprintf(&b, "- %s) %s\n", answerLetters[i], choice)
		}
	}
	letter := "A"
	if row.Answer >= 0 && row.Answer < 4 {
		letter = answerLetters[row.Answer]
	}
	fmt.Fprintf(&b, "\n**Answer:** %s\n", letter)
	return b.String()
}

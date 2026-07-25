package libbench

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// This file holds the dataset loaders and document renderers moved out of
// internal/librariansrc/librarian_gate_test.go so both the gate tests and the
// bench command share one implementation (design §3). They download real
// benchmark corpora (MMLU MIT, QuALITY / legalbench CC-BY-4.0) from HuggingFace at
// run time, cache the JSON under os.TempDir(), and render each row to a markdown
// document. Converted from the test helpers' t.Skipf/t.Logf to error returns.

var answerLetters = [...]string{"A", "B", "C", "D"}

// mmluCategories6 is the 6-category set used by the production-path case.
var mmluCategories6 = []string{
	"abstract_algebra", "anatomy", "astronomy",
	"computer_security", "machine_learning", "international_law",
}

// mmluCategories41 is the full 41-category MMLU set (820 files at 20/category).
var mmluCategories41 = []string{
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
	"machine_learning", "management", "marketing", "medical_genetics",
}

type mmluRow struct {
	Question string   `json:"question"`
	Subject  string   `json:"subject"`
	Choices  []string `json:"choices"`
	Answer   int      `json:"answer"`
}

type mmluResponse struct {
	Rows []struct {
		Row mmluRow `json:"row"`
	} `json:"rows"`
}

func downloadMMLU(client *http.Client, category string) ([]mmluRow, error) {
	if rows, ok := loadCache[mmluRow](mmluCacheDir(), category); ok {
		return rows, nil
	}
	url := fmt.Sprintf(
		"https://datasets-server.huggingface.co/rows?dataset=cais/mmlu&config=%s&split=test&offset=0&length=20",
		category,
	)
	resp, err := client.Get(url)
	if err != nil {
		return nil, fmt.Errorf("GET mmlu %s: %w", category, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET mmlu %s: HTTP %d", category, resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read mmlu %s: %w", category, err)
	}
	var data mmluResponse
	if err := json.Unmarshal(body, &data); err != nil {
		return nil, fmt.Errorf("parse mmlu %s: %w", category, err)
	}
	rows := make([]mmluRow, 0, len(data.Rows))
	for _, r := range data.Rows {
		rows = append(rows, r.Row)
	}
	saveCache(mmluCacheDir(), category, rows)
	return rows, nil
}

func mmluDoc(category string, num int, row mmluRow) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s — Question %d\n\n", strings.ReplaceAll(category, "_", " "), num)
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

// writeMMLU downloads the given categories (20 questions each) and writes one
// markdown doc per question, returning the file count.
func writeMMLU(client *http.Client, w CorpusWriter, categories []string) (int, error) {
	n := 0
	for _, cat := range categories {
		rows, err := downloadMMLU(client, cat)
		if err != nil {
			return n, err
		}
		for i, row := range rows {
			if err := w.Write(fmt.Sprintf("benchmark/%s/q%03d.md", cat, i+1), mmluDoc(cat, i+1, row)); err != nil {
				return n, err
			}
			n++
		}
	}
	return n, nil
}

type qualityRow struct {
	Article  string   `json:"article"`
	Question string   `json:"question"`
	Options  []string `json:"options"`
	Answer   int      `json:"answer"`
}

type qualityResponse struct {
	Rows []struct {
		Row qualityRow `json:"row"`
	} `json:"rows"`
}

func downloadQuality(client *http.Client, count int) ([]qualityRow, error) {
	key := fmt.Sprintf("quality-%d", count)
	if rows, ok := loadCache[qualityRow](qualityCacheDir(), key); ok {
		return rows, nil
	}
	url := fmt.Sprintf(
		"https://datasets-server.huggingface.co/rows?dataset=emozilla/quality&config=default&split=validation&offset=0&length=%d",
		count,
	)
	resp, err := client.Get(url)
	if err != nil {
		return nil, fmt.Errorf("GET quality: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET quality: HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read quality: %w", err)
	}
	var data qualityResponse
	if err := json.Unmarshal(body, &data); err != nil {
		return nil, fmt.Errorf("parse quality: %w", err)
	}
	rows := make([]qualityRow, 0, len(data.Rows))
	for _, r := range data.Rows {
		rows = append(rows, r.Row)
	}
	saveCache(qualityCacheDir(), key, rows)
	return rows, nil
}

func qualityDoc(num int, row qualityRow) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Long-Form Article %d\n\n", num)
	b.WriteString(row.Article)
	b.WriteString("\n\n---\n\n")
	fmt.Fprintf(&b, "**Comprehension Question:** %s\n\n", row.Question)
	for i, opt := range row.Options {
		if i < 4 {
			fmt.Fprintf(&b, "- %s) %s\n", answerLetters[i], opt)
		}
	}
	answer := "A"
	if row.Answer >= 0 && row.Answer < 4 {
		answer = answerLetters[row.Answer]
	}
	fmt.Fprintf(&b, "\n**Answer:** %s\n", answer)
	return b.String()
}

// writeQuality is best-effort: a download failure returns (0, nil) so the mixed
// corpus still builds from the other sources (as the gate did).
func writeQuality(client *http.Client, w CorpusWriter, count int) (int, error) {
	rows, err := downloadQuality(client, count)
	if err != nil {
		return 0, nil
	}
	for i, row := range rows {
		if err := w.Write(fmt.Sprintf("benchmark/quality/article%03d.md", i+1), qualityDoc(i+1, row)); err != nil {
			return 0, err
		}
	}
	return len(rows), nil
}

type legalRow struct {
	BillTitle          string `json:"bill_title"`
	BillSummary        string `json:"bill_summary"`
	CompanyName        string `json:"company_name"`
	CompanyDescription string `json:"company_description"`
	Answer             string `json:"answer"`
}

type legalResponse struct {
	Rows []struct {
		Row legalRow `json:"row"`
	} `json:"rows"`
}

func downloadLegal(client *http.Client, count int) ([]legalRow, error) {
	key := fmt.Sprintf("legal-%d", count)
	if rows, ok := loadCache[legalRow](legalCacheDir(), key); ok {
		return rows, nil
	}
	url := fmt.Sprintf(
		"https://datasets-server.huggingface.co/rows?dataset=nguha/legalbench&config=corporate_lobbying&split=test&offset=0&length=%d",
		count,
	)
	resp, err := client.Get(url)
	if err != nil {
		return nil, fmt.Errorf("GET legalbench: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET legalbench: HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read legalbench: %w", err)
	}
	var data legalResponse
	if err := json.Unmarshal(body, &data); err != nil {
		return nil, fmt.Errorf("parse legalbench: %w", err)
	}
	rows := make([]legalRow, 0, len(data.Rows))
	for _, r := range data.Rows {
		rows = append(rows, r.Row)
	}
	saveCache(legalCacheDir(), key, rows)
	return rows, nil
}

func legalDoc(num int, row legalRow) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Legislative Analysis %d\n\n", num)
	fmt.Fprintf(&b, "## Bill: %s\n\n", row.BillTitle)
	fmt.Fprintf(&b, "### Summary\n\n%s\n\n", row.BillSummary)
	fmt.Fprintf(&b, "## Company: %s\n\n", row.CompanyName)
	fmt.Fprintf(&b, "### Corporate Profile\n\n%s\n\n", row.CompanyDescription)
	fmt.Fprintf(&b, "**Lobbying Position:** %s\n", row.Answer)
	return b.String()
}

func writeLegal(client *http.Client, w CorpusWriter, count int) (int, error) {
	rows, err := downloadLegal(client, count)
	if err != nil {
		return 0, nil
	}
	for i, row := range rows {
		if err := w.Write(fmt.Sprintf("benchmark/legalbench/doc%03d.md", i+1), legalDoc(i+1, row)); err != nil {
			return 0, err
		}
	}
	return len(rows), nil
}

// --- generic temp-dir JSON cache (identical behavior to the gate's per-dataset caches) ---

func mmluCacheDir() string    { return filepath.Join(os.TempDir(), "shoka-mmlu-cache") }
func qualityCacheDir() string { return filepath.Join(os.TempDir(), "shoka-quality-cache") }
func legalCacheDir() string   { return filepath.Join(os.TempDir(), "shoka-legal-cache") }

func loadCache[T any](dir, key string) ([]T, bool) {
	data, err := os.ReadFile(filepath.Join(dir, key+".json"))
	if err != nil {
		return nil, false
	}
	var rows []T
	if err := json.Unmarshal(data, &rows); err != nil {
		return nil, false
	}
	return rows, len(rows) > 0
}

func saveCache[T any](dir, key string, rows []T) {
	_ = os.MkdirAll(dir, 0o755)
	data, err := json.Marshal(rows)
	if err != nil {
		return
	}
	_ = os.WriteFile(filepath.Join(dir, key+".json"), data, 0o644)
}

func newHTTPClient() *http.Client { return &http.Client{Timeout: 60 * time.Second} }

package libbench

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// This file holds the dataset loaders and document renderers moved out of
// internal/librariansrc/librarian_gate_test.go (since removed) so the gate tests and the
// commands under cmd/ share one implementation (design §3). They download real
// benchmark corpora (MMLU MIT, QuALITY / legalbench CC-BY-4.0) from HuggingFace at
// run time, cache the JSON under DatasetRoot(), and render each row to a markdown
// document. Converted from the test helpers' t.Skipf/t.Logf to error returns.

var answerLetters = [...]string{"A", "B", "C", "D"}

// datasetsBaseURL is the datasets-server this file fetches from. It is a var and not a
// literal in three format strings so a test can stand up a local server and simulate a
// short or failed response WITHOUT reaching the real one — which matters here more than
// usual: the cached rows on the machine are the fixture, and re-fetching to test a fetch
// failure is the one experiment that could destroy the thing it is about.
var datasetsBaseURL = "https://datasets-server.huggingface.co"

// mmluPerCategory is how many rows each MMLU category contributes. It is the `length`
// the request asks for, named once so the request, the cache check and the shortfall
// error cannot disagree about what a full category is.
const mmluPerCategory = 20

// ErrShortCorpus is what a fixture path returns when it produced fewer documents than
// the corpus is defined to contain (the 2026-08-21 "zero or one hundred" directive,
// § 2).
//
// It exists because the alternative was in the tree and shipped: writeQuality and
// writeLegal answered a failed download with (0, nil), so a mixed corpus missing both
// datasets built 121 documents instead of 141, ran, was measured, and said nothing. A corpus
// that is sometimes one size and sometimes another is not a fixture, and every trial
// additionally builds its vector index from it — so the work put on the GPU was not
// determined either. There is no degraded mode now: short is an error, immediately,
// naming what it got and what it expected.
var ErrShortCorpus = errors.New("short corpus")

// shortCorpus builds that error with both numbers in it. A message that says only
// "download failed" leaves the reader to find out how much of the corpus is missing.
func shortCorpus(what string, got, want int) error {
	return fmt.Errorf("%w: %s produced %d document(s), the fixture is defined as %d — "+
		"a trial on a corpus of the wrong size measures a different corpus, so this does not degrade",
		ErrShortCorpus, what, got, want)
}

// mmluCategories6 is the 6-category set the mixed haystack uses.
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
	if rows, ok := loadCache[mmluRow](mmluCacheDir(), category, mmluPerCategory); ok {
		return rows, nil
	}
	url := fmt.Sprintf(
		"%s/rows?dataset=cais/mmlu&config=%s&split=test&offset=0&length=%d",
		datasetsBaseURL, category, mmluPerCategory,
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
	if len(rows) != mmluPerCategory {
		return nil, shortCorpus("mmlu "+category, len(rows), mmluPerCategory)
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
	want := len(categories) * mmluPerCategory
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
	if n != want {
		return 0, shortCorpus("mmlu", n, want)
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

// qualityCacheKey and legalCacheKey name a dataset's cache entry. One definition each,
// so DatasetCached asks for the same file the downloader writes.
func qualityCacheKey(count int) string { return fmt.Sprintf("quality-%d", count) }
func legalCacheKey(count int) string   { return fmt.Sprintf("legal-%d", count) }

func downloadQuality(client *http.Client, count int) ([]qualityRow, error) {
	key := qualityCacheKey(count)
	if rows, ok := loadCache[qualityRow](qualityCacheDir(), key, count); ok {
		return rows, nil
	}
	url := fmt.Sprintf(
		"%s/rows?dataset=emozilla/quality&config=default&split=validation&offset=0&length=%d",
		datasetsBaseURL, count,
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
	if len(rows) != count {
		return nil, shortCorpus("quality", len(rows), count)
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

// writeQuality writes the QuALITY half of the mixed corpus, or fails.
//
// It used to answer a download failure with (0, nil) — "best-effort, the mixed corpus
// still builds from the other sources". What that bought was a gate running on 121
// documents while reporting nothing, which is worse than not running: an absent
// dataset became a silent change of subject. There is no best-effort here now.
func writeQuality(client *http.Client, w CorpusWriter, count int) (int, error) {
	rows, err := downloadQuality(client, count)
	if err != nil {
		return 0, fmt.Errorf("quality corpus: %w", err)
	}
	for i, row := range rows {
		if err := w.Write(fmt.Sprintf("benchmark/quality/article%03d.md", i+1), qualityDoc(i+1, row)); err != nil {
			return 0, err
		}
	}
	if len(rows) != count {
		return 0, shortCorpus("quality", len(rows), count)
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
	key := legalCacheKey(count)
	if rows, ok := loadCache[legalRow](legalCacheDir(), key, count); ok {
		return rows, nil
	}
	url := fmt.Sprintf(
		"%s/rows?dataset=nguha/legalbench&config=corporate_lobbying&split=test&offset=0&length=%d",
		datasetsBaseURL, count,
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
	if len(rows) != count {
		return nil, shortCorpus("legalbench", len(rows), count)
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

// writeLegal writes the legalbench half of the mixed corpus, or fails. Same rule and
// same reason as writeQuality: this returned (0, nil) too.
func writeLegal(client *http.Client, w CorpusWriter, count int) (int, error) {
	rows, err := downloadLegal(client, count)
	if err != nil {
		return 0, fmt.Errorf("legalbench corpus: %w", err)
	}
	for i, row := range rows {
		if err := w.Write(fmt.Sprintf("benchmark/legalbench/doc%03d.md", i+1), legalDoc(i+1, row)); err != nil {
			return 0, err
		}
	}
	if len(rows) != count {
		return 0, shortCorpus("legalbench", len(rows), count)
	}
	return len(rows), nil
}

// --- generic temp-dir JSON cache (identical behavior to the gate's per-dataset caches) ---

// DatasetRootEnv names the one environment variable that moves the dataset caches. Unset,
// they are under [DatasetRoot]'s default.
const DatasetRootEnv = "SHOKA_DATASET_DIR"

// DatasetRoot is the directory the benchmark dataset caches live in: shoka-mmlu-cache,
// shoka-quality-cache, shoka-legal-cache, shoka-wiki-cache and shoka-squad-cache, each a
// directory of JSON files.
//
// # Where, and why not os.TempDir()
//
// It is `shoka-measurements/datasets` under the operator's home directory, beside the other
// records of what was measured, and it is NOT under os.TempDir(). The caches were under
// TMPDIR, which is /tmp unless a session names another, and /tmp is cleared at boot and
// symlinked from session scratch directories that are removed with the session: on
// 2026-11-04 the symlinks were dangling at two runs in a row, and the gate and the three
// diagnostics that read them could not run, while the datasets themselves are public and
// unchanged. A cache that is rebuilt from the network after every reboot is paid for in the
// network, in the run that needed it, and in a report line that says "could not run" about
// a precondition nobody had reason to expect.
//
// # How a test finds it
//
// By calling this: every cache directory below is joined to it, and nothing in a test
// names a path. [DatasetRootEnv] (SHOKA_DATASET_DIR) overrides it for a machine whose home
// is not where the measurements are kept, and for the tests in this package that must not
// read or write the real one. When neither the variable nor the home directory can be
// resolved it falls back to os.TempDir(), which is the old behaviour and is what a bare
// container gets.
func DatasetRoot() string {
	if d := os.Getenv(DatasetRootEnv); d != "" {
		return d
	}
	if h, err := os.UserHomeDir(); err == nil && h != "" {
		return filepath.Join(h, "shoka-measurements", "datasets")
	}
	return os.TempDir()
}

func mmluCacheDir() string    { return filepath.Join(DatasetRoot(), "shoka-mmlu-cache") }
func qualityCacheDir() string { return filepath.Join(DatasetRoot(), "shoka-quality-cache") }
func legalCacheDir() string   { return filepath.Join(DatasetRoot(), "shoka-legal-cache") }

// loadCache reads a cached dataset, and accepts it only if it holds exactly the number
// of rows the caller expects.
//
// The count check is the point. It used to accept any non-empty file, so a cache
// written from a truncated response — or from an older, smaller request — was a second
// silent route to a short corpus, and one that no network failure was needed to reach.
// A cache that does not hold the full set is a MISS, not a smaller corpus.
func loadCache[T any](dir, key string, want int) ([]T, bool) {
	data, err := os.ReadFile(filepath.Join(dir, key+".json"))
	if err != nil {
		return nil, false
	}
	var rows []T
	if err := json.Unmarshal(data, &rows); err != nil {
		return nil, false
	}
	return rows, len(rows) == want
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

// DatasetCached reports whether the whole downloaded haystack is already on this machine,
// and says what is missing when it is not — WITHOUT touching the network.
//
// It exists for `principles/gate-test-acceptance.md` §4, which requires the gate corpus to
// be MMLU real data downloaded from huggingface.co and NOT procedurally generated. A test
// in the ordinary suite must not fetch, so a gate over the downloaded corpus can only run
// where the datasets are already here — and the difference between "it ran" and "it could
// not run" has to be a statement, never a silent substitution of the generated corpus.
// That substitution is the whole reason §4 exists: the corpus it replaced was procedurally
// generated text carrying MMLU category names, which read in a report as a benchmark
// result (`directives/2026-07-06-librarian-gate-test-mmlu.md`).
//
// It asks loadCache exactly what writeMixedCorpus asks it, at the same row counts, so
// "cached" here means the same corpus that would be built and not merely some file in the
// directory.
func DatasetCached() (bool, string) {
	var missing []string
	for _, cat := range mmluCategories6 {
		if _, ok := loadCache[mmluRow](mmluCacheDir(), cat, mmluPerCategory); !ok {
			missing = append(missing, "mmlu/"+cat)
		}
	}
	if _, ok := loadCache[qualityRow](qualityCacheDir(), qualityCacheKey(10), 10); !ok {
		missing = append(missing, "quality")
	}
	if _, ok := loadCache[legalRow](legalCacheDir(), legalCacheKey(10), 10); !ok {
		missing = append(missing, "legalbench")
	}
	if len(missing) == 0 {
		return true, "mmlu(" + strings.Join(mmluCategories6, ",") + ") + quality(10) + legalbench(10), all cached under " + DatasetRoot()
	}
	return false, "not cached under " + DatasetRoot() + ": " + strings.Join(missing, ", ")
}

// EnsureDatasets is what a test that needs the downloaded haystack calls instead of
// [DatasetCached] alone: when the haystack is whole it does nothing and asks the network for
// nothing, and when it is not it fetches what is missing, once, into [DatasetRoot] where it
// stays.
//
// This replaces the rule that stood here until 2026-11-04, that a test only ever READS the
// cache and a missing one is "could not run". The reason for that rule was that a cache
// under TMPDIR was reaped by the system and a fetch inside a sweep then made the corpus a
// function of the network at that moment. The cache is no longer reaped: it is fetched once
// per machine, into a directory nothing clears, and a fetch that fails (no route to
// huggingface.co, a dataset that moved) is a failure with its own words, not an unmet
// precondition. The corpus is still never a substitute: a short or failed dataset is an
// error and no partial set is used (see [FetchDatasets]).
//
// fetched reports whether this call went to the network. what is DatasetCached's account of
// the haystack afterwards.
func EnsureDatasets() (fetched bool, what string, err error) {
	if ok, w := DatasetCached(); ok {
		return false, w, nil
	}
	if _, err := FetchDatasets(); err != nil {
		_, w := DatasetCached()
		return true, w, fmt.Errorf("fetching the downloaded haystack into %s: %w", DatasetRoot(), err)
	}
	ok, w := DatasetCached()
	if !ok {
		return true, w, fmt.Errorf("every dataset was fetched into %s and DatasetCached still says no: %s", DatasetRoot(), w)
	}
	return true, w, nil
}

// DatasetFetch is one dataset's outcome from [FetchDatasets]: what it is, how many rows it
// holds, which cache file holds them, and whether this run had to ask the network for them.
//
// Downloaded is the distinction the report of a setup run needs. A cache that was already
// full and a cache this run filled leave the machine in the same state, and only one of
// them made a request; a setup step that cannot tell them apart cannot say whether the
// network was touched.
type DatasetFetch struct {
	Name       string
	Rows       int
	Dir        string
	Key        string
	Downloaded bool
}

// DatasetCacheDirs are the three directories [DatasetCached] reads, in the order it reads
// them. It is exported so a setup step can say where it is writing and a gate can say where
// it looked, without either re-deriving the layout — the same reason qualityCacheKey exists
// once rather than in the reader and the writer separately.
func DatasetCacheDirs() []string {
	return []string{mmluCacheDir(), qualityCacheDir(), legalCacheDir()}
}

// FetchDatasets populates the cache [DatasetCached] reads, through THIS FILE'S OWN
// downloaders — the same URLs at the same row counts writing the same cache files — so
// there is no second definition of what the corpus is that could drift from the first.
//
// It is the SETUP STEP: tools/bench-datasets runs it deliberately, and [EnsureDatasets] runs it
// for a test that finds the cache empty. Until 2026-11-04 a test never did, because the cache
// was under TMPDIR and was reaped, so a fetch inside a sweep made the corpus a function of
// the network at that moment; the cache is now in [DatasetRoot], which nothing clears, and a
// machine fetches once.
//
// A short or failed dataset is an error and no partial set is returned as if it were the
// corpus — ErrShortCorpus's reason, one level up from the writers.
func FetchDatasets() ([]DatasetFetch, error) {
	client := newHTTPClient()
	out := make([]DatasetFetch, 0, len(mmluCategories6)+2)

	for _, cat := range mmluCategories6 {
		_, had := loadCache[mmluRow](mmluCacheDir(), cat, mmluPerCategory)
		rows, err := downloadMMLU(client, cat)
		if err != nil {
			return out, fmt.Errorf("mmlu/%s: %w", cat, err)
		}
		out = append(out, DatasetFetch{
			Name: "mmlu/" + cat, Rows: len(rows), Dir: mmluCacheDir(), Key: cat, Downloaded: !had,
		})
	}

	qkey := qualityCacheKey(10)
	_, hadQuality := loadCache[qualityRow](qualityCacheDir(), qkey, 10)
	qrows, err := downloadQuality(client, 10)
	if err != nil {
		return out, fmt.Errorf("quality: %w", err)
	}
	out = append(out, DatasetFetch{
		Name: "quality", Rows: len(qrows), Dir: qualityCacheDir(), Key: qkey, Downloaded: !hadQuality,
	})

	lkey := legalCacheKey(10)
	_, hadLegal := loadCache[legalRow](legalCacheDir(), lkey, 10)
	lrows, err := downloadLegal(client, 10)
	if err != nil {
		return out, fmt.Errorf("legalbench: %w", err)
	}
	out = append(out, DatasetFetch{
		Name: "legalbench", Rows: len(lrows), Dir: legalCacheDir(), Key: lkey, Downloaded: !hadLegal,
	})

	return out, nil
}

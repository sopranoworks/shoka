// Package libbench is the librarian configuration-matrix bench: it runs the same
// corpus/question set through the real pkg/librarian.Ask path across a matrix of
// backend configurations and reports comparable per-configuration outcomes, so
// regressions and trade-offs are visible side by side (design report §2-§3).
//
// It is the ONE shared runner behind the librarian's harnesses: RunTrial is the
// extracted trial body that the mandatory live gate, the synthesis repro, and the
// MMLU gate tests all call, and that cmd/librarian-bench sweeps across a matrix.
// The bench's own logic (config expansion, grading, reporting, diff) is covered by
// hermetic tests with no backend; the real multi-config run is a standalone,
// ack-gated command.
package libbench

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/sopranoworks/shoka/internal/librariansrc"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
)

// Config is one matrix CELL and the baseline/diff key. Every field that can change
// the outcome is here, so a config change can never masquerade as a regression
// (the confound guard, design §1b). EffectiveCtx is measured (probed), not set.
type Config struct {
	Name         string  `yaml:"name" json:"name"`
	Provider     string  `yaml:"provider" json:"provider"`
	BaseURL      string  `yaml:"base_url" json:"base_url"`
	Model        string  `yaml:"model" json:"model"`
	EmbedModel   string  `yaml:"embed_model" json:"embed_model"`
	MaxSteps     int     `yaml:"max_steps" json:"max_steps"`
	Temperature  float64 `yaml:"temperature" json:"temperature"`
	SystemSuffix string  `yaml:"system_suffix" json:"system_suffix"`
	Vector       bool    `yaml:"vector" json:"vector"`
	// Rerank turns the search reranker ON for a trial (it is off by default, as in
	// production). It exists so a case can be measured on both sides of that
	// switch — the reranker changes both which documents are read and what the
	// model then says, so "did this regress?" is only answerable by comparing.
	Rerank bool `yaml:"rerank" json:"rerank"`
	// RerankURL addresses a dedicated cross-encoder rerank endpoint. Empty — the
	// default — means no cross-encoder, and the trial is exactly the trial that ran
	// before this field existed.
	// NotFoundOff turns the search-exhaustion detector OFF for a trial, restoring the
	// pre-2026-08-05 behaviour in which an unanswerable question runs its steps out. It
	// exists so the detector can be measured BY REMOVAL: it is on by default in production,
	// and a mechanism nobody can switch off is a mechanism nobody can price.
	NotFoundOff bool `yaml:"not_found_off" json:"not_found_off"`

	RerankURL    string `yaml:"rerank_url" json:"rerank_url"`
	RerankModel  string `yaml:"rerank_model" json:"rerank_model"`
	EffectiveCtx int    `yaml:"-" json:"effective_ctx"` // probed per config, not set in YAML

	// CanonicalizeState displaces the chat backend's KV-prefix cache before every ask,
	// so each ask is evaluated from the same canonical state instead of whatever state
	// the preceding requests left. Measured 2026-08-10: a byte-identical request returns
	// DIFFERENT completions at temperature 0 depending on the cached-prefix length its
	// prompt was evaluated under (each variant stable while the state is unchanged), so
	// two runs are comparable only if their evaluation states match. Costs four short
	// generations (~10s) per ask; off by default because a single-arm run does not need
	// it — it exists for comparisons.
	CanonicalizeState bool `yaml:"canonicalize_state" json:"canonicalize_state"`
}

// Tier groups cases by cost so an operator can select a subset.
type Tier string

const (
	TierSmoke     Tier = "smoke"     // tiny in-repo corpus, fast, no network
	TierSynthesis Tier = "synthesis" // several substantial synthetic docs, no network
	TierMMLU      Tier = "mmlu"      // HuggingFace-downloaded haystack, slow
)

// Grade is one trial's deterministic verdict: a rubric of boolean sub-checks
// (Details), a headline Correct, and a Score in [0,1]. No LLM-judge (design §2.4).
type Grade struct {
	Score   float64         `json:"score"`
	Correct bool            `json:"correct"`
	Details map[string]bool `json:"details"`
}

// CorpusWriter is how a Case writes its corpus files into the trial's temp store.
type CorpusWriter interface {
	Write(path, content string) error
	Count() int
}

// Case is one trial: it builds a corpus, poses a question, and grades the answer.
// Vector search on/off is a Config axis (RunTrial wires it), not a Case property.
type Case interface {
	Name() string
	Tier() Tier
	Build(ctx context.Context, w CorpusWriter) error
	Question() string
	Grade(res librarian.Result) Grade
}

// TrialRecord is the full per-trial record — everything today's investigations
// needed by hand (design §2.3).
type TrialRecord struct {
	Config Config `json:"config"`
	Case   string `json:"case"`
	Trial  int    `json:"trial"`

	Answer    string `json:"answer"`
	RawAnswer string `json:"raw_answer"`
	Grade     Grade  `json:"grade"`

	RawControlTokenLeak bool     `json:"raw_control_token_leak"`
	RawHarmonyLeak      bool     `json:"raw_harmony_leak"`
	StrippedClean       bool     `json:"stripped_clean"`
	StripPatterns       []string `json:"strip_patterns"`

	Steps           int  `json:"steps"`
	BudgetExhausted bool `json:"budget_exhausted"`
	ForcedFinal     bool `json:"forced_final"`
	MaxContextChars int  `json:"max_context_chars"`

	// The search-exhaustion statistic (2026-08-05). Consolidation carries the
	// per-search VALUES rather than a verdict, because a boundary can only be judged
	// against the distribution it has to separate — a record holding only "did it
	// fire" cannot answer what a different boundary would have done.
	SearchExhausted bool `json:"search_exhausted"`

	// Lexical coverage (2026-08-05) — now the statistic SearchExhausted is decided by.
	// Recorded so the planted cases can pin the counts and the run length can be
	// re-judged against a real distribution.
	Coverage    []librarian.SearchCoverage `json:"coverage,omitempty"`
	CoverageRun int                        `json:"coverage_run"`

	// Searches is the per-search record (2026-08-05): what each search returned and
	// what its score shape was. The per-trial summary cannot answer "how early is this
	// knowable", which is the whole question about a detector that costs 11 minutes.
	Searches []SearchEvent `json:"searches,omitempty"`

	Tools     []string `json:"tools"`
	ReadPaths []string `json:"read_paths"`

	// Citations is every path the ANSWER cited, with the verdict the librarian's
	// citation check reached (2026-08-07). Recorded because "did it fabricate a
	// source" is a measurable property of a trial and was previously only visible by
	// reading the prose.
	Citations []librarian.Citation `json:"citations,omitempty"`

	WallMS   int64  `json:"wall_ms"`
	Empty    bool   `json:"empty"`
	Excluded bool   `json:"excluded"` // environmental (setup/backend/timeout) — dropped from scoring
	Error    string `json:"error"`
}

// discardLogger is a slog logger that drops everything (RunTrial reads structural
// facts from Result.Trace, not from logs).
func discardLogger() *slog.Logger { return slog.New(slog.NewTextHandler(discardWriter{}, nil)) }

type discardWriter struct{}

func (discardWriter) Write(p []byte) (int, error) { return len(p), nil }

// benchWriter is the CorpusWriter backed by an FSGitStorage project.
type benchWriter struct {
	s        *storage.FSGitStorage
	ns, proj string
	n        int
}

func (w *benchWriter) Write(path, content string) error {
	if _, err := w.s.WriteFileVersioned(w.ns, w.proj, path, content, ""); err != nil {
		return err
	}
	w.n++
	return nil
}

func (w *benchWriter) Count() int { return w.n }

// Sync drains the WAL so pending writes are committed (their commit timestamps
// become observable). Used by Cases that need to control commit-time ordering.
func (w *benchWriter) Sync() bool { return w.s.WaitForWAL(120 * time.Second) }

// CommitTime returns a path's last-commit time (after a Sync). Used by the
// same-day tie-break Case to assert its stale/corrective docs got distinct commit
// seconds despite git's second-resolution timestamps.
func (w *benchWriter) CommitTime(path string) (time.Time, error) {
	m, err := w.s.LastCommitTimes(w.ns, w.proj, []string{path})
	if err != nil {
		return time.Time{}, err
	}
	return m[path], nil
}

// embedAdapter adapts an llm.Embedder to the corpus chunk-filter's ChunkEmbedder.
type embedAdapter struct{ e llm.Embedder }

func (a embedAdapter) EmbedText(ctx context.Context, text string) ([]float64, error) {
	vec, err := a.e.Embed(ctx, text)
	if err != nil {
		return nil, err
	}
	return vec.Values, nil
}

// RunTrial runs one Case at one Config through the REAL librarian path — a fresh
// temp FSGitStorage, the case's corpus, an optional vector index (when
// cfg.Vector and cfg.EmbedModel are set and the embedder probes OK), then
// librarian.Ask — and returns a fully-populated TrialRecord (drawing the loop
// internals from Result.Trace, per 4f52c91). A setup/backend failure marks the
// record Excluded rather than scoring it as a quality miss (design §2.3).
//
// The caller must have the provider's API key in the environment (OPENAI_API_KEY
// for the openai provider; local backends accept a placeholder). RunTrial never
// mutates the process environment.
func RunTrial(ctx context.Context, cfg Config, c Case) TrialRecord {
	rec := TrialRecord{Config: cfg, Case: c.Name()}

	dir, err := os.MkdirTemp("", "libbench-*")
	if err != nil {
		return excluded(rec, "mkdtemp: "+err.Error())
	}
	defer os.RemoveAll(dir)

	s, err := storage.NewFSGitStorage(dir)
	if err != nil {
		return excluded(rec, "new storage: "+err.Error())
	}
	defer s.Close()

	const ns, proj = "bench", "corpus"
	if err := s.CreateProject(ns, proj); err != nil {
		return excluded(rec, "create project: "+err.Error())
	}

	w := &benchWriter{s: s, ns: ns, proj: proj}
	if err := c.Build(ctx, w); err != nil {
		return excluded(rec, "build corpus: "+err.Error())
	}
	if !s.WaitForWAL(120 * time.Second) {
		return excluded(rec, "WAL drain timeout")
	}

	// Optional vector index (best-effort; a probe failure falls back to fulltext).
	var embedder llm.Embedder
	if cfg.Vector && cfg.EmbedModel != "" {
		e, eErr := llm.NewEmbedder(llm.LLMConfig{Provider: cfg.Provider, BaseURL: cfg.BaseURL, Model: cfg.EmbedModel})
		if eErr == nil {
			if _, probeErr := e.Embed(ctx, "probe"); probeErr == nil {
				s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: e, Model: cfg.EmbedModel})
				s.StartVectorWorker(ctx, 0)
				waitEmbeddings(s, w.Count(), 180*time.Second)
				waitVectorReady(s, ns, proj, 120*time.Second)
				embedder = e
			}
		}
	}

	corpus := librariansrc.NewCorpus(s, ns, proj).WithLogger(discardLogger())
	if embedder != nil {
		corpus.WithVectorSearch(s)
		corpus.WithChunkFilter(embedAdapter{embedder}, c.Question())
	}
	// Observe every search. The wrapper forwards BudgetedCorpus, so the loop admits
	// exactly what it would have admitted unobserved.
	obs := newSearchObserver(corpus, s, ns, proj)
	var askCorpus librarian.Corpus = obs

	client, err := llm.NewClient(llm.LLMConfig{
		Provider:    cfg.Provider,
		BaseURL:     cfg.BaseURL,
		Model:       cfg.Model,
		Temperature: cfg.Temperature,
	})
	if err != nil {
		return excluded(rec, "new client: "+err.Error())
	}

	maxSteps := cfg.MaxSteps
	lib := librarian.New(client, maxSteps).WithLogger(discardLogger())
	lib.SetRerank(cfg.Rerank)
	lib.SetCrossEncoder(librarian.NewHTTPCrossEncoder(cfg.RerankURL, cfg.RerankModel))
	if cfg.SystemSuffix != "" {
		lib.WithSystemSuffix(cfg.SystemSuffix)
	}

	root, err := s.ProjectPath(ns, proj)
	if err != nil {
		return excluded(rec, "project path: "+err.Error())
	}

	start := time.Now()
	res, askErr := lib.Ask(ctx, librarian.Request{
		Question:       c.Question(),
		Root:           root,
		IgnorePatterns: []string{".shoka*"},
		Corpus:         askCorpus,
	})
	rec.WallMS = time.Since(start).Milliseconds()
	if askErr != nil && !errors.Is(askErr, librarian.ErrEmptySynthesis) {
		// A backend that went away mid-run is environmental, not a quality miss.
		return excluded(rec, "ask: "+askErr.Error())
	}
	// An EMPTY answer is the opposite: it is exactly the quality miss this bench
	// exists to measure, so it must be graded rather than excluded. Excluding it
	// would delete the failures from the sample and report the remainder as the
	// score (2026-07-31, when the empty answer became an error instead of a silent
	// success).

	populate(&rec, res)
	rec.Searches = obs.Events()
	rec.Grade = c.Grade(res)
	return rec
}

func excluded(rec TrialRecord, why string) TrialRecord {
	rec.Excluded = true
	rec.Error = why
	return rec
}

// populate fills the record's measurements from the librarian Result + its Trace.
func populate(rec *TrialRecord, res librarian.Result) {
	rec.Answer = res.Answer
	rec.RawAnswer = res.RawAnswer
	rec.Empty = strings.TrimSpace(res.Answer) == ""
	rec.Citations = res.Citations

	rec.RawControlTokenLeak = controlTokenRe.MatchString(res.RawAnswer)
	rec.RawHarmonyLeak = harmonyPresent(res.RawAnswer)
	rec.StrippedClean = !controlTokenRe.MatchString(res.Answer) && !harmonyPresent(res.Answer)
	rec.StripPatterns = res.Trace.StripPatterns

	rec.Steps = res.Trace.Steps
	rec.BudgetExhausted = res.Trace.BudgetExhausted
	rec.ForcedFinal = res.Trace.ForcedFinal
	rec.MaxContextChars = res.Trace.MaxContextChars
	rec.SearchExhausted = res.Trace.SearchExhausted
	rec.Coverage = res.Trace.Coverage
	rec.CoverageRun = res.Trace.CoverageRun

	for _, c := range res.Calls {
		rec.Tools = append(rec.Tools, c.Tool)
		if c.Tool == "read" && !c.Refused && c.Path != "" {
			rec.ReadPaths = append(rec.ReadPaths, c.Path)
		}
	}
}

// waitEmbeddings blocks until at least target embeddings finish or the timeout
// elapses (best-effort — fulltext search still works without a complete index).
// waitVectorReady waits until a hybrid search stops reporting Degraded.
//
// waitEmbeddings alone is not enough: it returns as soon as the embedded COUNT reaches
// the target, while the project is marked ready only at the END of the reconcile sweep.
// Searching in that window returns Degraded=true, which the lexical-coverage capability
// correctly reports as UNMEASURABLE — so every planted trial recorded "?" and measured
// nothing. The gap was in the harness, not in the signal.
func waitVectorReady(s *storage.FSGitStorage, ns, proj string, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		res, err := s.SearchFilesHybrid(context.Background(), ns, proj, "readiness probe", "content", 1)
		if err == nil && !res.Degraded {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func waitEmbeddings(s *storage.FSGitStorage, target int, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		_, _, embedded, failed, _, _ := s.VectorCounters()
		if int(embedded) >= target || int(embedded+failed) >= target {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
}

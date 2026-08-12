package libbench

// Build once, ask many (2026-08-09).
//
// RunTrial builds a corpus per TRIAL. That is right for the Cases registry, where each case
// owns a small corpus and the build is part of what is being compared — and it is left
// exactly as it is. It is wrong for a generated corpus, where one unchanging 1000-document
// corpus would be written and re-embedded once per question per trial: 40 x 3 is 120 builds
// of the same thing, at 675 seconds each.
//
// So this is a second runner beside it. It generates once, writes once, indexes once, and
// then asks every question the requested number of trials against that one corpus. The
// property it exists for is asserted rather than assumed: the report carries the build and
// index counts, and a test checks they are one.
//
// Three things it does NOT do:
//   - it does not touch Cases or RunTrial;
//   - it does not read a document to grade — the manifest carries the ground truth, and
//     GradeAgainst takes only that and the answer;
//   - it does not let git decide the times. The generator's table does, through TimedStore.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/sopranoworks/shoka/internal/librariansrc"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
)

// GenRow is one question at one trial: the grade, and the question's varied properties
// carried alongside so results slice without re-deriving anything from the corpus.
type GenRow struct {
	Seed   uint64 `json:"seed"`
	Config string `json:"config"`
	Trial  int    `json:"trial"`

	QuestionID string `json:"question_id"`
	Question   string `json:"question"`
	Answerable bool   `json:"answerable"`

	Correct bool            `json:"correct"`
	Score   float64         `json:"score"`
	Details map[string]bool `json:"details"`
	Answer  string          `json:"answer"`

	// The varied properties, copied from the manifest. Every one of them is now a
	// PER-QUESTION value drawn inside one corpus, so grouping the rows by any of them is a
	// comparison across conditions rather than across corpora.
	AnswerPath     string      `json:"answer_path"`
	AnswerLine     int         `json:"answer_line"`
	AnswerGapLines int         `json:"answer_gap_lines"`
	NearMisses     int         `json:"near_misses"`
	DocLines       int         `json:"doc_lines"`
	Shape          string      `json:"shape"`
	Overlap        float64     `json:"overlap"`
	Facets         ShapeFacets `json:"facets"`
	Superseded     bool        `json:"superseded"`
	AnswerTime     time.Time   `json:"answer_time"`

	// The supersession cell, copied from the manifest so rows group by it directly. Empty
	// on a question with no superseded twin — which is the CONTROL, and the distinction
	// between "control" and "cell I forgot to record" is exactly why Superseded is carried
	// beside it rather than inferred from an empty string.
	Cell                   string `json:"cell,omitempty"`
	SupersededDateRelation string `json:"superseded_date_relation,omitempty"`
	SupersededRetracted    bool   `json:"superseded_retracted,omitempty"`
	SupersededBalance      string `json:"superseded_balance,omitempty"`
	SupersededPath         string `json:"superseded_path,omitempty"`
	RetractionPath         string `json:"retraction_path,omitempty"`
	RestateCurrentDocs     int    `json:"restate_current_docs,omitempty"`
	RestateSupersededDocs  int    `json:"restate_superseded_docs,omitempty"`

	// SupersededValue is what a WRONG answer would say. It is carried so the grader's
	// "correct" and the directive's "answered from the superseded document" are two
	// separate readings of one row rather than the same one: an answer can contain
	// neither value, and calling that "superseded" would invent a result.
	SupersededValue string `json:"superseded_value,omitempty"`

	// The best 1-based position each planted document reached in any search the loop
	// issued, or 0 for "never returned at all". Recorded only when GenRunOptions.
	// ObserveRanks is set; SearchCount is carried beside them so a rank of 0 with zero
	// searches (the loop never looked) is distinguishable from a rank of 0 with three
	// (it looked and the document was not there).
	//
	// These are FUSED ranks — the candidate set the corpus adapter returned. The position
	// after the cross-encoder is not observable at this seam, and widening it would mean
	// changing production code.
	// The redundancy cell, copied from the manifest so rows group by it directly, with the
	// paths needed to say WHICH documents took the seats and what each of them carried.
	RedCell         string   `json:"red_cell,omitempty"`
	RedDuplication  string   `json:"red_duplication,omitempty"`
	RedCompleteness string   `json:"red_completeness,omitempty"`
	RedProximity    string   `json:"red_proximity,omitempty"`
	DuplicatePaths  []string `json:"duplicate_paths,omitempty"`
	ComplementPath  string   `json:"complement_path,omitempty"`
	GroupValue      string   `json:"group_value,omitempty"`
	ComplementValue string   `json:"complement_value,omitempty"`

	SearchCount         int `json:"search_count,omitempty"`
	AnswerFusedRank     int `json:"answer_fused_rank,omitempty"`
	SupersededFusedRank int `json:"superseded_fused_rank,omitempty"`
	RetractionFusedRank int `json:"retraction_fused_rank,omitempty"`
	// ComplementFusedRank is the best position the complementary document reached, and
	// GroupBestFusedRank the best any document of the duplicated group reached. Both are
	// 1-based; 0 means never returned.
	ComplementFusedRank int `json:"complement_fused_rank,omitempty"`
	GroupBestFusedRank  int `json:"group_best_fused_rank,omitempty"`

	Steps           int      `json:"steps"`
	Tools           []string `json:"tools"`
	ReadPaths       []string `json:"read_paths"`
	SearchExhausted bool     `json:"search_exhausted"`
	// RerankCalls / RerankDegraded persist the trace's reranker counters. They exist
	// because an arm whose judge failed on EVERY call is otherwise indistinguishable in
	// a recording from an arm that reranked — which is how every ablation before
	// 2026-08-10 reported a never-consulted cross-encoder's arm as the cross-encoder's.
	RerankCalls    int `json:"rerank_calls"`
	RerankDegraded int `json:"rerank_degraded"`
	// QuestionAnchorTried / QuestionAnchorOK persist whether the judged window's question
	// anchor had a question vector to work from. The product keeps that failure silent by
	// design, so without this record a run whose judge saw anchor-less passages reads
	// exactly like one whose judge saw anchored ones (2026-08-10).
	// Phases is where this question's time went. Zero unless GenRunOptions.PhaseTiming was
	// set. Its Remainder is what none of the timed seams accounts for and is reported, never
	// distributed into a named phase.
	Phases PhaseTimes `json:"phases,omitzero"`

	QuestionAnchorTried bool   `json:"question_anchor_tried"`
	QuestionAnchorOK    bool   `json:"question_anchor_ok"`
	WallMS              int64  `json:"wall_ms"`
	Excluded            bool   `json:"excluded"`
	Error               string `json:"error"`
}

// GenRunReport is one configuration's run over one generated corpus.
type GenRunReport struct {
	Seed      uint64   `json:"seed"`
	Spec      Spec     `json:"spec"`
	Config    Config   `json:"config"`
	Trials    int      `json:"trials"`
	Rows      []GenRow `json:"rows"`
	Documents int      `json:"documents"`
	Questions int      `json:"questions"`

	// Conditions is the corpus's census — axis to value to count — carried on the report so
	// a slice can be read against how many records carried the condition. A group of three
	// and a group of three hundred read identically in a table otherwise.
	Conditions map[string]map[string]int `json:"conditions"`

	// Manifest is the ground truth for every question, carried so a recorded report can be
	// RE-GRADED offline: manifest plus the answers in Rows is everything a grading rule
	// needs, and neither the corpus nor a backend is required.
	//
	// It is here because it was missing when it was needed. The 2026-08-09 run reported
	// "answerable 0/89" and the harness had logged only pass/fail, so the question of what
	// the model actually said — and whether the rubric was right to reject it — could not be
	// answered without spending another 1.4 hours. A measurement that cannot be re-examined
	// without being repeated is not a measurement, it is a rumour.
	Manifest []GenQuestion `json:"manifest"`

	// Builds and IndexPasses are the property this runner exists for, recorded rather
	// than described. Both must be 1 however many questions and trials were asked.
	Builds      int `json:"builds"`
	IndexPasses int `json:"index_passes"`

	GenerateWall time.Duration `json:"generate_wall"`
	WriteWall    time.Duration `json:"write_wall"`
	IndexWall    time.Duration `json:"index_wall"`
	InferWall    time.Duration `json:"infer_wall"`
	TotalWall    time.Duration `json:"total_wall"`

	// DocumentsWritten, EmbedTexts and EmbedComputed are how "one build, one indexing
	// pass" is checked rather than claimed. If the corpus were rebuilt per trial these
	// would be N x T times the corpus, so asserting they equal the corpus once is the
	// property itself and not a proxy for it.
	DocumentsWritten int `json:"documents_written"`
	EmbedTexts       int `json:"embed_texts"`
	EmbedComputed    int `json:"embed_computed"`

	CacheHits     int     `json:"cache_hits"`
	CacheMisses   int     `json:"cache_misses"`
	CacheHitRate  float64 `json:"cache_hit_rate"`
	ModelIdentity string  `json:"model_identity"`
}

// GenRunOptions are the knobs a caller may want that are not part of Config.
type GenRunOptions struct {
	// Cache, when non-nil, is shared across runs so a second configuration over the same
	// corpus text reuses its vectors instead of recomputing them.
	Cache *VectorCache
	// IndexTimeout bounds the wait for the corpus to become searchable.
	IndexTimeout time.Duration
	// AskTimeout bounds one question.
	AskTimeout time.Duration
	// Progress, when non-nil, is called after each question with the row just produced.
	Progress func(GenRow)
	// ObserveRanks records, per question, the best position the answering document and its
	// superseded twin reached in any search the model issued. OFF by default: it wraps the
	// corpus, and a wrapper that existed for every caller would change what every earlier
	// recorded run measured. The wrapper used is the one searchobs.go already audits for
	// the forwarding problem, constructed WITHOUT a store so it performs no replay.
	ObserveRanks bool
	// PhaseTiming records, per question, where the time went: every LLM round-trip with its
	// prompt and completion size, every search, read, rerank and embedding call. OFF by
	// default because it wraps four interfaces, and a wrapper that existed for every caller
	// would change what every earlier recorded run measured.
	PhaseTiming bool
	// Client and Embedder override the backends the config would otherwise build. They
	// exist so the runner's own structure — one build, one indexing pass, one row per
	// question per trial — is testable without a live model; a runner whose only proof
	// is a live run is a runner nobody checks.
	Client   llm.Client
	Embedder llm.Embedder
}

// RunGenerated generates a corpus, indexes it ONCE, and asks every question `trials` times
// against it. The returned report carries the per-question rows and the costs, split.
func RunGenerated(ctx context.Context, cfg Config, spec Spec, trials int, opts GenRunOptions) (*GenRunReport, error) {
	genStart := time.Now()
	corpus, err := Generate(spec)
	if err != nil {
		return nil, fmt.Errorf("generate: %w", err)
	}
	return runCorpus(ctx, cfg, corpus, trials, opts, time.Since(genStart))
}

// RunGeneratedCorpus runs a sweep against a corpus the caller already has — a land loaded
// from disk, in practice. It is the same measurement as RunGenerated with the generation step
// removed, and it exists so a sweep can measure bytes whose identity was verified rather than
// bytes it produced itself a moment ago.
//
// It does NOT generate, and there is no fallback that would: a loader or a runner that
// quietly regenerated on a bad land would reproduce every recorded number and establish
// nothing.
func RunGeneratedCorpus(ctx context.Context, cfg Config, corpus *GenCorpus, trials int, opts GenRunOptions) (*GenRunReport, error) {
	if corpus == nil {
		return nil, errors.New("run: nil corpus")
	}
	return runCorpus(ctx, cfg, corpus, trials, opts, 0)
}

func runCorpus(ctx context.Context, cfg Config, corpus *GenCorpus, trials int, opts GenRunOptions, genWall time.Duration) (*GenRunReport, error) {
	if trials <= 0 {
		trials = 1
	}
	if opts.IndexTimeout <= 0 {
		opts.IndexTimeout = 90 * time.Minute
	}
	if opts.AskTimeout <= 0 {
		opts.AskTimeout = 10 * time.Minute
	}
	overall := time.Now()
	rep := &GenRunReport{
		Seed: corpus.Seed, Spec: corpus.Spec, Config: cfg, Trials: trials,
		Documents: len(corpus.Docs), Questions: len(corpus.Questions),
		Conditions: corpus.Conditions(),
		Manifest:   append([]GenQuestion(nil), corpus.Questions...),
		Builds:     1, GenerateWall: genWall,
	}

	dir, err := os.MkdirTemp("", "genrun-*")
	if err != nil {
		return nil, fmt.Errorf("mkdtemp: %w", err)
	}
	defer os.RemoveAll(dir)

	s, err := storage.NewFSGitStorage(dir)
	if err != nil {
		return nil, fmt.Errorf("new storage: %w", err)
	}
	defer s.Close()

	const ns, proj = "genrun", "corpus"
	if err := s.CreateProject(ns, proj); err != nil {
		return nil, fmt.Errorf("create project: %w", err)
	}

	// --- write (once) ---
	writeStart := time.Now()
	for _, d := range corpus.Docs {
		if _, werr := s.WriteFileVersioned(ns, proj, d.Path, d.Text(), ""); werr != nil {
			return nil, fmt.Errorf("write %s: %w", d.Path, werr)
		}
		rep.DocumentsWritten++
	}
	if !s.WaitForWAL(20 * time.Minute) {
		return nil, errors.New("WAL drain timed out")
	}
	rep.WriteWall = time.Since(writeStart)

	// The recorder is created once and reset per question; a sweep asks questions
	// sequentially, so one recorder is enough and the per-question snapshot is exact.
	var rec *phaseRecorder
	if opts.PhaseTiming {
		rec = newPhaseRecorder()
	}

	// --- index (once) ---
	var embedder llm.Embedder
	if cfg.Vector && cfg.EmbedModel != "" {
		e := opts.Embedder
		if e == nil {
			built, eErr := llm.NewEmbedder(llm.LLMConfig{Provider: cfg.Provider, BaseURL: cfg.BaseURL, Model: cfg.EmbedModel})
			if eErr != nil {
				return nil, fmt.Errorf("new embedder: %w", eErr)
			}
			if _, probeErr := built.Embed(ctx, "probe"); probeErr != nil {
				return nil, fmt.Errorf("embedder probe: %w", probeErr)
			}
			e = built
		}
		// The cache is ALWAYS installed, private when the caller supplied none. Its
		// counters are how EmbedTexts and EmbedComputed are known, and a text embedded
		// twice inside one run is the same waste as one embedded twice across runs.
		cache := opts.Cache
		if cache == nil {
			cache = NewVectorCache()
		}
		caching := NewCachingEmbedder(e, cache)
		use := llm.Embedder(caching)
		// Timed OUTSIDE the cache, so what is recorded is the time the pipeline actually
		// spends asking for a vector — a cache hit is fast and should read as fast. The
		// recorder is reset per question, so the indexing pass below is not counted.
		if rec != nil {
			use = &timedEmbedder{inner: use, rec: rec}
		}
		// The cache may be SHARED across runs, so its counters are cumulative. Every
		// figure this report carries is THIS run's, taken as a difference — a report that
		// quietly included a previous run's hits would overstate exactly the thing the
		// cache is being judged on.
		baseHits, baseMisses, _ := cache.Stat()
		indexStart := time.Now()
		s.SetVectorConfig(&storage.VectorIndexConfig{
			Embedder: use, Model: cfg.EmbedModel,
			Provider: cfg.Provider, BaseURL: cfg.BaseURL,
		})
		// The identity is only derived once the store has the config, and the store needs
		// the embedder to be configured — so it is supplied here, before any indexing
		// starts. Until it is set the cache is inert, which is the safe direction.
		rep.ModelIdentity = s.VectorStatus().ModelIdentity
		caching.SetIdentity(rep.ModelIdentity)
		s.StartVectorWorker(ctx, 0)
		rep.IndexPasses = 1
		if err := waitIndexed(ctx, s, ns, proj, len(corpus.Docs), opts.IndexTimeout); err != nil {
			return nil, err
		}
		rep.IndexWall = time.Since(indexStart)
		embedder = use
		hits, misses, _ := cache.Stat()
		rep.CacheHits, rep.CacheMisses = hits-baseHits, misses-baseMisses
		rep.EmbedTexts = rep.CacheHits + rep.CacheMisses
		rep.EmbedComputed = rep.CacheMisses
		if rep.EmbedTexts > 0 {
			rep.CacheHitRate = float64(rep.CacheHits) / float64(rep.EmbedTexts)
		}
	}

	client := opts.Client
	if client == nil {
		built, cErr := llm.NewClient(llm.LLMConfig{
			Provider: cfg.Provider, BaseURL: cfg.BaseURL, Model: cfg.Model, Temperature: cfg.Temperature,
		})
		if cErr != nil {
			return nil, fmt.Errorf("new client: %w", cErr)
		}
		client = built
	}
	root, err := s.ProjectPath(ns, proj)
	if err != nil {
		return nil, fmt.Errorf("project path: %w", err)
	}

	// The times the generator chose, presented through the one method that carries them.
	timed := NewTimedStore(s, corpus.Times())

	// --- ask (trials x questions, against the ONE corpus) ---
	inferStart := time.Now()
	for trial := 0; trial < trials; trial++ {
		for _, q := range corpus.Questions {
			row := askOne(ctx, cfg, client, s, timed, ns, proj, root, embedder, corpus, q, trial, opts.AskTimeout, opts.ObserveRanks, rec)
			rep.Rows = append(rep.Rows, row)
			if opts.Progress != nil {
				opts.Progress(row)
			}
		}
	}
	rep.InferWall = time.Since(inferStart)
	rep.TotalWall = time.Since(overall)
	return rep, nil
}

// askOne runs one question once. A fresh Corpus adapter per question is deliberate and is
// NOT a rebuild: the adapter is a few pointers over the already-built store, and it holds
// the per-question chunk filter and the last-coverage record, both of which are per-Ask
// state that must not leak between questions.
func askOne(
	ctx context.Context, cfg Config, client llm.Client, s *storage.FSGitStorage,
	store librariansrc.Store, ns, proj, root string, embedder llm.Embedder,
	corpus *GenCorpus, q GenQuestion, trial int, timeout time.Duration, observeRanks bool,
	rec *phaseRecorder,
) GenRow {
	row := GenRow{
		Seed: corpus.Seed, Config: cfg.Name, Trial: trial,
		QuestionID: q.ID, Question: q.Text, Answerable: q.Answerable,
		AnswerPath: q.AnswerPath, AnswerLine: q.AnswerLine,
		AnswerGapLines: q.AnswerGapLines, NearMisses: q.NearMisses,
		DocLines: q.DocLines, Shape: q.Shape,
		Overlap: q.Overlap, Facets: q.Facets,
		Superseded: q.SupersededPath != "", AnswerTime: q.AnswerTime,

		Cell: q.Cell, SupersededDateRelation: q.SupersededDateRelation,
		SupersededRetracted: q.SupersededRetracted, SupersededBalance: q.SupersededBalance,
		SupersededPath: q.SupersededPath, RetractionPath: q.RetractionPath,
		RestateCurrentDocs: q.RestateCurrentDocs, RestateSupersededDocs: q.RestateSupersededDocs,
		SupersededValue: q.SupersededValue,

		RedCell: q.RedCell, RedDuplication: q.RedDuplication,
		RedCompleteness: q.RedCompleteness, RedProximity: q.RedProximity,
		DuplicatePaths: q.DuplicatePaths, ComplementPath: q.ComplementPath,
		GroupValue: q.GroupValue, ComplementValue: q.ComplementValue,
	}

	if cfg.CanonicalizeState {
		if err := CanonicalizeBackendState(ctx, client); err != nil {
			row.Excluded = true
			row.Error = "canonicalize state: " + err.Error()
			return row
		}
		if cfg.Rerank && cfg.RerankURL != "" {
			if err := CanonicalizeJudgeState(ctx, librarian.NewHTTPCrossEncoder(cfg.RerankURL, cfg.RerankModel)); err != nil {
				row.Excluded = true
				row.Error = "canonicalize judge state: " + err.Error()
				return row
			}
		}
	}

	c := librariansrc.NewCorpus(store, ns, proj).WithLogger(discardLogger())
	if embedder != nil {
		c.WithVectorSearch(s)
		c.WithChunkFilter(embedAdapter{embedder}, q.Text)
	}
	if rec != nil {
		rec.Reset()
	}

	// The corpus the loop is given. Unwrapped unless ranks were asked for, so the default
	// path is byte-for-byte what it was.
	var corpusForAsk librarian.Corpus = c
	var ranks *searchObserver
	if observeRanks {
		watch := map[string]string{}
		if q.AnswerPath != "" {
			watch[q.AnswerPath] = "answer"
		}
		if q.SupersededPath != "" {
			watch[q.SupersededPath] = "superseded"
		}
		if q.RetractionPath != "" {
			watch[q.RetractionPath] = "retraction"
		}
		// Every group document shares ONE label, so bestRank("group") is the best position
		// any of them reached — which is the question "did the group get near the seats",
		// not "did this particular paraphrase".
		for _, p := range q.DuplicatePaths {
			watch[p] = "group"
		}
		if q.ComplementPath != "" {
			watch[q.ComplementPath] = "complement"
		}
		ranks = newSearchObserver(c, nil, ns, proj).watchPaths(watch)
		corpusForAsk = ranks
	}
	// Timed OUTERMOST, so a search's recorded wall includes everything the loop waited for
	// on that call — including the rank observer, which does no replay here and costs a map
	// lookup per hit.
	if rec != nil {
		corpusForAsk = &timedCorpus{inner: corpusForAsk, rec: rec}
	}

	askClient := client
	if rec != nil {
		askClient = &timedClient{inner: client, rec: rec}
	}
	lib := librarian.New(askClient, cfg.MaxSteps).WithLogger(discardLogger())
	lib.SetRerank(cfg.Rerank)
	if cfg.NotFoundOff {
		lib.SetNotFoundDetection(false)
	}
	ce := librarian.NewHTTPCrossEncoder(cfg.RerankURL, cfg.RerankModel)
	if rec != nil && ce != nil {
		ce = &timedCrossEncoder{inner: ce, rec: rec}
	}
	lib.SetCrossEncoder(ce)
	if cfg.SystemSuffix != "" {
		lib.WithSystemSuffix(cfg.SystemSuffix)
	}

	askCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	start := time.Now()
	res, askErr := lib.Ask(askCtx, librarian.Request{
		Question: q.Text, Root: root, IgnorePatterns: []string{".shoka*"}, Corpus: corpusForAsk,
	})
	elapsed := time.Since(start)
	row.WallMS = elapsed.Milliseconds()
	if rec != nil {
		row.Phases = rec.Snapshot()
		row.Phases.Attribute(elapsed)
	}
	if askErr != nil && !errors.Is(askErr, librarian.ErrEmptySynthesis) {
		row.Excluded = true
		row.Error = askErr.Error()
		return row
	}

	// Graded from the MANIFEST. No document is opened; 9cfbdc7's demonstration discards
	// the corpus entirely and grades anyway, and this is the same call.
	g := GradeAgainst(q, res.Answer)
	row.Correct = g.Correct
	row.Score = g.Score
	row.Details = g.Details
	row.Answer = res.Answer
	row.Steps = res.Trace.Steps
	row.SearchExhausted = res.Trace.SearchExhausted
	if ranks != nil {
		row.SearchCount = ranks.searchCount()
		row.AnswerFusedRank = ranks.bestRank("answer")
		row.SupersededFusedRank = ranks.bestRank("superseded")
		row.RetractionFusedRank = ranks.bestRank("retraction")
		row.ComplementFusedRank = ranks.bestRank("complement")
		row.GroupBestFusedRank = ranks.bestRank("group")
	}
	row.RerankCalls = res.Trace.RerankCalls
	row.RerankDegraded = res.Trace.RerankDegraded
	row.QuestionAnchorTried, row.QuestionAnchorOK = c.QuestionAnchorState()
	for _, call := range res.Calls {
		row.Tools = append(row.Tools, call.Tool)
		if call.Tool == "read" && !call.Refused && call.Path != "" {
			row.ReadPaths = append(row.ReadPaths, call.Path)
		}
	}
	return row
}

// waitIndexed blocks until every document has been processed AND a hybrid search stops
// reporting Degraded. Both are needed: the counter reaching the target only says the
// embeddings finished, while the project is marked ready at the end of the reconcile sweep,
// and searching in that window returns Degraded.
func waitIndexed(ctx context.Context, s *storage.FSGitStorage, ns, proj string, docs int, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		_, _, embedded, failed, _, _ := s.VectorCounters()
		if int(embedded+failed) >= docs {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		res, err := s.SearchFilesHybrid(ctx, ns, proj, "readiness probe", "content", 1)
		if err == nil && !res.Degraded {
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("index did not become searchable within %s", timeout)
}

// Summary counts the rows by side, which is what a report leads with.
func (r *GenRunReport) Summary() (answerableCorrect, answerableTotal, declined, notFoundTotal, excluded int) {
	for _, row := range r.Rows {
		if row.Excluded {
			excluded++
			continue
		}
		if row.Answerable {
			answerableTotal++
			if row.Correct {
				answerableCorrect++
			}
			continue
		}
		notFoundTotal++
		if row.Correct {
			declined++
		}
	}
	return
}

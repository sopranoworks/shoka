package libbench

// Retrieval only: where does each planted document land? (2026-08-12 directive "rank check").
//
// Three directives in a row have spent an hour each answering questions on a corpus whose
// complementary document turned out to sit at fused rank 1 — which is the one arrangement in
// which the seat budget cannot exclude it. This runs the first half of that pipeline and
// stops: generate, write, index, search, record ranks. **No LLM client is constructed, no
// question is asked, and no cross-encoder is called.**
//
// # What this measures, and what it stands in for
//
// The rank recorded here is the FUSED rank returned by the same corpus adapter the librarian
// searches through (`librariansrc.Corpus.Search`), at the same width the librarian asks for
// when reranking (`rankCandidates`). It is therefore the same quantity the sweeps recorded as
// `ComplementFusedRank`, taken at the same seam.
//
// One difference, and it is the reason a calibration cell exists: in a sweep the QUERY is
// whatever the model decided to search for, while here it is the question verbatim. The
// model's rewrites are not reproducible without running the model, so the check uses the
// question and REPORTS the substitution rather than hiding it. Whether the substitution
// matters is itself checked — against the ranks the sweeps already recorded on the same
// corpus condition.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"time"

	"github.com/sopranoworks/shoka/internal/librariansrc"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
)

// The two numbers the pass condition is expressed against, and as of 2026-08-28 they have
// different standing from each other. The old comment here said both "mirror unexported
// production constants (pkg/librarian: rerankCandidates, autoReadCount) and are repeated
// rather than imported because libbench must not depend on them". Neither half survived:
// libbench imports pkg/librarian already (librarian.Result is in its signatures), and one of
// the two production constants no longer exists.
//
//   - The AUTO-READ COUNT is librarian.AutoReadPlaces() now. It was exported on 2026-08-26
//     for exactly this, and its own doc comment says why: "a second spelling of the number
//     would let the check and the loop disagree about what 'served' means while both stayed
//     green". This file held that second spelling for two days.
//   - `rankCandidates` is NOT a mirror of anything any more, and saying it was is worse than
//     saying nothing. `rerankCandidates = 30` was deleted from production
//     (pkg/search/rerank.go records the removal: "that is the expression's, and
//     it is `limit`") — the width is now whatever a caller passes, so there is no declaration
//     to read. 30 is what this check has always used and what its recorded runs mean; it is
//     kept, restated as the check's OWN number rather than a copy of a constant that is gone,
//     and reading the real width instead needs the limit threaded from the caller that sets
//     it. Named in reports/2026-08-28-every-copy.md as too large for that sweep.
const (
	// rankCandidates is the width THIS CHECK measures against: the size of the candidate
	// set a document must stay inside. It is the check's own number, not a mirror.
	rankCandidates = 30
)

// RankLimit and RankSeatCut expose those two numbers to a harness that reports them.
func RankLimit() int   { return rankCandidates }
func RankSeatCut() int { return librarian.AutoReadPlaces() }

// RankCandidate is one returned hit with both retrieval signals, so the fused position can be
// read against the halves that produced it. A nil signal means the document was not in that
// half at all, which is a different statement from scoring badly in it.
type RankCandidate struct {
	Path  string   `json:"path"`
	Kind  string   `json:"kind"`
	Sim   *float64 `json:"similarity,omitempty"`
	Lex   *float64 `json:"lexical,omitempty"`
	Fused int      `json:"fused_rank"`
	// SimRank / LexRank are 1-based positions within the candidates carrying that signal,
	// computed over the returned set. 0 means the document carries no such signal.
	SimRank int `json:"sim_rank"`
	LexRank int `json:"lex_rank"`
}

// RankVariant is one query to search with. It exists because a corpus that survives the
// question verbatim can collapse under a single term — measured, not supposed: the 2026-08-12
// sweep recorded 113 model searches, none of them the question, and the corpus that scored
// 81 % verbatim scored 41 % under what the model actually asked.
type RankVariant struct {
	Name  string
	Query func(GenQuestion) string
}

// RankRow is one question's retrieval outcome under ONE query variant.
type RankRow struct {
	QuestionID string `json:"question_id"`
	Question   string `json:"question"`
	// Variant names the query kind, and Query is the text actually searched with. Both are
	// recorded so a table of ranks says which question was asked to produce them.
	Variant string `json:"variant,omitempty"`
	Query   string `json:"query,omitempty"`

	RedCell         string `json:"red_cell,omitempty"`
	RedDuplication  string `json:"red_duplication,omitempty"`
	RedCompleteness string `json:"red_completeness,omitempty"`
	RedProximity    string `json:"red_proximity,omitempty"`
	RedHost         string `json:"red_host,omitempty"`

	ComplementPath string   `json:"complement_path,omitempty"`
	DuplicatePaths []string `json:"duplicate_paths,omitempty"`
	DecoyPaths     []string `json:"decoy_paths,omitempty"`

	// Returned is how many candidates the search produced; the ranks below are positions
	// within it, 1-based, and 0 means "never returned".
	Returned       int             `json:"returned"`
	ComplementRank int             `json:"complement_fused_rank"`
	GroupRanks     []int           `json:"group_fused_ranks,omitempty"`
	GroupBestRank  int             `json:"group_best_fused_rank"`
	DecoyBestRank  int             `json:"decoy_best_fused_rank,omitempty"`
	ComplementSim  int             `json:"complement_sim_rank"`
	ComplementLex  int             `json:"complement_lex_rank"`
	GroupBestSim   int             `json:"group_best_sim_rank"`
	GroupBestLex   int             `json:"group_best_lex_rank"`
	Candidates     []RankCandidate `json:"candidates,omitempty"`
	SearchMS       int64           `json:"search_ms"`
	Error          string          `json:"error,omitempty"`
}

// RankReport is one corpus's rank check.
type RankReport struct {
	Seed       uint64                    `json:"seed"`
	Spec       Spec                      `json:"spec"`
	Documents  int                       `json:"documents"`
	Questions  int                       `json:"questions"`
	Conditions map[string]map[string]int `json:"conditions"`
	Limit      int                       `json:"limit"`
	SeatCut    int                       `json:"seat_cut"`
	Rows       []RankRow                 `json:"rows"`

	WriteWall  time.Duration `json:"write_wall"`
	IndexWall  time.Duration `json:"index_wall"`
	SearchWall time.Duration `json:"search_wall"`
	TotalWall  time.Duration `json:"total_wall"`

	EmbedTexts    int    `json:"embed_texts"`
	EmbedComputed int    `json:"embed_computed"`
	ModelIdentity string `json:"model_identity"`

	// IndexBytes is the vector index DB's size on disk once the probe's writes and
	// embedding have finished — the fourth thing a chunking change trades, beside Rows,
	// EmbedTexts/EmbedComputed and the wall clocks (open.md item BX). 0 if it could not
	// be stat'd (the index was never built, e.g. every document failed to embed).
	IndexBytes int64 `json:"index_bytes"`
}

// RankOptions are the knobs the probe needs. There is deliberately no Client field: this
// runner cannot ask a question even by accident.
type RankOptions struct {
	Cache    *VectorCache
	Embedder llm.Embedder
	// IndexTimeout bounds the readiness half of the index wait; zero means ctx. See
	// GenRunOptions.IndexTimeout, and waitIndexBuilt.
	IndexTimeout time.Duration
	Progress     func(RankRow)
	// Variants are the queries to search with, each producing one row per question. Empty
	// means the single default variant "verbatim", which is the question itself — so a
	// caller written before variants existed measures exactly what it measured.
	Variants []RankVariant
	// Questions, when non-empty, restricts the probe to those question IDs.
	Questions []string
}

// RankProbe writes a corpus, indexes it once, and searches it once per question, recording
// where every planted document landed. It runs no inference beyond the embeddings the index
// and the query need.
func RankProbe(ctx context.Context, cfg Config, corpus *GenCorpus, opts RankOptions) (*RankReport, error) {
	if corpus == nil {
		return nil, errors.New("rank probe: nil corpus")
	}
	if !cfg.Vector || cfg.EmbedModel == "" {
		// A rank check on the lexical half alone would answer a question nobody asked: the
		// recorded rank-1 results are FUSED ranks, and refusing is better than silently
		// measuring half the pipeline.
		return nil, errors.New("rank probe: needs the vector half configured (cfg.Vector, cfg.EmbedModel)")
	}
	overall := time.Now()

	ic, err := buildIndexedCorpus(ctx, cfg, corpus, opts.Cache, opts.Embedder, opts.IndexTimeout, nil)
	if err != nil {
		return nil, err
	}
	defer ic.Close()

	rep := &RankReport{
		Seed: corpus.Seed, Spec: corpus.Spec,
		Documents: len(corpus.Docs), Questions: len(corpus.Questions),
		Conditions: corpus.Conditions(),
		Limit:      rankCandidates, SeatCut: librarian.AutoReadPlaces(),
		WriteWall: ic.writeWall, IndexWall: ic.indexWall,
		EmbedTexts:    ic.cacheHits + ic.cacheMisses,
		EmbedComputed: ic.cacheMisses,
		ModelIdentity: ic.modelIdentity,
	}

	kindOf := make(map[string]string, len(corpus.Docs))
	for _, d := range corpus.Docs {
		kindOf[d.Path] = d.Kind
	}

	variants := opts.Variants
	if len(variants) == 0 {
		variants = []RankVariant{{Name: "verbatim", Query: func(q GenQuestion) string { return q.Text }}}
	}
	only := questionFilter(opts.Questions)

	searchStart := time.Now()
	for _, v := range variants {
		for _, q := range corpus.Questions {
			if !q.Answerable || q.RedCell == "" || !only(q.ID) {
				continue
			}
			row := rankOne(ctx, ic, corpus, q, v, kindOf)
			rep.Rows = append(rep.Rows, row)
			if opts.Progress != nil {
				opts.Progress(row)
			}
		}
	}
	rep.SearchWall = time.Since(searchStart)
	rep.TotalWall = time.Since(overall)
	if fi, statErr := os.Stat(ic.store.VectorIndexPath(genRunNS, genRunProject)); statErr == nil {
		rep.IndexBytes = fi.Size()
	}
	return rep, nil
}

// rankOne searches for one question and records where its planted documents landed.
//
// The adapter is built exactly as askOne builds it — same store, same vector searcher, same
// per-question chunk filter — because a rank measured through a differently-configured corpus
// is a rank in a different pipeline.
func rankOne(ctx context.Context, ic *indexedCorpus, corpus *GenCorpus, q GenQuestion, v RankVariant, kindOf map[string]string) RankRow {
	query := q.Text
	if v.Query != nil {
		query = v.Query(q)
	}
	row := RankRow{
		QuestionID: q.ID, Question: q.Text, Variant: v.Name, Query: query,
		RedCell: q.RedCell, RedDuplication: q.RedDuplication,
		RedCompleteness: q.RedCompleteness, RedProximity: q.RedProximity,
		RedHost:        q.RedHost,
		ComplementPath: q.ComplementPath, DuplicatePaths: q.DuplicatePaths,
		DecoyPaths: q.DecoyPaths,
	}

	c := librariansrc.NewCorpus(NewTimedStore(ic.store, corpus.Times()), genRunNS, genRunProject).
		WithLogger(discardLogger())
	c.WithVectorSearch(ic.store)

	start := time.Now()
	hits, err := c.Search(ctx, query, rankCandidates)
	row.SearchMS = time.Since(start).Milliseconds()
	if err != nil {
		row.Error = err.Error()
		return row
	}

	// The two half-rankings, derived from the signals the hits carry rather than recomputed
	// from the index: a document's position among the candidates that have a similarity, and
	// among those that have a lexical score. The FUSED order is production's own — nothing
	// here re-sorts it.
	simRank := halfRanks(hits, func(h librarian.Hit) *float64 { return h.Similarity })
	lexRank := halfRanks(hits, func(h librarian.Hit) *float64 { return h.Lexical })

	row.Returned = len(hits)
	for i, h := range hits {
		row.Candidates = append(row.Candidates, RankCandidate{
			Path: h.Path, Kind: kindOf[h.Path], Sim: h.Similarity, Lex: h.Lexical,
			Fused: i + 1, SimRank: simRank[h.Path], LexRank: lexRank[h.Path],
		})
	}
	at := make(map[string]int, len(hits))
	for i, h := range hits {
		if _, seen := at[h.Path]; !seen {
			at[h.Path] = i + 1
		}
	}

	row.ComplementRank = at[q.ComplementPath]
	row.ComplementSim, row.ComplementLex = simRank[q.ComplementPath], lexRank[q.ComplementPath]
	for _, p := range q.DuplicatePaths {
		r := at[p]
		row.GroupRanks = append(row.GroupRanks, r)
		if r > 0 && (row.GroupBestRank == 0 || r < row.GroupBestRank) {
			row.GroupBestRank = r
			row.GroupBestSim, row.GroupBestLex = simRank[p], lexRank[p]
		}
	}
	for _, p := range q.DecoyPaths {
		if r := at[p]; r > 0 && (row.DecoyBestRank == 0 || r < row.DecoyBestRank) {
			row.DecoyBestRank = r
		}
	}
	return row
}

// halfRanks positions the candidates that carry one signal, best first. Documents without the
// signal get no rank at all (0), because "absent from this half" and "last in this half" are
// different facts and the whole point of the breakdown is to tell them apart.
//
// Ties break on path, which is the tie-break the path's own fusion uses (search.rrfBefore),
// so identical copies are numbered the same way here as they are there.
func halfRanks(hits []librarian.Hit, sel func(librarian.Hit) *float64) map[string]int {
	type row struct {
		path string
		v    float64
	}
	var rows []row
	for _, h := range hits {
		if v := sel(h); v != nil {
			rows = append(rows, row{h.Path, *v})
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].v != rows[j].v {
			return rows[i].v > rows[j].v
		}
		return rows[i].path < rows[j].path
	})
	out := make(map[string]int, len(rows))
	for i, r := range rows {
		if _, seen := out[r.path]; !seen {
			out[r.path] = i + 1
		}
	}
	return out
}

// --- the shared build: write once, index once ---

const (
	genRunNS      = "genrun"
	genRunProject = "corpus"
)

// indexedCorpus is a generated corpus written to a temporary store and indexed once. It is
// shared by the answering runner and the rank probe on purpose: two implementations of "write
// it and index it" would eventually differ, and every number either of them produces would
// then be about a slightly different pipeline.
type indexedCorpus struct {
	store    *storage.FSGitStorage
	dir      string
	root     string
	embedder llm.Embedder
	// built is the embedder THIS corpus constructed from the endpoint, closed with it; see
	// trialEnv.embedder.
	built io.Closer

	written     int
	indexPasses int
	writeWall   time.Duration
	indexWall   time.Duration

	cacheHits     int
	cacheMisses   int
	modelIdentity string
}

func (ic *indexedCorpus) Close() {
	if ic == nil {
		return
	}
	if ic.store != nil {
		ic.store.Close()
	}
	if ic.built != nil {
		_ = ic.built.Close()
	}
	if ic.dir != "" {
		os.RemoveAll(ic.dir)
	}
}

func buildIndexedCorpus(
	ctx context.Context, cfg Config, corpus *GenCorpus, cache *VectorCache,
	embedder llm.Embedder, indexTimeout time.Duration, rec *phaseRecorder,
) (*indexedCorpus, error) {
	dir, err := os.MkdirTemp("", "genrun-*")
	if err != nil {
		return nil, fmt.Errorf("mkdtemp: %w", err)
	}
	ic := &indexedCorpus{dir: dir}

	s, err := storage.NewFSGitStorage(dir)
	if err != nil {
		os.RemoveAll(dir)
		return nil, fmt.Errorf("new storage: %w", err)
	}
	ic.store = s

	if err := s.CreateProject(genRunNS, genRunProject); err != nil {
		ic.Close()
		return nil, fmt.Errorf("create project: %w", err)
	}
	root, err := s.ProjectPath(genRunNS, genRunProject)
	if err != nil {
		ic.Close()
		return nil, fmt.Errorf("project path: %w", err)
	}
	ic.root = root

	// --- write (once) ---
	writeStart := time.Now()
	for _, d := range corpus.Docs {
		_, werr := s.WriteFileVersioned(genRunNS, genRunProject, d.Path, d.Text(), "")
		if errors.Is(werr, storage.ErrWriteDisabled) {
			// The WAL refuses past its threshold (1000 entries by default), and a
			// corpus in the thousands — which is what lands exist to provide — fills
			// it mid-burst. Drain and retry the one refused write; a corpus that
			// cannot be written is not a smaller corpus.
			if !s.WaitForWAL(storage.WALDrainCeilingBulk) {
				ic.Close()
				return nil, fmt.Errorf("write %s: WAL did not drain", d.Path)
			}
			_, werr = s.WriteFileVersioned(genRunNS, genRunProject, d.Path, d.Text(), "")
		}
		if werr != nil {
			ic.Close()
			return nil, fmt.Errorf("write %s: %w", d.Path, werr)
		}
		ic.written++
	}
	if !s.WaitForWAL(storage.WALDrainCeilingBulk) {
		ic.Close()
		return nil, errors.New("WAL drain timed out")
	}
	ic.writeWall = time.Since(writeStart)

	// --- index (once) ---
	if !cfg.Vector || cfg.EmbedModel == "" {
		return ic, nil
	}
	e := embedder
	if e == nil {
		// RequestTimeout passed through, as in buildTrialEnv; see the note there.
		built, eErr := llm.NewEmbedder(llm.LLMConfig{
			Provider: cfg.EmbedderProvider(), BaseURL: cfg.EmbedderBaseURL(), Model: cfg.EmbedModel,
			RequestTimeout: cfg.RequestTimeout,
		})
		if eErr != nil {
			ic.Close()
			return nil, fmt.Errorf("new embedder: %w", eErr)
		}
		if c, ok := built.(io.Closer); ok {
			ic.built = c
		}
		if _, probeErr := built.Embed(ctx, "probe"); probeErr != nil {
			ic.Close()
			return nil, fmt.Errorf("embedder probe: %w", probeErr)
		}
		e = built
	}
	// The cache is ALWAYS installed, private when the caller supplied none. Its counters are
	// how EmbedTexts and EmbedComputed are known, and a text embedded twice inside one run is
	// the same waste as one embedded twice across runs.
	if cache == nil {
		cache = NewVectorCache()
	}
	caching := NewCachingEmbedder(e, cache)
	use := llm.Embedder(caching)
	// Timed OUTSIDE the cache, so what is recorded is the time the pipeline actually spends
	// asking for a vector — a cache hit is fast and should read as fast. The recorder is reset
	// per question, so the indexing pass below is not counted.
	if rec != nil {
		use = &timedEmbedder{inner: use, rec: rec}
	}
	// The cache may be SHARED across runs, so its counters are cumulative. Every figure this
	// report carries is THIS run's, taken as a difference — a report that quietly included a
	// previous run's hits would overstate exactly the thing the cache is being judged on.
	baseHits, baseMisses, _ := cache.Stat()
	indexStart := time.Now()
	s.SetVectorConfig(&storage.VectorIndexConfig{
		Embedder: use, Model: cfg.EmbedModel,
		Provider: cfg.EmbedderProvider(), BaseURL: cfg.EmbedderBaseURL(),
		MaxInputTokens: cfg.EmbedInputTokens,
	})
	// The identity is only derived once the store has the config, and the store needs the
	// embedder to be configured — so it is supplied here, before any indexing starts. Until it
	// is set the cache is inert, which is the safe direction.
	ic.modelIdentity = s.VectorStatus().ModelIdentity
	caching.SetIdentity(ic.modelIdentity)
	s.StartVectorWorker(ctx, 0)
	ic.indexPasses = 1
	if err := waitIndexBuilt(ctx, s, genRunNS, genRunProject, len(corpus.Docs), cfg.RequestTimeout, indexTimeout); err != nil {
		ic.Close()
		return nil, err
	}
	ic.indexWall = time.Since(indexStart)
	ic.embedder = use
	hits, misses, _ := cache.Stat()
	ic.cacheHits, ic.cacheMisses = hits-baseHits, misses-baseMisses
	return ic, nil
}

// questionFilter turns a list of question IDs into a predicate. An empty list means "every
// question", so a caller that does not restrict the run is unaffected.
func questionFilter(ids []string) func(string) bool {
	if len(ids) == 0 {
		return func(string) bool { return true }
	}
	want := make(map[string]bool, len(ids))
	for _, id := range ids {
		want[id] = true
	}
	return func(id string) bool { return want[id] }
}

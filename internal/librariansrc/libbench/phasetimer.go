package libbench

// Where the time in a question actually goes (2026-08-12 directive "extreme duplication" §1).
//
// The last three sweeps recorded generate / write / index / infer and NOTHING INSIDE infer.
// Asked where ~37 s per question went, the only honest answer was "not recorded". This is the
// fix, and it is built to a hard constraint: **it changes no production code.** Every timer
// here wraps an INTERFACE the harness already supplies — llm.Client, llm.Embedder,
// librarian.Corpus, librarian.CrossEncoder — so what is measured is the shipped pipeline
// with a stopwatch on its seams, not an instrumented variant of it.
//
// # What that boundary can and cannot see
//
// It CAN separate, per question: every LLM round-trip individually with its prompt and
// completion size; every corpus Search; every corpus Read (the auto-read fetch); every rerank
// call; and every embedding call.
//
// It CANNOT separate what happens INSIDE one call. `Corpus.Search` reaches
// `SearchFilesHybrid`, which does the vector half, the lexical half and the RRF fusion behind
// one function call in internal/storage; timing those three apart would mean editing
// production code, which §3 forbids. So they are reported together as SEARCH, and the report
// says so rather than implying a decomposition it does not have.
//
// Embedding IS separable, because the embedder is its own interface — and measuring it is
// what showed that it lives on the READ path rather than the search path (see EmbedWall).
//
// Likewise the auto-read SELECTION logic (which candidates get seats) runs inside the
// librarian between a Search and the Reads that follow; only the Reads are visible here. The
// unattributed remainder in the sum is where that, and every other in-process step, lands —
// and it is REPORTED rather than distributed, because a residual folded into a named phase is
// a number that looks measured and is not.

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// RoundTrip is one LLM call: how long it took and how much text went each way.
//
// Sizes are CHARACTERS, not tokens. The harness cannot see the tokeniser without asking the
// backend, and a character count that says it is a character count is worth more than a token
// estimate that would be quietly wrong by whatever the ratio happens to be for this model.
type RoundTrip struct {
	N               int   `json:"n"` // 1-based index within the question
	WallMS          int64 `json:"wall_ms"`
	PromptChars     int   `json:"prompt_chars"`
	CompletionChars int   `json:"completion_chars"`
	ToolCalls       int   `json:"tool_calls"` // tool_use blocks the model returned
}

// PhaseTimes is one question's breakdown. Every field is wall time at a seam, so the parts
// are comparable with each other and with the whole.
type PhaseTimes struct {
	RoundTrips []RoundTrip `json:"round_trips"`

	LLMCalls   int   `json:"llm_calls"`
	LLMWallMS  int64 `json:"llm_wall_ms"`
	SearchWall int64 `json:"search_wall_ms"`
	SearchN    int   `json:"search_calls"`
	ReadWall   int64 `json:"read_wall_ms"`
	ReadN      int   `json:"read_calls"`
	ListWall   int64 `json:"list_wall_ms"`
	ListN      int   `json:"list_calls"`
	RerankWall int64 `json:"rerank_wall_ms"`
	RerankN    int   `json:"rerank_calls_timed"`

	// EmbedWall is time inside the embedder. It is NOT a sibling of the others — it is
	// already counted inside another phase — so it is reported as a component and never
	// added alongside.
	//
	// MEASURED 2026-08-12, correcting what this comment first claimed: the embedding is
	// almost entirely inside READ, not inside Search. Over 32 questions the mean was
	// embed 3437 ms against read 3370 ms and search 286 ms, and embed <= read+search held
	// on every row. The chunk filter anchors each candidate's excerpt against the question
	// vector, and that runs on the Read path, not on the search path.
	EmbedWall int64 `json:"embed_wall_ms"`
	EmbedN    int   `json:"embed_calls"`

	// TotalMS is the whole question, measured around the Ask. Attributed is the sum of the
	// sibling phases; Remainder is what none of them accounts for. Remainder is reported,
	// never distributed.
	TotalMS     int64 `json:"total_ms"`
	AttributedM int64 `json:"attributed_ms"`
	RemainderMS int64 `json:"remainder_ms"`
}

// Attribute fills the derived fields. Siblings are LLM + Search + Read + List + Rerank;
// EmbedWall is deliberately excluded because it is inside SearchWall.
func (p *PhaseTimes) Attribute(total time.Duration) {
	p.TotalMS = total.Milliseconds()
	p.AttributedM = p.LLMWallMS + p.SearchWall + p.ReadWall + p.ListWall + p.RerankWall
	p.RemainderMS = p.TotalMS - p.AttributedM
}

// phaseRecorder collects one question's timings. One recorder is shared by the wrappers and
// reset between questions, which is safe because a sweep asks questions sequentially; the
// mutex is there because a librarian may issue tool calls from more than one goroutine.
type phaseRecorder struct {
	mu sync.Mutex
	p  PhaseTimes
}

func newPhaseRecorder() *phaseRecorder { return &phaseRecorder{} }

func (r *phaseRecorder) Reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.p = PhaseTimes{}
}

func (r *phaseRecorder) Snapshot() PhaseTimes {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.p
	out.RoundTrips = append([]RoundTrip(nil), r.p.RoundTrips...)
	return out
}

func (r *phaseRecorder) addRoundTrip(d time.Duration, promptChars, completionChars, toolCalls int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.p.LLMCalls++
	r.p.LLMWallMS += d.Milliseconds()
	r.p.RoundTrips = append(r.p.RoundTrips, RoundTrip{
		N: r.p.LLMCalls, WallMS: d.Milliseconds(),
		PromptChars: promptChars, CompletionChars: completionChars, ToolCalls: toolCalls,
	})
}

func (r *phaseRecorder) add(field *int64, count *int, d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	*field += d.Milliseconds()
	*count++
}

func (r *phaseRecorder) addSearch(d time.Duration) { r.add(&r.p.SearchWall, &r.p.SearchN, d) }
func (r *phaseRecorder) addRead(d time.Duration)   { r.add(&r.p.ReadWall, &r.p.ReadN, d) }
func (r *phaseRecorder) addList(d time.Duration)   { r.add(&r.p.ListWall, &r.p.ListN, d) }
func (r *phaseRecorder) addRerank(d time.Duration) { r.add(&r.p.RerankWall, &r.p.RerankN, d) }
func (r *phaseRecorder) addEmbed(d time.Duration)  { r.add(&r.p.EmbedWall, &r.p.EmbedN, d) }

// --- the wrappers. Each one forwards exactly, and times exactly. ---

type timedClient struct {
	inner llm.Client
	rec   *phaseRecorder
}

// paramsChars is the prompt size as the harness can see it: the system prompt plus every
// block of every message. It counts the text the loop assembled, which is what grows as a
// conversation accumulates tool results.
func paramsChars(p llm.CreateMessageParams) int {
	n := len(p.System)
	for _, m := range p.Messages {
		for _, b := range m.Content {
			n += len(b.Text) + len(b.Input) + len(b.Content)
		}
	}
	return n
}

func messageChars(m llm.Message) (chars, toolCalls int) {
	for _, b := range m.Content {
		chars += len(b.Text) + len(b.Input) + len(b.Content)
		if b.Type == llm.BlockToolUse {
			toolCalls++
		}
	}
	return chars, toolCalls
}

func (c *timedClient) CreateMessage(ctx context.Context, p llm.CreateMessageParams) (llm.Message, error) {
	prompt := paramsChars(p)
	start := time.Now()
	msg, err := c.inner.CreateMessage(ctx, p)
	d := time.Since(start)
	completion, tools := messageChars(msg)
	c.rec.addRoundTrip(d, prompt, completion, tools)
	return msg, err
}

type timedEmbedder struct {
	inner llm.Embedder
	rec   *phaseRecorder
}

func (e *timedEmbedder) Embed(ctx context.Context, text string) (*vector.EvaluationVector, error) {
	start := time.Now()
	v, err := e.inner.Embed(ctx, text)
	e.rec.addEmbed(time.Since(start))
	return v, err
}

// EmbedBatch forwards the batch interface when the inner embedder has it. Dropping it would
// turn one request per index pass into one per chunk, which is a large and silent change to
// what is being measured — the same class of mistake as dropping a forwarded capability.
func (e *timedEmbedder) EmbedBatch(ctx context.Context, texts []string) ([]*vector.EvaluationVector, error) {
	b, ok := e.inner.(llm.BatchEmbedder)
	if !ok {
		out := make([]*vector.EvaluationVector, 0, len(texts))
		for _, t := range texts {
			v, err := e.Embed(ctx, t)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	}
	start := time.Now()
	v, err := b.EmbedBatch(ctx, texts)
	e.rec.addEmbed(time.Since(start))
	return v, err
}

// Submit forwards the dispatcher surface when the inner embedder has it, for the reason
// EmbedBatch is forwarded: without it the index build behind this timer is one request at
// a time, which is not the shipped build. What is timed is the interval from the hand-in
// to the resolve — the time the pipeline spent asking for the vector, the wait at the door
// included, which is the same thing the synchronous surfaces measure here.
func (e *timedEmbedder) Submit(ctx context.Context, texts []string) llm.Pending {
	d, ok := e.inner.(llm.Dispatcher)
	if !ok {
		start := time.Now()
		v, err := e.EmbedBatch(ctx, texts)
		e.rec.addEmbed(time.Since(start))
		return llm.Resolved(v, err)
	}
	return &timedPending{inner: d.Submit(ctx, texts), rec: e.rec, start: time.Now()}
}

// StatedInputCapacity forwards to inner when it can answer, and reports nothing otherwise —
// the same forwarding EmbedBatch and Submit do above, and for the same reason (open.md item
// BP): a wrapper exposing only Embed would silently drop llm.InputCapacityAsker, and
// deriveInputBound would fall straight to the blind resting width for every corpus timed
// through this wrapper, with nothing red to say so.
func (e *timedEmbedder) StatedInputCapacity(ctx context.Context) llm.InputCapacity {
	if a, ok := e.inner.(llm.InputCapacityAsker); ok {
		return a.StatedInputCapacity(ctx)
	}
	return llm.InputCapacity{Source: llm.InputSourceNone}
}

// ProbeInputCapacity forwards for the same reason StatedInputCapacity does.
func (e *timedEmbedder) ProbeInputCapacity(ctx context.Context, probeBytes int) llm.InputCapacity {
	if a, ok := e.inner.(llm.InputCapacityAsker); ok {
		return a.ProbeInputCapacity(ctx, probeBytes)
	}
	return llm.InputCapacity{Source: llm.InputSourceNone}
}

type timedPending struct {
	inner llm.Pending
	rec   *phaseRecorder
	start time.Time
}

func (p *timedPending) Resolve(ctx context.Context) ([]*vector.EvaluationVector, error) {
	v, err := p.inner.Resolve(ctx)
	p.rec.addEmbed(time.Since(p.start))
	return v, err
}

func (p *timedPending) Done() <-chan struct{}    { return p.inner.Done() }
func (p *timedPending) Started() <-chan struct{} { return p.inner.Started() }

// Same assertion, same reason, as searchObserver's: a wrapper that drops an optional
// capability changes what the loop does, silently.
var (
	_ librarian.Corpus                = (*timedCorpus)(nil)
	_ librarian.ReadingCorpus         = (*timedCorpus)(nil)
	_ librarian.LexicalCoverage       = (*timedCorpus)(nil)
	_ librarian.LexicalCoverageWindow = (*timedCorpus)(nil)
	_ librarian.IndexShortfall        = (*timedCorpus)(nil)
	_ librarian.DocumentSet           = (*timedCorpus)(nil)
)

type timedCorpus struct {
	inner librarian.Corpus
	rec   *phaseRecorder
}

func (c *timedCorpus) Search(ctx context.Context, q string, limit int) ([]librarian.Hit, error) {
	start := time.Now()
	hits, err := c.inner.Search(ctx, q, limit)
	c.rec.addSearch(time.Since(start))
	return hits, err
}

// SearchReading forwards librarian.ReadingCorpus, for the same reason the coverage pair
// is forwarded: the librarian type-asserts the corpus for it, and a wrapper that dropped
// it would make the loop read the top rows rather than the ones the ANSWER chose — a timer
// that altered what the loop reads would be measuring a different pipeline.
func (c *timedCorpus) SearchReading(ctx context.Context, q string, limit, places int, alreadyRead []string) ([]librarian.Hit, []string, error) {
	rc, ok := c.inner.(librarian.ReadingCorpus)
	if !ok {
		hits, err := c.Search(ctx, q, limit)
		return hits, nil, err
	}
	start := time.Now()
	hits, read, err := rc.SearchReading(ctx, q, limit, places, alreadyRead)
	c.rec.addSearch(time.Since(start))
	return hits, read, err
}

// ProjectDocuments forwards librarian.DocumentSet. A wrapper that dropped it would make the
// citation check list the project directory by directory instead of asking the store, and a
// wrapper around a corpus without it can say only that the set is not known.
func (c *timedCorpus) ProjectDocuments(ctx context.Context) ([]string, error) {
	ds, ok := c.inner.(librarian.DocumentSet)
	if !ok {
		return nil, errors.New("the wrapped corpus cannot give the project's documents")
	}
	return ds.ProjectDocuments(ctx)
}

func (c *timedCorpus) Read(ctx context.Context, path string, offset, limit int) ([]byte, error) {
	start := time.Now()
	b, err := c.inner.Read(ctx, path, offset, limit)
	c.rec.addRead(time.Since(start))
	return b, err
}

func (c *timedCorpus) List(ctx context.Context, dir string) ([]librarian.Entry, error) {
	start := time.Now()
	e, err := c.inner.List(ctx, dir)
	c.rec.addList(time.Since(start))
	return e, err
}

type timedCrossEncoder struct {
	inner llm.Ranker
	rec   *phaseRecorder
}

func (c *timedCrossEncoder) Rerank(ctx context.Context, query string, passages []string) ([]float64, error) {
	start := time.Now()
	s, err := c.inner.Rerank(ctx, query, passages)
	c.rec.addRerank(time.Since(start))
	return s, err
}

// CoverageOfLastSearch / CoverageOfLastSearchTop forward the lexical-coverage capability.
//
// Not optional: the librarian type-asserts the corpus for these (coverage.go), and a
// wrapper that dropped them would leave the loop with Known=false on every search —
// changing when it decides a search is exhausted. A timer that altered the loop's
// control flow would be measuring a different pipeline.
func (c *timedCorpus) CoverageOfLastSearch() librarian.SearchCoverage {
	if lc, ok := c.inner.(librarian.LexicalCoverage); ok {
		return lc.CoverageOfLastSearch()
	}
	return librarian.SearchCoverage{}
}

func (c *timedCorpus) CoverageOfLastSearchTop(n int) librarian.SearchCoverage {
	if w, ok := c.inner.(librarian.LexicalCoverageWindow); ok {
		return w.CoverageOfLastSearchTop(n)
	}
	if lc, ok := c.inner.(librarian.LexicalCoverage); ok {
		return lc.CoverageOfLastSearch()
	}
	return librarian.SearchCoverage{}
}

// UnindexedOfLastSearch forwards librarian.IndexShortfall, on the same terms: the loop
// reads it and puts it on the answer, so a timer that dropped it would report a whole
// corpus over a short one — a measurement of a different pipeline, which is the one thing
// this wrapper must never be.
func (c *timedCorpus) UnindexedOfLastSearch() int {
	if s, ok := c.inner.(librarian.IndexShortfall); ok {
		return s.UnindexedOfLastSearch()
	}
	return 0
}

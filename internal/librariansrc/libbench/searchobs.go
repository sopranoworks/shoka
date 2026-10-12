package libbench

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian"
)

// Per-search observation (2026-08-05).
//
// The consolidation detector cannot say anything until several searches have happened —
// it is 1 − new/returned ACROSS successive searches — and the measured cost of that is
// 11m26s and ~30 round-trips to reach an error. Whether an unanswerable question is
// visible earlier is a question about what ONE search already carries, and answering it
// needs the searches themselves recorded rather than the per-trial summary.
//
// This observes; it changes nothing. The corpus it wraps is the same corpus, the results
// it returns are the results the loop gets, and the scores it records come from a replay
// of the same deterministic query rather than from a widened seam.

// SearchEvent is one search as the harness saw it.
type SearchEvent struct {
	N       int    `json:"n"`     // 1-based search index within the trial
	Query   string `json:"query"` // the query the model issued
	StepsMS int64  `json:"since_ask_ms"`

	// What the loop got.
	Returned int  `json:"returned"` // hits after guard + trim, i.e. what the model saw
	Zero     bool `json:"zero"`     // the search returned nothing at all

	// The score shape of the returned set, from a REPLAY of the same query through
	// SearchFilesHybrid. Scores are computed in internal/storage and dropped at the
	// librarian seam, so this is the only way to see them without widening that seam —
	// which 497c8dc §0 declined to do for want of exactly this evidence.
	//
	// THAT REASON HAS EXPIRED, and is left standing here with this note rather than acted
	// on (2026-08-26, whose directive asked the question and said not to answer it with a
	// deletion). The seam carries the scores now: librarian.Hit gained Lexical and
	// Similarity when the recency slot needed to ask whether a candidate was about the
	// question, and this observer wraps the Corpus, so it already SEES both on every hit
	// it records. TopSim, MinSim, SpreadSim, TopLexical, LexicalHits, ScoredHits and
	// HasScores are all computable from `hits` without a second search. Only
	// ReplayReturn — how many rows existed BEFORE the librarian's trim — needs anything
	// the seam does not carry, and the answer's own Truncated says whether there were
	// more (Corpus.TruncatedLastSearch).
	//
	// What that costs today is a second hybrid search per search, on every generated
	// run, for a number the wrapper is holding.
	HasScores  bool    `json:"has_scores"`
	TopSim     float64 `json:"top_similarity"`
	MinSim     float64 `json:"min_similarity"`
	SpreadSim  float64 `json:"spread_similarity"` // top − min across the returned set
	TopLexical float64 `json:"top_lexical"`
	// LexicalHits is how many returned documents were in the BM25 result set at all.
	// It is recorded SEPARATELY from TopLexical because a top score of 0 has three
	// different causes and they are not the same fact: nothing came back; no returned
	// document contains a query term (Lexical nil); or a term occurs in EVERY document
	// so its idf is 0 and its score is legitimately zero. Only the max would conflate
	// them, and a signal built on the wrong one of the three would not transfer.
	LexicalHits  int `json:"lexical_hits"`
	ScoredHits   int `json:"scored_hits"`   // hits carrying a similarity at all
	ReplayReturn int `json:"replay_return"` // hits the replay saw, before the librarian's trim

	// Ranks is the 1-based position each WATCHED label reached in THIS search's returned
	// hits; a label absent from the map was not returned by this search. Nil unless
	// watchPaths was called.
	//
	// It exists beside `best` because the two answer different questions and the second
	// cannot be derived from the first: `best` is one number per question, and a question
	// issues several searches with several queries. Asking "did the model's query change
	// where the document landed" needs the per-search values, and the query is already
	// recorded on the same event.
	Ranks map[string]int `json:"ranks,omitempty"`
}

// searchObserver wraps a Corpus and records every search that passes through it.
type searchObserver struct {
	inner    librarian.Corpus
	store    *storage.FSGitStorage
	ns, proj string
	start    time.Time

	mu     sync.Mutex
	events []SearchEvent

	// watch maps a path to a label, and best records the LOWEST 1-based position that
	// path reached in any search's returned hits — 0 meaning it was never returned at
	// all. This answers "was the document in the candidate set, and where", which is a
	// question about the set the loop actually saw and so cannot be reconstructed from a
	// query replayed afterwards: the model chooses its own queries.
	//
	// Opt-in. With watch nil the observer behaves exactly as it did, so no existing
	// caller's measurement moves.
	watch map[string]string
	best  map[string]int
}

// The capabilities this wrapper must forward, asserted where it is defined rather than
// discovered when a gate goes red. Forgetting one is not a compile error by itself — the
// librarian type-asserts, so a missing method is a silent fall-back — and both of the two
// times it happened it cost a red gate and a bisection.
var (
	_ librarian.Corpus                = (*searchObserver)(nil)
	_ librarian.IndexShortfall        = (*searchObserver)(nil)
	_ librarian.ReadingCorpus         = (*searchObserver)(nil)
	_ librarian.DocumentSet           = (*searchObserver)(nil)
	_ librarian.LexicalCoverage       = (*searchObserver)(nil)
	_ librarian.LexicalCoverageWindow = (*searchObserver)(nil)
)

func newSearchObserver(inner librarian.Corpus, s *storage.FSGitStorage, ns, proj string) *searchObserver {
	return &searchObserver{inner: inner, store: s, ns: ns, proj: proj, start: time.Now()}
}

// watchPaths turns on rank recording for the given path→label map.
//
// Constructed with a nil store, this observer does NO replay, so watching costs one map
// lookup per returned hit and nothing else. That matters: the replay is a second hybrid
// search per search, and paying it here would change how long a question takes without
// changing what it measures.
func (o *searchObserver) watchPaths(watch map[string]string) *searchObserver {
	o.watch = watch
	o.best = map[string]int{}
	return o
}

// bestRank reports the lowest position a watched label reached, or 0 if it was never
// returned. Zero is "absent", NOT "rank zero" — the ranks reported are 1-based precisely so
// those two cannot be confused in a table.
func (o *searchObserver) bestRank(label string) int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.best[label]
}

// searchCount is how many searches the loop issued, so a rank of 0 can be told apart from
// a question where no search happened at all.
func (o *searchObserver) searchCount() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.events)
}

func (o *searchObserver) Search(ctx context.Context, query string, limit int) ([]librarian.Hit, error) {
	hits, err := o.inner.Search(ctx, query, limit)
	o.observe(ctx, query, limit, hits, err)
	return hits, err
}

// SearchReading forwards librarian.ReadingCorpus.
//
// Forwarded for the same reason CoverageOfLastSearch is, and it is the same defect if it
// is not — measured on 2026-08-22, when it was not: both temporal gates went red because
// the loop fell back to reading the top three rows, so the recency place the ANSWER had
// chosen never reached it, and the corrective was listed instead of read. A wrapper that
// does not forward an optional capability is indistinguishable from a corpus that never
// had it.
//
// An inner corpus that does not implement it answers the plain Search and names no read
// places, which is what the caller does with a corpus of its own.
func (o *searchObserver) SearchReading(ctx context.Context, query string, limit, places int, alreadyRead []string) ([]librarian.Hit, []string, error) {
	rc, ok := o.inner.(librarian.ReadingCorpus)
	if !ok {
		hits, err := o.Search(ctx, query, limit)
		return hits, nil, err
	}
	hits, read, err := rc.SearchReading(ctx, query, limit, places, alreadyRead)
	o.observe(ctx, query, limit, hits, err)
	return hits, read, err
}

// observe records one search: what it returned, the score shape of the ranking behind it,
// and where any watched document landed.
func (o *searchObserver) observe(ctx context.Context, query string, limit int, hits []librarian.Hit, err error) {

	ev := SearchEvent{Query: query, StepsMS: time.Since(o.start).Milliseconds()}
	ev.Returned = len(hits)
	ev.Zero = len(hits) == 0 && err == nil

	// Replay for the score shape. Deterministic for a fixed index and query (the
	// reranker is off by default), so this reports the ranking the loop just used.
	if o.store != nil {
		if res, rerr := o.store.SearchFilesHybrid(ctx, o.ns, o.proj, query, "content", limit, "", ""); rerr == nil {
			ev.ReplayReturn = len(res.Matches)
			first := true
			for _, m := range res.Matches {
				if m.Similarity == nil {
					continue
				}
				ev.ScoredHits++
				v := *m.Similarity
				if first {
					ev.TopSim, ev.MinSim, first = v, v, false
				}
				if v > ev.TopSim {
					ev.TopSim = v
				}
				if v < ev.MinSim {
					ev.MinSim = v
				}
			}
			for _, m := range res.Matches {
				if m.Lexical == nil {
					continue
				}
				ev.LexicalHits++
				if *m.Lexical > ev.TopLexical {
					ev.TopLexical = *m.Lexical
				}
			}
			ev.HasScores = ev.ScoredHits > 0
			ev.SpreadSim = ev.TopSim - ev.MinSim
		}
	}

	o.mu.Lock()
	ev.N = len(o.events) + 1
	o.events = append(o.events, ev)
	if o.watch != nil {
		per := map[string]int{}
		for i, h := range hits {
			label, ok := o.watch[h.Path]
			if !ok {
				continue
			}
			if prev, seen := o.best[label]; !seen || i+1 < prev {
				o.best[label] = i + 1
			}
			if prev, seen := per[label]; !seen || i+1 < prev {
				per[label] = i + 1
			}
		}
		if len(per) > 0 {
			o.events[len(o.events)-1].Ranks = per
		}
	}
	o.mu.Unlock()
}

func (o *searchObserver) Read(ctx context.Context, path string, offset, limit int) ([]byte, error) {
	return o.inner.Read(ctx, path, offset, limit)
}

func (o *searchObserver) List(ctx context.Context, dir string) ([]librarian.Entry, error) {
	return o.inner.List(ctx, dir)
}

// ProjectDocuments forwards librarian.DocumentSet. A wrapper that dropped it would make the
// citation check list the project directory by directory instead of asking the store, and a
// wrapper around a corpus without it can say only that the set is not known.
func (o *searchObserver) ProjectDocuments(ctx context.Context) ([]string, error) {
	ds, ok := o.inner.(librarian.DocumentSet)
	if !ok {
		return nil, errors.New("the wrapped corpus cannot give the project's documents")
	}
	return ds.ProjectDocuments(ctx)
}

// CoverageOfLastSearch forwards librarian.LexicalCoverage.
//
// Forgetting this was a real defect, not a hypothetical one: without it every search in
// the planted matrix recorded "unmeasurable", because a wrapper that does not forward an
// optional capability is indistinguishable from a corpus that never had it. That is the
// same hazard the capability exists to avoid — absent input must not be mistaken for a
// measurement — arriving from the other direction. Anything that wraps a Corpus must
// forward every optional capability the wrapped one implements.
func (o *searchObserver) CoverageOfLastSearch() librarian.SearchCoverage {
	if c, ok := o.inner.(librarian.LexicalCoverage); ok {
		return c.CoverageOfLastSearch()
	}
	return librarian.SearchCoverage{}
}

// CoverageOfLastSearchTop forwards librarian.LexicalCoverageWindow.
//
// Forwarded for the same reason CoverageOfLastSearch is, and it is the same defect if it
// is not: a wrapper that forwards one capability and forgets the other compiles, passes,
// and silently narrows the observation window back to whatever the caller asked for.
func (o *searchObserver) CoverageOfLastSearchTop(n int) librarian.SearchCoverage {
	if c, ok := o.inner.(librarian.LexicalCoverageWindow); ok {
		return c.CoverageOfLastSearchTop(n)
	}
	if c, ok := o.inner.(librarian.LexicalCoverage); ok {
		return c.CoverageOfLastSearch()
	}
	return librarian.SearchCoverage{}
}

// UnindexedOfLastSearch forwards librarian.IndexShortfall.
//
// Forwarded for the same reason the coverage pair is, and it is the same defect if it is
// not — but this one changes what a READER is told rather than only what is measured: the
// librarian carries the shortfall onto its answer, so an observer that dropped it would
// make every benched answer report a whole corpus over a short one.
func (o *searchObserver) UnindexedOfLastSearch() int {
	if c, ok := o.inner.(librarian.IndexShortfall); ok {
		return c.UnindexedOfLastSearch()
	}
	return 0
}

func (o *searchObserver) Events() []SearchEvent {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]SearchEvent(nil), o.events...)
}

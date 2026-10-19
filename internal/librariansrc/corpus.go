// Package librariansrc is the Shoka-side data source for the ask_the_librarian
// module (backlog B-73): it adapts a Shoka project (a namespace/project on the
// storage layer) to the provider-neutral librarian.Corpus interface.
//
// This adapter — NOT pkg/librarian — is where the dependency on internal/storage
// lives, keeping pkg/librarian free of internal/storage and go-git (the archlint
// boundary). The librarian's guard (root-confinement + symlink-skip + ignore)
// still wraps every call, so this adapter only does raw, project-scoped access.
package librariansrc

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/search"
)

// Store is the minimal slice of the storage layer the adapter needs.
// *storage.FSGitStorage satisfies it.
type Store interface {
	SearchFiles(namespace, projectName, query, searchIn, from, to string) (storage.Answer, error)
	// SearchFilesForAnswer is the ranking's door for a caller whose `limit` bounds the
	// whole answer. It is here, on the minimal store, because it is what a search of
	// this corpus IS — with a vector index or without one, the door degrades to the
	// term derivation internally rather than making the adapter choose a second route.
	SearchFilesForAnswer(ctx context.Context, namespace, projectName, query, searchIn string, limit int, from, to string, band search.Band, places int, alreadyRead []string) (storage.HybridSearchResult, error)
	ReadFile(namespace, projectName, path string) (string, error)
	ListFiles(namespace, projectName, path string) ([]string, map[string]time.Time, error)
	// DocumentsEndingWith is the project's documents whose path ends with the fragment,
	// answered from the store's own catalog: only the matches leave the store.
	DocumentsEndingWith(namespace, projectName, fragment string) ([]string, error)
	// LastCommitTimes returns each path's last-modifying commit time — the recency
	// signal for the bounded recency-slot selection (redesign §2). Prefix-less docs
	// rely on it; the librarian prefers a YYYY-MM-DD filename prefix when present.
	LastCommitTimes(namespace, projectName string, paths []string) (map[string]time.Time, error)
}

// HybridSearcher is what ANSWERS a semantic search: one call that raises the question,
// runs every derivation it has and hands back the answer, already one ranked set.
// *storage.FSGitStorage satisfies it via SearchFilesForAnswer, and it is the only thing
// this adapter ever attaches. SearchFilesForAnswer rather than SearchFilesHybrid because
// the two callers' `limit` bounds different things: the tool's reader can scroll past a
// substring match the number does not cover, and this one is a context window. Saying so
// in the QUESTION is what lets the answer's cut — and the guarantee that the newest
// document survives it — stay in one place.
//
// # There is no half-searcher any more
//
// There was: a VectorSearcher offering the cosine scan alone, for which this adapter
// ran the lexical half itself, merged the two by path, ranked the merged set with
// storage.OrderHybrid and truncated. That was a SECOND assembly of the answer — the
// thing search.C.MakeResult exists to be — and it did not even fuse the same rankings:
// the path fuses each half's own retrieval output, while the merged-set ordering
// derived two rankings from the result rows' score COLUMNS, which grants an exact
// match a position on the cosine axis it was never retrieved on (an exact hit is
// scored with no similarity floor, and that number is nobody's rank).
//
// Nothing in production ever took that route — *storage.FSGitStorage has always
// satisfied this interface — so what the fallback served was test fakes injecting
// synthetic semantic results, and what it cost was a second ordering implementation
// that had to be kept in step with the path's by hand. Requiring THIS interface is
// what makes "the adapter assembles nothing" a compile-time fact rather than a rule.
type HybridSearcher interface {
	SearchFilesForAnswer(ctx context.Context, namespace, projectName, query, searchIn string, limit int, from, to string, band search.Band, places int, alreadyRead []string) (storage.HybridSearchResult, error)
}

// Corpus adapts one Shoka project to librarian.Corpus.
type Corpus struct {
	store     Store
	vec       HybridSearcher // nil when semantic search is not configured
	namespace string
	project   string
	logger    *slog.Logger
	// band is how far from the question a document may sit and still be gathered by
	// the meaning half — the CALLER's choice, taken at the MCP door and carried here
	// (2026-09-04, open.md BB). The zero value is search.BandNormal, which is what a
	// request that names no band asks at, so a Corpus nobody set a band on searches as
	// every search of this corpus always has.
	band search.Band

	// lastCoverage is the lexical coverage of the most recent Search, for
	// librarian.LexicalCoverage. Guarded because Search may be called from the tool
	// layer while a caller reads it; see the interface's doc comment for why holding
	// this on the corpus at all is acceptable only while one corpus serves one Ask.
	covMu        sync.Mutex
	lastCoverage librarian.SearchCoverage
	// lastTruncated is whether the most recent search stopped at the answer's ceiling
	// rather than at the end of what matched. Same lock, same lifetime, same reason.
	lastTruncated bool
	// lastSpread is the most recent search answer's own figure — the standard
	// deviation of the resemblance values its rows carried (search.R.Spread).
	// Same lock, same lifetime, same reason; nil is the answer's own absence.
	lastSpread *float64
	// lastUnindexed is how many of this project's documents the most recent answer's
	// MEANING half did not hold (storage.HybridSearchResult.Unindexed). Same lock, same
	// lifetime, same reason.
	lastUnindexed int
	// lastDegraded, lastNotice and lastCause are the most recent answer's own degrade
	// facts (storage.HybridSearchResult.Degraded/Notice/Cause), carried the same way
	// as the four above rather than re-derived — item CK. lastCause is nil whenever
	// lastDegraded is false.
	lastDegraded bool
	lastNotice   string
	lastCause    error
}

// CoverageOfLastSearch implements librarian.LexicalCoverage — observing-only. Nothing in
// the loop acts on it; it is recorded so the real-corpus distribution can be collected
// before any rule is written against it.
func (c *Corpus) CoverageOfLastSearch() librarian.SearchCoverage {
	c.covMu.Lock()
	defer c.covMu.Unlock()
	return c.lastCoverage
}

// TruncatedLastSearch reports whether the last search this corpus ran STOPPED rather
// than ENDED: the substring walk had more matching documents than the answer had room
// for (storage.ExactSearchResult.Truncated, HybridSearchResult.Truncated).
//
// It is recorded here rather than added to librarian.SearchCoverage because that type is
// in the published pkg/librarian module and this is an internal fact about one adapter's
// last call. Nothing in the loop acts on it yet — what this change requires is that the
// fact is not lost at the boundary, which is what recording and exposing it is.
func (c *Corpus) TruncatedLastSearch() bool {
	c.covMu.Lock()
	defer c.covMu.Unlock()
	return c.lastTruncated
}

// noteTruncated records whether one search stopped short.
func (c *Corpus) noteTruncated(cut bool) {
	c.covMu.Lock()
	c.lastTruncated = cut
	c.covMu.Unlock()
}

// SpreadOfLastSearch is the last answer's spread — the standard deviation of the
// resemblance values its rows carried — exactly as the answer reported it, nil
// when the answer carried none (docs/contracts/mcp-v1.md#clause-search-spread).
//
// Observing-only, like TruncatedLastSearch and for the same reason: it is an
// answer-level fact, so it cannot ride librarian.Hit, and it is an internal fact
// about one adapter's last call, so it does not join the published module's
// types. Nothing in the loop acts on it; recording and exposing it is what keeps
// the fact from being lost at this boundary.
func (c *Corpus) SpreadOfLastSearch() *float64 {
	c.covMu.Lock()
	defer c.covMu.Unlock()
	return c.lastSpread
}

// noteSpread records one search answer's spread, absence included.
func (c *Corpus) noteSpread(sd *float64) {
	c.covMu.Lock()
	c.lastSpread = sd
	c.covMu.Unlock()
}

// UnindexedOfLastSearch implements librarian.IndexShortfall: how many of this project's
// documents the last search's MEANING half did not hold, as the answer reported it
// (storage.HybridSearchResult.Unindexed) and as `search_files` reports it on the wire.
//
// Unlike TruncatedLastSearch and SpreadOfLastSearch, this one is READ. The librarian
// carries it to Result.Trace.Unindexed and the tool puts it on its own answer, because a
// reader of the librarian never sees the rows: they are handed prose, so an absence they
// could have noticed in a row set is one nothing but this can tell them about. What reads
// it and what it is forbidden to weigh is at librarian.Trace.Unindexed.
//
// Zero is "nothing to say" — the index holds every document, or no pass has concluded —
// and it is deliberately not distinguished here, for the reason
// docs/contracts/mcp-v1.md#clause-search-unindexed gives on the wire.
func (c *Corpus) UnindexedOfLastSearch() int {
	c.covMu.Lock()
	defer c.covMu.Unlock()
	return c.lastUnindexed
}

// noteUnindexed records one search answer's shortfall.
func (c *Corpus) noteUnindexed(n int) {
	c.covMu.Lock()
	c.lastUnindexed = n
	c.covMu.Unlock()
}

// DegradedLastSearch is the most recent answer's own degrade facts, exactly as
// storage.HybridSearchResult reported them (item CK): whether the meaning half ran, the
// reader-facing notice, and the derivation's own cause behind it (nil unless degraded).
//
// Observing-only, like TruncatedLastSearch and SpreadOfLastSearch: an internal fact about
// one adapter's last call, kept so it is not lost at this boundary rather than because the
// loop acts on it. A caller that wants it as a product decision (a reach probe printing it,
// a trial record keeping it) reads it here rather than parsing a log line, which is what
// libbench's own corpus logger being discarded used to cost (item CM).
func (c *Corpus) DegradedLastSearch() (degraded bool, notice string, cause error) {
	c.covMu.Lock()
	defer c.covMu.Unlock()
	return c.lastDegraded, c.lastNotice, c.lastCause
}

// noteDegraded records one search answer's degrade facts.
func (c *Corpus) noteDegraded(degraded bool, notice string, cause error) {
	c.covMu.Lock()
	c.lastDegraded, c.lastNotice, c.lastCause = degraded, notice, cause
	c.covMu.Unlock()
}

// noteCoverage records one search's coverage. UNKNOWN is the default and the important
// case: it is what a path with no BM25 half reports, and what a degraded lexical half
// reports, so neither can masquerade as "found nothing lexically".
func (c *Corpus) noteCoverage(cov librarian.SearchCoverage) {
	c.covMu.Lock()
	c.lastCoverage = cov
	c.covMu.Unlock()
}

// CoverageOfLastSearchTop implements librarian.LexicalCoverageWindow.
//
// n is IGNORED, and that is the answer rather than a stub. The window existed because the
// previous statistic counted returned documents, so it changed with how many the caller
// asked for; per-term coverage is a statement about the query and the corpus, identical at
// every limit and under every ordering. Keeping the method means a caller that asks for a
// window still gets a correct answer instead of falling back to a different one.
func (c *Corpus) CoverageOfLastSearchTop(int) librarian.SearchCoverage {
	return c.CoverageOfLastSearch()
}

// coverageOf turns storage's term coverage into the librarian's.
//
// UNKNOWN is the default and the important case: it is what a path with no BM25 half
// reports, and what a degraded lexical half reports, so neither can masquerade as "none of
// the query's words are in this corpus" — which is the firing condition.
//
// # It used to discard a measurement it had (2026-08-28)
//
// The guard read `if degraded || !tc.Known`, and `degraded` is HybridSearchResult.Degraded
// — which means the SEMANTIC derivation did not run, not that the term coverage is
// unmeasured. On the degrade route the door runs `search.Q.ToClex`, a whole derivation,
// and that derivation is the one that measures coverage (search/derive.go, corpus.Terms);
// so `Terms` came back fully measured, with Known true, and this threw it away.
//
// The cost was that the not-found detector was structurally INERT wherever the vector half
// was absent or unavailable — an embedder-less deployment, an unreadable index, and the
// named degrade-route gate — because every search reported "not measurable" and an
// unmeasurable search never counts as uncovered. Two independent conditions were being
// spelled with one flag, and only one of them is this function's business.
//
// `tc.Known` is the whole safety property and it already answers the question precisely:
// it is set by the term source that computed the split, and by nothing else. A corpus with
// no lexical half never reaches it.
//
// The term lists are bounded before they reach a trace: naming which words were absent is
// what makes a refusal reconstructable, but a pathological query must not put an unbounded
// list in a log line.
func coverageOf(tc storage.TermCoverage) librarian.SearchCoverage {
	if !tc.Known {
		return librarian.SearchCoverage{}
	}
	return librarian.SearchCoverage{
		Covered: len(tc.Present),
		Total:   len(tc.Present) + len(tc.Absent),
		Known:   true,
		Present: boundTerms(tc.Present),
		Absent:  boundTerms(tc.Absent),
	}
}

// coverageTermsInTrace bounds how many terms of each kind the trace names.
const coverageTermsInTrace = 12

func boundTerms(in []string) []string {
	if len(in) <= coverageTermsInTrace {
		return append([]string(nil), in...)
	}
	return append([]string(nil), in[:coverageTermsInTrace]...)
}

// NewCorpus binds the adapter to a single namespace/project on the given store.
func NewCorpus(store Store, namespace, project string) *Corpus {
	return &Corpus{store: store, namespace: namespace, project: project}
}

// WithBand fixes the band every search of this corpus asks at: the caller's word, parsed
// at the door that took it (internal/tools.AskTheLibrarianHandler), so nothing here can
// turn a typo into a search. It is on the corpus rather than in Search's arguments
// because it is a property of the ASK — one question, one band, however many searches
// the loop issues to answer it — and because librarian.Corpus is the published module's
// interface and this is not its business.
//
// The zero value searches at normal; see storage.SearchFilesForAnswer for why that is
// the default and not merely the leftover.
func (c *Corpus) WithBand(b search.Band) *Corpus {
	c.band = b
	return c
}

// WithVectorSearch attaches the searcher that answers a semantic search. When it is
// set, Search asks it for an answer; when it is not, Search is the substring walk
// alone. Nothing between those two exists — see HybridSearcher.
func (c *Corpus) WithVectorSearch(v HybridSearcher) *Corpus {
	c.vec = v
	return c
}

// WithLogger attaches a structured logger for search diagnostics.
func (c *Corpus) WithLogger(l *slog.Logger) *Corpus {
	c.logger = l
	return c
}

func (c *Corpus) log() *slog.Logger {
	if c.logger == nil {
		return slog.New(slog.DiscardHandler)
	}
	return c.logger
}

var (
	_ librarian.Corpus         = (*Corpus)(nil)
	_ librarian.ReadingCorpus  = (*Corpus)(nil)
	_ librarian.IndexShortfall = (*Corpus)(nil)
)

// Search returns the project's best matches for a query, ranked across BOTH the
// lexical and the semantic half on one scale.
//
// # It reads an answer; it does not make one
//
// There are two routes and they differ in WHO IS ASKED, never in what this function
// then does with what comes back. With a searcher attached, the path is asked for an
// answer (hybridSearch); with none, the substring walk is asked for its matches
// (fulltextSearch). Either way this function joins nothing, orders nothing and
// re-scores nothing: the rows arrive in the order the answer put them in, and what
// happens here afterwards is the librarian's own two facts — the modified times its
// recency slot needs, and the bound its context window needs.
//
// It used to have a third route, and that route ASSEMBLED. It ran the lexical half
// and the cosine scan in parallel, built a result row per hit, joined the two by
// path through a score map and a seen map, ordered the merged set with
// storage.OrderHybrid and truncated. Every one of those steps had a counterpart
// inside the path, and keeping two of them in step is what the 2026-08-04 recall
// diagnosis was about: concatenating lexical-then-semantic and truncating discarded
// the answering document at semantic rank 4 (C2/C4), and for the query "Handler" over
// the diagnosis corpus 71 lexical matches filled the list while all five semantic hits
// were dropped. The route is gone rather than repaired — see HybridSearcher — and with
// it the last caller of an exported ordering function outside the search package.
//
// This does NOT fix recall in general. The ranking underneath is flat for the
// phrasings a model tends to produce (0.0246 between rank 1 and rank 12 on the
// measured question), and no ordering change reaches that — see the diagnosis's C5.
//
// defaultSearchLimit is how many results a search returns when the caller names no
// limit. It is a named constant because the not-found detector's observation window has
// to be the same number — a limit-less search must be observed over the same window
// whether or not a reranker widened the underlying fetch — and two copies of it would
// drift into exactly the deployment-dependent verdict CoverageOfLastSearchTop exists to
// prevent.
const defaultSearchLimit = 20

func (c *Corpus) Search(ctx context.Context, query string, limit int) ([]librarian.Hit, error) {
	if limit <= 0 {
		limit = defaultSearchLimit
	}
	// Reset coverage to UNKNOWN before every search. Only the hybrid path can measure
	// it, and without this reset a fulltext-only or degraded search would report the
	// PREVIOUS search's coverage — a stale positive is worse than no signal, and this
	// is the one place it could happen.
	c.noteCoverage(librarian.SearchCoverage{})
	c.noteTruncated(false)
	c.noteSpread(nil)
	c.noteUnindexed(0)

	// ONE route. The searcher a test injected if there is one, and otherwise the store's
	// own door — which is the same function, and which degrades to the term derivation
	// when nothing is embedded rather than handing the adapter a second kind of answer
	// to bound for itself.
	//
	// There used to be a second route here, and what it cost is what this change is
	// about: it returned the substring walk's own order, unranked and unbounded, and the
	// adapter then cut it to `limit` — a consumer deciding which documents an answer
	// offers, and the only thing keeping the newest document alive through that cut was
	// a rule the consumer applied by hand. The bound is part of the question now
	// (search.Q.BoundingTheAnswer), so the cut and the guarantee are where the ranking is.
	var hs HybridSearcher = c.vec
	if hs == nil {
		hs = c.store
	}
	hits, _, err := c.hybridSearch(ctx, hs, query, limit, 0, nil)
	return hits, err
}

// SearchReading is librarian.ReadingCorpus: the same search, plus the caller saying how
// many of the answer's rows it will READ and which documents it has already put in front
// of its reader — and the answer saying which rows those places go to.
//
// It is one more thing the QUESTION carries and one more thing the ANSWER says, and it is
// neither a second route nor a second ranking: `places` and `alreadyRead` reach
// search.Q.Reading through the same door, and what comes back is search.R.Reading rendered
// as the paths it names. The librarian used to make this choice itself, from the rows,
// without the two facts it needed — see librarian.ReadingCorpus.
func (c *Corpus) SearchReading(ctx context.Context, query string, limit, places int, alreadyRead []string) ([]librarian.Hit, []string, error) {
	if limit <= 0 {
		limit = defaultSearchLimit
	}
	c.noteCoverage(librarian.SearchCoverage{})
	c.noteTruncated(false)
	c.noteSpread(nil)
	c.noteUnindexed(0)
	var hs HybridSearcher = c.vec
	if hs == nil {
		hs = c.store
	}
	return c.hybridSearch(ctx, hs, query, limit, places, alreadyRead)
}

// hybridSearch is what a search IS here — the only route, since the second one went:
// one call that runs every
// derivation, scores EVERY lexical hit with a real cosine (no floor, so a
// low-similarity exact match stays visible and distinguishable rather than being
// assumed relevant), and hands back one ranked answer — each half de-duplicated on its
// own scale, the two fused, and a judge given the last word where one is installed.
// The librarian and the search_files tool get that ordering from the same function, so
// the two tools cannot rank a corpus differently.
//
// It was called "the production path" while there was another one to be it instead of;
// there is not. The other one was this adapter's own: with no searcher attached it ran the
// substring walk directly, unranked and unbounded, and then cut the result to `limit`
// itself. That route is gone. A store with nothing embedded reaches the same door and the
// door degrades to the term derivation inside itself, which is a whole derivation rather
// than a second kind of answer for this function to bound by hand.
//
// The librarian differs from the search_files tool surface in one way, and it is
// deliberate: the tool never drops a substring match, whereas the librarian must fit a
// context window, so its `limit` bounds every row. That difference is in the QUESTION now
// (SearchFilesForAnswer → search.Q.BoundingTheAnswer) rather than in a cut applied here
// afterwards, which is what lets the answer's own guarantee — the newest document keeps
// the last place — hold for both callers from one rule.
func (c *Corpus) hybridSearch(ctx context.Context, hs HybridSearcher, query string, limit, places int, alreadyRead []string) ([]librarian.Hit, []string, error) {
	log := c.log()
	log.Debug("corpus search", slog.String("methods", "hybrid"))
	start := time.Now()
	// The librarian asks of the whole corpus: it is answering a question, not showing a
	// reader a window they chose, so there are no dates to narrow to.
	res, err := hs.SearchFilesForAnswer(ctx, c.namespace, c.project, query, "content", limit, "", "", c.band, places, alreadyRead)
	if err != nil {
		return nil, nil, err
	}
	c.noteCoverage(coverageOf(res.Terms))
	c.noteTruncated(res.Truncated)
	// The answer's own figure, carried as the answer reported it — absence
	// included. Carried, not read: librarian.Hit.Resembles' standing, at the
	// answer level.
	c.noteSpread(res.Spread)
	// What the last concluded sweep left out of this project's chunk index, as the
	// answer reported it. Read and carried — never counted here — and it is the one of
	// these three the loop acts on (UnindexedOfLastSearch says why).
	c.noteUnindexed(res.Unindexed)
	c.noteDegraded(res.Degraded, res.Notice, res.Cause)
	hits := hitsFromMatches(res.Matches)
	c.populateModified(hits)
	// NOT cut here. The answer arrived bounded — the question carried the bound — so
	// there is nothing left for this function to remove, and removing anything would be
	// a consumer deciding what an answer offers.
	log.Debug("corpus search",
		slog.Int("hybrid_matches", len(res.Matches)),
		slog.Int("merged", len(hits)),
		slog.Bool("degraded", res.Degraded),
		slog.Bool("truncated", res.Truncated),
		slog.Int("unindexed", res.Unindexed),
		slog.Int64("hybrid_ms", time.Since(start).Milliseconds()))
	// What the ANSWER said to read, as the paths it named. Nothing is chosen here: the
	// positions are the answer's own, over its own rows, and this reads them off.
	read := make([]string, 0, len(res.Reading))
	for _, i := range res.Reading {
		if i >= 0 && i < len(res.Matches) {
			read = append(read, res.Matches[i].Path)
		}
	}
	return hits, read, nil
}

// hitsFromMatches maps ranked storage matches to librarian hits, preserving R1's
// contract for a semantic hit: Offset is the matched chunk's 0-based line, and the
// snippet is a ONE-LINE excerpt of that span. The collapse matters — the search
// tool renders one hit per line under "Other results", so an embedded newline
// would read as two results. A span that could not be read keeps the honest zero
// and the old label rather than an invented position.
//
// # Why the conversion exists at all (asked, 2026-08-26)
//
// The row side does not convert: storage.SearchMatch is an ALIAS of search.Match, so the
// MCP payload and the WebSocket frame carry the path's own type. This is the one place a
// row is rebuilt field by field, and the question is whether it has to be.
//
// It does, and the reason is structural rather than a matter of taste. `pkg/` is its own Go
// module (`github.com/sopranoworks/shoka/pkg`) and it does not require the root module;
// `pkg/search` lives in the root module and is `internal/` besides. So
// librarian.Hit cannot be an alias of search.Match without inverting the module dependency
// — the librarian would have to depend on the product it is injected into.
//
// What Hit holds that Match cannot, field by field:
//
//	Modified    the document's git commit time, filled by populateModified from the STORE
//	            below. A search row has no such field and should not: recency is the
//	            product's record, not the answer's.
//	Resembles   HitResemblance, a pkg-side type; the same fact, in the module that can name it.
//
// And what it holds that Match also holds — Path, Snippet, Offset, Lexical, Similarity,
// ChunkOffset, WindowOffset, and now Match — is carried across one for one, which is what makes the
// conversion a translation and not a filter. The rule for this boundary is therefore not
// "carry what the consumer wants" but "carry everything, and say why anything does not
// cross"; before this commit the row's own provenance did not cross and nothing said so.
func hitsFromMatches(ms []storage.SearchMatch) []librarian.Hit {
	hits := make([]librarian.Hit, 0, len(ms))
	for _, m := range ms {
		// Carry BOTH relevance signals through. They are what lets the recency slot
		// ask whether a candidate is about the question; without them the slot can
		// only ask which document is newest, which is how it came to be awarded to a
		// report about an event struct (2026-08-06 bisection §2.1).
		h := librarian.Hit{
			Path: m.Path, Snippet: m.Snippet, Offset: m.Offset,
			Lexical: m.Lexical, Similarity: m.Similarity,
			// Which retrieval found it. The row calls this its provenance and it was
			// read here and thrown away until 2026-08-26 — the adapter used it to
			// reshape a snippet and did not carry it, so the one fact the path names
			// "provenance" was the one fact that stopped at this boundary.
			Match: m.Match,
			// The best chunk's line, which for an exact hit is a different place from
			// the substring's line. Carried for the reranker's second window; nothing
			// reads it for display.
			ChunkOffset: m.ChunkOffset,
			// And where within that chunk the passage that scored it begins. Carried
			// on the same terms; nothing past this boundary reads it yet.
			WindowOffset: m.WindowOffset,
		}
		// How alike this row is to an earlier row of the same answer. Carried, not
		// read: the adapter's job is that the fact is not lost at this boundary
		// (librarian.Hit.Resembles says who may ever act on it, and it is not here).
		if m.Resembles != nil {
			h.Resembles = &librarian.HitResemblance{Path: m.Resembles.Path, Similarity: m.Resembles.Similarity}
		}
		if m.Match == "semantic" || m.Match == "lexical_semantic" {
			// Both labels share the same snippet source: the candidate's raw chunk
			// text, never a phrase walk's — so both need the same collapse.
			h.Snippet = strings.Join(strings.Fields(m.Snippet), " ")
			if h.Snippet == "" {
				h.Snippet = "(semantic match)"
				h.Offset = 0
			}
		}
		hits = append(hits, h)
	}
	return hits
}

// populateModified fills each hit's Modified from the store's last-commit times
// (best-effort; a lookup error leaves Modified zero, so DateLabel falls back to the
// filename prefix). This is the commit-time recency signal for prefix-less docs.
func (c *Corpus) populateModified(hits []librarian.Hit) {
	if len(hits) == 0 {
		return
	}
	paths := make([]string, len(hits))
	for i, h := range hits {
		paths[i] = h.Path
	}
	times, err := c.store.LastCommitTimes(c.namespace, c.project, paths)
	if err != nil {
		c.log().Debug("corpus search: last-commit-times failed", slog.String("error", err.Error()))
		return
	}
	for i := range hits {
		if t, ok := times[hits[i].Path]; ok {
			hits[i].Modified = t
		}
	}
}

// Read returns only the [offset, offset+limit) line span of the file. The whole
// file is loaded by storage (as any read does), but ONLY the bounded span is
// returned, so a huge file never enters the librarian's context — the B-73
// guarantee (design report §1.3). limit <= 0 means to end.
func (c *Corpus) Read(_ context.Context, path string, offset, limit int) ([]byte, error) {
	content, err := c.store.ReadFile(c.namespace, c.project, path)
	if err != nil {
		return nil, err
	}
	return []byte(librarian.SliceLines(content, offset, limit)), nil
}

// Identify is librarian.Corpus's question: the store finds the documents the fragment ends,
// from its catalog, and the hints choose among them with the one rule every implementer
// shares (librarian.Hints.Narrow).
func (c *Corpus) Identify(_ context.Context, fragment string, hints librarian.Hints) ([]string, error) {
	m, err := c.store.DocumentsEndingWith(c.namespace, c.project, fragment)
	if err != nil {
		return nil, err
	}
	return hints.Narrow(m), nil
}

// List maps Shoka's catalog listing (leaf names; directories carry a trailing
// "/") to librarian entries.
func (c *Corpus) List(_ context.Context, dir string) ([]librarian.Entry, error) {
	names, _, err := c.store.ListFiles(c.namespace, c.project, dir)
	if err != nil {
		return nil, err
	}
	entries := make([]librarian.Entry, 0, len(names))
	for _, n := range names {
		if strings.HasSuffix(n, "/") {
			entries = append(entries, librarian.Entry{Name: strings.TrimSuffix(n, "/"), IsDir: true})
		} else {
			entries = append(entries, librarian.Entry{Name: n, IsDir: false})
		}
	}
	return entries, nil
}

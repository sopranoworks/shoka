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
	"github.com/sopranoworks/shoka/internal/storage/document"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// Store is the minimal slice of the storage layer the adapter needs.
// *storage.FSGitStorage satisfies it.
type Store interface {
	SearchFiles(namespace, projectName string, query document.Query, searchIn string) ([]storage.SearchMatch, error)
	ReadFile(namespace, projectName, path string) (string, error)
	ListFiles(namespace, projectName, path string) ([]string, map[string]time.Time, error)
	// LastCommitTimes returns each path's last-modifying commit time — the recency
	// signal for the bounded recency-slot selection (redesign §2). Prefix-less docs
	// rely on it; the librarian prefers a YYYY-MM-DD filename prefix when present.
	LastCommitTimes(namespace, projectName string, paths []string) (map[string]time.Time, error)
}

// VectorSearcher performs vector similarity search for a project.
// *storage.FSGitStorage satisfies it via VectorSearch.
type VectorSearcher interface {
	VectorSearch(ctx context.Context, namespace, projectName, query string, limit int) ([]storage.VectorSearchResult, error)
}

// HybridSearcher is the optional capability that runs BOTH halves of a search and
// returns them already ranked on one scale — lexical hits carrying a real cosine
// alongside the semantic ones. *storage.FSGitStorage satisfies it via
// SearchFilesHybrid, so this is the production path.
//
// A searcher that offers only VectorSearch (the test fakes, which inject synthetic
// semantic results) still works: Search falls back to running the two halves
// itself.
//
// The two paths fuse the same way — reciprocal-rank fusion at the same damping
// constant, with the same path tie-break — but they do not fuse the same rankings,
// and that is deliberate rather than an oversight. The production path fuses each
// half's OWN retrieval output; the fallback has no halves to hand, so it fuses the
// two rankings storage.OrderHybrid derives from the merged set's score columns. The
// difference shows on an entry carrying a score its half never ranked it for — an
// exact match is scored with no similarity floor, and that cosine is not a rank the
// semantic scan returned — which the production path leaves ranked by nothing rather
// than granting it a position on an axis it was never retrieved on.
type HybridSearcher interface {
	SearchFilesHybrid(ctx context.Context, namespace, projectName, query, searchIn string, limit int) (storage.HybridSearchResult, error)
}

// QuestionAnchorer is the optional capability behind the reranker's question-anchored
// judged window (2026-08-10): given the QUESTION — its text and its embedding, one
// value — name the start line of a file's most question-relevant stored chunk.
// *storage.FSGitStorage satisfies it via BestChunkFor over the chunk vectors the index
// already holds, so the lookup costs no embedding call. Absence of the capability, of
// the index, or of the file's chunks all mean "no anchor", and the hit keeps only the
// anchors it already had.
type QuestionAnchorer interface {
	BestChunkFor(namespace, projectName, path string, q document.Query) (int, bool)
}

// Corpus adapts one Shoka project to librarian.Corpus.
type Corpus struct {
	store     Store
	vec       VectorSearcher // nil when classifier not configured
	embedder  ChunkEmbedder  // nil when chunk filtering not available
	query     string         // question for chunk similarity filtering
	readCap   int            // Layer 1 per-document char cap; 0 = uncapped
	namespace string
	project   string
	logger    *slog.Logger

	// questionVec caches the question's embedding for QuestionAnchorer lookups: one
	// Corpus serves one Ask, so the question is embedded at most once per Ask however
	// many searches the loop issues. questionVecTried distinguishes "not yet embedded"
	// from "embedding failed" so a broken embedder is not retried on every search.
	questionMu       sync.Mutex
	questionVec      *vector.EvaluationVector
	questionVecTried bool

	// lastCoverage is the lexical coverage of the most recent Search, for
	// librarian.LexicalCoverage. Guarded because Search may be called from the tool
	// layer while a caller reads it; see the interface's doc comment for why holding
	// this on the corpus at all is acceptable only while one corpus serves one Ask.
	covMu        sync.Mutex
	lastCoverage librarian.SearchCoverage
}

// CoverageOfLastSearch implements librarian.LexicalCoverage — observing-only. Nothing in
// the loop acts on it; it is recorded so the real-corpus distribution can be collected
// before any rule is written against it.
func (c *Corpus) CoverageOfLastSearch() librarian.SearchCoverage {
	c.covMu.Lock()
	defer c.covMu.Unlock()
	return c.lastCoverage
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
// The term lists are bounded before they reach a trace: naming which words were absent is
// what makes a refusal reconstructable, but a pathological query must not put an unbounded
// list in a log line.
func coverageOf(tc storage.TermCoverage, degraded bool) librarian.SearchCoverage {
	if degraded || !tc.Known {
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

// SetReadBudget implements librarian.BudgetedCorpus: it tells the corpus how many
// characters one document may occupy, so the chunk filter selects within that cap
// (Layer 1) rather than returning everything above the similarity threshold and
// leaving the admission point to truncate arbitrarily.
//
// It is advisory. The guarantee is enforced at admission in pkg/librarian's loop;
// this only improves WHICH material survives when the cap binds.
func (c *Corpus) SetReadBudget(maxChars int) { c.readCap = maxChars }

// WithVectorSearch attaches a vector searcher for hybrid search. When set,
// Search runs fulltext and vector in parallel, merging results.
func (c *Corpus) WithVectorSearch(v VectorSearcher) *Corpus {
	c.vec = v
	return c
}

// WithChunkFilter attaches a chunk embedder and query for post-read
// similarity filtering. When set, full-file reads split into chunks, embed
// each against the query, and pass only relevant chunks to the LLM.
func (c *Corpus) WithChunkFilter(embedder ChunkEmbedder, query string) *Corpus {
	c.embedder = embedder
	c.query = query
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

var _ librarian.Corpus = (*Corpus)(nil)

// Search returns the project's best matches for a query, ranked across BOTH the
// lexical and the semantic half on one scale.
//
// It used to CONCATENATE the halves — every lexical hit first, in directory walk
// order, then whatever semantic hits were left, then a truncation to limit. That
// discarded documents the system had already found: for the query "Handler" over
// the diagnosis corpus, 71 lexical matches filled the list and all five semantic
// hits were dropped, including the answering document at semantic rank 4 (0.6141);
// the same document was in the lexical set too, at position 39 of 71, cut because
// reports/ sorts after design/ (2026-08-04 recall diagnosis, C1-C4).
//
// Now: the lexical half is not truncated before ranking, the semantic bound is
// applied to the merged list rather than to the semantic half alone, and ordering
// is storage.OrderHybrid — the same function search_files uses, so the two tools
// cannot rank the same corpus differently. The auto-read set, which is the first
// three entries, therefore becomes the top three by score.
//
// This does NOT fix recall in general. The ranking underneath is flat for the
// phrasings a model tends to produce (0.0246 between rank 1 and rank 12 on the
// measured question), and no ordering change reaches that — see the diagnosis's C5.
//
// Vector/semantic failure is non-fatal: the lexical half is returned alone.
// defaultSearchLimit is how many results a search returns when the caller names no
// limit. It is a named constant because the not-found detector's observation window has
// to be the same number — a limit-less search must be observed over the same window
// whether or not a reranker widened the underlying fetch — and two copies of it would
// drift into exactly the deployment-dependent verdict CoverageOfLastSearchTop exists to
// prevent.
const defaultSearchLimit = 20

func (c *Corpus) Search(ctx context.Context, query string, limit int) ([]librarian.Hit, error) {
	log := c.log()
	if limit <= 0 {
		limit = defaultSearchLimit
	}
	// Reset coverage to UNKNOWN before every search. Only the hybrid path can measure
	// it, and without this reset a fulltext-only or degraded search would report the
	// PREVIOUS search's coverage — a stale positive is worse than no signal, and this
	// is the one place it could happen.
	c.noteCoverage(librarian.SearchCoverage{})

	if c.vec == nil {
		log.Debug("corpus search", slog.String("methods", "fulltext"))
		ftStart := time.Now()
		hits, err := c.fulltextSearch(query)
		if err != nil {
			return nil, err
		}
		c.populateModified(hits)
		hits = recencyPreservingTruncate(hits, limit)
		log.Debug("corpus search",
			slog.Int("fulltext_hits", len(hits)),
			slog.Int64("fulltext_ms", time.Since(ftStart).Milliseconds()))
		return hits, nil
	}

	if hs, ok := c.vec.(HybridSearcher); ok {
		return c.hybridSearch(ctx, hs, query, limit)
	}

	log.Debug("corpus search", slog.String("methods", "fulltext+vector"))

	// Run fulltext and vector search in parallel.
	type ftResult struct {
		hits []librarian.Hit
		err  error
		ms   int64
	}
	type vecResult struct {
		results []storage.VectorSearchResult
		err     error
		ms      int64
	}

	var wg sync.WaitGroup
	var ft ftResult
	var vr vecResult

	wg.Add(2)
	go func() {
		defer wg.Done()
		start := time.Now()
		ft.hits, ft.err = c.fulltextSearch(query)
		ft.ms = time.Since(start).Milliseconds()
	}()
	go func() {
		defer wg.Done()
		start := time.Now()
		// C1: ask for limit, not a fixed 5. The bound belongs on the MERGED list —
		// capping the semantic half first is what put a rank-4 hit outside the
		// result set before anything had been compared.
		vr.results, vr.err = c.vec.VectorSearch(ctx, c.namespace, c.project, query, limit)
		vr.ms = time.Since(start).Milliseconds()
	}()
	wg.Wait()

	// Fulltext error is fatal (same as before).
	if ft.err != nil {
		log.Debug("corpus search: fulltext failed", slog.String("error", ft.err.Error()))
		return nil, ft.err
	}

	// Vector error is non-fatal — just use fulltext results.
	if vr.err != nil {
		log.Debug("corpus search: vector failed, falling back to fulltext",
			slog.String("error", vr.err.Error()),
			slog.Int("fulltext_hits", len(ft.hits)),
			slog.Int64("fulltext_ms", ft.ms))
		c.populateModified(ft.hits)
		return recencyPreservingTruncate(ft.hits, limit), nil
	}

	// Rank both halves on one scale. A lexical hit that the semantic scan ALSO
	// returned carries that score; one it did not carries none, and OrderHybrid
	// places unscored hits after scored ones rather than dropping them. (The
	// production path scores every lexical hit — see hybridSearch — but an injected
	// VectorSearcher can only supply what it returned.)
	score := make(map[string]float64, len(vr.results))
	for _, r := range vr.results {
		score[r.Path] = r.Similarity
	}
	seen := make(map[string]bool, len(ft.hits))
	matches := make([]storage.SearchMatch, 0, len(ft.hits)+len(vr.results))
	for _, h := range ft.hits {
		seen[h.Path] = true
		m := storage.SearchMatch{Path: h.Path, Snippet: h.Snippet, Offset: h.Offset, Match: "exact"}
		if s, ok := score[h.Path]; ok {
			sim := s
			m.Similarity = &sim
			m.Match = "both"
		}
		matches = append(matches, m)
	}
	for _, r := range vr.results {
		if seen[r.Path] {
			continue
		}
		seen[r.Path] = true
		h := c.vectorHit(r) // R1: the matched chunk's line and an excerpt of its span
		sim := r.Similarity
		matches = append(matches, storage.SearchMatch{
			Path: h.Path, Snippet: h.Snippet, Offset: h.Offset,
			Match: "semantic", Similarity: &sim,
		})
	}

	merged := hitsFromMatches(storage.OrderHybrid(matches))
	c.populateModified(merged)
	merged = recencyPreservingTruncate(merged, limit)

	log.Debug("corpus search",
		slog.Int("fulltext_hits", len(ft.hits)),
		slog.Int64("fulltext_ms", ft.ms),
		slog.Int("vector_hits", len(vr.results)),
		slog.Int64("vector_ms", vr.ms),
		slog.Int("merged", len(merged)))

	return merged, nil
}

// hybridSearch is the production path: one call that runs both halves, scores
// EVERY lexical hit with a real cosine (no floor, so a low-similarity exact match
// stays visible and distinguishable rather than being assumed relevant), and
// returns them already ranked — each half de-duplicated on its own scale, the two
// fused, and a judge given the last word where one is installed. The librarian and
// the search_files tool get that ordering from the same function, so the two tools
// cannot rank a corpus differently.
//
// The librarian differs from the search_files tool surface in one way, and it is
// deliberate: the tool never drops a lexical hit, whereas the librarian must fit a
// context window, so the ranked list is bounded at limit. What is dropped is
// therefore the lowest-scoring tail rather than an arbitrary walk-order tail.
func (c *Corpus) hybridSearch(ctx context.Context, hs HybridSearcher, query string, limit int) ([]librarian.Hit, error) {
	log := c.log()
	log.Debug("corpus search", slog.String("methods", "hybrid"))
	start := time.Now()
	res, err := hs.SearchFilesHybrid(ctx, c.namespace, c.project, query, "content", limit)
	if err != nil {
		return nil, err
	}
	c.noteCoverage(coverageOf(res.Terms, res.Degraded))
	hits := hitsFromMatches(res.Matches)
	c.populateModified(hits)
	c.populateQuestionAnchors(ctx, hits)
	hits = recencyPreservingTruncate(hits, limit)
	log.Debug("corpus search",
		slog.Int("hybrid_matches", len(res.Matches)),
		slog.Int("merged", len(hits)),
		slog.Bool("degraded", res.Degraded),
		slog.Int64("hybrid_ms", time.Since(start).Milliseconds()))
	return hits, nil
}

// populateQuestionAnchors sets each hit's QuestionOffset to the start line of its most
// question-relevant stored chunk, when that is a place no existing anchor names. It
// needs three things at once — the chunk-filter question, an embedder for it, and a
// vector searcher that can look chunks up — and quietly does nothing when any is
// absent, which is the honest fallback §1.3 of the 2026-08-10 directive requires: a
// hit with no question anchor keeps the anchors it already had, never a fabricated one.
func (c *Corpus) populateQuestionAnchors(ctx context.Context, hits []librarian.Hit) {
	anchorer, ok := c.vec.(QuestionAnchorer)
	if !ok || c.embedder == nil || c.query == "" {
		return
	}
	vec := c.questionVector(ctx)
	if vec == nil {
		return
	}
	// The question travels as ONE value from here down: its text (guarded non-empty
	// above) and the embedding just produced. The refusal cannot fire; it is handled
	// because "cannot happen" is a claim about this guard, not a property of NewQuery.
	q, qerr := document.NewQuery(c.query, vec)
	if qerr != nil {
		return
	}
	for i := range hits {
		if start, found := anchorer.BestChunkFor(c.namespace, c.project, hits[i].Path, q); found {
			s := start
			hits[i].QuestionOffset = &s
		}
	}
}

// questionVector embeds the Ask's question once and caches it for every later search
// of the same Corpus. A failure is cached too — the loop issues several searches, and
// re-embedding against a backend that just failed would add latency to every one of
// them for the same nil.
func (c *Corpus) questionVector(ctx context.Context) *vector.EvaluationVector {
	c.questionMu.Lock()
	defer c.questionMu.Unlock()
	if c.questionVecTried {
		return c.questionVec
	}
	c.questionVecTried = true
	vec, err := c.embedder.EmbedText(ctx, c.query)
	if err != nil {
		c.log().Debug("question anchor: embedding failed; hits keep their existing anchors",
			slog.String("error", err.Error()))
		return nil
	}
	c.questionVec = vec
	return vec
}

// QuestionAnchorState reports whether the question embedding behind the judged window's
// question anchor was attempted and whether it succeeded. It exists for the measuring
// instrument: the anchor's failure is deliberately silent in the product (an enrichment
// must not fail a search), which means a run whose judge saw anchor-less passages is
// otherwise indistinguishable from one whose judge saw anchored ones — and 2026-08-10's
// investigation needed exactly that distinction to rule a mechanism in or out.
func (c *Corpus) QuestionAnchorState() (tried, ok bool) {
	c.questionMu.Lock()
	defer c.questionMu.Unlock()
	return c.questionVecTried, c.questionVec != nil
}

// hitsFromMatches maps ranked storage matches to librarian hits, preserving R1's
// contract for a semantic hit: Offset is the matched chunk's 0-based line, and the
// snippet is a ONE-LINE excerpt of that span. The collapse matters — the search
// tool renders one hit per line under "Other results", so an embedded newline
// would read as two results. A span that could not be read keeps the honest zero
// and the old label rather than an invented position.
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
			// The best chunk's line, which for an exact hit is a different place from
			// the substring's line. Carried for the reranker's second window; nothing
			// reads it for display.
			ChunkOffset: m.ChunkOffset,
		}
		if m.Match == "semantic" {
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

// vectorSnippetMaxChars bounds the excerpt carried for a semantic hit. It matches
// the bound hybrid search already applies to the same span, so the two callers that
// fill VectorSearchResult.Snippet from a span agree on how much they show.
const vectorSnippetMaxChars = 300

// vectorHit builds the librarian hit for a vector-only search result, carrying the
// matched chunk's POSITION through instead of discarding it.
//
// The vector index scores per chunk and reports the winning chunk's line span, but
// this adapter used to build every semantic hit as {Offset: 0, Snippet: "(semantic
// match)"}. That made three pieces of model-facing text false: the search tool's
// description, the read tool's description, and the system prompt all tell the model
// to pass a hit's offset to read in order to reach the matching passage of a large
// file. With offset pinned to 0 the model was steered to the top of the document —
// for an 82KB design log, its title page — and never received the material that
// answered the question (2026-08-01 diagnosis §2.3/§3.2).
//
// Units line up with no conversion, and that is checked by test rather than assumed:
// chunking.Chunk.StartLine is 0-based inclusive, storage.SearchMatch.Offset (the
// fulltext path) is documented as the 0-based line of the match, and SliceLines —
// which is what the read tool ultimately calls — skips exactly that many leading
// lines. So both hit paths give Offset one meaning: the 0-based line to read from.
//
// A result with no usable span keeps the honest zero and the old label. Never
// produce a number the source did not supply: an offset one line off the answer on
// every hit would be worse than a zero the model can recognise as no information.
func (c *Corpus) vectorHit(r storage.VectorSearchResult) librarian.Hit {
	h := librarian.Hit{Path: r.Path, Snippet: "(semantic match)"}
	if r.StartLine < 0 || r.EndLine <= r.StartLine {
		return h
	}
	h.Offset = r.StartLine
	if s := c.spanSnippet(r.Path, r.StartLine, r.EndLine); s != "" {
		h.Snippet = s
	}
	return h
}

// spanSnippet returns a one-line excerpt of a document's [startLine, endLine) span,
// or "" when the span cannot be read.
//
// It slices with SliceLines — the very function the read tool uses — so the snippet
// is literally the head of what read(path, offset, limit) returns for the offset
// alongside it. Whitespace is collapsed because the caller renders one hit per line
// in the "Other results" list, where an embedded newline would split a single hit
// across two lines and read as two.
func (c *Corpus) spanSnippet(path string, startLine, endLine int) string {
	content, err := c.store.ReadFile(c.namespace, c.project, path)
	if err != nil {
		return ""
	}
	text := strings.Join(strings.Fields(librarian.SliceLines(content, startLine, endLine-startLine)), " ")
	if text == "" {
		return ""
	}
	if trimmed, dropped := librarian.TruncateToChars(text, vectorSnippetMaxChars); dropped > 0 {
		return trimmed + "…"
	}
	return text
}

// fulltextSearch returns ALL substring matches, unranked and untruncated (the walk
// already visited every file). Bounding is the caller's job and happens only after
// both halves have been ranked together — truncating here, in directory walk
// order, is C4 of the recall diagnosis.
func (c *Corpus) fulltextSearch(query string) ([]librarian.Hit, error) {
	q, qerr := document.NewQuery(query, nil)
	if qerr != nil {
		return nil, qerr
	}
	matches, err := c.store.SearchFiles(c.namespace, c.project, q, "content")
	if err != nil {
		return nil, err
	}
	all := make([]librarian.Hit, 0, len(matches))
	for _, m := range matches {
		all = append(all, librarian.Hit{Path: m.Path, Snippet: m.Snippet, Offset: m.Offset})
	}
	return all, nil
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

// recencyPreservingTruncate is librarian.TruncatePreservingRecency under the name
// this package has always used. The rule lives in pkg/librarian because the search
// tool must apply the SAME cut after reranking; one implementation, two cut points.
func recencyPreservingTruncate(all []librarian.Hit, limit int) []librarian.Hit {
	return librarian.TruncatePreservingRecency(all, limit)
}

// Read returns only the [offset, offset+limit) line span of the file. The whole
// file is loaded by storage (as any read does), but ONLY the bounded span is
// returned, so a huge file never enters the librarian's context — the B-73
// guarantee (design report §1.3). limit <= 0 means to end.
//
// When a ChunkEmbedder is configured and this is a full-file read (offset <= 0,
// limit <= 0), the content is split into chunks, each embedded against the
// query, and only chunks above the similarity threshold are returned. Ranged
// reads skip chunk filtering — the LLM already targeted a specific section.
func (c *Corpus) Read(ctx context.Context, path string, offset, limit int) ([]byte, error) {
	content, err := c.store.ReadFile(c.namespace, c.project, path)
	if err != nil {
		return nil, err
	}

	if c.embedder != nil && c.query != "" && offset <= 0 && limit <= 0 {
		filtered, ferr := chunkFilter(ctx, c.embedder, c.query, content, c.readCap, c.log())
		if ferr != nil {
			c.log().Debug("chunk filter failed, using full content",
				slog.String("path", path),
				slog.String("error", ferr.Error()))
		} else {
			return []byte(filtered), nil
		}
	}

	return []byte(librarian.SliceLines(content, offset, limit)), nil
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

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
)

const vectorSearchMaxResults = 5

// Store is the minimal slice of the storage layer the adapter needs.
// *storage.FSGitStorage satisfies it.
type Store interface {
	SearchFiles(namespace, projectName, query, searchIn string) ([]storage.SearchMatch, error)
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

// Search runs fulltext content search and, when a vector searcher is configured,
// also runs vector similarity search in parallel. Results are merged (union,
// deduplicated by path). Vector search failure is non-fatal — falls back to
// fulltext only.
func (c *Corpus) Search(ctx context.Context, query string, limit int) ([]librarian.Hit, error) {
	log := c.log()
	if limit <= 0 {
		limit = 20
	}

	if c.vec == nil {
		log.Debug("corpus search", slog.String("methods", "fulltext"))
		ftStart := time.Now()
		hits, err := c.fulltextSearch(query, limit)
		log.Debug("corpus search",
			slog.Int("fulltext_hits", len(hits)),
			slog.Int64("fulltext_ms", time.Since(ftStart).Milliseconds()))
		return hits, err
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
		ft.hits, ft.err = c.fulltextSearch(query, limit)
		ft.ms = time.Since(start).Milliseconds()
	}()
	go func() {
		defer wg.Done()
		start := time.Now()
		vecLimit := limit
		if vecLimit > vectorSearchMaxResults {
			vecLimit = vectorSearchMaxResults
		}
		vr.results, vr.err = c.vec.VectorSearch(ctx, c.namespace, c.project, query, vecLimit)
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
		return ft.hits, nil
	}

	// Merge: fulltext hits first (they have snippets/offsets), then add
	// vector-only hits that weren't in fulltext.
	seen := make(map[string]bool, len(ft.hits))
	merged := make([]librarian.Hit, 0, len(ft.hits)+len(vr.results))
	for _, h := range ft.hits {
		seen[h.Path] = true
		merged = append(merged, h)
	}
	for _, r := range vr.results {
		if seen[r.Path] {
			continue
		}
		seen[r.Path] = true
		merged = append(merged, c.vectorHit(r))
	}
	// Vector-only hits carry no date yet; give them the same commit-time signal so
	// the recency slot can weigh them (fulltext hits are already populated). The
	// recency-preserved fulltext hits come first, so the cap never drops them.
	if len(merged) > len(ft.hits) {
		c.populateModified(merged[len(ft.hits):])
	}
	if len(merged) > limit {
		merged = merged[:limit]
	}

	log.Debug("corpus search",
		slog.Int("fulltext_hits", len(ft.hits)),
		slog.Int64("fulltext_ms", ft.ms),
		slog.Int("vector_hits", len(vr.results)),
		slog.Int64("vector_ms", vr.ms),
		slog.Int("merged", len(merged)))

	return merged, nil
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

func (c *Corpus) fulltextSearch(query string, limit int) ([]librarian.Hit, error) {
	matches, err := c.store.SearchFiles(c.namespace, c.project, query, "content")
	if err != nil {
		return nil, err
	}
	// Gather ALL matches first (the walk already visited every file) so the bounded
	// recency guarantee can consider matches beyond the truncation cut.
	all := make([]librarian.Hit, 0, len(matches))
	for _, m := range matches {
		all = append(all, librarian.Hit{Path: m.Path, Snippet: m.Snippet, Offset: m.Offset})
	}
	c.populateModified(all)
	return recencyPreservingTruncate(all, limit), nil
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

// recencyPreservingTruncate returns the first (limit-1) walk-order hits PLUS the
// single most-recently-dated match across ALL hits (redesign §2, corpus half): a
// bounded guarantee that the newest matching document survives truncation and
// reaches the model, so a later doc that reverses an earlier one is never silently
// dropped. It reorders nothing else and drops at most one walk-order hit. limit<=0 or
// a set already within limit is returned unchanged.
func recencyPreservingTruncate(all []librarian.Hit, limit int) []librarian.Hit {
	if limit <= 0 || len(all) <= limit {
		return all
	}
	// Index of the newest DATED match across the whole set, by the temporal
	// comparator (filename day, then commit time for same-day ties) — the same
	// ordering the recency slot uses, so a same-day tie preserves the corrective
	// (later-committed) match rather than the first walk-order one.
	newest := -1
	for i := range all {
		if librarian.DateLabel(all[i]) == "" {
			continue
		}
		if newest < 0 || librarian.HitLater(all[i], all[newest]) {
			newest = i
		}
	}
	kept := make([]librarian.Hit, 0, limit)
	kept = append(kept, all[:limit-1]...)
	// Last slot: the newest match if truncation would otherwise drop it, else the
	// normal next walk-order hit.
	if newest >= limit-1 {
		kept = append(kept, all[newest])
	} else {
		kept = append(kept, all[limit-1])
	}
	return kept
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

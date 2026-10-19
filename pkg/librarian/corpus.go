package librarian

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sopranoworks/shoka/pkg/doctime"
)

// Hit is one search result. Offset is the 0-based line of the first match,
// usable directly as the read tool's `offset` so the next read is ranged to the
// passage instead of pulling the whole file — the granularity fix that keeps a
// huge single file (e.g. the ~368k backlog) out of the librarian's context.
//
// Modified is the document's git commit (recency) time when the product-side
// Corpus adapter can supply it; the zero value means "unknown", in which case the
// tool layer falls back to the filename date. It is the signal behind the
// temporal-awareness annotation (later documents may supersede earlier ones).
// Lexical and Similarity are the hit's two relevance signals, carried through so
// the recency slot can ask whether a candidate is about the QUESTION before handing
// it the one auto-read slot reserved for recency. Both are nil when the corpus could
// not measure them, and nil means "not measured" — never "scored zero". A term that
// occurs in every document legitimately scores 0.0 while still being present, and a
// corpus with no lexical half measures nothing at all; collapsing those two into a
// zero is the mistake this pointer exists to prevent (see coverage.go).
type Hit struct {
	Path     string
	Snippet  string
	Offset   int
	Modified time.Time

	// Match is WHICH RETRIEVAL found this document — "lexical", "semantic", "exact",
	// "both" or "lexical_semantic" (term AND meaning, no phrase walk) — as the search
	// answer's own row reported it (search.Match.Match, whose doc comment names it
	// the row's provenance).
	//
	// It did not cross this boundary until 2026-08-26. The adapter read it to reshape a
	// semantic snippet and dropped it, so past this type nothing could say by which
	// retrieval a document arrived — a fact the path had, computed once, that no
	// consumer could reach. It is carried on exactly the terms Resembles is: the
	// adapter's job at a boundary is that a fact is not lost crossing it.
	//
	// Empty means the corpus that answered has no such notion — the built-in fsCorpus
	// is a substring grep — and that is not the same as a retrieval called "".
	Match string

	Lexical    *float64 // BM25 term score; non-nil exactly when the document contains a query term
	Similarity *float64 // cosine to the query; non-nil when the document has a stored vector

	// ChunkOffset is the start line of the document's BEST passage against the query —
	// the passage whose cosine Similarity reports. It is NOT a second position for the
	// reader and nothing displays it: for a semantic or lexical hit it equals Offset,
	// and only an EXACT hit makes the two differ, because there Offset is the literal
	// substring's own line and the best passage was never consulted.
	//
	// It existed for the librarian's reranker, which judged a document on one window read
	// at Offset. 125681f measured a document where that is the wrong page: the
	// corrective's literal match is at line 179, its statement of the current value at
	// line 11, and line 11 is inside the document's highest-cosine chunk. The judge had
	// never seen it.
	//
	// NOTHING IN THIS PACKAGE READS IT NOW. Re-ranking is a stage of the search
	// derivation (pkg/search.C.rerank) and the judge there is shown the
	// passage the CANDIDATE is, taken by the retrieval that found it — so the problem
	// this field solved does not arise on that side of the boundary. It is still carried
	// because it is the wire contract's `chunk_offset`
	// (docs/contracts/mcp-v1.md), which the adapter fills from the answer's own row;
	// what went is its reader, not the fact.
	//
	// A POINTER, and for the same reason Lexical and Similarity are: nil means no chunk
	// position was determined — no vector half, nothing embedded yet, an unreadable
	// store — and that is NOT the same as line 0. Line 0 is the opening chunk, which on
	// the measured document is the one holding the answer, so a zero sentinel would
	// discard exactly the case this field exists for. A consumer that sees nil falls
	// back to the single window rather than inventing a second one.
	ChunkOffset *int

	// WindowOffset is where, WITHIN the best passage, the stretch that produced
	// Similarity begins — a 0-based byte offset from the passage's own start, as the
	// search answer's own row reported it (search.Match.WindowOffset). A passage the
	// embedder took whole carries 0; one it was given as overlapping windows carries the
	// start of the window that scored best. nil means no passage was measured, which is
	// not the same as 0.
	//
	// Carried, not read: nothing here uses it yet. What would is the excerpt a hit is
	// served with, grown outward from this offset rather than cut from the head; that is
	// named in reports/2026-09-02-ah-one-chunk-several-vectors.md and is not this
	// field's business. The adapter's job at the boundary is that the fact is not lost.
	WindowOffset *int

	// Resembles is how alike this hit is to an EARLIER hit of the same answer — the
	// largest cosine between the two hits' best passages, and the path of the hit it
	// was measured against. It is the wire contract's `resembles`
	// (docs/contracts/mcp-v1.md), filled by the adapter from the answer's own row.
	//
	// NOTHING IN THIS PACKAGE READS IT. It is carried so the fact is not lost at the
	// boundary — the same standing TruncatedLastSearch records on the adapter side:
	// observed first, acted on only if a measured rule is ever written against it.
	//
	// nil means no earlier hit could be measured against this one (the first hit,
	// a degraded search's hits, a document with no stored vector) — which is NOT a
	// resemblance of 0.0.
	Resembles *HitResemblance
}

// HitResemblance is one hit's likeness to an earlier hit of the same answer.
type HitResemblance struct {
	Path       string
	Similarity float64
}

// recordOf is how a Hit's half of the rule's step 2 reaches the rule: the commit time
// the product-side adapter filled in, and whether it filled one in at all. The zero
// value means the adapter could not supply one (populateModified's best-effort miss,
// or a corpus with no store behind it), which is exactly "the record cannot place this
// document" — the rule's own condition, not a sentinel invented here.
func recordOf(h Hit) func() (time.Time, bool) {
	return func() (time.Time, bool) { return h.Modified, !h.Modified.IsZero() }
}

// DateLabel returns a hit's YYYY-MM-DD recency label: the date written into its name
// FIRST (a date written into the filename is the meaningful, stable signal), the
// commit time (Hit.Modified, set by the product adapter) as the fallback for files
// that carry no such date, and "" when neither can place it. This is the single date
// source used by BOTH the search annotation (Phase A) and the recency-slot selection
// (Phase 2), so they never disagree.
//
// The rule itself is not here. It is doctime.Of — the same function the store derives
// its ordering key with (pkg/recency.go) — so "filename first, commit
// time as the fallback, neither is an answer" is one derivation with two callers
// rather than two implementations kept in step by a parity test. What is here is what
// this caller DOES with the answer: renders it as a day. The store renders the same
// answer as an ordering key, which is the whole of the difference between them.
func DateLabel(h Hit) string {
	day, named := doctime.Parse(h.Path)
	when := doctime.Of(day, named, doctime.FromTheName, recordOf(h))
	if d, ok := when.Named(); ok {
		return d
	}
	if at, ok := when.Landed(); ok {
		return at.Format("2006-01-02")
	}
	return ""
}

// HitLater reports whether a is temporally later than b: the DAY (DateLabel) FIRST —
// the meaningful, stable signal — then the commit time as the SAME-DAY tie-break.
// Strict: equal day AND equal/zero commit time ⇒ false (no ordering). Commit time
// NEVER overrides the day, so a freshly ingested old-dated document (old filename
// prefix, new commit time) still loses on the day comparison before commit time is
// ever consulted — the design's reason for filename-day primacy is preserved. Used by
// both selection call sites (the recency slot and the truncation guarantee) so they
// order same-day documents identically.
//
// Both steps go through the rule, and the second one deliberately: the tie-break asks
// doctime for the instant at ToTheInstant depth rather than reading Hit.Modified, so
// there is no second place that decides when the record is consulted. A hit the record
// cannot place answers the zero instant there, which is what Modified held before —
// the comparison is unchanged, and it is now the rule making it.
func HitLater(a, b Hit) bool {
	da, db := DateLabel(a), DateLabel(b)
	if da != db {
		return da > db
	}
	return instantOf(a).After(instantOf(b))
}

// instantOf is step 2 asked for outright: the instant the record places this hit at,
// or the zero time when it cannot place it (because the record has nothing, or because
// the name is what placed the document and a day is not an instant). It is HitLater's
// tie-break and nothing else calls it.
func instantOf(h Hit) time.Time {
	day, named := doctime.Parse(h.Path)
	at, _ := doctime.Of(day, named, doctime.ToTheInstant, recordOf(h)).Landed()
	return at
}

// Entry is one directory entry from a List.
type Entry struct {
	Name  string
	IsDir bool
}

// Corpus is the injected data source the librarian reads through. The harness
// wraps EVERY call with the guard (root-confinement + symlink-skip + ignore),
// so a Corpus implementation only does raw access — it is trusted-but-verified:
// even if Search surfaced an ignored or escaping path, the guard drops it before
// the LLM sees it, and Read/List paths are guard-validated first.
//
// Read returns only the [offset, offset+limit) line span (limit <= 0 means to
// end) — the bound that keeps a large file out of the librarian's context.
type Corpus interface {
	Search(ctx context.Context, query string, limit int) ([]Hit, error)
	Read(ctx context.Context, path string, offset, limit int) ([]byte, error)
	List(ctx context.Context, dir string) ([]Entry, error)
	// Identify answers which documents of the project a written name identifies: the ones
	// whose path ends with the fragment, narrowed by the hints (see Hints). It is part of the
	// port and not an optional capability — a corpus or a wrapper that does not supply it
	// does not compile — and it carries a QUESTION, not a dump: the caller never receives the
	// project's document list and does no matching of its own. An error means the question
	// could not be answered completely, never "nothing"; the check then reports
	// `unresolved`, not `absent`. The zero Hints is a complete question.
	Identify(ctx context.Context, fragment string, hints Hints) ([]string, error)
}

// Hints are facts the caller holds that may help a corpus choose between documents a
// fragment identifies. They narrow and never match: a hint cannot make a fragment identify a
// document whose path does not end with it, cannot remove the only candidate, and cannot
// turn "no document" into anything. They are facts of the answer and of its trace, not a
// reading of the model's wording. The zero value is no hints, and a lookup with none is
// complete.
type Hints struct {
	// Named are the paths the same answer named in full.
	Named []string
	// Read are the paths the run read.
	Read []string
	// Admit says whether the guard lets the librarian cite a path. A path it refuses is not
	// a candidate at all: it is removed BEFORE the hints weigh anything, so a hint can never
	// narrow to a document the caller will then discard and so produce `absent` while an
	// admissible document existed. Nil admits every path.
	Admit func(path string) bool
}

// Narrow chooses among candidates (documents already known to end with the fragment) by the
// hints, and is the one statement of how they are weighed, shared by every implementer so a
// corpus cannot weigh them differently:
//
//  0. The candidates Admit refuses are removed first. Weighing is among what the caller can
//     use, so a hint never ends in a document that is then discarded.
//  1. One candidate, or none: returned as it is. A hint never removes the only document.
//  2. Of several, those the run READ, when any were: what the run read is the answer's own
//     grounding, the strongest fact available, and this is the read-set rule of 2026-10-13
//     (one read -> that one; several read -> those; none read -> go on).
//  3. Of several still, those in the DIRECTORY of a path the answer named in full, when any
//     are: `reports/…-note-000.md through note-009.md` names its end in the directory it
//     names its start in. A path with no directory says nothing about location and is
//     ignored here. This is weaker than a read, so it is applied second and only narrows.
//  4. Otherwise all of them.
//
// The order is argued, not measured: a fact about what the run opened outranks an inference
// from where the answer wrote its other paths.
//
// The result keeps the order the candidates were GIVEN: this function does not order what it
// was handed. Each producer states the order it returns (Catalog.EndingWith: sorted by full
// path; fsCorpus.Identify: the walk's, lexical within each directory), so a tie's candidate
// list has one order because its source defines one, not because a consumer repaired it.
func (h Hints) Narrow(candidates []string) []string {
	var out []string
	for _, c := range candidates {
		if h.Admit == nil || h.Admit(c) {
			out = append(out, c)
		}
	}
	if len(out) < 2 {
		return out
	}
	if r := keepIn(out, h.Read, func(c, h string) bool { return c == h }); len(r) > 0 {
		out = r
	}
	if len(out) < 2 {
		return out
	}
	var dirs []string
	for _, n := range h.Named {
		if i := strings.LastIndex(n, "/"); i > 0 {
			dirs = append(dirs, n[:i])
		}
	}
	if r := keepIn(out, dirs, func(c, d string) bool {
		i := strings.LastIndex(c, "/")
		return i > 0 && c[:i] == d
	}); len(r) > 0 {
		out = r
	}
	return out
}

func keepIn(cands, with []string, same func(c, w string) bool) []string {
	var out []string
	for _, c := range cands {
		for _, w := range with {
			if same(c, w) {
				out = append(out, c)
				break
			}
		}
	}
	return out
}

// ReadingCorpus is a Corpus whose ANSWER says which of its rows are the READ PLACES.
//
// # Why the answer decides and this package does not
//
// This package used to decide, in recencySlotReads: the top N rows are read, with at most
// one of those places given to a newer row from further down. Two of the three facts that
// choice turns on are not in a Hit and must not be — which rows the cross-encoder
// PROMOTED, and what the meaning retrieval measured across the WHOLE answer — so once the
// judge became a stage of the ranking (pkg/search.C.rerank) the rule was
// choosing without them, and could spend its one recency place on a seat the judge had won
// by reading the query and the passage together.
//
// So the rule moved to where those facts are, and what crosses back is the outcome: the
// paths to read, in the order to read them. This interface is how a corpus that HAS a
// ranking says so. `places` is how many rows this caller will put in front of its reader
// and `alreadyRead` is what it has already put there, both of which are the caller's own
// facts and travel in.
//
// # A corpus that does not implement it
//
// Reads its top `places` rows, in order. That is what the built-in fsCorpus does — it has
// no ranking, no judge and no cosine, so there is nothing for a recency place to be chosen
// against — and it is what the rule itself degraded to on such a corpus anyway.
//
// PATHS and not indices, because the guard filters between the two: a row this package
// drops for being out-of-root, ignored or a symlink would shift every index after it.
type ReadingCorpus interface {
	SearchReading(ctx context.Context, query string, limit, places int, alreadyRead []string) (hits []Hit, read []string, err error)
}

// IndexShortfall is an OPTIONAL capability a Corpus may implement to report that the
// corpus its last search ran over is NOT THE WHOLE PROJECT: how many of the project's
// documents the MEANING half does not hold, as of the index build that last finished.
//
// # It is one fact, produced once, and this is the last boundary it crosses
//
// The count is made where a vector sweep pass concludes and is read — never re-derived —
// by the search that carries it. It reaches the product's search tool as `unindexed`
// (docs/contracts/mcp-v1.md, clause-search-unindexed), and until 2026-09-03 it stopped at
// the adapter that feeds this package: the librarian synthesised over a corpus it could
// see was short and said nothing about it. Nothing here computes it, and nothing may:
// counting documents in a consumer is a second derivation of a fact the path already has.
//
// # Why it is not on a Hit
//
// It is an ANSWER-level fact, not a row's — the same standing as the spread of an answer's
// resemblances. A Hit carries what is true of one document; this is true of the corpus the
// question was put to. It travels on the search tool's own result to the loop, and out on
// Result.Trace.Unindexed.
//
// # What zero means
//
// Nothing to say: the index holds every document, OR the corpus cannot answer the question
// (no such capability, no vector half, a first build that has not concluded). Those are
// not distinguished HERE for the same reason the contract does not distinguish them on the
// wire — a caller reading a zero is being told nothing, never being told the index is
// whole. What distinguishes them at the door is `degraded`, and that is the door's job.
type IndexShortfall interface {
	// UnindexedOfLastSearch reports the shortfall of the most recent Search call.
	UnindexedOfLastSearch() int
}

// unindexedOfLastSearch asks a corpus what its last search's meaning half was missing, or
// 0 from one that has no such notion. It mirrors coverageOfLastSearch: the capability is
// optional-by-absence, and an absent measurement reports the value that claims nothing.
func unindexedOfLastSearch(c Corpus) int {
	if s, ok := c.(IndexShortfall); ok {
		return s.UnindexedOfLastSearch()
	}
	return 0
}

// SliceLines returns the [offset, offset+limit) slice of content's lines. A
// negative offset is clamped to 0; limit <= 0 means "to the end". Exported so a
// product's Corpus adapter (e.g. the Shoka adapter) ranges identically to the
// built-in fsCorpus.
func SliceLines(content string, offset, limit int) string {
	if offset <= 0 && limit <= 0 {
		return content
	}
	lines := strings.Split(content, "\n")
	if offset < 0 {
		offset = 0
	}
	if offset >= len(lines) {
		return ""
	}
	end := len(lines)
	if limit > 0 && offset+limit < end {
		end = offset + limit
	}
	return strings.Join(lines[offset:end], "\n")
}

const snippetRunes = 100

// snippetAround returns up to snippetRunes runes of context on each side of the
// match at byte index bidx (rune-aware, so multibyte content is never split).
func snippetAround(content string, bidx, matchByteLen int) string {
	if bidx < 0 {
		return ""
	}
	ridx := len([]rune(content[:bidx]))
	qLen := len([]rune(content[bidx : bidx+matchByteLen]))
	runes := []rune(content)
	start := ridx - snippetRunes
	if start < 0 {
		start = 0
	}
	end := ridx + qLen + snippetRunes
	if end > len(runes) {
		end = len(runes)
	}
	return strings.TrimSpace(string(runes[start:end]))
}

// fsCorpus is the built-in filesystem Corpus: a trivial substring grep + plain
// file read/list under a root. It backs the fixture-based tests and the local
// debug path; the Shoka data source (index fast-path, ranged storage read) is a
// separate product-side adapter injected via Request.Corpus.
type fsCorpus struct{ root string }

// NewFSCorpus returns a filesystem Corpus rooted at root.
func NewFSCorpus(root string) Corpus {
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	return &fsCorpus{root: root}
}

func (c *fsCorpus) Read(_ context.Context, path string, offset, limit int) ([]byte, error) {
	data, err := os.ReadFile(filepath.Join(c.root, filepath.FromSlash(path)))
	if err != nil {
		return nil, err
	}
	return []byte(SliceLines(string(data), offset, limit)), nil
}

func (c *fsCorpus) List(_ context.Context, dir string) ([]Entry, error) {
	entries, err := os.ReadDir(filepath.Join(c.root, filepath.FromSlash(dir)))
	if err != nil {
		return nil, err
	}
	out := make([]Entry, 0, len(entries))
	for _, e := range entries {
		out = append(out, Entry{Name: e.Name(), IsDir: e.IsDir()})
	}
	return out, nil
}

// Identify answers from the tree. The built-in filesystem corpus has no catalog, so the only
// way it can know which files end with a fragment is to look: it walks its root per question
// — a question asked only for a name that stands at no path — and returns the matches, not the
// listing, in the walk's order (lexical within each directory; filepath.WalkDir's contract).
//
// WHO USES THIS CORPUS (2026-10-13): only a Request that sets no Corpus — Ask's default
// (librarian.go) — gets it. The server (internal/tools/librarian.go) and the bench
// (internal/librariansrc/libbench) always pass the store's corpus, which answers from the
// catalog; the one non-test caller that leaves it nil is cmd/gate-multimodel, a manual gate
// tool over a temporary tree. So the walk is not on the production path. It stays a walk
// because this corpus has no catalog, and an index of its own would be a second copy of the
// tree that goes stale with it. The cost: one WalkDir of the root per name standing at no
// path, at most maxCheckedCitations (64) per answer. An unreadable directory is an error, never a shorter answer. Symlinks are not
// followed (WalkDir does not).
func (c *fsCorpus) Identify(ctx context.Context, fragment string, hints Hints) ([]string, error) {
	if fragment == "" {
		return nil, nil
	}
	var out []string
	err := filepath.WalkDir(c.root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		if d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		rel, rerr := filepath.Rel(c.root, p)
		if rerr != nil {
			return rerr
		}
		if rel = filepath.ToSlash(rel); rel != fragment && strings.HasSuffix(rel, fragment) {
			out = append(out, rel)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return hints.Narrow(out), nil
}

func (c *fsCorpus) Search(_ context.Context, query string, limit int) ([]Hit, error) {
	q := strings.ToLower(query)
	if q == "" {
		return nil, nil
	}

	words := strings.Fields(q)

	var hits []Hit
	err := filepath.WalkDir(c.root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		data, rerr := os.ReadFile(p)
		if rerr != nil {
			return nil
		}
		content := string(data)
		lower := strings.ToLower(content)

		// Try exact substring match first.
		bidx := strings.Index(lower, q)
		if bidx < 0 {
			// Fall back to all-words match: every word in the query
			// must appear somewhere in the file. Long words are
			// prefix-matched (min 5 chars) to handle inflection
			// differences (e.g. "documentation" matches "documented").
			if len(words) < 2 {
				return nil
			}
			for _, w := range words {
				if !containsWordOrPrefix(lower, w) {
					return nil
				}
			}
			bidx = strings.Index(lower, words[0])
		}

		rel, relErr := filepath.Rel(c.root, p)
		if relErr != nil {
			return nil
		}
		hits = append(hits, Hit{
			Path:    filepath.ToSlash(rel),
			Snippet: snippetAround(content, bidx, len(query)),
			Offset:  strings.Count(content[:bidx], "\n"),
		})
		if limit > 0 && len(hits) >= limit {
			return filepath.SkipAll
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return hits, nil
}

const wordPrefixMinLen = 5

func containsWordOrPrefix(content, word string) bool {
	if strings.Contains(content, word) {
		return true
	}
	if len(word) > wordPrefixMinLen {
		return strings.Contains(content, word[:wordPrefixMinLen])
	}
	return false
}

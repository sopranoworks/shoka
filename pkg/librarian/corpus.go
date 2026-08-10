package librarian

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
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

	Lexical    *float64 // BM25 term score; non-nil exactly when the document contains a query term
	Similarity *float64 // cosine to the query; non-nil when the document has a stored vector

	// ChunkOffset is the start line of the document's BEST passage against the query —
	// the passage whose cosine Similarity reports. It is NOT a second position for the
	// reader and nothing displays it: for a semantic or lexical hit it equals Offset,
	// and only an EXACT hit makes the two differ, because there Offset is the literal
	// substring's own line and the best passage was never consulted.
	//
	// It exists for the reranker, which judges a document on one window read at Offset.
	// 125681f measured a document where that is the wrong page: the corrective's literal
	// match is at line 179, its statement of the current value at line 11, and line 11
	// is inside the document's highest-cosine chunk. The judge had never seen it.
	//
	// A POINTER, and for the same reason Lexical and Similarity are: nil means no chunk
	// position was determined — no vector half, nothing embedded yet, an unreadable
	// store — and that is NOT the same as line 0. Line 0 is the opening chunk, which on
	// the measured document is the one holding the answer, so a zero sentinel would
	// discard exactly the case this field exists for. A consumer that sees nil falls
	// back to the single window rather than inventing a second one.
	ChunkOffset *int

	// QuestionOffset is the start line of the document's best stored chunk against the
	// QUESTION the user asked — not the search query. The reranker judges (question,
	// passage) pairs, and ChunkOffset anchors by the query, which is a different text:
	// on the 2026-08-10 measured failure the query's best anchor was the title page
	// while the question's best chunks held the answer statement. Populated by the
	// corpus from chunk vectors the index already stores (one question embedding per
	// Ask, no per-candidate embedding); nil whenever the capability, the index, the
	// document's chunks, or the question embedding is absent — the honest fallback is
	// the anchors the hit already carries, never a fabricated one.
	QuestionOffset *int
}

// DateLabel returns a hit's YYYY-MM-DD recency label, filename date FIRST (a date
// written into the filename is the meaningful, stable signal) and the git commit
// time (Hit.Modified, set by the product adapter) as the fallback for files that
// carry no filename date. "" when neither is known. This is the single date source
// used by BOTH the search annotation (Phase A) and the recency-slot selection
// (Phase 2), so they never disagree. Commit-time is the fallback, not the primary,
// because a freshly-ingested dated document is committed "now" — its filename date,
// not its commit time, is what a reader means by its date.
func DateLabel(h Hit) string {
	if d := filenameDate(h.Path); d != "" {
		return d
	}
	if !h.Modified.IsZero() {
		return h.Modified.Format("2006-01-02")
	}
	return ""
}

// HitLater reports whether a is temporally later than b: the filename-date DAY
// (DateLabel) FIRST — the meaningful, stable signal — then the git commit time
// (Hit.Modified) as the SAME-DAY tie-break. Strict: equal day AND equal/zero commit
// time ⇒ false (no ordering). Commit time NEVER overrides the day, so a freshly
// ingested old-dated document (old filename prefix, new commit time) still loses on
// the day comparison before commit time is ever consulted — the design's reason for
// filename-day primacy is preserved. Used by both selection call sites (the recency
// slot and the truncation guarantee) so they order same-day documents identically.
func HitLater(a, b Hit) bool {
	da, db := DateLabel(a), DateLabel(b)
	if da != db {
		return da > db
	}
	return a.Modified.After(b.Modified)
}

// Date-plausibility bounds for a filename date label: a sane document-era year and
// in-range month/day. The year bound is the real safety lever for the compact form
// (a bare 8-digit run) — it trims most non-date digit runs; month/day do the rest.
const (
	dateMinYear = 1900
	dateMaxYear = 2999
)

// filenameDate extracts a normalized YYYY-MM-DD date written into the basename of
// path, or "" if the basename carries no parseable date. It generalizes beyond the
// original leading-`YYYY-MM-DD`-only rule to the date forms a general-purpose
// document system should read, judged on parse-safety (see the design report), not
// on any one operator's naming convention.
//
// Resolution order — a LEADING anchor takes precedence, then a bounded embedded date:
//  1. Leading separated  YYYY<sep>MM<sep>DD  with sep the same char in {- _ .}
//     (ISO 8601 extended is the '-' case; '_'/'.' are the alt-separator forms).
//  2. Leading compact     YYYYMMDD           (ISO 8601 basic), digit-bounded.
//  3. The first bounded hyphenated  YYYY-MM-DD  occurring later in the basename
//     (e.g. report-2026-07-22-foo.md). Only the self-identifying hyphenated form is
//     scanned non-leading; an embedded compact 8-digit run or _/. group is far more
//     likely a non-date token (id, hash, version) than a date, so those are not.
//
// Every accepted form is validated for plausibility (dateMinYear..dateMaxYear,
// month 01-12, day 01-31), so a non-date digit run (12345678-, an out-of-range
// 2026-77-99) is rejected and falls through to the commit-time fallback. The
// leading '-' case is a strict subset of the original behavior, so existing
// `YYYY-MM-DD-slug` filenames parse bit-for-bit as before. Pure string work — no
// storage or git dependency, so it stays inside pkg/librarian.
func filenameDate(path string) string {
	base := path
	if i := strings.LastIndexByte(base, '/'); i >= 0 {
		base = base[i+1:]
	}
	if d, ok := leadingSeparatedDate(base); ok {
		return d
	}
	if d, ok := leadingCompactDate(base); ok {
		return d
	}
	if d, ok := embeddedHyphenatedDate(base); ok {
		return d
	}
	return ""
}

// leadingSeparatedDate parses a leading YYYY<sep>MM<sep>DD where sep is the SAME
// character at both positions and one of {- _ .}. Requires zero-padded fields, a
// right boundary (non-digit or end) after the day so a longer run is not misread,
// and a plausible date. Normalizes the separator to '-'.
func leadingSeparatedDate(base string) (string, bool) {
	if len(base) < 10 {
		return "", false
	}
	sep := base[4]
	if !isDateSep(sep) || base[7] != sep {
		return "", false
	}
	if !allDigits(base[0:4]) || !allDigits(base[5:7]) || !allDigits(base[8:10]) {
		return "", false
	}
	if !rightBoundary(base, 10) {
		return "", false
	}
	return normalizedDate(base[0:4], base[5:7], base[8:10])
}

// leadingCompactDate parses a leading YYYYMMDD (ISO 8601 basic): exactly 8 leading
// digits with a right boundary (non-digit or end) — so 123456789- is not truncated
// to an 8-digit "date" — and a plausible date. This form has the most
// false-positive exposure (a bare digit run), so the plausibility check is what
// makes it safe.
func leadingCompactDate(base string) (string, bool) {
	if len(base) < 8 || !allDigits(base[0:8]) {
		return "", false
	}
	if !rightBoundary(base, 8) {
		return "", false
	}
	return normalizedDate(base[0:4], base[4:6], base[6:8])
}

// embeddedHyphenatedDate scans for the first bounded YYYY-MM-DD (hyphenated ISO
// extended only) occurring within base — e.g. report-2026-07-22-foo.md. Both sides
// must be non-digit boundaries so an adjacent digit cannot shift a field, and the
// date must be plausible. Deliberately restricted to the hyphenated form: an
// embedded compact run or _/. group is too ambiguous to read mid-name.
func embeddedHyphenatedDate(base string) (string, bool) {
	for i := 0; i+10 <= len(base); i++ {
		if i > 0 && isDigit(base[i-1]) {
			continue // left boundary: year must not be preceded by a digit
		}
		if base[i+4] != '-' || base[i+7] != '-' {
			continue
		}
		if !allDigits(base[i:i+4]) || !allDigits(base[i+5:i+7]) || !allDigits(base[i+8:i+10]) {
			continue
		}
		if !rightBoundary(base, i+10) {
			continue
		}
		if d, ok := normalizedDate(base[i:i+4], base[i+5:i+7], base[i+8:i+10]); ok {
			return d, true
		}
	}
	return "", false
}

// normalizedDate validates the (already all-digit) year/month/day fields against
// the plausibility bounds and returns the canonical YYYY-MM-DD string, or ok=false
// if the date is out of range.
func normalizedDate(yStr, mStr, dStr string) (string, bool) {
	y, _ := strconv.Atoi(yStr)
	m, _ := strconv.Atoi(mStr)
	d, _ := strconv.Atoi(dStr)
	if y < dateMinYear || y > dateMaxYear || m < 1 || m > 12 || d < 1 || d > 31 {
		return "", false
	}
	return fmt.Sprintf("%04d-%02d-%02d", y, m, d), true
}

func isDigit(c byte) bool   { return c >= '0' && c <= '9' }
func isDateSep(c byte) bool { return c == '-' || c == '_' || c == '.' }

// allDigits reports whether s is non-empty and every byte is an ASCII digit.
func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isDigit(s[i]) {
			return false
		}
	}
	return true
}

// rightBoundary reports whether index i is a right edge for a date token: the end of
// s or a non-digit, so a longer digit run is never truncated into a spurious date.
func rightBoundary(s string, i int) bool { return i >= len(s) || !isDigit(s[i]) }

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

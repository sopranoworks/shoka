package storage

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"iter"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/storer"
	"github.com/go-git/go-git/v5/utils/merkletrie"
	"github.com/sopranoworks/shoka/internal/storage/index"
	"github.com/sopranoworks/shoka/pkg/document"
	"github.com/sopranoworks/shoka/pkg/search"
)

// FileChange describes a file modified since a point in time/history.
type FileChange struct {
	Path string `json:"path"`
	Hash string `json:"hash"`
	Kind string `json:"kind"` // added | modified | deleted
}

// SearchMatch is one row of a search answer: a file matching a query, with an optional
// context snippet, a position, a provenance and the numbers the two instruments
// measured.
//
// It is an ALIAS for search.Match, and the alias is the point. The type moved to the
// package that MAKES an answer (C.MakeResult) when the last stage of the path stopped
// being a function beside the path; every consumer of a search result — the MCP tool
// layer, the web payload, the librarian's adapter — keeps naming it storage.SearchMatch
// and keeps compiling, because an alias is the same type and not a conversion.
//
// This package's own exact-mode walk is no longer among them as a MAKER of rows: it is a
// retrieval now (projectCorpus.Phrase), and the rows mode:"exact" answers with are the
// path's, made at the one place rows are made.
//
// See search.Match for what a row is that a candidate is not, and for the json tags,
// which are the contract's wire shape and are unchanged.
type SearchMatch = search.Match

const snippetRunes = 100

// ListFilesSince returns files changed after the given point, which may be an
// RFC3339 timestamp or a Git commit hash (exclusive). Each file is reported once
// with the kind of its most recent change and the hash of that commit. The walk ends with ctx,
// and a call whose context has ended answers that and no changes.
func (s *FSGitStorage) ListFilesSince(ctx context.Context, namespace, projectName, since string) ([]FileChange, error) {
	projectPath, err := s.getProjectPath(namespace, projectName)
	if err != nil {
		return nil, err
	}

	r, err := openForWalk(ctx, projectPath)
	if err != nil {
		return nil, err
	}
	head, err := r.Head()
	if err != nil {
		return []FileChange{}, nil // no commits yet
	}

	var (
		sinceHash plumbing.Hash
		sinceTime time.Time
		hashMode  bool
		timeMode  bool
	)
	if since != "" {
		if t, e2 := time.Parse(time.RFC3339, since); e2 == nil {
			sinceTime, timeMode = t, true
		} else if full, e := resolveRef(r, since); e == nil {
			h := plumbing.NewHash(full)
			if _, e := r.CommitObject(h); e != nil {
				return nil, fmt.Errorf("invalid 'since': no commit %s", full[:MinCommitRefLen])
			}
			sinceHash, hashMode = h, true
		} else if errors.Is(e, ErrCommitRefAmbiguous) || errors.Is(e, ErrCommitRefUnknown) || errors.Is(e, ErrCommitRefTooShort) {
			return nil, fmt.Errorf("invalid 'since': %w", e)
		} else {
			return nil, fmt.Errorf("invalid 'since': must be an RFC3339 timestamp or a commit hash (at least %d characters)", MinCommitRefLen)
		}
	}

	cIter, err := r.Log(&git.LogOptions{From: head.Hash(), Order: git.LogOrderCommitterTime})
	if err != nil {
		return nil, fmt.Errorf("failed to read git log: %w", err)
	}
	defer cIter.Close()

	seen := make(map[string]bool)
	changes := []FileChange{}

	err = cIter.ForEach(func(c *object.Commit) error {
		if hashMode && c.Hash == sinceHash {
			return storer.ErrStop
		}
		if timeMode && !c.Author.When.After(sinceTime) {
			return storer.ErrStop
		}

		cTree, err := c.Tree()
		if err != nil {
			return nil
		}

		record := func(path, kind string) {
			if path == "" || seen[path] {
				return
			}
			seen[path] = true
			changes = append(changes, FileChange{Path: path, Hash: c.Hash.String(), Kind: kind})
		}

		if c.NumParents() == 0 {
			// Root commit: every file is an addition.
			fIter := cTree.Files()
			_ = fIter.ForEach(func(f *object.File) error {
				record(f.Name, "added")
				return nil
			})
			return nil
		}

		parent, err := c.Parent(0)
		if err != nil {
			return nil
		}
		parentTree, err := parent.Tree()
		if err != nil {
			return nil
		}
		diff, err := parentTree.Diff(cTree)
		if err != nil {
			return nil
		}
		for _, ch := range diff {
			action, err := ch.Action()
			if err != nil {
				continue
			}
			switch action {
			case merkletrie.Insert:
				record(ch.To.Name, "added")
			case merkletrie.Delete:
				record(ch.From.Name, "deleted")
			default:
				record(ch.To.Name, "modified")
			}
		}
		return nil
	})
	if err != nil && err != storer.ErrStop {
		return nil, fmt.Errorf("failed to walk commits: %w", err)
	}

	// A commit whose trees the walk could not take was passed over above; where that was the
	// context ending, what was gathered is not the changes.
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("failed to read git log: %w", err)
	}
	return changes, nil
}

// SearchFiles is mode:"exact": the files whose name and/or content contain the query's
// text, case-insensitively, as a substring. searchIn is one of "filename", "content" or
// "both" (default); from/to narrow which part of the corpus is asked.
//
// # It is a DOOR, and the derivation is the path's
//
// It raises the same question SearchFilesHybrid raises, of the same corpus, and derives
// it once — ToCexact — then asks the set for its answer. There is no second assembly
// here: no row is built, nothing is joined by path, nothing is re-sorted, counted or
// trimmed. What used to be here was a sink that took the walk's matches until it had
// PhraseSeats of them and built the result around them, which is the answer being made
// in two places for two modes.
//
// # The contract clause the old arrangement was defended by
//
// docs/contracts/mcp-v1.md#clause-search-exact-output says exact-mode JSON omits
// `match`. (It used to add "and is unchanged byte for byte since v1"; that half was
// retired on 2026-08-20 — this mode gained offset in 2026-06 and notice in 2026-07,
// so what is unchanged is the substring semantics and the walk order, not the
// bytes.) That clause governs the OUTPUT and not the ROUTE. Where a
// field is omitted is the boundary's business — the same division HybridSearchResult
// already makes for Degraded and Notice — so the rows this returns carry the provenance
// the walk gave them ("exact"), and the exact-mode serializers do not emit it. See
// ExactRows, which is where that omission is written, and TestExactModeJSONIsUnchanged,
// which compares the bytes.
//
// # What its answer says, and what it cannot say
//
// Matches and Truncated are exactly what they were: the substring matches in walk order,
// at most search.PhraseSeats of them, and whether the walk had more to give than the
// answer had room for. Terms — the third field of an answer — is Known=false here and
// always will be: no term retrieval runs on this route, and reporting "no term of yours
// is in this corpus" for a measurement nobody made is the one thing Coverage.Known
// exists to prevent.
func (s *FSGitStorage) SearchFiles(namespace, projectName, query, searchIn, from, to string) (Answer, error) {
	// The corpus is bound here and resolved when Ask opens the field. As on the
	// hybrid door, this is the last line that names a project.
	corpus := s.corpusFor(namespace, projectName)
	q, err := search.Ask(corpus, query, searchIn, search.ModeExact, 0, from, to)
	if err != nil {
		return Answer{}, err
	}
	found, err := q.ToCexact()
	if err != nil {
		return Answer{}, err
	}
	return found.MakeResult(), nil
}

// ExactRows is an exact-mode answer's rows as a BOUNDARY reports them.
//
// mode:"exact" carries three fields — path, snippet, offset — which
// docs/contracts/mcp-v1.md#clause-search-exact-output documents. (`offset` arrived in
// 2026-06, not at v1; the clause no longer claims this shape is unchanged since v1.) The derivation is the
// substring walk and its rows say so ("exact"), which is true and is the answer's
// business; emitting it is not, because a response that gained a field would not be the
// response the clause names. So the provenance is cleared here, once, and both surfaces
// that answer mode:"exact" — the MCP tool and the web UI's SEARCH_RESULT frame — clear
// it through this.
//
// # What stops a future caller emitting `match` in exact mode
//
// Nothing structural, and that is stated rather than implied: SearchMatch has the field,
// this returns the same type, and a caller that serialized an exact answer's Matches
// directly would emit it. What guards it is a test that compares the response BYTES
// before and after (TestExactModeJSONIsUnchanged, internal/tools) — which is the only
// thing that can guard a promise about bytes anyway, since a type with the field
// removed would still be serialized by somebody.
func ExactRows(matches []SearchMatch) []SearchMatch {
	out := make([]SearchMatch, len(matches))
	for i, m := range matches {
		m.Match = ""
		out[i] = m
	}
	return out
}

// walkMatches is the substring walk, as a STREAM: every managed file whose name and/or
// content contains the query, in walk order, yielded as it is found.
//
// # It reads no further than it is pulled
//
// The read that decides whether a file matches is inside the walk, so a consumer that
// stops taking stops the reading with it: the walk is abandoned at the file after the
// last one taken. That is the whole reason this is a stream — a walk that built the
// population first would read every matching file in the corpus to hand back a bounded
// slice, which is work following the corpus.
//
// It is told nothing about how many are wanted. The two consumers — exact mode and the
// hybrid path's substring derivation — each apply their own ceiling by letting go.
// pass: none, one search's own walk, holding no lock
func (s *FSGitStorage) walkMatches(namespace, projectName string, query document.Query, searchIn string, w search.Within) (iter.Seq[SearchMatch], error) {
	within := rangeOf(w)
	bounded := within.Set()
	projectPath, err := s.getProjectPath(namespace, projectName)
	if err != nil {
		return nil, err
	}
	if searchIn == "" {
		searchIn = "both"
	}
	if searchIn != "filename" && searchIn != "content" && searchIn != "both" {
		return nil, fmt.Errorf("invalid search_in: must be filename, content, or both")
	}

	q := strings.ToLower(query.Text())

	// Full-text fast path (I2, decision A — gated-walk): when content is searched,
	// the query has at least one bigram, and the project's derivative index is
	// healthy, the index narrows which files have their content read. The walk,
	// filename matching, order, and makeSnippet are the SAME code path as the
	// fallback, so the result is byte-for-byte identical — only files whose indexed
	// bigram set cannot contain the query skip the os.ReadFile. A file with no index
	// record (unindexed / a failed best-effort update) is always read, so the gate
	// never causes a false negative for a tracked file; truth-verify (the substring
	// check below) removes every bigram false positive. A query shorter than 2 runes
	// (no bigram) or an unhealthy/absent index falls through to reading every file.
	searchesContent := searchIn == "content" || searchIn == "both"
	var (
		queryBigrams []string
		ix           *index.Index
		// gate is whether the index may narrow which files are READ. It is the
		// project-wide health check, because skipping a read on a stale record
		// would be a false negative for the whole search.
		gate bool
	)
	if searchesContent {
		queryBigrams = index.Bigrams(query.Text())
		ix = s.indexForRead(namespace, projectName)
		gate = ix != nil && len(queryBigrams) > 0 && s.IndexHealthy(namespace, projectName)
		// One atomic add per content query (M2): fastpath when the index engaged
		// (narrowing reads), fallback when no query bigram or an unhealthy/absent
		// index means every file is read. Filename-only searches never reach here,
		// so they are counted in neither bucket. This is the only metric touch on
		// the search path and it is once per query, never per file.
		if gate {
			s.searchFastpath.Add(1)
		} else {
			s.searchFallback.Add(1)
		}
	}

	return func(yield func(SearchMatch) bool) {
		// errStopWalk ends the walk when the consumer has what it wants. WalkDir has
		// no other way to be told, and SkipAll would be indistinguishable from a real
		// early exit in the error it returns.
		stopped := false
		walkErr := filepath.WalkDir(projectPath, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if p != projectPath && derivativeWalkSkipDir(d.Name()) {
					return filepath.SkipDir
				}
				return nil
			}
			if derivativeWalkSkipFile(d.Name()) {
				return nil
			}

			rel, relErr := filepath.Rel(projectPath, p)
			if relErr != nil {
				return nil
			}
			rel = filepath.ToSlash(rel)

			// The field's range, applied before the document is opened: this walk has
			// no key order for a cursor to stop at, and the READ is the work, so
			// deciding here is the walk being bounded rather than its output
			// filtered. It costs a point read of the document's landed instant, and
			// it is paid only when a range was asked for — an unnarrowed walk asks
			// nothing. The comparison is the one the posting cursor makes, against
			// the same two bounds.
			if bounded && !within.Holds(s.orderOf(namespace, projectName, rel)) {
				return nil
			}

			nameMatch := strings.Contains(strings.ToLower(rel), q)

			contentMatch := false
			snippet := ""
			// The line the match is on, found where the match was found. This walk has
			// the document open — it read it to decide whether it matches at all — so
			// the line is the line the words were seen on, and there is nothing to look
			// up, nothing to check the bytes against, and no window in which a record
			// could describe other bytes.
			matchLine := 0
			if searchesContent {
				// Gate the content read on the index: skip only when it definitively
				// knows this file cannot contain the query (record present AND its
				// bigram set lacks one of the query's). Absent record / read error →
				// read (safe). This is the only place the fast path diverges from the
				// fallback's work, never from its result.
				read := true
				if gate {
					if rec, found, gerr := ix.GetRecord(rel); gerr == nil && found && !rec.ContainsAllBigrams(queryBigrams) {
						read = false
					}
				}
				if read {
					data, readErr := os.ReadFile(p)
					if readErr == nil && strings.Contains(strings.ToLower(string(data)), q) {
						contentMatch = true
						snippet, matchLine = makeSnippet(string(data), q)
					}
				}
			}

			// A filename-only match names no position in the document — the query's
			// words are not in it — so its offset stays 0, which is this path's one
			// spelling of "no position was determined".
			var m SearchMatch
			switch searchIn {
			case "filename":
				if !nameMatch {
					return nil
				}
				m = SearchMatch{Path: rel}
			case "content":
				if !contentMatch {
					return nil
				}
				m = SearchMatch{Path: rel, Snippet: snippet, Offset: matchLine}
			default: // both
				if !nameMatch && !contentMatch {
					return nil
				}
				m = SearchMatch{Path: rel, Snippet: snippet}
				if contentMatch {
					m.Offset = matchLine
				}
			}
			if !yield(m) {
				stopped = true
				return filepath.SkipAll
			}
			return nil
		})
		if walkErr != nil && !stopped {
			// A walk that failed yields what it found and stops. The signature has no
			// error to carry here — a stream ends, it does not report — and the two
			// consumers both treat a short substring set the way they treat a small
			// corpus. It is logged where it can be seen.
			s.log().Warn("substring walk failed",
				"namespace", namespace, "project", projectName, "err", walkErr)
		}
	}, nil
}

// SearchFastpathStats returns the cumulative count of content-searching queries
// that engaged the index fast path versus those that fell back to reading every
// file, for shoka_search_fastpath_total{outcome}. It counts once per content query
// (filename-only searches reach neither bucket). It tells the present->fast /
// absent->slow story: a healthy, populated index pushes the ratio toward fastpath.
func (s *FSGitStorage) SearchFastpathStats() (fastpath, fallback int64) {
	return s.searchFastpath.Load(), s.searchFallback.Load()
}

// makeSnippet returns up to snippetRunes runes of context on each side of the first
// (case-insensitive) occurrence of queryLower in content, plus the 0-BASED LINE that
// occurrence starts on. It is rune-aware so multibyte content (e.g. Japanese) is never
// split mid-rune. A non-match returns ("", 0).
//
// # The line is where the match was found, not something the offset was turned into
//
// Nothing here converts a byte position into a line, and nothing counts newlines:
// phraseAt looks for the query IN THE LINES, so the line is the index of the line it
// found it on, and the position within that line is a position within a line. The
// window is then taken from the lines around it. There is no byte offset into the
// document at any point, so there is nothing to convert — see
// TestNoPlaceConvertsAByteOffsetToALine.
//
// This used to hold a byte offset and hand it to the store, which named the line from
// the boundaries it recorded when the document landed, verified against a hash of the
// bytes the walk had just read. The walk already has the document — it read it to
// decide whether it matches — so the store was being asked a question the caller could
// answer, at the price of hashing every matching file (15.4 MB per search for one
// common term on the live corpus) and a window in which the recorded boundaries
// described other bytes and the position degraded to 0.
func makeSnippet(content, queryLower string) (string, int) {
	lines := strings.Split(content, "\n")
	startLine, startAt, endLine, endAt := phraseAt(lines, queryLower)
	if startLine < 0 {
		return "", 0
	}

	// The matched text itself, which is always in the window whatever it costs.
	mid := lines[startLine][startAt:]
	if startLine == endLine {
		mid = lines[startLine][startAt:endAt]
	} else {
		mid = strings.Join(append(append([]string{mid}, lines[startLine+1:endLine]...),
			lines[endLine][:endAt]), "\n")
	}

	// Up to snippetRunes runes before it, taken from its own line and then from the
	// lines above until there are enough or the document begins.
	head := []rune(lines[startLine][:startAt])
	for i := startLine - 1; i >= 0 && len(head) < snippetRunes; i-- {
		head = append([]rune(lines[i]+"\n"), head...)
	}
	if len(head) > snippetRunes {
		head = head[len(head)-snippetRunes:]
	}

	// And up to snippetRunes after it, the same way, downwards.
	tail := []rune(lines[endLine][endAt:])
	for i := endLine + 1; i < len(lines) && len(tail) < snippetRunes; i++ {
		tail = append(tail, []rune("\n"+lines[i])...)
	}
	if len(tail) > snippetRunes {
		tail = tail[:snippetRunes]
	}

	return strings.TrimSpace(string(head) + mid + string(tail)), startLine
}

// phraseAt finds the first occurrence of q (already lower-cased) in lines, and returns
// where it starts and ends: the line and the byte offset within that line, for each
// end. A query with no newline in it ends on the line it starts on. It returns a
// negative start line for no occurrence.
//
// It is written over lines rather than over the document's bytes because a line found
// is a line, and a byte offset found is something that has to be converted into one.
// The two agree exactly: strings.Split on the newline yields the same lines the
// document has, in order, so the first line holding the query holds the document's
// first occurrence of it.
//
// A query that spans a line break is handled here rather than excluded: it is rare and
// it is legal, the walk's own containment test admits it, and a match the walk admits
// must get a position from the same place every other match gets one.
func phraseAt(lines []string, q string) (startLine, startAt, endLine, endAt int) {
	parts := strings.Split(q, "\n")
	last := len(parts) - 1
	for i := range lines {
		low := strings.ToLower(lines[i])
		if last == 0 {
			if at := strings.Index(low, q); at >= 0 {
				return i, at, i, at + len(q)
			}
			continue
		}
		if i+last >= len(lines) || !strings.HasSuffix(low, parts[0]) {
			continue
		}
		matched := true
		for k := 1; k < last; k++ {
			if strings.ToLower(lines[i+k]) != parts[k] {
				matched = false
				break
			}
		}
		if matched && strings.HasPrefix(strings.ToLower(lines[i+last]), parts[last]) {
			return i, len(low) - len(parts[0]), i + last, len(parts[last])
		}
	}
	return -1, 0, 0, 0
}

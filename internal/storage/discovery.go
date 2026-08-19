package storage

import (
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
	"github.com/sopranoworks/shoka/internal/storage/document"
	"github.com/sopranoworks/shoka/internal/storage/index"
	"github.com/sopranoworks/shoka/internal/storage/search"
)

// FileChange describes a file modified since a point in time/history.
type FileChange struct {
	Path string `json:"path"`
	Hash string `json:"hash"`
	Kind string `json:"kind"` // added | modified | deleted
}

// SearchMatch is a file matching a query, with an optional context snippet.
// Offset is the 0-based line of the first content match (0 for filename-only
// matches); it lets a passage-oriented reader (e.g. the librarian's ranged read,
// B-73) seek to the hit instead of reading the whole file.
//
// Match and Similarity are populated only by the hybrid (semantic) search path
// (SearchFilesHybrid) and carry TWO orthogonal signals — see that method's doc:
//   - Match: lexical provenance, "exact" | "semantic" | "both". Empty (omitted)
//     for a plain exact SearchFiles result, so exact-mode JSON is unchanged.
//   - Similarity: the file's REAL cosine to the query (raw, ~0..1), computed for
//     EVERY hybrid result including exact matches — an exact match is NEVER given
//     a fake 1.0; its true (possibly low) on-topic-ness lives here, separate from
//     the lexical certainty carried by Match. A *float64 (not a bare float) so a
//     file with no stored vector yet serializes as absent/null, never a genuine
//     0.0 cosine.
type SearchMatch struct {
	Path       string   `json:"path"`
	Snippet    string   `json:"snippet,omitempty"`
	Offset     int      `json:"offset,omitempty"`
	Match      string   `json:"match,omitempty"`
	Similarity *float64 `json:"similarity,omitempty"`
	// Lexical is the file's BM25 score for the query's terms — a THIRD signal,
	// orthogonal to both of the others. Match says whether the file contained the
	// query as one literal phrase; Similarity says how close its best passage is in
	// meaning; Lexical says how well its terms match, which is what neither of the
	// others can express for a multi-word query. Unbounded (not a 0..1 score), so it
	// is comparable only against other Lexical values for the same query. nil means
	// no query term occurs in the file, which is different from a score of 0.
	// Populated only by SearchFilesHybrid.
	Lexical *float64 `json:"lexical,omitempty"`
	// ChunkOffset is the start line of the file's BEST chunk against the query — the
	// same chunk whose cosine is reported in Similarity. It is not a second position
	// for the reader: for a semantic or lexical hit it equals Offset, and only an
	// EXACT hit makes the two differ, because there Offset is the literal substring's
	// own line and the best chunk was never consulted.
	//
	// It exists because those two answer different questions, and 125681f measured a
	// case where the difference decides an answer: on `GitCote bare` the corrective's
	// literal match is at line 179 while the passage stating the current value is at
	// line 11, inside chunk 0 — the document's highest-cosine chunk. A judge shown only
	// the substring's window is judging the wrong page.
	//
	// A POINTER, and for the same reason Similarity and Lexical are: nil means "no
	// chunk position was determined" (no vector half, nothing embedded yet, an
	// unreadable store), and that is not the same as line 0. Line 0 is a perfectly
	// ordinary chunk start — it is the OPENING chunk, the one a report states its
	// outcome in, and on the measured document it is exactly the chunk that holds the
	// answer. A zero sentinel would have discarded precisely the case this field exists
	// for; it did, in the first version of this change, and the measurement caught it.
	//
	// Costs nothing to populate: chunkVecsForPath is already called on every path that
	// sets Similarity, and this keeps the StartLine that call computed and discarded.
	ChunkOffset *int `json:"chunk_offset,omitempty"`
}

const snippetRunes = 100

// ListFilesSince returns files changed after the given point, which may be an
// RFC3339 timestamp or a Git commit hash (exclusive). Each file is reported once
// with the kind of its most recent change and the hash of that commit.
func (s *FSGitStorage) ListFilesSince(namespace, projectName, since string) ([]FileChange, error) {
	projectPath, err := s.getProjectPath(namespace, projectName)
	if err != nil {
		return nil, err
	}

	r, err := git.PlainOpen(projectPath)
	if err != nil {
		return nil, fmt.Errorf("failed to open git repository: %w", err)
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
		h := plumbing.NewHash(since)
		if _, e := r.CommitObject(h); e == nil {
			sinceHash, hashMode = h, true
		} else if t, e2 := time.Parse(time.RFC3339, since); e2 == nil {
			sinceTime, timeMode = t, true
		} else {
			return nil, fmt.Errorf("invalid 'since': must be a commit hash or RFC3339 timestamp")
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

	return changes, nil
}

// SearchFiles returns files whose name and/or content contain the query's text
// (case-insensitive substring). searchIn is one of "filename", "content", or
// "both" (default). Content matches include a short context snippet.
//
// It is the walk's SINK for exact mode: it takes what the walk yields until it has
// search.PhraseSeats of them and stops. The same walk is streamed by the hybrid path's
// substring derivation, seated at the same number, which is what makes hybrid recall a
// strict superset of exact recall rather than something that happens to hold — one walk,
// one ceiling, two consumers.
//
// The query arrives as a document.Query, which cannot be empty — NewQuery refused
// it where the text entered — so the "query is required" check this function used
// to make is a state its parameter cannot express.
func (s *FSGitStorage) SearchFiles(namespace, projectName string, query document.Query, searchIn string, within search.Within) (ExactSearchResult, error) {
	found, err := s.walkMatches(namespace, projectName, query, searchIn, within)
	if err != nil {
		return ExactSearchResult{}, err
	}
	out := ExactSearchResult{Matches: []SearchMatch{}}
	for m := range found {
		if len(out.Matches) >= search.PhraseSeats {
			// The seats are taken and the walk had more. Saying so is the whole
			// difference between an answer that is complete and one that stopped, and
			// it is the one thing that can be recorded here for free: counting what
			// was passed over would mean walking exactly what the seats exist to avoid
			// walking.
			out.Truncated = true
			break
		}
		out.Matches = append(out.Matches, m)
	}
	return out, nil
}

// ExactSearchResult is what mode:"exact" answers: the matches, and whether the walk had
// more to give than the answer has room for.
//
// Truncated is a BOOLEAN and not a count, deliberately. A count of what was passed over
// is a walk of every remaining matching file — the work search.PhraseSeats exists to
// bound — so the honest choice is the fact that costs nothing to know. What a reader
// does with it is theirs; what they could not do before is know it at all.
type ExactSearchResult struct {
	// Matches is the substring matches, in walk order, at most search.PhraseSeats of
	// them. Never nil, so the wire shape is always a list.
	Matches []SearchMatch
	// Truncated is true when the walk found more than the answer holds. False is the
	// ordinary case and means the answer is every match there is.
	Truncated bool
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

package librarian

import (
	"context"
	"fmt"
	"strings"
)

const (
	autoReadCount    = 3
	autoReadMaxChars = 1500
)

// AutoReadPlaces is how many of a search's rows are returned with the text found in the
// document: the READ PLACES - the window that serves a reader, as distinct from the window that
// retrieves. The rest of the rows carry only the snippet they matched with.
//
// Exported because a fixture check has to know it (2026-08-26). `mmlu-confusion`'s decoy was
// retrieved at rank 20 of 20 and never read, so an element whose subject is that document
// asserted nothing for seven weeks; the check that catches it asks whether a subject lands in
// THIS window, and a second spelling of the number would let the check and the tool disagree
// about what "read" means while both stayed green.
func AutoReadPlaces() int { return autoReadCount }

// searchRows runs the search for one query over the corpus and returns its rows, in the order
// the ranking put them, and how many of the project's documents the meaning half did not hold.
//
// # What the rows are
//
// Every hit the guard approves is a row. The rows the ANSWER says to read (the corpus's own
// ranking decides: which rows the judge promoted, what the meaning retrieval measured) carry the
// excerpt found in the document - the whole document when it fits the allowance, else the
// passage at the match, with the opening spent on what the allowance leaves (composeAutoRead).
// The rest carry the snippet the search matched them with.
//
// The rows are filled by place in the ranking and never sorted: the order is the ranking's, and
// this function is a consumer of it. A document promoted into a read place is still listed where
// the ranking put it, and so is the one whose place it took.
//
// # Markers are numbered in the order documents are first named
//
// The read places first, in the order they are read, then the listed rows in rank order. That
// order is observable (a promoted row gets a lower number than the rows above it) and is the
// order the markers were always numbered in.
func searchRows(ctx context.Context, g *Guard, c Corpus, query string, limit int) (rows []Passage, unindexed int, err error) {
	if strings.TrimSpace(query) == "" {
		return nil, 0, fmt.Errorf("query is required")
	}
	var (
		hits     []Hit
		readSaid []string
		serr     error
	)
	// A corpus that HAS a ranking is asked for the read places with the answer
	// (ReadingCorpus): which rows are read is decided from what the judge promoted and what the
	// meaning retrieval measured, and neither of those is in a Hit. One that has not answers the
	// plain Search and its top places are read.
	if rc, ok := c.(ReadingCorpus); ok {
		hits, readSaid, serr = rc.SearchReading(ctx, query, limit, autoReadCount, nil)
	} else {
		hits, serr = c.Search(ctx, query, limit)
	}
	// What the meaning half did not hold is read IMMEDIATELY after the search, before anything
	// else can call Search again: the corpus holds it for its most recent call only.
	unindexed = unindexedOfLastSearch(c)
	if serr != nil {
		return nil, unindexed, fmt.Errorf("search failed: %v", serr)
	}

	// Guard-filter: drop any hit whose path is out-of-root, ignored, or a symlink.
	var approved []Hit
	for _, h := range hits {
		if _, _, gerr := g.Resolve(h.Path, false); gerr != nil {
			continue
		}
		approved = append(approved, h)
	}
	if len(approved) == 0 {
		return nil, unindexed, nil
	}

	readN := autoReadCount
	if readN > len(approved) {
		readN = len(approved)
	}
	// Which rows are read. The ANSWER said so (search.C.reading, reached through ReadingCorpus
	// above) and this translates what it said into positions in the set the guard left standing
	// - by PATH, because the guard may have dropped a row and every index after it would then
	// name a different document. It selects; it does not reorder.
	reading := readingPlaces(approved, readN, readSaid)

	var marks markers
	byRank := make([]*Passage, len(approved))
	for _, i := range reading {
		h := approved[i]
		data, rerr := c.Read(ctx, h.Path, 0, 0)
		if rerr != nil {
			// Its name was handed out and its text was not: it has a marker and no row.
			marks.mark(h.Path)
			continue
		}
		content := string(data)
		// Read AT THE MATCH, not from the top - but the whole document FIRST, and the offset
		// only when that does not fit. Seeking is what rescues a large document, and NOT
		// seeking is what keeps a small one whole: a document that already fits loses nothing
		// to truncation, so starting partway into it would only discard its opening, which for
		// a short corrective note can be the very sentence that states the current state.
		if len(content) > autoReadMaxChars && h.Offset > 0 {
			// Too big to show whole, and we know where the match is. Show THERE.
			if span, serr := c.Read(ctx, h.Path, h.Offset, 0); serr == nil && len(span) > 0 {
				content = string(span)
				// A match near the end leaves most of the allowance unspent: the window runs
				// from the match to EOF. Spend the remainder on the opening, where a report
				// states its outcome, and say what was skipped (autoreadwindow.go). The lead is
				// a RANGED read, so its line numbering is the file's own.
				if autoReadMaxChars-len(content) > autoReadMinLead {
					if lead, lerr := c.Read(ctx, h.Path, 0, h.Offset); lerr == nil {
						content, _ = composeAutoRead(string(lead), content, h.Offset, autoReadMaxChars)
					}
				}
			}
		}
		if len(content) > autoReadMaxChars {
			content = content[:autoReadMaxChars] + "\n[truncated]"
		}
		byRank[i] = &Passage{
			Reference: Reference{Marker: marks.mark(h.Path), Path: h.Path, Status: ReferenceRead},
			Text:      EscapeMarkers(content)}
	}

	// The remaining hits, as the snippet each matched with.
	read := make(map[int]bool, len(reading))
	for _, i := range reading {
		read[i] = true
	}
	for i := range approved {
		if read[i] {
			continue
		}
		h := approved[i]
		byRank[i] = &Passage{
			Reference: Reference{Marker: marks.mark(h.Path), Path: h.Path, Status: ReferenceListed},
			Text:      EscapeMarkers(h.Snippet)}
	}
	for _, p := range byRank {
		if p != nil {
			rows = append(rows, *p)
		}
	}
	return rows, unindexed, nil
}

// readingPlaces translates the corpus's answer - which paths to read, in order - into positions
// in the rows the guard left standing, topping up from the front when it named fewer than readN.
//
// The rule itself moved to pkg/search.C.reading: the choice turns on two facts that are not in a
// Hit and must not be - which rows the cross-encoder PROMOTED, and what the meaning retrieval
// measured across the whole answer - so a rule here would choose without them.
func readingPlaces(approved []Hit, readN int, said []string) []int {
	if readN <= 0 || len(approved) == 0 {
		return nil
	}
	if readN > len(approved) {
		readN = len(approved)
	}
	at := make(map[string]int, len(approved))
	for i, h := range approved {
		if _, dup := at[h.Path]; !dup {
			at[h.Path] = i
		}
	}
	reads := make([]int, 0, readN)
	taken := make(map[int]bool, readN)
	for _, p := range said {
		if len(reads) == readN {
			break
		}
		i, ok := at[p]
		if !ok || taken[i] {
			continue
		}
		taken[i] = true
		reads = append(reads, i)
	}
	for i := 0; i < len(approved) && len(reads) < readN; i++ {
		if taken[i] {
			continue
		}
		taken[i] = true
		reads = append(reads, i)
	}
	return reads
}

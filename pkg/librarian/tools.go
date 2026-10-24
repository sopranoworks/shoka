package librarian

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
)

const (
	autoReadCount    = 3
	autoReadMaxChars = 1500
)

// AutoReadPlaces is how many of a search's rows the loop reads without being asked —
// the WINDOW THAT SERVES the answerer, as distinct from the window that retrieves.
//
// Exported because a fixture check has to know it (2026-08-26). `mmlu-confusion`'s decoy
// was retrieved at rank 20 of 20 and never served, so an element whose subject is that
// document asserted nothing for seven weeks; the check that catches it asks whether a
// subject lands in THIS window, and a second spelling of the number would let the check
// and the loop disagree about what "served" means while both stayed green.
func AutoReadPlaces() int { return autoReadCount }

// toolResult is the outcome of one tool dispatch. Errors are encoded as
// isError + content (which becomes a tool_result error fed back to the model),
// never as a Go error that would abort the loop — a refused access is data, not
// a crash. path records the path/dir/query the call targeted, for the trace.
type toolResult struct {
	content       string
	isError       bool
	path          string
	autoReadPaths []string // paths auto-read by the search tool (for source tracking)

	// unindexed is how many of the project's documents the MEANING half of this search
	// did not hold (IndexShortfall). It rides the tool's own result because that is
	// what already travels from a dispatch back to the loop — the same route
	// autoReadPaths takes — so carrying an answer-level fact costs no new parameter on
	// any call site. Zero from every tool but search, and from a corpus with no such
	// notion.
	unindexed int

	// passages is what the search returned, in the RANKING's order, as structured rows - the
	// same rows the content string renders for the model. Set by the search tool only. It is
	// filled by place in the ranking and not sorted: the order is the ranking's.
	passages []Passage
}

// toolFunc dispatches one tool call from its raw JSON arguments.
type toolFunc func(ctx context.Context, input json.RawMessage) toolResult

// tool pairs an LLM-facing definition with its Go dispatch.
type tool struct {
	def      llm.ToolDef
	dispatch toolFunc
}

// readArgs / listArgs / searchArgs are the tool input shapes.
type readArgs struct {
	Path   string `json:"path"`
	Offset int    `json:"offset"`
	Limit  int    `json:"limit"`
}

type listArgs struct {
	Dir string `json:"dir"`
}

type searchArgs struct {
	Query string `json:"query"`
	Limit int    `json:"limit"`
}

// buildTools returns the read-only, constraint-wrapped tool set for one guard +
// corpus. It is EXACTLY {read, list, search}; there is deliberately no
// write/delete/move (B-49 — an out-of-bounds operation is not a registered
// hand). Every dispatch runs through the guard BEFORE the corpus is touched,
// and every search hit is guard-filtered before the model sees it.
func buildTools(g *Guard, c Corpus, mem *servedMemo) []tool {
	return []tool{
		{
			def: llm.ToolDef{
				Name: "read",
				Description: "Read a UTF-8 text file from the corpus. Supports ranged reads: " +
					"'offset' skips that many leading lines (0-based) and 'limit' caps the " +
					"number of lines returned (omit or 0 for the whole file). Use the 'offset' " +
					"from a search hit to read just the passage of a large file. Paths are " +
					"relative to the corpus root; reads outside the root, of ignored files, " +
					"or through symlinks are refused.",
				Properties: map[string]any{
					"path":   map[string]any{"type": "string", "description": "File path relative to the corpus root."},
					"offset": map[string]any{"type": "integer", "description": "Number of leading lines to skip (0-based). Optional."},
					"limit":  map[string]any{"type": "integer", "description": "Maximum number of lines to return. Optional; 0 means all."},
				},
				Required: []string{"path"},
			},
			dispatch: readDispatch(g, c, mem),
		},
		{
			def: llm.ToolDef{
				Name: "list",
				Description: "List the entries of a directory in the corpus. 'dir' is relative to " +
					"the corpus root (omit or '.' for the root). Directories end with '/'. " +
					"Ignored entries and symlinks are omitted; listing outside the root is refused.",
				Properties: map[string]any{
					"dir": map[string]any{"type": "string", "description": "Directory path relative to the corpus root. Optional; defaults to the root."},
				},
				Required: []string{},
			},
			dispatch: listDispatch(g, c, mem),
		},
		{
			def: llm.ToolDef{
				Name: "search",
				Description: "Search the corpus for matching files by keyword. Matches files containing " +
					"the query as a substring, or (for multi-word queries) files containing all " +
					"query words in any order. Returns a context snippet and the 0-based line of " +
					"the match ('offset'). Pass that 'offset' to the read tool to read just the " +
					"matching passage of a large file. Out-of-root, ignored, and symlink hits are " +
					"never returned.",
				Properties: map[string]any{
					"query": map[string]any{"type": "string", "description": "Keywords to search for (case-insensitive)."},
					"limit": map[string]any{"type": "integer", "description": "Maximum number of hits to return. Optional."},
				},
				Required: []string{"query"},
			},
			dispatch: searchDispatch(g, c, mem),
		},
	}
}

func readDispatch(g *Guard, c Corpus, mem *servedMemo) toolFunc {
	return func(ctx context.Context, input json.RawMessage) toolResult {
		var args readArgs
		if err := json.Unmarshal(input, &args); err != nil {
			return toolResult{content: fmt.Sprintf("invalid arguments: %v", err), isError: true}
		}
		res := toolResult{path: args.Path}

		if _, _, err := g.Resolve(args.Path, false); err != nil {
			res.content, res.isError = fmt.Sprintf("refused: %v", err), true
			return res
		}
		data, err := c.Read(ctx, args.Path, args.Offset, args.Limit)
		if err != nil {
			res.content, res.isError = fmt.Sprintf("cannot read %q: %v", args.Path, err), true
			return res
		}
		// A read the MODEL asked for is always served in full, even when the transcript
		// already holds those bytes. Only the record is kept, so a later auto-read knows
		// the document is held — and it is kept through noteRead rather than admit,
		// because admit's false branch counts a suppression and nothing is suppressed
		// here. This line called admit and discarded its answer until 2026-08-28, which
		// made every re-read the model asked for arrive in the trace as bytes the
		// transcript had been spared; see served.go, noteRead.
		//
		// Suppressing it was tried and measured, and it broke the temporal-same-day live
		// gate deterministically: the model auto-read three small notes, asked to read two
		// of them again, received "(already provided in full earlier)" for both, and then
		// emitted no text and no further tool call. Three attempts, identical trajectory,
		// empty answer — where the same case answered correctly when the content came
		// back. An auto-read is SHOKA's choice and re-sending it is pure waste; an
		// explicit read is the model's deliberate act, and refusing it changes the
		// conversation in ways Shoka cannot predict. The waste this whole mechanism exists
		// to stop — eight documents arriving as twenty-one bodies — was auto-reads, so
		// nothing measured is given up by leaving this path alone.
		mem.noteRead(args.Path, data)
		// The document carries its marker, in the section framing a search result's
		// auto-read uses, so the model finds it in the same place whichever tool served it.
		// The text is the document's own except where it held the marker's form.
		res.content = fmt.Sprintf("=== %s ===\n%s", named(corpusPath(args.Path), mem.mark(args.Path)), EscapeMarkers(string(data)))
		return res
	}
}

func listDispatch(g *Guard, c Corpus, mem *servedMemo) toolFunc {
	return func(ctx context.Context, input json.RawMessage) toolResult {
		var args listArgs
		if len(input) > 0 {
			if err := json.Unmarshal(input, &args); err != nil {
				return toolResult{content: fmt.Sprintf("invalid arguments: %v", err), isError: true}
			}
		}
		dir := args.Dir
		if dir == "" {
			dir = "."
		}
		res := toolResult{path: dir}

		_, rel, err := g.Resolve(dir, true)
		if err != nil {
			res.content, res.isError = fmt.Sprintf("refused: %v", err), true
			return res
		}
		entries, err := c.List(ctx, dir)
		if err != nil {
			res.content, res.isError = fmt.Sprintf("cannot list %q: %v", dir, err), true
			return res
		}

		type entry struct {
			name, rel string
			isDir     bool
		}
		kept := map[string]entry{}
		var names []string
		for _, e := range entries {
			childRel := e.Name
			if rel != "." && rel != "" {
				childRel = rel + "/" + e.Name
			}
			// Drop ignored entries and symlinks — the guard refuses both.
			if _, _, gerr := g.Resolve(childRel, e.IsDir); gerr != nil {
				continue
			}
			name := e.Name
			if e.IsDir {
				name += "/"
			}
			kept[name] = entry{name: name, rel: childRel, isDir: e.IsDir}
			names = append(names, name)
		}
		sort.Strings(names)
		// A file is a document handed to the model by name: it carries a marker, assigned in
		// the order the listing shows. A directory is not a document and carries none.
		out := make([]string, 0, len(names))
		for _, n := range names {
			k := kept[n]
			if k.isDir {
				out = append(out, EscapeMarkers(k.name))
				continue
			}
			out = append(out, named(k.name, mem.mark(k.rel)))
		}
		if len(out) == 0 {
			res.content = "(empty)"
		} else {
			res.content = strings.Join(out, "\n")
		}
		return res
	}
}

// docDateLabel returns a hit's YYYY-MM-DD recency label. It delegates to DateLabel
// (filename-prefix primary, commit-time fallback) so the annotation and the
// recency-slot selection share one date source.
func docDateLabel(h Hit) string { return DateLabel(h) }

// readingPlaces is which rows this dispatch reads, as positions in `approved`.
//
// # It decides nothing
//
// `said` is what the ANSWER said to read, in the order to read it — the outcome of
// pkg/search.C.reading, which is where the rule lives now. This translates
// it: each path is looked up in the set the guard left standing, and one that is not
// there (dropped as out-of-root, ignored or a symlink) is passed over rather than
// substituted for. A duplicate is passed over too, because a place spent twice on one
// document is a place spent on nothing.
//
// What is left over — an answer that said nothing, or said fewer places than there are —
// is filled from the top of the ranking in order, skipping what is already being read.
// That is also the whole behaviour for a corpus with no ranking to speak from
// (librarian.ReadingCorpus, which fsCorpus does not implement): its top `readN` rows.
//
// # What went, and where it went
//
// recencySlotReads, and the four rules under it (SlotSimilarityTop, SlotEligible,
// SlotEvictee, the relevance band). They are pkg/search.C.reading now,
// unchanged in substance and with two things they did not have here: the set of rows the
// JUDGE promoted — which a Hit does not carry and must not — and the meaning retrieval's
// measurements across the whole answer. The first is why they moved: `protected` was lost
// when the judge became a stage of the ranking, and a rule that cannot see the judge's
// promotions will eventually spend one.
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

// frontmatterStatus returns the value of a `status:` key inside a leading
// ---…--- YAML frontmatter block, or "" if absent. Advisory context only — it is
// surfaced as a label, never used to filter or rank (design §3/§4).
func frontmatterStatus(content string) string {
	s := strings.TrimLeft(content, " \t\r\n")
	if !strings.HasPrefix(s, "---") {
		return ""
	}
	rest := s[3:]
	end := strings.Index(rest, "\n---")
	if end < 0 {
		return ""
	}
	for _, line := range strings.Split(rest[:end], "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "status:"); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// frontmatterHeadLines is how much of a document is re-read to recover its
// frontmatter status when the auto-read started past it. Frontmatter lives at the
// very top; this is generous.
const frontmatterHeadLines = 30

// autoReadStatus returns the document's frontmatter status for the annotation.
// When the auto-read began at character zero the content already holds it; when it
// began at a match further down, the head is read separately.
func autoReadStatus(ctx context.Context, c Corpus, h Hit, content string, seeked bool) string {
	if !seeked {
		return frontmatterStatus(content)
	}
	head, err := c.Read(ctx, h.Path, 0, frontmatterHeadLines)
	if err != nil {
		return ""
	}
	return frontmatterStatus(string(head))
}

// dateStatusMeta formats the bracketed header annotation, e.g.
// " [dated 2026-07-20, 3rd newest of 10, status: active]". Empty parts are omitted;
// all-empty => "".
//
// order is the hit's temporal position within THIS result set (temporalorder.go). It is
// carried beside the date rather than folded into it because the two answer different
// questions: the date says when the document is from, the position says where it stands
// relative to the others in the same answer — and on the measured failure every document
// carried the same date, so only the second could tell them apart.
func dateStatusMeta(date, order, status string) string {
	parts := make([]string, 0, 3)
	if date != "" {
		parts = append(parts, "dated "+date)
		// A position with no date is not rendered: DateLabel is what produces a rank,
		// so the two are set together, and a bare "3rd newest" beside no date would be
		// unreadable.
		if order != "" {
			parts = append(parts, order)
		}
	}
	if status != "" {
		parts = append(parts, "status: "+status)
	}
	if len(parts) == 0 {
		return ""
	}
	return " [" + strings.Join(parts, ", ") + "]"
}

func searchDispatch(g *Guard, c Corpus, mem *servedMemo) toolFunc {
	return func(ctx context.Context, input json.RawMessage) toolResult {
		var args searchArgs
		if err := json.Unmarshal(input, &args); err != nil {
			return toolResult{content: fmt.Sprintf("invalid arguments: %v", err), isError: true}
		}
		res := toolResult{path: args.Query}
		if strings.TrimSpace(args.Query) == "" {
			res.content, res.isError = "query is required", true
			return res
		}

		// The caller's limit, as asked. There is no widened fetch here any more: the
		// stage that needed a wider set to promote from is inside the ranking now
		// (pkg/search.C.rerank), where it sees each half's full seats
		// whatever number this asks for, so widening here would only fetch rows that
		// would then have to be trimmed back out.
		//
		// The not-found detector's window is unaffected and always was the caller's
		// limit, which is now the only number in this function.
		//
		// A corpus that HAS a ranking is asked for the read places with the answer
		// (ReadingCorpus): which rows are read is decided from what the judge promoted
		// and what the meaning retrieval measured, and neither of those is in a Hit.
		// One that has not answers the plain Search and its top places are read.
		var (
			hits     []Hit
			readSaid []string
			err      error
		)
		if rc, ok := c.(ReadingCorpus); ok {
			hits, readSaid, err = rc.SearchReading(ctx, args.Query, args.Limit, autoReadCount, mem.heldPaths())
		} else {
			hits, err = c.Search(ctx, args.Query, args.Limit)
		}
		// Read coverage IMMEDIATELY after the search, before anything else can call
		// Search again — the corpus holds it for its most recent call only.
		//
		// A corpus without the capability yields the ZERO SearchCoverage, i.e. Known
		// false, which is recorded as "no measurement was possible". Nothing decides on
		// it since 2026-09-09 (coverage.go); it is carried to the trace and the log line
		// so the distribution stays readable off a real deployment.
		// The window is the CALLER'S limit, and now so is the search's.
		cov := coverageOfLastSearch(c, args.Limit)
		// And what that same search's meaning half did not hold, read at the same moment
		// and for the same reason: the corpus holds it for its most recent call only.
		// Carried out on the result; nothing here reads it (IndexShortfall says why the
		// loop is where it is read, and what it is not allowed to weigh).
		res.unindexed = unindexedOfLastSearch(c)
		if err != nil {
			res.content, res.isError = fmt.Sprintf("search failed: %v", err), true
			return res
		}

		// Guard-filter: drop any hit whose path is out-of-root, ignored, or a
		// symlink BEFORE it (or its snippet) ever reaches the model.
		var approved []Hit
		for _, h := range hits {
			if _, _, gerr := g.Resolve(h.Path, false); gerr != nil {
				continue
			}
			approved = append(approved, h)
		}

		// Record the RANKED set — not the auto-read subset — against everything
		// retrieval has surfaced in this attempt, with the coverage read above. A search
		// that returns ten documents all of which were already surfaced has told the loop
		// nothing new, whatever words produced it.
		//
		// The coverage describes what RETRIEVAL found, which is why it is taken at the
		// corpus call rather than here — the guard drops paths for access reasons that
		// have nothing to do with whether the query's terms appear in the corpus. The
		// PATHS are the guard-approved ones, because they are what the model was given.
		var approvedPaths []string
		for _, h := range approved {
			approvedPaths = append(approvedPaths, h.Path)
		}
		mem.noteSearch(approvedPaths, cov)

		if len(approved) == 0 {
			res.content = "(no matches)"
			return res
		}

		// Auto-read top N files so the LLM receives content directly and
		// can synthesize an answer without a separate read call.
		readN := autoReadCount
		if readN > len(approved) {
			readN = len(approved)
		}

		// Which rows are read. The ANSWER said so (search.C.reading, reached through
		// ReadingCorpus above) and this translates what it said into positions in the
		// set the guard left standing — by PATH, because the guard may have dropped a
		// row and every index after it would then name a different document.
		//
		// It selects; it does not reorder. `approved` is what the ranking handed over
		// and this function is a consumer, so the one thing it may not do is permute it:
		// a document promoted into a read place is still listed where the ranking put
		// it, and so is the one whose place it took.
		reading := readingPlaces(approved, readN, readSaid)

		// Temporal position within THIS result set, computed once over the final set,
		// so the ranks describe exactly the documents the model is about to be shown
		// and no others. A position quoted against a set the reader cannot see would be
		// unverifiable by them.
		ranks, datedCount := TemporalRanks(approved)
		orderOf := func(i int) string { return temporalOrderLabel(ranks[i], datedCount) }

		var sections []string
		// The structured rows, by place in the ranking (filled below, never sorted).
		byRank := make([]*Passage, len(approved))
		for _, i := range reading {
			h := approved[i]
			// Read AT THE MATCH, not from the top.
			//
			// A hit whose offset is known points at the passage that made it a hit,
			// and the "Other results" line beside it already advertises that offset
			// and quotes from there. Reading the document from character zero and
			// cutting at autoReadMaxChars threw that away and handed the model a
			// title page: on the measured corpus the answering passage of
			// reports/2026-07-17-initial-vertical-slice-complete.md sits at line 79,
			// about 5,500 characters in, so every auto-read of it delivered the
			// frontmatter and a summary while the sentence containing the answer —
			// a fixed `--model haiku` in the launch command — was never in the
			// context at all. Retrieval had ranked the document correctly, R1 had
			// computed the right line, the snippet showed the right section, and
			// this read discarded all three (2026-08-04 determinism capture, msg[15]).
			//
			// The whole document is read FIRST, and the offset is used only when that
			// does not fit. This ordering matters both ways round: seeking is what
			// rescues a large document, and NOT seeking is what keeps a small one
			// whole. A document that already fits loses nothing to truncation, so
			// starting partway into it would only discard its opening — which for a
			// short corrective note can be the very sentence that states the current
			// state, and is what broke the temporal-same-day gate when this first
			// read unconditionally at the offset.
			// A document this attempt has already put in front of the model in full is
			// not read again. This is the single largest source of the wasted budget
			// that produced the Layer-3 refusal: four near-paraphrase searches
			// auto-reading the same top three documents turned eight distinct
			// documents into twenty-one bodies. See served.go.
			//
			// Checked BEFORE the read, unlike readDispatch's check: there the model
			// named the path and a silent skip would hide a document that had since
			// become unreadable, whereas here the path came from a search this same
			// dispatch just ran, so its existence is not in question and the read would
			// be pure cost.
			if mem.held(h.Path) {
				mem.suppress()
				sections = append(sections,
					alreadyServedMarker(h.Path, mem.mark(h.Path), dateStatusMeta(docDateLabel(h), orderOf(i), "")))
				continue
			}
			data, rerr := c.Read(ctx, h.Path, 0, 0)
			if rerr != nil {
				// Its name was handed out and its text was not: it is listed.
				sections = append(sections, fmt.Sprintf("=== %s%s ===\n(read error: %v)", named(h.Path, mem.mark(h.Path)), dateStatusMeta(docDateLabel(h), orderOf(i), ""), rerr))
				continue
			}
			content := string(data)
			seeked := false
			if len(content) > autoReadMaxChars && h.Offset > 0 {
				// Too big to show whole, and we know where the match is. Show THERE.
				if span, serr := c.Read(ctx, h.Path, h.Offset, 0); serr == nil && len(span) > 0 {
					content, seeked = string(span), true
					// A match near the end leaves most of the allowance unspent: the
					// window runs from the match to EOF, so on the measured corrective
					// 1,500 characters bought 504 — its commit trailer — while the
					// documents it corrects arrived whole with the source line quoted.
					// Spend the remainder on the opening, where a report states its
					// outcome, and say what was skipped. See autoreadwindow.go.
					//
					// The lead is a RANGED read, so it is never chunk-filtered and its
					// line numbering is the file's own — the count in the marker has to
					// be true.
					if autoReadMaxChars-len(content) > autoReadMinLead {
						if lead, lerr := c.Read(ctx, h.Path, 0, h.Offset); lerr == nil {
							merged, fromHead := composeAutoRead(
								string(lead), content, h.Offset, autoReadMaxChars)
							// fromHead means the frontmatter is in the text already, so
							// the separate status re-read below is not needed.
							content, seeked = merged, !fromHead
						}
					}
				}
			}
			if len(content) > autoReadMaxChars {
				content = content[:autoReadMaxChars] + "\n[truncated]"
			}
			res.autoReadPaths = append(res.autoReadPaths, h.Path)
			// Record what was served, keyed by the bytes: a later read of a DIFFERENT
			// part of the same document is new material and is still admitted, and a
			// later read that happens to return the same text is not, whatever
			// arguments asked for it.
			mem.admit(h.Path, []byte(content))
			// Annotate with the document's date (and any frontmatter status) so the
			// model can reason about recency/supersession — later docs may correct
			// earlier ones (temporal-awareness fix).
			//
			// A ranged read starts past the frontmatter, so the status has to be
			// fetched from the head separately. Losing it would be a real loss: a
			// document marked superseded must still say so when the passage quoted
			// from it is halfway down.
			meta := dateStatusMeta(docDateLabel(h), orderOf(i), autoReadStatus(ctx, c, h, content, seeked))
			sections = append(sections, fmt.Sprintf("=== %s%s ===\n%s", named(h.Path, mem.mark(h.Path)), meta, EscapeMarkers(content)))
			byRank[i] = &Passage{
				Reference: Reference{Marker: mem.mark(h.Path), Path: h.Path, Status: ReferenceRead},
				Text:      EscapeMarkers(content)}
		}

		// Remaining hits as path-only references — annotated with the date so a
		// more-recent doc that was NOT auto-read is legible as more recent (the
		// prompt tells the model to read such a result before answering).
		if len(approved) > len(reading) {
			read := make(map[int]bool, len(reading))
			for _, i := range reading {
				read[i] = true
			}
			var remaining []string
			for i := range approved {
				if read[i] {
					continue
				}
				h := approved[i]
				byRank[i] = &Passage{
					Reference: Reference{Marker: mem.mark(h.Path), Path: h.Path, Status: ReferenceListed},
					Text:      EscapeMarkers(h.Snippet)}
				if lbl := docDateLabel(h); lbl != "" {
					dated := "dated " + lbl
					if ord := orderOf(i); ord != "" {
						dated += ", " + ord
					}
					remaining = append(remaining, fmt.Sprintf("%s (%s, offset %d): %s", named(h.Path, mem.mark(h.Path)), dated, h.Offset, EscapeMarkers(h.Snippet)))
				} else {
					remaining = append(remaining, fmt.Sprintf("%s (offset %d): %s", named(h.Path, mem.mark(h.Path)), h.Offset, EscapeMarkers(h.Snippet)))
				}
			}
			sections = append(sections, "Other results:\n"+strings.Join(remaining, "\n"))
		}

		res.content = strings.Join(sections, "\n\n")
		for _, p := range byRank {
			if p != nil {
				res.passages = append(res.passages, *p)
			}
		}
		return res
	}
}

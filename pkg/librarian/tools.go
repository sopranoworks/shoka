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

// toolResult is the outcome of one tool dispatch. Errors are encoded as
// isError + content (which becomes a tool_result error fed back to the model),
// never as a Go error that would abort the loop — a refused access is data, not
// a crash. path records the path/dir/query the call targeted, for the trace.
type toolResult struct {
	content       string
	isError       bool
	path          string
	autoReadPaths []string // paths auto-read by the search tool (for source tracking)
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
func buildTools(g *Guard, c Corpus, rr *reranker, sx *searchExhaustion, mem *servedMemo) []tool {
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
			dispatch: listDispatch(g, c),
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
			dispatch: searchDispatch(g, c, rr, sx, mem),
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
		// the document is held.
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
		mem.admit(args.Path, data)
		res.content = string(data)
		return res
	}
}

func listDispatch(g *Guard, c Corpus) toolFunc {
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

		var out []string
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
			out = append(out, name)
		}
		sort.Strings(out)
		if len(out) == 0 {
			res.content = "(empty)"
		} else {
			res.content = strings.Join(out, "\n")
		}
		return res
	}
}

// recencySlotCount is the bounded number of auto-read slots reserved for the
// most-recently-dated match. Exactly one, ever (redesign §2.3): the recency slot may
// displace at most a single relevance slot, and only when strictly newer — which is
// what prevents the bury-foundational-docs regression.
const recencySlotCount = 1

// docDateLabel returns a hit's YYYY-MM-DD recency label. It delegates to DateLabel
// (filename-prefix primary, commit-time fallback) so the annotation and the
// recency-slot selection share one date source.
func docDateLabel(h Hit) string { return DateLabel(h) }

// slotRelevanceBand is how far below the best cosine in a result set a document may
// sit and still be allowed to win the recency slot.
//
// It is the midpoint of a measured separation, not a tuned constant. On the 2026-08-06
// reproduction pair the document that SHOULD win the slot sat 0.008 and 0.035 below
// the best hit on the two queries; the unrelated newer document that actually took it
// sat 0.156 and 0.219 below. 0.10 is as near the middle of 0.035…0.156 as a round
// number gets, so it carries roughly equal margin against admitting the wrong document
// and against excluding the right one. A band sweep at 0.02/0.05/0.08/0.10/0.15/0.20
// is in TestSlotConstraintDiag; 0.02 silences the slot entirely and 0.20 restores most
// of the defect.
//
// A RELATIVE band, not an absolute floor: cosines are not comparable across queries —
// f68a162 measured a working query's spread at 0.0966 against a failing one's 0.0246 —
// so "within this far of the best answer we found" is a question the numbers can
// answer, and "above 0.6" is not.
const slotRelevanceBand = 0.10

// slotBandEpsilon absorbs binary floating-point representation error at the band's edge.
// Neither 0.1 nor 0.7 nor 0.8 is exactly representable, and 0.8 - 0.7 evaluates to
// 0.10000000000000009 — strictly greater than 0.1 — so a document sitting exactly one
// band below the best would be rejected by an exact comparison, for reasons that have
// nothing to do with relevance. The tolerance is far smaller than any cosine difference
// that could matter and makes the constant mean what it says.
const slotBandEpsilon = 1e-9

// SlotSimilarityTop returns the best cosine in a result set, and whether any similarity
// was measured in it at all.
//
// It returns the TOP rather than a precomputed floor so eligibility can be decided on
// the GAP (top - candidate <= band), which is what the rule actually says. Subtracting
// first and comparing against the difference is not the same thing in binary floating
// point: 0.80 - 0.10 is 0.7000000000000001, so a candidate at exactly 0.70 — a document
// precisely one band below the best — would be rejected by a floor comparison and
// admitted by a gap comparison. The gap is the honest reading of "within 0.10 of the
// best", and the boundary test pins it.
//
// Exported alongside SlotEligible so the retrieval diagnostic that chose the band can
// evaluate the SHIPPING rule rather than a copy of it — a replica of a selection rule
// is exactly what drifts, and this pair is small enough that exporting it is cheaper
// than maintaining the copy.
func SlotSimilarityTop(hits []Hit) (top float64, measured bool) {
	for _, h := range hits {
		if h.Similarity != nil && (!measured || *h.Similarity > top) {
			top, measured = *h.Similarity, true
		}
	}
	return top, measured
}

// SlotEligible reports whether a hit may WIN the recency slot: it must carry a date,
// and — when the result set has semantic scores at all — it must be within
// slotRelevanceBand of the best one. top and measured come from SlotSimilarityTop.
//
// # Why relevance-constrained recency
//
// The slot used to range over every dated hit and take the newest, with no reference
// to whether that document was about the question. That made every improvement to
// retrieval a regression: each widening of the candidate pool is another chance that
// something newer but unrelated takes the one slot reserved for a document that
// corrects an earlier one. Measured over 12 real queries as the pool widened, the slot
// promoted an off-query document 4, then 8, then 8, then 8 times (2026-08-06 bisection
// §2.5); on the reproduction pair it went to a report about adopting an event struct
// while the corrective fell out of the auto-read set (§2.1). Narrowing retrieval to fix
// that would throw away the recall those commits bought — the award was wrong, not the
// search.
//
// # Why not lexical presence, which was tried first
//
// Hit.Lexical is non-nil exactly when a document is in the query's BM25 result set, and
// that looked like the cheapest honest answer to "is this about what was asked". It was
// MEASURED AND REJECTED: on the real corpus BM25 returns a score for very nearly
// everything a multi-word query retrieves — the document that stole the slot scored
// 6.81 while the corrective scored 8.58 — so the rule was byte-identical to the old one
// on all 12 queries and on both reproduction queries. Cosine distance separates the two
// where term presence does not.
//
// # The case that must NOT be read as "irrelevant"
//
// UNMEASURED (measured false): a corpus with no semantic half — fsCorpus, any
// embedder-less deployment. Every hit has a nil Similarity, which is byte-identical to
// "nothing was close enough", and treating it that way would silently switch the slot
// off for those deployments. An absent measurement must not disable a working feature,
// so every dated hit stays eligible and the behaviour is exactly what it was before
// this existed. The constraint is therefore INERT without a vector index — a stated
// limit, not an oversight.
//
// A hit with no Similarity inside a set that HAS them is a document with no stored
// vector yet — freshly written, not embedded. It is ineligible, and that is a real cost
// worth naming: a just-written corrective cannot win the slot until the embedder
// catches up. The window is one vector-worker pass, and the document is still returned
// and still visible as a dated "Other result" that the prompt tells the model to read;
// only the automatic promotion waits. Admitting it instead would reopen the hole for
// precisely the newest, least-vetted documents.
//
// The bar the candidate must clear — the newest hit already inside the top readN — is
// deliberately NOT constrained. It is not a candidate; it is the statement "everything
// being read already is at least this recent", which is true whether or not those
// documents are relevance-competitive.
func SlotEligible(h Hit, top float64, measured bool) bool {
	if DateLabel(h) == "" {
		return false // no date signal — can never win the slot
	}
	if !measured {
		return true // unmeasured: behave exactly as before the constraint existed
	}
	if h.Similarity == nil {
		return false // in a scored set, an unscored document cannot be shown competitive
	}
	return top-*h.Similarity <= slotRelevanceBand+slotBandEpsilon
}

// SlotEvictee picks WHICH auto-read slot a promotion spends: the temporally OLDEST hit
// among the top readN, never the single best relevance hit.
//
// # The measured failure
//
// The slot used to spend index readN-1 — the lowest-ranked auto-read slot, whoever
// happened to be standing there. Relevance rank says nothing about recency, and on the
// query the Order-ID question actually issues, `rohrpost Order ID`, the document standing
// there was the answer:
//
//	1  2026-07-20  sim=0.646  directives/…-verify-create-order-parent-authorization.md
//	2  2026-07-20  sim=0.640  directives/…-fix-create-order-parent-scope.md
//	3  2026-07-22  sim=0.644  reports/2026-07-22-unify-order-id-minting-complete.md   <- EVICTED
//	4  2026-07-24  sim=0.638  reports/2026-07-24-adopt-rohrpostlink-event-struct-complete.md  <- promoted
//
// A report about event plumbing that mentions minting once displaced the document that
// settles the question, and ten of ten cold runs then answered from the superseded
// investigation (2026-08-07 §3.2). The document thrown out was the NEWEST hit inside the
// top N — the very hit the promotion's own comparison had just used as its bar. The slot
// asked "is anything outside newer than the newest inside?", was told yes, and paid for
// the answer by deleting the newest inside.
//
// # The rule, and why this one
//
// The slot spends one auto-read place on recency. The place it should give up is the one
// carrying the LEAST recency — not the one carrying the least relevance, and above all not
// the one carrying the most recency. Evicting the oldest makes "never evict the newest
// inside the top N" a theorem rather than a special case: the oldest and the newest are the
// same hit only when the top N is temporally uniform, and then no ordering information is
// being destroyed because there is none.
//
// Index 0 is excluded. Something has to be inviolable or a recency award could delete the
// single best relevance hit, and the best hit is the one the whole ranking exists to find.
// With readN = 3 that leaves two candidates, which is enough for the rule to have an effect
// while keeping the "at most one displacement" bound intact.
//
// # Two rules NOT adopted, both rejected on evidence
//
//   - "Never promote something less relevant than what it evicts." It breaks the acceptance
//     case this slot exists for: a corrective is normally slightly LESS relevant than the
//     hits it corrects, which is precisely why it sits outside the top N and needs a slot.
//     Measured in 2026-08-06 §1.1 and re-confirmed here.
//   - "Decline whenever the evictee would be the newest inside the top N", the narrower
//     rule named in 2026-08-07 §9. It fixes `rohrpost Order ID` and BREAKS the same
//     acceptance case: there the newest hit inside the top N sits at index readN-1 too, so
//     declining leaves the corrective unread. Evicting the oldest reaches the same outcome
//     on the failing query without giving up the case the slot is for — and on the
//     acceptance corpus it additionally keeps the stale document the corrective corrects,
//     which is the separate 2026-08-06 §5.3 item 2 defect.
//
// Nothing about the PROMOTION changes: same relevance band, same strictly-newer bar, same
// single displacement. Only the seat it takes.
// Exported for the same reason SlotEligible and SlotSimilarityTop are: the retrieval
// diagnostics and the acceptance case must evaluate the SHIPPING rule, not a copy of it
// that can drift away from it silently.
func SlotEvictee(approved []Hit, readN int) int {
	oldest := -1
	for i := 1; i < readN; i++ {
		// "Not strictly later than the incumbent" — so a temporal TIE advances the
		// choice and the LOWEST-RANKED of the tied hits wins. On a set carrying no
		// ordering information at all (equal days, equal or absent commit times) that
		// is index readN-1, which is exactly what this function used to be: with no
		// recency to compare, the rule degrades to the old behaviour rather than to an
		// arbitrary one.
		if oldest < 0 || !HitLater(approved[i], approved[oldest]) {
			oldest = i
		}
	}
	if oldest < 0 {
		return readN - 1
	}
	return oldest
}

// recencySlotSwap applies the bounded recency slot (redesign §2.3) to the
// guard-approved hits, given the auto-read count readN. If an ELIGIBLE hit
// (SlotEligible) OUTSIDE the top readN is strictly newer (by DateLabel) than EVERY hit
// within the top readN, it is swapped into the auto-read slot SlotEvictee chooses — the
// temporally oldest, never index 0 — so its content is auto-read; exactly one slot moves
// (recencySlotCount = 1). It fires ONLY when a genuinely newer, relevance-competitive doc
// exists outside the top slots; it does nothing when the newest is already in the top
// slots, when the best outside date is not strictly greater (equal), or when dates are
// unknown. This bound is what prevents burying foundational docs: a stable-topic query
// whose top relevance hits are already the newest spends no slot.
// It mutates approved in place and returns the promoted index, or -1.
// The two 2026-08-10 refinements, stated where they act:
//
//   - protected: paths the cross-encoder PICKED for this query. The slot exists to
//     correct a fused ranking's blindness to recency — a ranking assembled without
//     reading anything. A cross-encoder's picks were made READING the query and the
//     passages together, and the slot overriding that judgement by date alone is how
//     the measured q005 lost its seat: the judge seated the answering document at 3 and
//     the swap evicted exactly that seat for a newer near-miss. A seat won by the judge
//     is not the slot's to spend. With no reranker the set is empty and nothing changes,
//     which is what keeps every rerank-off acceptance case (8a241c7's planted case,
//     temporal-scale, temporal-same-day) byte-identical.
//
//   - served: paths whose content this attempt has already put in front of the model.
//     The slot's purpose is that a newer document is actually READ; promoting an
//     already-served document renders as an already-served marker, so the swap would
//     spend a seat to display a marker — strictly worse than either document's content
//     whichever arm is running.
func recencySlotSwap(approved []Hit, readN int, protected, served func(string) bool) int {
	if recencySlotCount == 0 || readN <= 0 || readN >= len(approved) {
		return -1
	}
	if protected == nil {
		protected = func(string) bool { return false }
	}
	if served == nil {
		served = func(string) bool { return false }
	}
	// Newest of the top readN relevance hits, by the temporal comparator (filename
	// day, then commit time for same-day ties).
	topBest := 0
	for i := 1; i < readN; i++ {
		if HitLater(approved[i], approved[topBest]) {
			topBest = i
		}
	}
	// The best cosine is taken over the WHOLE set, so the bar is the same number
	// whichever hit is being judged.
	top, measured := SlotSimilarityTop(approved)
	// Newest ELIGIBLE hit strictly outside the top readN. An already-served outsider
	// is not eligible: its promotion would render as a marker, not content.
	best := -1
	for i := readN; i < len(approved); i++ {
		if !SlotEligible(approved[i], top, measured) || served(approved[i].Path) {
			continue
		}
		if best < 0 || HitLater(approved[i], approved[best]) {
			best = i
		}
	}
	// Fire only when the best outsider is STRICTLY later than the newest top slot;
	// a true tie (equal day AND equal/zero commit time) is not later ⇒ declines.
	if best < 0 || !HitLater(approved[best], approved[topBest]) {
		return -1
	}
	evict := SlotEvictee(approved, readN)
	// The seat the judge seated is not the slot's to spend: decline rather than pick a
	// different victim, because SlotEvictee's choice IS the principled one (the oldest
	// non-first seat) and evicting anyone else would reintroduce the failure 1c4c56b
	// fixed under a new name.
	if protected(approved[evict].Path) {
		return -1
	}
	approved[evict], approved[best] = approved[best], approved[evict]
	return evict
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

func searchDispatch(g *Guard, c Corpus, rr *reranker, sx *searchExhaustion, mem *servedMemo) toolFunc {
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

		// Retrieve WIDELY when reranking, then trim after. Recall@30 on the measured
		// corpus was 13 of 13 phrasings against 8 at 10: reranking a ten-result list
		// can only reorder what retrieval already surfaced, and the whole point is to
		// promote a document ranking did not put near the top. Without reranking the
		// caller's limit is used directly, exactly as before.
		fetch := args.Limit
		if rr != nil && fetch < rerankCandidates {
			fetch = rerankCandidates
		}
		hits, err := c.Search(ctx, args.Query, fetch)
		// Read coverage IMMEDIATELY after the search, before anything else can call
		// Search again — the corpus holds it for its most recent call only.
		//
		// A corpus without the capability yields the ZERO SearchCoverage, i.e. Known
		// false, which never extends a run. That is the whole safety property now that
		// a refusal is wired: an absent measurement must not be readable as "found
		// nothing".
		// The window is the CALLER'S limit, never the widened fetch. Reranking asks
		// retrieval for a wider set purely so the reranker has candidates to promote;
		// counting coverage over that wider set would make the not-found detector's
		// verdict depend on whether a reranker happens to be configured, which is a
		// property of the deployment and not of the corpus.
		cov := coverageOfLastSearch(c, args.Limit)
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

		// Rerank AFTER the guard, so a passage the model must never see is never
		// put in a rerank prompt either. A nil reranker, or any failure inside it,
		// leaves the ranked order exactly as it was.
		approved = rr.order(ctx, args.Query, approved, c.Read)

		// Trim back to what the caller asked for. The wide fetch above exists for the
		// reranker's benefit, not the model's: the result the model sees is still the
		// requested size, now drawn from a set the reranker has had a say in.
		//
		// The cut has to keep the recency guarantee. Cutting by position alone
		// discards the reserved slot the corpus set aside for the newest matching
		// document, and the symptom is a stale answer given confidently — which is
		// what the temporal-same-day gate caught when this trim was first written.
		approved = TruncatePreservingRecency(approved, args.Limit)

		// Record the search: the query, what the model was given, and the coverage read
		// above. The coverage describes what RETRIEVAL found, which is why it is taken
		// at the corpus call rather than here — the guard drops paths for access reasons
		// that have nothing to do with whether the query's terms appear in the corpus.
		sx.observe(args.Query, approved, cov)

		// Record the RANKED set — not the auto-read subset — against everything
		// retrieval has surfaced in this attempt. A search that returns ten documents
		// all of which were already surfaced has told the loop nothing new, whatever
		// words produced it.
		var approvedPaths []string
		for _, h := range approved {
			approvedPaths = append(approvedPaths, h.Path)
		}
		mem.noteSearch(approvedPaths)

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

		// Bounded recency slot (redesign §2.3): if the single newest-dated match is
		// beyond the auto-read cut AND strictly newer than the top slots, swap it in so
		// a later document that reverses an earlier one is actually read (paired with
		// the corpus's guarantee that the newest match survives search truncation).
		// The judge's picks are protected and served outsiders are ineligible — see
		// recencySlotSwap.
		recencySlotSwap(approved, readN, rr.pickedFor(args.Query), mem.held)

		// Temporal position within THIS result set, computed once over the final set —
		// after the trim and after the slot swap, so the ranks describe exactly the
		// documents the model is about to be shown and no others. A position quoted
		// against a set the reader cannot see would be unverifiable by them.
		ranks, datedCount := TemporalRanks(approved)
		orderOf := func(i int) string { return temporalOrderLabel(ranks[i], datedCount) }

		var sections []string
		for i := 0; i < readN; i++ {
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
					alreadyServedMarker(h.Path, dateStatusMeta(docDateLabel(h), orderOf(i), "")))
				continue
			}
			data, rerr := c.Read(ctx, h.Path, 0, 0)
			if rerr != nil {
				sections = append(sections, fmt.Sprintf("=== %s%s ===\n(read error: %v)", h.Path, dateStatusMeta(docDateLabel(h), orderOf(i), ""), rerr))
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
			sections = append(sections, fmt.Sprintf("=== %s%s ===\n%s", h.Path, meta, content))
		}

		// Remaining hits as path-only references — annotated with the date so a
		// more-recent doc that was NOT auto-read is legible as more recent (the
		// prompt tells the model to read such a result before answering).
		if len(approved) > readN {
			var remaining []string
			for i := readN; i < len(approved); i++ {
				h := approved[i]
				if lbl := docDateLabel(h); lbl != "" {
					dated := "dated " + lbl
					if ord := orderOf(i); ord != "" {
						dated += ", " + ord
					}
					remaining = append(remaining, fmt.Sprintf("%s (%s, offset %d): %s", h.Path, dated, h.Offset, h.Snippet))
				} else {
					remaining = append(remaining, fmt.Sprintf("%s (offset %d): %s", h.Path, h.Offset, h.Snippet))
				}
			}
			sections = append(sections, "Other results:\n"+strings.Join(remaining, "\n"))
		}

		res.content = strings.Join(sections, "\n\n")
		return res
	}
}

// TruncatePreservingRecency keeps the first (limit-1) hits in their given order
// PLUS the single newest-dated hit across the WHOLE set — a bounded guarantee that
// a later document which reverses an earlier one survives truncation and reaches
// the model. It reorders nothing else and drops at most one hit. limit <= 0, or a
// set already within limit, is returned unchanged.
//
// It lives here, exported, because the guarantee has to hold at EVERY point a
// result set is cut, and those points are in two modules: the corpus adapter cuts
// after ranking, and the search tool cuts again after reranking. Two copies of a
// rule like this drift, and when this one drifts the symptom is a stale answer
// delivered confidently — the temporal-same-day gate exists for exactly that.
//
// # This is NOT relevance-constrained, and that asymmetry is deliberate
//
// SlotEligible constrains the recency SLOT to documents carrying a query term. The
// same constraint is deliberately not applied here, because the two guarantees fail
// in opposite directions:
//
//   - The slot SUBSTITUTES. Promoting the wrong document evicts a relevance hit from
//     one of only three auto-read slots, and the evicted document is the cost. Being
//     strict is right: a wrong promotion is a real loss.
//   - This TRUNCATES. Reserving the last of `limit` (10-20) places for the newest
//     document costs one low-ranked slot, and the document it keeps stays visible as
//     a dated "Other result" the model is told to read. Being strict here would
//     instead DELETE a document from the result set — and the document most at risk
//     is a corrective one that the semantic half retrieved but that shares no term
//     with a colloquially-phrased question (2026-08-05 §2). Dropping it is
//     unrecoverable; keeping an off-query hit at the last position is not.
//
// Be permissive where the failure mode is deletion, strict where it is substitution.
func TruncatePreservingRecency(all []Hit, limit int) []Hit {
	if limit <= 0 || len(all) <= limit {
		return all
	}
	// Newest DATED hit by the temporal comparator (filename day, then commit time
	// for same-day ties) — the same ordering the recency slot uses, so a same-day
	// tie preserves the corrective (later-committed) hit rather than the first.
	newest := -1
	for i := range all {
		if DateLabel(all[i]) == "" {
			continue
		}
		if newest < 0 || HitLater(all[i], all[newest]) {
			newest = i
		}
	}
	kept := make([]Hit, 0, limit)
	kept = append(kept, all[:limit-1]...)
	if newest >= limit-1 {
		kept = append(kept, all[newest])
	} else {
		kept = append(kept, all[limit-1])
	}
	return kept
}

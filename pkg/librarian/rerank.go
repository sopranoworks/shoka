package librarian

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
)

// Reranking: one extra model round-trip per distinct search, asking the model
// which of the retrieved passages is most likely to CONTAIN the answer.
//
// It exists because ranking alone does not reach the auto-read set. Over the
// 2026-08-04 measurement corpus, fusing term-level and semantic scores put the
// answering document into the ten results the model sees on 8 of 13 phrasings
// (against 2 before), but into the top THREE — the ones the search tool reads
// automatically — on only 3. Reranking moves that to 6 of 13, and in particular it
// is what makes the two searches the measured trajectory actually issued
// ("Handler agent", "handler_agent") deliver the answering passage.
//
// It is not free and it is not uniformly good, and both are measured:
//   - Cost: one call per distinct query. 17.4s mean with a local gpt-oss:20b,
//     8.7s with gpt-oss:120b over the cloud endpoint. A run issues ~9 searches
//     (6 distinct), so this is the dominant cost of a librarian question.
//   - It demotes. On both models, two queries whose answer the fused ranking had
//     already placed in the top three came back outside it. The net is +4 of 13,
//     not +6.
//
// Two shapes were measured and this is the better one. Asking for a SET ("pick the
// best five of these thirty") beats scoring passages one at a time: pointwise
// scoring saturates — most candidates come back a 10 — so the ordering degenerates,
// and it costs 30 calls instead of 1 (72-93s per search on both models) while
// producing a WORSE ordering than no reranking at all.
//
// What it does not do: it fails on exactly the phrasings the ranking fails on. For
// the measured question, every phrasing containing the word "selectable" fails
// under both models, because the reranker makes the same mistake the embedder
// makes — it scores the Switch-Agent documents as answering "is the Handler
// selectable per Order". That is a property of the question, not of the model.

const (
	// rerankCandidates is how many retrieved passages are offered for reranking.
	// Recall@30 was 13/13 on the measurement corpus: the answering document is in
	// a 30-candidate set for every phrasing, so the reranker always has it to find.
	rerankCandidates = 30
	// rerankPicks is how many the model is asked to choose. Five is what was
	// measured; it comfortably covers the three auto-read slots.
	rerankPicks = 5
	// rerankPassageChars bounds each candidate's excerpt in the prompt.
	rerankPassageChars = 700
	// rerankPassageLines is how much of a document is read at the hit's offset to
	// build that excerpt. R1 made the offset point at the matching passage, so this
	// reads the matching passage rather than the title page.
	rerankPassageLines = 30
)

// reranker holds the per-request state: the client to call and a cache, because a
// loop re-issues the same query several times in one run (the measured trajectory
// issued 9 searches with only 6 distinct queries) and a repeat must not be paid
// for twice.
type reranker struct {
	client   llm.Client
	question string
	log      *slog.Logger

	// ce, when non-nil, replaces the batch-prompt judgement with a cross-encoder call.
	// It is a different KIND of judge, not a faster one — see crossencoder.go.
	ce CrossEncoder

	mu       sync.Mutex
	cache    map[string][]string // query -> ordered paths the model picked
	calls    int                 // rerank attempts made (cache hits excluded)
	degraded int                 // attempts that fell back to the retrieval order
}

func newReranker(client llm.Client, question string, log *slog.Logger) *reranker {
	return &reranker{client: client, question: question, log: log, cache: map[string][]string{}}
}

// newCrossEncoderReranker returns a reranker that judges with a cross-encoder. The llm
// client is still carried because nothing else about the reranker changes: the candidate
// set, the passage construction and the cache are the same, so the two judges are
// comparable by construction rather than by care.
func newCrossEncoderReranker(ce CrossEncoder, question string, log *slog.Logger) *reranker {
	return &reranker{ce: ce, question: question, log: log, cache: map[string][]string{}}
}

// stat reports how many rerank attempts were made and how many of those degraded to the
// unreranked order. A degrade is not an error the caller sees — the query still succeeds —
// so it has to be visible in the trace or it is invisible entirely.
func (r *reranker) stat() (calls, degraded int) {
	if r == nil {
		return 0, 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls, r.degraded
}

func (r *reranker) noteDegraded() {
	r.mu.Lock()
	r.degraded++
	r.mu.Unlock()
}

func (r *reranker) noteCall() {
	r.mu.Lock()
	r.calls++
	r.mu.Unlock()
}

// order returns hits reordered so the model's picks come first, followed by the
// remaining hits in their existing ranked order.
//
// EVERY failure path returns the input unchanged. A reranker that cannot rerank
// must never fail a search, never empty a result set, and never propagate an
// error: the fused ordering is a perfectly good answer and is what the caller had
// before. This is deliberate — the reranker calls the same model that is already
// capable of returning nothing, and it must not become a second source of empty
// results.
func (r *reranker) order(ctx context.Context, query string, hits []Hit, read func(context.Context, string, int, int) ([]byte, error)) []Hit {
	if r == nil || len(hits) < 2 {
		return hits
	}
	pool := hits
	if len(pool) > rerankCandidates {
		pool = pool[:rerankCandidates]
	}

	if picked, ok := r.cached(query); ok {
		return applyPicks(hits, picked)
	}

	passages := make([]string, 0, len(pool))
	for _, h := range pool {
		passages = append(passages, r.passage(ctx, h, read))
	}
	r.noteCall()

	if r.ce != nil {
		// The cross-encoder judges a document on more than one window; see windows().
		// The batch-prompt judge below does NOT, and cannot: it numbers candidates
		// 1..N and asks for picks by number, so two windows for one document would
		// either be two candidates the model can pick separately or a numbering the
		// reply cannot address. A judge that returns scores can take a maximum; a
		// judge that returns an ordering has nothing to take it over.
		flat, owner := r.windowsOf(ctx, pool, passages, read)
		return r.orderByCrossEncoder(ctx, query, hits, pool, flat, owner)
	}

	msg, err := r.client.CreateMessage(ctx, llm.CreateMessageParams{
		Messages: []llm.Message{{
			Role:    llm.RoleUser,
			Content: []llm.Block{{Type: llm.BlockText, Text: rerankPrompt(r.question, pool, passages)}},
		}},
	})
	if err != nil {
		r.noteDegraded()
		r.log.Debug("rerank: call failed, keeping the ranked order", slog.String("error", err.Error()))
		return hits
	}
	idx := parsePicks(extractText(msg), len(pool))
	if len(idx) == 0 {
		r.noteDegraded()
		r.log.Debug("rerank: no usable ordering, keeping the ranked order")
		return hits
	}
	picked := make([]string, 0, len(idx))
	for _, i := range idx {
		picked = append(picked, pool[i].Path)
	}
	r.store(query, picked)
	r.log.Debug("rerank", slog.String("query", query), slog.Int("candidates", len(pool)), slog.Int("picked", len(picked)))
	return applyPicks(hits, picked)
}

// orderByCrossEncoder scores every candidate with the cross-encoder and puts the best
// rerankPicks first, which is the same shape applyPicks already implements — so the two
// judges differ only in HOW the picks are chosen, never in what is done with them.
//
// A failed call is not an error the query sees. The retrieval order is a perfectly good
// answer and is what the caller had a moment ago; a reranker that cannot rerank must
// never empty a result set or fail a search. The degrade is counted instead, so it
// reaches the trace: a configured endpoint that silently stopped answering would
// otherwise look identical to one that was never configured.
func (r *reranker) orderByCrossEncoder(ctx context.Context, query string, hits, pool []Hit, passages []string, owner []int) []Hit {
	scores, err := r.ce.Rerank(ctx, r.question, passages)
	if err != nil {
		r.noteDegraded()
		r.log.Debug("rerank: cross-encoder unavailable, keeping the ranked order",
			slog.String("query", query), slog.String("error", err.Error()))
		return hits
	}
	if len(scores) != len(passages) {
		r.noteDegraded()
		r.log.Debug("rerank: cross-encoder returned the wrong number of scores, keeping the ranked order",
			slog.Int("scores", len(scores)), slog.Int("passages", len(passages)),
			slog.Int("candidates", len(pool)))
		return hits
	}
	// A document's score is the BEST of its windows. Max, not mean: the windows are
	// alternative places the answer might be, not parts of one argument, and averaging
	// would penalise a document precisely for being long enough to need a second look —
	// which is the property correctives have (56c7ae7 §1.4). The maximum is also what
	// the trace and the picks then read, so one number means one thing throughout.
	best := make([]float64, len(pool))
	seen := make([]bool, len(pool))
	for i, s := range scores {
		o := owner[i]
		if !seen[o] || s > best[o] {
			best[o], seen[o] = s, true
		}
	}
	idx := make([]int, len(pool))
	for i := range idx {
		idx[i] = i
	}
	// A stable sort so equal scores keep the retrieval order rather than an arbitrary
	// one: a backend that scores everything alike must reproduce the input ranking.
	sort.SliceStable(idx, func(a, b int) bool { return best[idx[a]] > best[idx[b]] })
	n := rerankPicks
	if n > len(idx) {
		n = len(idx)
	}
	picked := make([]string, 0, n)
	for _, i := range idx[:n] {
		picked = append(picked, pool[i].Path)
	}
	r.store(query, picked)
	r.log.Debug("rerank: cross-encoder", slog.String("query", query),
		slog.Int("candidates", len(pool)), slog.Int("windows", len(passages)),
		slog.Int("picked", len(picked)))
	return applyPicks(hits, picked)
}

func (r *reranker) cached(query string) ([]string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	v, ok := r.cache[query]
	return v, ok
}

func (r *reranker) store(query string, picked []string) {
	r.mu.Lock()
	r.cache[query] = picked
	r.mu.Unlock()
}

// passage builds one candidate's excerpt: the document at the hit's offset, which
// after R1 is the matched passage. A read failure falls back to the snippet the
// hit already carries, so a candidate is never silently dropped from the prompt.
func (r *reranker) passage(ctx context.Context, h Hit, read func(context.Context, string, int, int) ([]byte, error)) string {
	return r.passageAt(ctx, h, h.Offset, read)
}

// passageAt is passage at an arbitrary line, so the same construction serves both
// windows and the two can never differ in anything but where they start.
func (r *reranker) passageAt(ctx context.Context, h Hit, offset int, read func(context.Context, string, int, int) ([]byte, error)) string {
	text := h.Snippet
	if read != nil {
		if data, err := read(ctx, h.Path, offset, rerankPassageLines); err == nil && len(data) > 0 {
			text = string(data)
		}
	}
	text = strings.Join(strings.Fields(text), " ")
	if trimmed, dropped := TruncateToChars(text, rerankPassageChars); dropped > 0 {
		return trimmed + "…"
	}
	return text
}

// Judging a document on more than one window (2026-08-08).
//
// # The measured failure
//
// The cross-encoder was shown one window per document: rerankPassageLines read at the
// hit's offset. For a document whose MATCH and whose ANSWER are in different places that
// is the wrong page, and 125681f measured the consequence precisely. Asked "Are GitCote's
// repositories bare?", the corrective is fused rank 8 on two different queries — identical
// — and the cross-encoder puts it at 3 on one and 4 on the other, against three auto-read
// slots. The only thing that differs is the window:
//
//	offset 179  "…convert hosted repositories from non-bare to bare"   score 3.7935  rank 3
//	offset  23  "…HEADLINE — pull-from-seed WORKS today"               score 2.8188  rank 4
//
// Same document, same question, 0.97 of score between them, which is exactly the gap
// between seat 3 and rank 4. The passage that states the current value is at line 11 —
// inside chunk 0, the document's HIGHEST-cosine chunk on the query that works and second
// on the one that fails — and the judge had seen it on neither.
//
// # The second window, and why this one
//
// The document's BEST CHUNK against the query, which Hit.ChunkOffset carries. It is the
// measured answer for this document, and it is the right KIND of answer: the second window
// should be the passage the corpus itself thinks is most about the question, not a fixed
// position that happens to work here. 56c7ae7 chose the document's OPENING for a different
// problem — what the auto-read delivers to the model — and the opening is the right answer
// there, because a report states its outcome at the top and the reader needs to know what
// the document IS. A judge is not a reader: it is asked whether this document answers the
// question, and the best evidence for that is the passage most about it. The two choices
// are not in competition; they serve different consumers.
//
// # The first window is NOT replaced
//
// 2026-08-01 found an answering sentence 5,500 characters into a document and measured that
// reading from the top delivered a title page. Reading AT the match is what rescues a large
// document, and it stays. This adds; it does not move.
//
// # What it costs, and when it costs nothing
//
// A second window is built only when the two positions actually differ. For a semantic or
// lexical hit ChunkOffset EQUALS Offset — the corpus derived the offset from the best chunk
// — so those candidates are scored once, exactly as before. Only an exact hit, where Offset
// is the literal substring's line, produces two. A document with no chunk position (no
// vector half, nothing embedded, an unreadable store) has ChunkOffset 0 and is scored once.
// Identical text from two positions is also collapsed, so a short document cannot be paid
// for twice.

// extraWindowLines returns the lines, besides the hit's own, that a candidate is judged
// at: the document's BEST CHUNK against the query, when that is a different place.
//
// # Why this window
//
// It is the right window for an EXACT hit, which is the case where the two positions
// differ: there Offset is the literal substring's line and the best chunk was never
// consulted. On `GitCote bare` the best chunk is chunk 0, the chunk holding the statement
// of the current value, and the judge had never seen it (125681f §1.4).
//
// # Why NOT the document's opening as well, which was measured
//
// The opening is what 56c7ae7 chose for a different consumer — what the auto-read
// delivers to the model — and adding it here as a second extra window was implemented and
// measured. It IMPROVES the reranker's own acceptance case (the 13 phrasings went
// <=3 11/13 -> 12/13, <=5 12/13 -> 13/13, and the `selectable` split's <=5 4/5 -> 5/5,
// with "selectable per Order" moving 23 -> 5 for the first time under any method) and it
// REGRESSES the case this work exists for: on the pinned `GitCote bare` set the corrective
// fell from rerank rank 3 to 5, out of the auto-read seats, and the answer went from 5 of 5
// correct to 1 of 5.
//
// The reason is structural rather than incidental. Giving every candidate its opening does
// not add evidence about one document; it changes what all of them are compared on, and
// the documents whose OPENING is most on-topic are precisely the ones that discuss the
// question rather than resolve it — the investigation and the verification, not the report
// that records the change. It also costs what a blanket rule costs: 1.97 windows per
// candidate and 8.13s per search against 4.15s, where this rule costs 1.08 and 4.43s.
//
// So the second window is targeted, not blanket: it fires only where the corpus determined
// two different positions for the same document.
func (r *reranker) extraWindowLines(h Hit) []int {
	if h.ChunkOffset == nil || *h.ChunkOffset == h.Offset {
		return nil // one position, or none determined: nothing to add
	}
	return []int{*h.ChunkOffset}
}

// windowsOf flattens each candidate's windows into one list for a single scoring call,
// with owner[i] naming the candidate window i belongs to. primary is the already-built
// first window, so it is never read twice.
func (r *reranker) windowsOf(ctx context.Context, pool []Hit, primary []string,
	read func(context.Context, string, int, int) ([]byte, error)) (flat []string, owner []int) {
	flat = make([]string, 0, len(pool)*2)
	owner = make([]int, 0, len(pool)*2)
	for i, h := range pool {
		flat = append(flat, primary[i])
		owner = append(owner, i)
		seen := map[string]bool{primary[i]: true}
		for _, at := range r.extraWindowLines(h) {
			extra := r.passageAt(ctx, h, at, read)
			if extra == "" || seen[extra] {
				continue // a read failure fell back to the snippet, or the text repeats
			}
			seen[extra] = true
			flat = append(flat, extra)
			owner = append(owner, i)
		}
	}
	return flat, owner
}

func rerankPrompt(question string, hits []Hit, passages []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You are ranking passages for a documentation search.\n\nQuestion: %s\n\n", question)
	fmt.Fprintf(&b, "Below are %d numbered passages. Choose the %d most likely to contain the\n"+
		"answer to the question, best first. A passage that states a concrete fact\n"+
		"answering the question beats one that merely discusses the topic.\n\n"+
		"Reply with only %d numbers separated by commas, e.g. \"12,3,27,1,9\".\n\n",
		len(passages), rerankPicks, rerankPicks)
	for i, p := range passages {
		fmt.Fprintf(&b, "[%d] %s\n%s\n", i+1, hits[i].Path, p)
	}
	return b.String()
}

var rerankNumRe = regexp.MustCompile(`\d+`)

// parsePicks reads the model's reply as a list of 1-based candidate numbers,
// preferring the LAST line: a reasoning model often narrates before answering, and
// the answer is at the end. Out-of-range and duplicate numbers are dropped rather
// than treated as an error — a partially usable ordering is still an ordering.
func parsePicks(text string, n int) []int {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	lines := strings.Split(strings.TrimSpace(text), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if idx := pickNumbers(lines[i], n); len(idx) > 0 {
			return idx
		}
	}
	return nil
}

func pickNumbers(s string, n int) []int {
	seen := map[int]bool{}
	out := make([]int, 0, rerankPicks)
	for _, m := range rerankNumRe.FindAllString(s, -1) {
		v, err := strconv.Atoi(m)
		if err != nil || v < 1 || v > n || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v-1)
		if len(out) == rerankPicks {
			break
		}
	}
	return out
}

// applyPicks puts the picked paths first, in the model's order, and keeps every
// other hit behind them in its existing ranked order. Nothing is dropped.
//
// Placing the picks first — rather than fusing their ranks with the retrieval
// ranks — is what was measured to work: fusing dilutes the reranker's judgement
// back into the ranking it was brought in to correct (3 of 13 against 6).
func applyPicks(hits []Hit, picked []string) []Hit {
	if len(picked) == 0 {
		return hits
	}
	byPath := make(map[string]Hit, len(hits))
	for _, h := range hits {
		byPath[h.Path] = h
	}
	out := make([]Hit, 0, len(hits))
	taken := make(map[string]bool, len(picked))
	for _, p := range picked {
		if h, ok := byPath[p]; ok && !taken[p] {
			taken[p] = true
			out = append(out, h)
		}
	}
	for _, h := range hits {
		if !taken[h.Path] {
			out = append(out, h)
		}
	}
	return out
}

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
		return r.orderByCrossEncoder(ctx, query, hits, pool, passages)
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
func (r *reranker) orderByCrossEncoder(ctx context.Context, query string, hits, pool []Hit, passages []string) []Hit {
	scores, err := r.ce.Rerank(ctx, r.question, passages)
	if err != nil {
		r.noteDegraded()
		r.log.Debug("rerank: cross-encoder unavailable, keeping the ranked order",
			slog.String("query", query), slog.String("error", err.Error()))
		return hits
	}
	if len(scores) != len(pool) {
		r.noteDegraded()
		r.log.Debug("rerank: cross-encoder returned the wrong number of scores, keeping the ranked order",
			slog.Int("scores", len(scores)), slog.Int("candidates", len(pool)))
		return hits
	}
	idx := make([]int, len(pool))
	for i := range idx {
		idx[i] = i
	}
	// A stable sort so equal scores keep the retrieval order rather than an arbitrary
	// one: a backend that scores everything alike must reproduce the input ranking.
	sort.SliceStable(idx, func(a, b int) bool { return scores[idx[a]] > scores[idx[b]] })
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
		slog.Int("candidates", len(pool)), slog.Int("picked", len(picked)))
	return applyPicks(hits, picked)
}

func (r *reranker) cached(query string) ([]string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	v, ok := r.cache[query]
	return v, ok
}

// pickedFor reports whether a path is among the picks this reranker produced for query,
// as a predicate for the recency slot: a seat the judge chose by reading the passages is
// not the slot's to spend on a date. A nil reranker, a judge that degraded, or a query
// never reranked all yield a predicate that is false everywhere — the slot then behaves
// exactly as it did before the judge existed.
func (r *reranker) pickedFor(query string) func(string) bool {
	if r == nil {
		return nil
	}
	picked, ok := r.cached(query)
	if !ok || len(picked) == 0 {
		return nil
	}
	set := make(map[string]bool, len(picked))
	for _, p := range picked {
		set[p] = true
	}
	return func(path string) bool { return set[path] }
}

func (r *reranker) store(query string, picked []string) {
	r.mu.Lock()
	r.cache[query] = picked
	r.mu.Unlock()
}

// passage builds ONE excerpt per candidate — one document, one passage.
//
// # Why one, and what went wrong when it was two
//
// /v1/rerank takes a query and a SET of documents and returns them ordered; llama.cpp's
// server requires `--pooling rank` and documents its contract as "rerank documents
// according to a given query". A document appears once. Its score is the ordering's
// byproduct, defined within one call over a set — not a quantity to compare with another
// score for the same document, and not one to maximise over.
//
// fe4c0a4 sent the same document twice — the hit's window and its best chunk — and took the
// MAX of the two scores. That asks the endpoint how a passage compares to itself, which is
// not a question it answers, and the consequences were measured all week: two byte-identical
// pairs in one request score differently by position (-2.910993576 at index 0,
// -2.924151897 at index 1), sixty copies alternate between two values, and the acceptance
// table read 11/13 on some runs and 12/13 on others from an unchanged tree. Taking a max
// over two positions is taking the better of two draws from that artefact.
//
// # What replaces it
//
// The candidate's positions are joined into ONE passage, within the SAME per-document
// budget. rerankPassageChars is the document's whole allowance either way, so a request
// carries no more text than before and every document appears exactly once.
//
// The alternatives were weighed rather than assumed. A single window SPANNING both
// positions is not available: on the measured document they are line 0 and line 179, so the
// span is the whole file. Choosing between them by a signal that does not need the endpoint
// throws away whichever is not chosen, and 125681f measured that either choice alone loses
// a case — the hit alone loses `GitCote bare`, the opening for everyone cost 5-of-5 down to
// 1-of-5. The union keeps both and asks one question.
//
// # What it costs
//
// Only a document with two determined positions is affected — 8.5% of candidates on the
// measured corpus — and its two windows get half the allowance each. Measured on the
// document this exists for: the hit's window is 497 characters (under half already, so
// untouched) and the opening window is truncated from 700 to 350, which still carries the
// title that made it useful. That the opening's value here is the TITLE and not the
// `PlainInit(projPath, true)` line — which sits at character 840, beyond even the 700-char
// window — is worth saying plainly, because earlier reports implied otherwise.
func (r *reranker) passage(ctx context.Context, h Hit, read func(context.Context, string, int, int) ([]byte, error)) string {
	lines := passageLines(h)
	per := rerankPassageChars / len(lines)
	parts := make([]string, 0, len(lines))
	for _, at := range lines {
		if p := r.passageAt(ctx, h, at, read, per); p != "" && !containsString(parts, p) {
			parts = append(parts, p)
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, passageJoin)
}

// passageJoin separates the windows of one passage. It marks an elision rather than
// pretending the two are contiguous.
const passageJoin = " … "

// passageLines returns the distinct positions a candidate is judged at, in document
// order: the hit's own line, the document's best chunk against the QUERY when the corpus
// determined a different one, and the best chunk against the QUESTION (2026-08-10) —
// which is what the judge is actually asked about, and which the first two anchors can
// both miss when the query's match is a title and the answer sits deep. Duplicates
// collapse, so a document whose anchors agree is judged on one window exactly as before,
// and a hit carrying no question anchor keeps the anchors it already had (§1.3: the
// honest fallback, never a fabricated one). Ascending so the passage reads in the order
// the document does.
func passageLines(h Hit) []int {
	lines := []int{h.Offset}
	if h.ChunkOffset != nil {
		lines = append(lines, *h.ChunkOffset)
	}
	if h.QuestionOffset != nil {
		lines = append(lines, *h.QuestionOffset)
	}
	seen := map[int]bool{}
	out := lines[:0]
	for _, n := range lines {
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	sort.Ints(out)
	return out
}

func containsString(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

// passageAt reads one window: rerankPassageLines at `offset`, whitespace folded, cut to
// `limit` characters. A read failure falls back to the snippet the hit already carries, so
// a candidate is never silently dropped from the request.
func (r *reranker) passageAt(ctx context.Context, h Hit, offset int,
	read func(context.Context, string, int, int) ([]byte, error), limit int) string {
	text := h.Snippet
	if read != nil {
		if data, err := read(ctx, h.Path, offset, rerankPassageLines); err == nil && len(data) > 0 {
			text = string(data)
		}
	}
	text = strings.Join(strings.Fields(text), " ")
	if trimmed, dropped := TruncateToChars(text, limit); dropped > 0 {
		return trimmed + "…"
	}
	return text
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

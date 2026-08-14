package librariansrc

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/sopranoworks/shoka/internal/chunking"
	"github.com/sopranoworks/shoka/pkg/vector"
)

const (
	chunkMinChars      = 50
	chunkMaxChars      = 500
	chunkMinSimilarity = 0.3
)

// ChunkEmbedder embeds text into a vector for chunk-level similarity filtering.
// The vector arrives with its norm settled — the embedder computed it when it
// answered — so scoring a chunk against the query is one dot product, judged by
// vector.Cosine itself.
type ChunkEmbedder interface {
	EmbedText(ctx context.Context, text string) (*vector.EvaluationVector, error)
}

// scored is a chunk with its similarity to the query, the unit both the threshold
// pass and Layer 1's cap select over.
type scored struct {
	ch  chunk
	sim float64
}

// chunk is the librarian's local view of a chunk. It mirrors chunking.Chunk; the
// splitting itself is delegated to the shared internal/chunking package so there
// is exactly one splitter implementation.
type chunk struct {
	content       string
	startLine     int // 0-based inclusive
	endLine       int // 0-based exclusive
	isFrontmatter bool
}

// splitChunks delegates to the shared paragraph splitter and adapts the result to
// the local chunk type used by chunkFilter/formatFilteredChunks.
func splitChunks(content string, minChars, maxChars int) []chunk {
	shared := chunking.SplitParagraphs(content, minChars, maxChars)
	out := make([]chunk, len(shared))
	for i, c := range shared {
		out[i] = chunk{content: c.Text, startLine: c.StartLine, endLine: c.EndLine, isFrontmatter: c.IsFrontmatter}
	}
	return out
}

// formatFilteredChunks concatenates kept chunks with position markers.
func formatFilteredChunks(chunks []chunk) string {
	var b strings.Builder
	for i, c := range chunks {
		if i > 0 {
			b.WriteByte('\n')
		}
		if c.isFrontmatter {
			b.WriteString(c.content)
		} else {
			fmt.Fprintf(&b, "[lines %d-%d]\n%s", c.startLine+1, c.endLine, c.content)
		}
	}
	return b.String()
}

// chunkFilter splits content into chunks, embeds each against the query, and
// returns only chunks above the similarity threshold. Frontmatter is always
// included. If no body chunks pass the threshold, the first body chunk is kept
// so the LLM has some context.
//
// maxChars is Layer 1's per-document cap (2026-07-31 context budget): the kept set
// is additionally bounded to that many characters, choosing by descending
// similarity. Zero or negative means uncapped — the historical behaviour.
//
// Note what the cap does NOT rescue: a document yielding a single chunk returns
// whole regardless (there is nothing to select between), and the admission point in
// pkg/librarian's loop is what actually guarantees the bound. This cap makes the
// material that survives the better material; it is not the guarantee.
func chunkFilter(ctx context.Context, embedder ChunkEmbedder, query, content string, maxChars int, log *slog.Logger) (string, error) {
	chunks := splitChunks(content, chunkMinChars, chunkMaxChars)
	if len(chunks) <= 1 {
		return content, nil
	}

	queryVec, err := embedder.EmbedText(ctx, query)
	if err != nil {
		return "", fmt.Errorf("embed query: %w", err)
	}

	var body []scored
	var fm []chunk
	embedStart := time.Now()

	for _, ch := range chunks {
		if ch.isFrontmatter {
			fm = append(fm, ch)
			continue
		}
		vec, err := embedder.EmbedText(ctx, ch.content)
		if err != nil {
			return "", fmt.Errorf("embed chunk [lines %d-%d]: %w", ch.startLine+1, ch.endLine, err)
		}
		sim, cerr := vector.Cosine(queryVec, vec)
		if cerr != nil {
			// A pair the judgement refuses — a width mismatch between two answers
			// from the same embedder, which no shipped backend produces — scores the
			// chunk at the floor's own zero rather than failing the whole read: the
			// filter is an enrichment, and this caller's refusal-meaning is "not
			// selected", logged rather than fatal.
			log.Debug("chunk filter: chunk not comparable to the query",
				slog.Int("start_line", ch.startLine+1), slog.String("reason", cerr.Error()))
			sim = 0
		}
		body = append(body, scored{ch: ch, sim: sim})
	}
	embedMs := time.Since(embedStart).Milliseconds()

	// Threshold pass: relevance only. This is what the filter has always done, and
	// on its own it bounds NOTHING — ten relevant sections keep all ten, and a
	// uniformly on-topic document keeps itself whole.
	var above []scored
	belowThreshold := 0
	for _, s := range body {
		if s.sim >= chunkMinSimilarity {
			above = append(above, s)
		} else {
			belowThreshold++
		}
	}
	if len(above) == 0 && len(body) > 0 {
		above = append(above, body[0])
	}

	// Layer 1 (2026-07-31 context budget): the top-K and per-document char cap the
	// filter has never had. maxChars <= 0 keeps the historical unbounded behaviour,
	// so a caller that has not opted in is unaffected.
	//
	// Selection is by DESCENDING SIMILARITY rather than document order, so when the
	// cap binds it keeps the most relevant sections rather than the earliest. The
	// kept set is then restored to document order, because a summary assembled out
	// of order reads as non-sequitur to the model.
	kept, droppedByCap := applyChunkCap(above, maxChars)

	all := append(fm, kept...)
	filteredBytes := 0
	for _, c := range all {
		filteredBytes += len(c.content)
	}

	log.Debug("chunk filter",
		slog.Int("total_chunks", len(chunks)),
		slog.Int("embedded_chunks", len(body)),
		slog.Int("above_threshold", len(above)),
		slog.Int("kept_chunks", len(kept)),
		slog.Int("dropped_by_cap", droppedByCap),
		slog.Int("cap_chars", maxChars),
		slog.Int("below_threshold", belowThreshold),
		slog.Int64("embed_ms", embedMs),
		slog.Int("original_bytes", len(content)),
		slog.Int("filtered_bytes", filteredBytes),
		slog.String("filtered_pct", fmt.Sprintf("%.0f%%",
			100*float64(filteredBytes)/float64(max(len(content), 1)))))

	return formatFilteredChunks(all), nil
}

// applyChunkCap bounds a relevance-ordered candidate set to maxChars, choosing by
// descending similarity and returning the survivors in document order. It reports
// how many candidates the cap dropped.
//
// maxChars <= 0 is uncapped: every candidate survives, in document order — exactly
// the behaviour before the cap existed.
func applyChunkCap(above []scored, maxChars int) ([]chunk, int) {
	inOrder := func(sel []scored) []chunk {
		sort.SliceStable(sel, func(i, j int) bool { return sel[i].ch.startLine < sel[j].ch.startLine })
		out := make([]chunk, 0, len(sel))
		for _, s := range sel {
			out = append(out, s.ch)
		}
		return out
	}
	if maxChars <= 0 {
		return inOrder(append([]scored(nil), above...)), 0
	}

	byScore := append([]scored(nil), above...)
	sort.SliceStable(byScore, func(i, j int) bool { return byScore[i].sim > byScore[j].sim })

	var sel []scored
	spent := 0
	for _, s := range byScore {
		if spent > 0 && spent+len(s.ch.content) > maxChars {
			continue
		}
		sel = append(sel, s)
		spent += len(s.ch.content)
	}
	// The highest-scoring chunk is admitted even when it alone exceeds the cap:
	// returning nothing would lose the document entirely, and the admission point
	// truncates what it cannot fit.
	return inOrder(sel), len(above) - len(sel)
}

package librariansrc

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/sopranoworks/shoka/internal/chunking"
	"github.com/sopranoworks/shoka/pkg/librarian/classifier"
)

const (
	chunkMinChars      = 50
	chunkMaxChars      = 500
	chunkMinSimilarity = 0.3
)

// ChunkEmbedder embeds text into a vector for chunk-level similarity filtering.
type ChunkEmbedder interface {
	EmbedText(ctx context.Context, text string) ([]float64, error)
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
func chunkFilter(ctx context.Context, embedder ChunkEmbedder, query, content string, log *slog.Logger) (string, error) {
	chunks := splitChunks(content, chunkMinChars, chunkMaxChars)
	if len(chunks) <= 1 {
		return content, nil
	}

	queryVec, err := embedder.EmbedText(ctx, query)
	if err != nil {
		return "", fmt.Errorf("embed query: %w", err)
	}

	type scored struct {
		ch  chunk
		sim float64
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
		sim := classifier.CosineSimilarity(queryVec, vec)
		body = append(body, scored{ch: ch, sim: sim})
	}
	embedMs := time.Since(embedStart).Milliseconds()

	var kept []chunk
	belowThreshold := 0
	for _, s := range body {
		if s.sim >= chunkMinSimilarity {
			kept = append(kept, s.ch)
		} else {
			belowThreshold++
		}
	}

	if len(kept) == 0 && len(body) > 0 {
		kept = append(kept, body[0].ch)
	}

	all := append(fm, kept...)
	filteredBytes := 0
	for _, c := range all {
		filteredBytes += len(c.content)
	}

	log.Debug("chunk filter",
		slog.Int("total_chunks", len(chunks)),
		slog.Int("embedded_chunks", len(body)),
		slog.Int("above_threshold", len(kept)),
		slog.Int("below_threshold", belowThreshold),
		slog.Int64("embed_ms", embedMs),
		slog.Int("original_bytes", len(content)),
		slog.Int("filtered_bytes", filteredBytes),
		slog.String("filtered_pct", fmt.Sprintf("%.0f%%",
			100*float64(filteredBytes)/float64(max(len(content), 1)))))

	return formatFilteredChunks(all), nil
}

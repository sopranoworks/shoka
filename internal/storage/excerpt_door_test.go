package storage

// WHERE THE WAITS IN THIS FILE COME FROM.
//
// DERIVED. Every `context.WithTimeout` here bounds a wait for the in-process index worker to
// finish embedding a fixture corpus against a stand-in embedder that answers immediately —
// no network, no model. What it is really waiting for is a goroutine reaching a channel,
// whose worst measured latency in this repository is testspan.InProcessLatency (81µs under
// -race), plus the store's own WAL drain, whose worst measured value is
// storage.walDrainMeasured (9.581s, from 738 instrumented drains on 2026-09-11). A minute is
// 6.3 times that worst drain and it is a HANG bound, not a budget: a run that is merely slow
// still finishes inside it, and no recorded run has reached it.

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/chunking"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// The excerpt grows toward the higher-scoring neighbour, through the door (2026-09-06,
// directives/2026-09-06-the-excerpt-lands.md §3; the rule is
// reports/progress/2026-09-06-growing-toward-the-neighbour.md). The walk itself is
// pinned on the chunk (pkg/document, excerpt_test.go); these hold that what
// the door hands a reader IS the walk's answer: the winner's text where the winner is
// not the head, and a crossing where the parts are open.

// TestExcerpt_TheWinnersTextReachesTheRow: a chunk whose winning index is not its first
// yields, on the wire, an excerpt that begins with the winner's own text at its pointer
// — not the part's head, which is what every reader was handed before.
//
// The rows are the MEANING rows: a substring hit's snippet is the substring's own
// context (makeSnippet, ±100 runes), which is a different thing from the excerpt and is
// not this pin's, so the questions are phrases the document never holds verbatim.
func TestExcerpt_TheWinnersTextReachesTheRow(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestExcerpt_TheWinnersTextReachesTheRow")()
	s, _, files := windowedProject(t)
	ctx := context.Background()
	doc := files["long.md"]

	past := 0
	for _, query := range []string{"alpha12 alpha13", "alpha30 alpha31 alpha32", "alpha5 alpha9", "alpha33 alpha35 alpha37", "alpha1 alpha3", "alpha8 alpha4", "alpha21 alpha7"} {
		require.NotContains(t, strings.ToLower(doc), strings.ToLower(query), "the fixture is not posed: %q is a substring, and its row would carry the substring's snippet", query)
		res, err := s.SearchFilesHybrid(ctx, "ns", "proj", query, "both", 10, "", "")
		require.NoError(t, err)
		require.False(t, res.Degraded, "%s: %s", query, res.Notice)
		for _, m := range res.Matches {
			if m.Path != "long.md" || m.WindowOffset == nil || *m.WindowOffset == 0 {
				continue
			}
			// The query words ("alphaN") are the document's own filler vocabulary,
			// so the term retrieval measures this row too — item GP's own case —
			// even though it is not a substring/phrase match, which is what this
			// guard actually checks.
			require.Equal(t, "lexical_semantic", m.Match, "%s: the row is not a phrase match", query)
			past++
			// The pointer, in the document: the part's start plus the winner's offset.
			parts := chunking.SplitHeadings(doc)
			var at int
			for _, p := range parts {
				if p.StartLine == *m.ChunkOffset {
					at = p.StartByte + *m.WindowOffset
				}
			}
			require.Greater(t, at, 0, "%s: the row's part was not found among the splitter's", query)
			winner := strings.TrimSpace(doc[at:min(at+40, len(doc))])
			require.True(t, strings.HasPrefix(m.Snippet, winner) || strings.Contains(m.Snippet, winner),
				"%s: the excerpt does not carry the winner's text at %d; it begins %q", query, at, head(m.Snippet, 40))
			require.False(t, strings.HasPrefix(m.Snippet, "## Section"),
				"%s: the excerpt is the part's head, not the winner's", query)
		}
	}
	require.Greater(t, past, 0, "no row carried an offset past 0; the pin asserts nothing about the winner")
}

func head(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// TestExcerpt_MarkdownCrossesThePartBoundary: a Markdown part under the cap is served
// with its neighbours — the join a blank line inside the excerpt, the far neighbour cut
// at the cap — as what-reaches-the-reader §4 decided, and the row still points at the
// part.
//
// The document is a title with paragraphs and no heading below it, so its parts are
// the paragraph pieces, whose indexed text carries the title as a prefix
// (chunking.SplitHeadings): that text is not a substring of the document, so the
// question that is exactly it meets the part at a cosine of 1 through the stand-in and
// reaches a MEANING row rather than a substring hit, whose snippet is a different thing.
// A section's text is its own source bytes, which no question can equal without also
// being a substring; the walk across sections is pinned on the chunk
// (pkg/document) and over real chunks (internal/chunking).
func TestExcerpt_MarkdownCrossesThePartBoundary(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestExcerpt_MarkdownCrossesThePartBoundary")()
	e := &limitedEmbedder{maxTokens: 4000, bytesPerToken: 3, dims: 8}
	long := strings.Repeat("The long paragraph carries the argument the short one only names. ", 8)
	doc := "# Doc\n\nAn introduction.\n\nOne line, and the cap is far away.\n\n" + long + "\n"
	s := narrowStore(t, e, map[string]string{"doc.md": doc})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.StartVectorWorker(ctx, 0)
	joinAtCleanup(t, s, cancel)
	wctx, wcancel := context.WithTimeout(ctx, 60*time.Second)
	defer wcancel()
	short, werr := s.WaitVectorReady(wctx, "ns", "proj")
	require.NoError(t, werr)
	require.Zero(t, short)

	parts := chunking.Split("doc.md", doc, s.vectorMaxBytes())
	require.Len(t, parts, 4, "the fixture is a title and three paragraph pieces")
	require.False(t, parts[2].Closed)
	require.NotContains(t, strings.ToLower(doc), strings.ToLower(parts[2].Text), "the fixture is not posed: the piece's text is a substring")
	res, err := s.SearchFilesHybrid(ctx, "ns", "proj", parts[2].Text, "both", 10, "", "")
	require.NoError(t, err)
	require.False(t, res.Degraded, res.Notice)
	require.Len(t, res.Matches, 1)
	m := res.Matches[0]
	// The query is the part's own source words, so the term retrieval measures this
	// row too (item GP's own case) even though it is not a substring/phrase match.
	require.Equal(t, "lexical_semantic", m.Match)
	require.NotNil(t, m.ChunkOffset)
	require.Equal(t, parts[2].StartLine, *m.ChunkOffset, "the row does not point at the short part")
	require.Contains(t, m.Snippet, "One line, and the cap is far away.")
	require.Contains(t, m.Snippet, "\n\nThe long paragraph carries", "the excerpt stopped at the part boundary")
	require.True(t, strings.HasSuffix(m.Snippet, "…"), "the long neighbour was not cut at the cap: %q", m.Snippet)
	require.NotContains(t, m.Snippet, "# Doc\nOne line", "the prefix is in the excerpt: it was read from the text, not the document")
}

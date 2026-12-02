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
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/chunking"
	"github.com/sopranoworks/shoka/pkg/document"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// AA: the bound is a bound.
//
// AC made the bound the endpoint's own — asked for rather than guessed at. It did not touch
// the side that produces the chunk, and until chunking.RuleVersion 3 that side could hand
// the endpoint a chunk larger than the size it had just stated: a source line longer than
// the bound was emitted whole at every bound. So an exactly-discovered limit and a guessed
// one failed identically on such a document, and W's re-split could not help — it re-emits
// the same indivisible line and stops when its estimate stops shrinking.
//
// These are the end-to-end half. The splitter's own guarantee is pinned in
// internal/chunking; what is asserted here is that a PROJECT holding such a document
// indexes, through the real client, against an endpoint that refuses anything larger.

// longLineDoc is a document whose body is ONE line longer than any bound this endpoint can
// state: Japanese prose, written one paragraph per line and carrying no space anywhere in
// it, which is the shape no whitespace rule can divide.
func longLineDoc(seed string, repeats int) string {
	var b strings.Builder
	b.WriteString("# " + seed + "\n\n")
	for i := 0; i < repeats; i++ {
		// Numbered, so two pieces of the line are never the same text. A repeating
		// fixture would let a reassembly or an excerpt check pass on the wrong bytes.
		fmt.Fprintf(&b, "第%d項、灯台の記録は港の実装に従うものであり、実装が変われば記録もまた変わる。", i)
	}
	b.WriteString("\n")
	return b.String()
}

// longestLine is the fixture check: the document must actually pose the case before
// anything is measured with it.
func longestLine(doc string) int {
	n := 0
	for _, l := range strings.Split(doc, "\n") {
		if len(l) > n {
			n = len(l)
		}
	}
	return n
}

// AA §4: a project holding a line longer than the bound indexes.
//
// The endpoint states nothing in metadata and refuses with both numbers, so the bound is the
// one the ladder discovers from a refusal — and the document's single line is several times
// it. Every chunk the splitter makes is then within what the endpoint accepts, and no file
// is refused at all.
func TestTheBoundIsABound_AProjectWithAnIndivisibleLineIndexes(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheBoundIsABound_AProjectWithAnIndivisibleLineIndexes")()
	e := &askEndpoint{bytesPerToken: 4, maxTokens: 300}
	files := map[string]string{
		"long.md":  longLineDoc("灯台", 24),
		"mixed.md": plainDoc("alpha", 2, 10) + "\n" + longLineDoc("港湾", 18),
	}
	s, bound := askedStore(t, e, files)

	// The fixture, before anything is measured with it.
	require.Greater(t, longestLine(files["long.md"]), bound.MaxBytes,
		"the document's longest line fits the bound, so this asserts nothing about a line that does not")
	require.Greater(t, longestLine(files["mixed.md"]), bound.MaxBytes,
		"the second document does not pose the case either")

	// The index rule's side of it, at the bound the store installed: no INDEX of any
	// chunk exceeds it (until RuleVersion 4 this checked the chunks, which the splitter
	// then sized to the bound; a chunk is unbounded now and its indexes are what is
	// sent). ASSERT rather than REQUIRE: this is a second observation of the same defect,
	// and stopping here would mean a break is noticed by the rule check and the
	// end-to-end half — the one this pin exists for — never runs at all.
	for path, body := range files {
		for _, c := range chunking.SplitHeadings(body) {
			for _, w := range chunking.Indexes(c.Text, bound.MaxBytes) {
				assert.LessOrEqual(t, w.Len, bound.MaxBytes,
					"%s: an index of %d bytes was made against a bound of %d", path, w.Len, bound.MaxBytes)
			}
		}
	}

	// Forget the ladder's own discovery. The bound came from a REFUSAL — the probe was
	// refused, which is how the endpoint stated its limit — so what is asserted below is
	// that nothing was refused AFTER the bound was installed.
	require.Equal(t, llm.InputSourceRefusal, bound.Source,
		"this endpoint states nothing in metadata, so the bound must come from its refusal")
	require.Equal(t, 1, e.refusedCount(), "the probe did not have to be refused to find the limit")
	e.reset()

	indexes(t, s, files)
	assert.Zero(t, e.refusedCount(),
		"the endpoint refused a document after stating its limit: the bound is not being honoured")
}

// AA §4: an index built under the previous splitting rule is discarded rather than mixed.
//
// chunking.RuleVersion is a BuildCondition, so a store carrying the old one is removed at
// open and the project re-embeds. This is the pin that says what happens to an index built
// before the division existed — and it is the whole migration: there is no partial one,
// because a chunk's key is its ordinal and every ordinal after a divided line shifts.
func TestTheBoundIsABound_AnIndexBuiltUnderTheOldRuleIsDiscarded(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheBoundIsABound_AnIndexBuiltUnderTheOldRuleIsDiscarded")()
	require.Equal(t, chunking.RuleVersion, currentBuildConditions().ChunkerVersion,
		"the chunker's rule version is not what the store records, so a change to the "+
			"splitter would not invalidate anything")

	stored := currentBuildConditions()
	stored.ChunkerVersion = chunking.RuleVersion - 1
	field, oldV, newV, differs := stored.firstDiff(currentBuildConditions())
	require.True(t, differs, "an index built under the previous rule is not detected as stale")
	assert.Equal(t, "chunker_version", field)
	// Asserted "2" and "3" until 2026-09-06, when the rule moved to 4 (the chunking
	// decisions landing as one rebuild); it asserts the rule's own integer and the one
	// before it, so the next bump moves it without a hand edit and a bump nobody
	// intended is still caught by the golden snapshot's coupling.
	assert.Equal(t, strconv.Itoa(chunking.RuleVersion-1), oldV)
	assert.Equal(t, strconv.Itoa(chunking.RuleVersion), newV)
}

// currentBuildConditions is what a store records today, with the fields this pin does not
// speak about filled in so firstDiff has something to compare.
func currentBuildConditions() BuildConditions {
	return BuildConditions{
		SchemaVersion:     "3",
		Model:             "asked",
		Dimensions:        8,
		Provider:          "openai",
		BaseURL:           "http://endpoint.invalid/v1",
		ChunkerVersion:    chunking.RuleVersion,
		MaxBytes:          1382,
		EmbedInputVersion: 1,
		ModelIdentity:     "local:endpoint.invalid:asked",
	}
}

// AA §4: what a reader is told when a text still exceeds the bound.
//
// The backstop WARN in vectorSubmit was the whole of the old answer to an oversized chunk:
// it logged and embedded anyway. It stays, because a bound can still be mis-set by
// configuration — but it must be unreachable through the rule, which is what this asserts
// over the shape that used to reach it. RESTATED 2026-09-06: the WARN is predicated on an
// INDEX now (a chunk is not sized to a request), so it is the index rule that must never
// produce a text the backstop would name.
func TestTheBoundIsABound_TheBackstopIsNoLongerReachedThroughTheSplitter(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheBoundIsABound_TheBackstopIsNoLongerReachedThroughTheSplitter")()
	for _, bound := range []int{300, 810, 1382, 5529} {
		doc := longLineDoc("灯台", 60)
		chunks := chunking.SplitHeadings(doc)
		_, texts := chunkWindows(chunks, bound)
		for _, text := range texts {
			require.LessOrEqual(t, len(text), bound,
				"bound %d: the rule produced an index the backstop would WARN about", bound)
		}
	}
}

// open.md BU (2026-09-05; closed 2026-09-06): the oversize WARN was predicated on the CHUNK,
// and the chunk is not what is sent. Over a chunk wider than the width the log is silent —
// the predicate is on the index now, and an index is within the width by construction —
// while the vectors are still produced: the chunk is stored as several windows.
func TestTheBoundIsABound_TheBackstopIsSilentOnAChunkWiderThanTheWidth(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheBoundIsABound_TheBackstopIsSilentOnAChunkWiderThanTheWidth")()
	e := &limitedEmbedder{maxTokens: 1 << 20, bytesPerToken: 3, dims: 8}
	files := map[string]string{"wide.md": oversizedDoc("alpha", 1, 60, 220)}
	s := narrowStore(t, e, files)
	var logs bytes.Buffer
	s.SetLogger(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	width := s.vectorMaxBytes()
	posed := false
	for _, c := range chunking.SplitHeadings(files["wide.md"]) {
		if len(c.Text) > width {
			posed = true
		}
	}
	require.True(t, posed, "the fixture is not posed: no chunk is wider than the width %d", width)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.StartVectorWorker(ctx, 0)
	joinAtCleanup(t, s, cancel)
	wctx, wcancel := context.WithTimeout(ctx, 60*time.Second)
	defer wcancel()
	short, werr := s.WaitVectorReady(wctx, "ns", "proj")
	require.NoError(t, werr)
	require.Zero(t, short)
	require.NotContains(t, logs.String(), "exceeds the request width", "the backstop fired on a chunk that was sent as indexes within the width")
	require.NotContains(t, logs.String(), "exceeds embedder max_bytes")
	st := s.vectorForRead("ns", "proj")
	require.NotNil(t, st)
	chunks, err := st.FileChunks("wide.md")
	require.NoError(t, err)
	several := 0
	for _, c := range chunks {
		k := 0
		c.EachWindow(func(document.Window) { k++ })
		if k > 1 {
			several++
		}
	}
	require.Greater(t, several, 0, "the wide chunk was not stored as several windows")
}

// AA §4: the readiness the project reaches is a real one, so the pin above cannot pass on a
// project that indexed nothing. Kept separate because it is a different claim.
//
// RESTATED 2026-09-06. It asserted that the store held the line's PIECES as chunks —
// more than two records for the document. A line is not divided into chunks any more:
// the document is its heading paragraph and the line, whole, and the line's record
// carries several WINDOWS, each within the bound; that is what is asserted.
func TestTheBoundIsABound_TheIndexedProjectHoldsThePiecesOfTheLine(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheBoundIsABound_TheIndexedProjectHoldsThePiecesOfTheLine")()
	e := &askEndpoint{bytesPerToken: 4, maxTokens: 300}
	files := map[string]string{"long.md": longLineDoc("灯台", 24)}
	s, bound := askedStore(t, e, files)
	require.Greater(t, longestLine(files["long.md"]), bound.MaxBytes)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.StartVectorWorker(ctx, 0)
	joinAtCleanup(t, s, cancel)
	wctx, wcancel := context.WithTimeout(ctx, 60*time.Second)
	defer wcancel()
	short, werr := s.WaitVectorReady(wctx, "ns", "proj")
	require.NoError(t, werr)
	require.Zero(t, short, "the pass left %d document(s) out of the index", short)

	// What the counters say, before the store is reached for. A file the endpoint
	// refused leaves no store at all, and "ready and no store" is a much worse
	// description of that than "the file failed to embed".
	_, _, embedded, failed, _, _ := s.VectorCounters()
	require.Zero(t, failed, "the document was refused: its longest line was handed to the endpoint whole")
	require.EqualValues(t, len(files), embedded, "the document was not stored")

	st := s.vectorForRead("ns", "proj")
	require.NotNil(t, st, "the project is ready and has no store")
	chunks, err := st.FileChunks("long.md")
	require.NoError(t, err)
	want := chunking.SplitHeadings(files["long.md"])
	require.Equal(t, len(want), len(chunks),
		"the store holds %d chunks for a document the splitter divides into %d", len(chunks), len(want))
	several := 0
	for i, c := range chunks {
		k := 0
		c.EachWindow(func(w document.Window) {
			k++
			require.LessOrEqual(t, w.Length, bound.MaxBytes, "chunk %d: a stored window is wider than the bound", i)
		})
		if k > 1 {
			several++
		}
	}
	require.Equal(t, 1, several,
		"the line's chunk must be the one record carrying several windows; %d do", several)
}

// AA §4: the excerpt a reader is shown is the CHUNK's own text, read from its byte span.
//
// projectCorpus.chunkText read a chunk's excerpt by LINE. That was the same bytes for every
// chunk that existed before a line could be divided — a chunk was a whole number of lines —
// and it would have shown the second piece of a divided line the text of the first, which is
// a snippet of material the chunk's vector is not of. It reads the byte span now.
//
// RESTATED 2026-09-06. A line is not divided into chunks any more, so the pieces this
// asserted over do not exist; what remains true, and is asserted, is that each chunk's
// excerpt is its own source bytes — the heading paragraph's and the line's — and that the
// prefix a paragraph piece carries in its Text is NOT in its excerpt, since the excerpt is
// read from the span and the prefix is not at that place in the file.
//
// RESTATED AGAIN 2026-09-06, the same day, when the excerpt began to grow
// (document.Chunk.Excerpt; directives/2026-09-06-the-excerpt-lands.md). It asserted that
// the excerpt was a HEAD of the piece's own bytes, through chunkText, which read one span
// and capped it. That is no longer right for a piece under the cap: its excerpt begins
// with its own bytes and then grows into its neighbour, so the relation is that the
// excerpt is a head of the piece's bytes (a piece at the cap) OR the piece's bytes are a
// head of the excerpt (a piece under it). The prefix is still in neither, and the two
// pieces still show different text. It asks the chunk, which is where the excerpt is.
func TestTheBoundIsABound_TheExcerptIsThePiecesOwnText(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheBoundIsABound_TheExcerptIsThePiecesOwnText")()
	doc := longLineDoc("灯台", 24)
	pieces := chunking.SplitHeadings(doc)
	require.Len(t, pieces, 2, "the fixture is a heading paragraph and the line")
	require.True(t, strings.HasPrefix(pieces[1].Text, "# 灯台\n"), "the line's chunk carries the heading prefix in its text")

	// The parts as the store holds them — one window each over the piece's own source
	// bytes — met by one question, so every index is scored and the walk can cross.
	file := document.NewFileRef("long.md")
	one, err := vector.New([]float64{1})
	require.NoError(t, err)
	parts := make([]document.Chunk, len(pieces))
	for i, ch := range pieces {
		c, err := document.NewStoredChunk(file, ch.Ordinal, document.Span{
			StartLine: ch.StartLine, EndLine: ch.EndLine, StartByte: ch.StartByte, EndByte: ch.EndByte,
		}, []document.Window{{Length: ch.EndByte - ch.StartByte, Vec: one}}, "", ch.Closed)
		require.NoError(t, err)
		parts[i], _, err = c.Meets(one)
		require.NoError(t, err)
	}

	seen := map[string]bool{}
	for i, ch := range pieces {
		got := parts[i].Excerpt([]byte(doc), parts, 300)
		require.NotEmpty(t, got, "piece %d has no excerpt", i)
		own := strings.TrimSpace(doc[ch.StartByte:ch.EndByte])
		require.True(t, strings.HasPrefix(own, strings.TrimSuffix(got, "\u2026")) || strings.HasPrefix(got, own),
			"piece %d's excerpt does not begin with its own bytes", i)
		require.False(t, seen[got], "piece %d shows the same text as an earlier piece: the "+
			"excerpt is being read by line and every piece of a divided line looks alike", i)
		seen[got] = true
		if i > 0 {
			require.False(t, strings.HasPrefix(got, "# 灯台"), "the prefix is in the excerpt: it was read from Text, not from the span")
		}
	}
}

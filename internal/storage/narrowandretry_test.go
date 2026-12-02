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
	"strings"
	"sync"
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

// Narrow and retry, without reading the message (2026-09-04, open.md BK).
//
// # What went wrong
//
// `embedNarrowed` ran only when `llm.InputLimitFrom` returned non-nil — a refusal carrying
// `n_prompt_tokens` and `n_ctx`. A backend that refuses any other way had the file DROPPED,
// with no retry at any width: seven of sixty generated documents on 2026-09-04 and one of a
// hundred and thirteen real ones on 2026-09-03, every one refused with a message carrying no
// such fields, none retried. A document's searchability depended on a vendor's JSON.
//
// And the parse could not be got right. Two shapes have been measured from one backend, and
// no measurement establishes that they are its shapes — a version, a build flag or a proxy
// changes them. A rule whose correctness nobody can check is wrong silently.
//
// # What these pin
//
// That the FACT of an error triggers the narrowing, whatever the error looks like; that a
// stated limit is a shortcut and never a gate; that a refusal about something else costs the
// bounded attempts and then fails naming itself; and that the windows a message did not guide
// are the same windows.
//
// They are hermetic — the stand-ins below are the endpoint — and none of them asserts a
// number a real tokenizer produced.

// alwaysRefusingEmbedder answers everything with one error that is not about size. It is the
// cost side of not parsing: this is what an operator with a wrong credential now pays.
//
// The vector worker calls it from its own goroutine, so what it records is behind a mutex —
// the count IS the assertion here and reading it unguarded would be reading a value nobody
// wrote in this goroutine.
type alwaysRefusingEmbedder struct {
	err error

	mu    sync.Mutex
	calls int
	sizes []int
}

func (e *alwaysRefusingEmbedder) Embed(_ context.Context, text string) (*vector.EvaluationVector, error) {
	// item AD's once-per-config probe (probeConfigOnce) calls Embed exactly as a chunk
	// does — but it is not a chunk, and this fixture's calls/sizes are a claim about the
	// FILE's own cost, so the probe is refused the same way without joining that count.
	if isTruncationProbeText(text) {
		return nil, e.err
	}
	e.mu.Lock()
	e.calls++
	e.sizes = append(e.sizes, len(text))
	e.mu.Unlock()
	return nil, e.err
}

func (e *alwaysRefusingEmbedder) stat() (calls int, sizes []int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.calls, append([]int(nil), e.sizes...)
}

// lockedBuffer is a log sink the worker's goroutine writes and the test's goroutine reads.
// slog serialises neither side, so the lock is the test's own.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// TestNarrowAndRetry_TheWidthRuleHalvesAndTakesAHintOnlyWhenItNarrows is `narrowedWidth`
// alone: the pure decision, with no store around it.
//
// The default is the halving, argued from the guarantee rather than measured. A stated limit
// is used when it narrows further than the halving would, and is ignored — never obeyed as a
// refusal to retry — when it is absent, when it is zero, or when its arithmetic does not
// narrow at all.
func TestNarrowAndRetry_TheWidthRuleHalvesAndTakesAHintOnlyWhenItNarrows(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNarrowAndRetry_TheWidthRuleHalvesAndTakesAHintOnlyWhenItNarrows")()
	const width = 5529
	// The hint's own arithmetic: refused × MaxTokens / PromptTokens × margin.
	hinted := func(refused, maxTok, promptTok int) int {
		return int(float64(refused) * float64(maxTok) / float64(promptTok) * maxBytesSafetyMargin)
	}
	for _, c := range []struct {
		name  string
		width int
		hint  *llm.InputTooLarge
		want  int
	}{
		{"no hint at all halves", width, nil, width / 2},
		{"a hint that narrows further is taken",
			width, &llm.InputTooLarge{PromptTokens: 760, MaxTokens: 120}, hinted(width, 120, 760)},
		{"a hint attributed to the text it refused is taken against that length",
			width, &llm.InputTooLarge{PromptTokens: 262, MaxTokens: 120, RefusedBytes: 786},
			hinted(786, 120, 262)},
		{"a hint that would not narrow falls to the halving",
			// Attributed to a text far larger than the current width — which is what a
			// refusal carried over from an earlier, wider attempt looks like — its
			// arithmetic lands above the width and decides nothing.
			width, &llm.InputTooLarge{PromptTokens: 2049, MaxTokens: 2048, RefusedBytes: 20000},
			width / 2},
		{"a hint with no numbers is no hint",
			width, &llm.InputTooLarge{}, width / 2},
		{"a width of one has nothing left to halve", 1, nil, 0},
		{"no bound at all is nothing to narrow from", 0, nil, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			require.Equal(t, c.want, narrowedWidth(c.width, c.hint))
		})
	}
	// And the sequence three attempts walk, from the bound this project derives when an
	// endpoint answers nothing: an eighth, which is llm.inputProbeAttempts' depth.
	w, seq := width, []int{}
	for i := 0; i < vectorNarrowAttempts; i++ {
		w = narrowedWidth(w, nil)
		seq = append(seq, w)
	}
	require.Equal(t, []int{width / 2, width / 4, width / 8}, seq)
	t.Logf("from a bound of %d an unguided narrowing tries %v — an eighth of the bound after "+
		"%d attempts", width, seq, vectorNarrowAttempts)
}

// bareRefusalProject is a project whose one long document the stand-in refuses at the derived
// bound and answers with NO JSON AT ALL, indexed to readiness.
//
// The endpoint's limit is posed so that the FIRST halving is still refused and the second is
// taken — so the fixture asserts something about the loop and not only about its first step.
func bareRefusalProject(t *testing.T) (*FSGitStorage, *limitedEmbedder, map[string]string) {
	t.Helper()
	// maxTokens was 700 until 2026-09-05, posed against a derived bound of 5529, and 250
	// from then against a bound of 2048 (the ceiling replaced the bytes-per-token ratio).
	// The bound is the RESTING width now — 8191, the widest limit the repository documents
	// (2026-09-06, the fallback constant gone) — so the endpoint's limit moves with it to
	// keep the same three-way pose the requires below state: past the bound, past its
	// first halving, inside its second. The document's sections grow with it, so that a
	// section is wider than what the endpoint takes and is refused at all.
	e := &limitedEmbedder{maxTokens: 1000, bytesPerToken: 3, dims: 8, bare: true}
	files := map[string]string{
		"long.md":  oversizedDoc("alpha", 3, 60, 70),
		"short.md": "# Short\n\nA document the endpoint takes whole.\n",
	}
	s := narrowStore(t, e, files)

	bound := s.vectorMaxBytes()
	takes := e.maxTokens * e.bytesPerToken
	require.Greater(t, bound, takes,
		"the fixture is not posed: the derived bound (%d) already fits this endpoint (%d bytes)",
		bound, takes)
	require.Greater(t, bound/2, takes,
		"the fixture is not posed: the FIRST halving (%d) already fits this endpoint (%d bytes), "+
			"so nothing here says anything about the attempts after the first", bound/2, takes)
	require.LessOrEqual(t, bound/4, takes,
		"the fixture is not posed: a quarter of the bound (%d) is still past this endpoint (%d "+
			"bytes), so the file cannot index within %d attempts", bound/4, takes, vectorNarrowAttempts)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	s.StartVectorWorker(ctx, 0)
	joinAtCleanup(t, s, cancel)
	wctx, wcancel := context.WithTimeout(ctx, 60*time.Second)
	defer wcancel()
	short, werr := s.WaitVectorReady(wctx, "ns", "proj")
	require.NoError(t, werr)
	require.Zero(t, short, "the index is short %d document(s): a file the endpoint refused with "+
		"no JSON at all was not retried at a narrower width", short)
	return s, e, files
}

// TestNarrowAndRetry_ARefusalWithNoFieldsAtAllStillNarrowsAndIndexes is §5's first pin and
// the case the product dropped: a bare error, no JSON, nothing to parse — and the file
// narrows, retries and indexes.
func TestNarrowAndRetry_ARefusalWithNoFieldsAtAllStillNarrowsAndIndexes(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNarrowAndRetry_ARefusalWithNoFieldsAtAllStillNarrowsAndIndexes")()
	s, e, files := bareRefusalProject(t)

	// The refusal really did state nothing: the production reader finds no limit in it.
	_, err := e.Embed(context.Background(), strings.Repeat("x", s.vectorMaxBytes()))
	require.Error(t, err)
	require.Nil(t, llm.InputLimitFrom(err),
		"this stand-in states a limit after all, so the pin would pass on the old rule too")
	require.NotContains(t, err.Error(), "{",
		"this stand-in answers with JSON, and §5's first pin is the case with none")

	_, _, embedded, failed, _, _ := s.VectorCounters()
	assert.EqualValues(t, len(files), embedded, "not every file was stored")
	assert.Zero(t, failed, "a file failed although a narrower width was inside what the "+
		"endpoint takes")

	st := s.vectorForRead("ns", "proj")
	require.NotNil(t, st)
	stored, err := st.FilePaths()
	require.NoError(t, err)
	for p := range files {
		assert.Contains(t, stored, p, "%s is not in the index", p)
	}
	// Every text it accepted was inside what it takes, and it was reached by halving: the
	// widest accepted text is past a quarter of the bound and inside a half of it.
	widest := 0
	for _, n := range e.sizes {
		if n > widest {
			widest = n
		}
	}
	require.NotZero(t, widest)
	assert.LessOrEqual(t, e.tokens(strings.Repeat("x", widest)), e.maxTokens,
		"the endpoint accepted %d bytes, which is past the limit it enforces", widest)
	t.Logf("derived bound %d, endpoint takes ~%d bytes; refused %d of %d requests and then "+
		"stored both files, widest accepted %d bytes", s.vectorMaxBytes(),
		e.maxTokens*e.bytesPerToken, e.refused, e.calls, widest)
}

// TestNarrowAndRetry_TheWindowsOfAnUnguidedNarrowingAreTheSameWindows is §5's fourth pin: a
// narrowing no message guided produces the same window structure as one a refusal supplied a
// width for — several windows per refused chunk, covering it from first byte to last, and the
// properties the index rule promises.
//
// RESTATED 2026-09-06. It used to read the width off the widest stored window, take the
// stride as half of it, and check the arithmetic guarantee — a passage of W − S + 1 bytes
// at every offset lies in some window. An index is cut at a sentence now
// (reports/progress/2026-09-06-a-chunk-is-a-paragraph.md §3, §3a), so it reads the STORED
// spans and checks the sentence properties over the chunk's own text: every index ends at
// a sentence boundary unless its last sentence is wider than the width (P3), and every pair
// of adjacent sentences that fits the width is whole in some index (P2). The stride is not
// computed anywhere in this file any more.
func TestNarrowAndRetry_TheWindowsOfAnUnguidedNarrowingAreTheSameWindows(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNarrowAndRetry_TheWindowsOfAnUnguidedNarrowingAreTheSameWindows")()
	s, e, files := bareRefusalProject(t)
	st := s.vectorForRead("ns", "proj")
	require.NotNil(t, st)

	got, err := st.FileChunks("long.md")
	require.NoError(t, err)
	require.NotEmpty(t, got)
	several := 0
	for i, c := range got {
		var ws []document.Window
		c.EachWindow(func(w document.Window) { ws = append(ws, w) })
		require.NotEmpty(t, ws)
		span := c.Span().EndByte - c.Span().StartByte
		require.Equal(t, 0, ws[0].Offset, "chunk %d's first window does not start where the chunk does", i)
		last := ws[len(ws)-1]
		require.Equal(t, span, last.Offset+last.Length, "chunk %d's last window does not end where the chunk does", i)
		if len(ws) == 1 {
			continue
		}
		several++
		// The width, read off the windows themselves rather than assumed: the widest
		// window is at most the width the narrowing settled on, and every window is within
		// what the endpoint takes.
		width := 0
		for _, w := range ws {
			if w.Length > width {
				width = w.Length
			}
		}
		require.LessOrEqual(t, width, e.maxTokens*e.bytesPerToken, "chunk %d: a stored window is wider than the endpoint takes", i)
		// The chunk's own text — its source span; these chunks carry no heading prefix, so
		// the stored offsets are offsets into it — and its sentences by the rule's own
		// predicate.
		text := files["long.md"][c.Span().StartByte:c.Span().EndByte]
		sents := chunking.Sentences(text)
		ends := map[int]bool{}
		for _, sn := range sents {
			ends[sn.End()] = true
		}
		held := func(start, end int) bool {
			for _, w := range ws {
				if w.Offset <= start && end <= w.Offset+w.Length {
					return true
				}
			}
			return false
		}
		for j, w := range ws {
			require.Truef(t, ends[w.Offset+w.Length] || w.Length >= width,
				"chunk %d: window %d ends at %d, which is not a sentence boundary; the windows are %v", i, j, w.Offset+w.Length, ws)
		}
		for j, sn := range sents {
			if sn.Len <= width {
				require.Truef(t, held(sn.Off, sn.End()), "chunk %d: P1: sentence %d is in no window", i, j)
			}
			if j > 0 && sents[j-1].Len+sn.Len <= width {
				require.Truef(t, held(sents[j-1].Off, sn.End()), "chunk %d: P2: sentences %d and %d are whole in no window", i, j-1, j)
			}
		}
	}
	require.Greater(t, several, 0,
		"no chunk carries several windows: the narrowing produced nothing to assert over")
	t.Logf("long.md: %d chunks, %d of them carrying several windows, from a narrowing no "+
		"message guided; the endpoint refused %d of %d requests", len(got), several, e.refused, e.calls)
}

// TestNarrowAndRetry_TheWinningWindowOfAnUnguidedNarrowingReachesR is the rest of §5's fourth
// pin: a non-zero `WindowOffset` on a row, from windows no refusal named a width for.
func TestNarrowAndRetry_TheWinningWindowOfAnUnguidedNarrowingReachesR(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNarrowAndRetry_TheWinningWindowOfAnUnguidedNarrowingReachesR")()
	s, e, _ := bareRefusalProject(t)
	ctx := context.Background()
	past := 0
	for _, query := range []string{"alpha7", "alpha12 alpha13", "Section alpha-2", "alpha30 alpha31 alpha32", "alpha1"} {
		res, err := s.SearchFilesHybrid(ctx, "ns", "proj", query, "both", 10, "", "")
		require.NoError(t, err)
		require.False(t, res.Degraded, "%s: %s", query, res.Notice)
		for _, m := range res.Matches {
			if m.WindowOffset != nil && *m.WindowOffset > 0 {
				past++
			}
		}
	}
	require.Greater(t, past, 0,
		"no row carried a window offset past 0, so nothing here says the winning window of an "+
			"unguided narrowing reaches the reader")
	t.Logf("%d row(s) across five queries carry a non-zero window offset; the endpoint refused "+
		"%d of %d requests and never said why", past, e.refused, e.calls)
}

// TestNarrowAndRetry_AStatedLimitIsTakenAtTheFirstRetryRatherThanAHalving is §5's second
// pin: an endpoint that DOES state its limit behaves as it did — the first retry is at the
// width its own arithmetic gives, which here is far narrower than a halving. That is the
// whole value of keeping the hint, and it is all the hint does.
//
// The document is ONE chunk and ONE index on purpose, so that the second request the
// endpoint sees is the first RETRY and not the next text of the first pass. It was 40
// lines until 2026-09-05, when the derived bound fell from 5529 to 2048 and 40 lines
// became three chunks. It carried a heading until 2026-09-06, when a document of one
// section began to be divided at its paragraphs and the heading became a paragraph of
// its own — a second request; it is one paragraph with no heading now. The require below
// is what says the fixture is posed.
func TestNarrowAndRetry_AStatedLimitIsTakenAtTheFirstRetryRatherThanAHalving(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNarrowAndRetry_AStatedLimitIsTakenAtTheFirstRetryRatherThanAHalving")()
	e := &limitedEmbedder{maxTokens: 120, bytesPerToken: 3, dims: 8}
	var body strings.Builder
	for l := 0; l < 30; l++ {
		body.WriteString(strings.Repeat(fmt.Sprintf("alpha%d ", l), 7))
		body.WriteString("\n")
	}
	files := map[string]string{"a.md": body.String()}
	s := narrowStore(t, e, files)
	bound := s.vectorMaxBytes()
	_, sent := chunkWindows(chunking.SplitHeadings(files["a.md"]), bound)
	require.Len(t, sent, 1,
		"the fixture is not posed: the document is more than one index at the bound, so the "+
			"second request is the first pass's and not the first retry")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.StartVectorWorker(ctx, 0)
	joinAtCleanup(t, s, cancel)
	wctx, wcancel := context.WithTimeout(ctx, 60*time.Second)
	defer wcancel()
	short, werr := s.WaitVectorReady(wctx, "ns", "proj")
	require.NoError(t, werr)
	require.Zero(t, short)
	_, _, embedded, failed, _, _ := s.VectorCounters()
	require.EqualValues(t, 1, embedded)
	require.Zero(t, failed)

	require.Greater(t, len(e.tried), 1)
	refused, first := e.tried[0], e.tried[1]
	require.Greater(t, e.tokens(strings.Repeat("x", refused)), e.maxTokens,
		"the fixture is not posed: the first request was not refused")
	assert.Less(t, first, bound/2,
		"the first retry was at %d bytes, which a halving of the bound (%d) would have reached "+
			"anyway: the endpoint's stated limit did not shorten the first retry", first, bound/2)
	t.Logf("bound %d; the endpoint refused one chunk of %d bytes, a halving would have retried "+
		"at %d and the endpoint's own ratio retried at %d; %d of %d requests refused",
		bound, refused, bound/2, first, e.refused, e.calls)
}

// TestNarrowAndRetry_ARescuedFilesSuccessLineNamesTheRefusal is open.md item CG's pin. A file
// the endpoint refused and the narrowing then rescued used to log success with no trace of
// what the endpoint said — an operator's only route to the refusal's own words was to make the
// file FAIL outright. The success line now carries `cause`, the same error the failure path
// already quoted.
func TestNarrowAndRetry_ARescuedFilesSuccessLineNamesTheRefusal(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNarrowAndRetry_ARescuedFilesSuccessLineNamesTheRefusal")()
	e := &limitedEmbedder{maxTokens: 1000, bytesPerToken: 3, dims: 8, silent: true}
	files := map[string]string{"long.md": oversizedDoc("alpha", 3, 60, 70)}
	s := narrowStore(t, e, files)

	logs := &lockedBuffer{}
	s.SetLogger(slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.StartVectorWorker(ctx, 0)
	joinAtCleanup(t, s, cancel)
	wctx, wcancel := context.WithTimeout(ctx, 60*time.Second)
	defer wcancel()
	short, werr := s.WaitVectorReady(wctx, "ns", "proj")
	require.NoError(t, werr)
	require.Zero(t, short, "the file was not rescued: this pin needs the success path")

	require.Eventually(t, func() bool {
		return strings.Contains(logs.String(), "was embedded as windows at a narrower width") &&
			strings.Contains(logs.String(), "server_error")
	}, 30*time.Second, 10*time.Millisecond,
		"the rescued file's success line does not name the endpoint's own refusal: %s", logs.String())
}

// TestNarrowAndRetry_ARefusalThatIsNotAboutSizeCostsTheAttemptsAndNamesItself is §5's third
// pin, and it is the PRICE of not parsing rather than a benefit of it: an endpoint refusing
// for a reason no width can fix is asked once and then `vectorNarrowAttempts` more times, and
// then the file fails with the endpoint's own error in front of the operator.
func TestNarrowAndRetry_ARefusalThatIsNotAboutSizeCostsTheAttemptsAndNamesItself(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNarrowAndRetry_ARefusalThatIsNotAboutSizeCostsTheAttemptsAndNamesItself")()
	const credential = "401 Unauthorized: incorrect api key provided"
	e := &alwaysRefusingEmbedder{err: fmt.Errorf(`POST "/v1/embeddings": %s`, credential)}
	files := map[string]string{"a.md": "# A\n\nOne short section, one chunk, so the count is the rule's own.\n"}

	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	for p, c := range files {
		_, err := s.WriteFileVersioned("ns", "proj", p, c, "")
		require.NoError(t, err)
	}
	require.True(t, s.WaitForWAL(WALDrainCeiling))
	logs := &lockedBuffer{}
	s.SetLogger(slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	s.SetVectorConfig(&VectorIndexConfig{Embedder: e, Model: "refusing", Dimensions: 8})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.StartVectorWorker(ctx, 0)
	joinAtCleanup(t, s, cancel)
	waitForVectorProcessed(t, s, 1)

	_, _, embedded, failed, _, _ := s.VectorCounters()
	assert.Zero(t, embedded)
	assert.EqualValues(t, 1, failed, "the file did not fail against an endpoint that refuses everything")

	// What the operator sees is the endpoint's own error, not a width. The sweep logs it
	// AFTER the counter it bumps, so this is waited for rather than read once.
	require.Eventually(t, func() bool { return strings.Contains(logs.String(), credential) },
		30*time.Second, 10*time.Millisecond,
		"the failure never named what the endpoint actually said; the log holds %q", logs.String())

	// The cost, exactly: the file is one chunk short enough to be one window at every
	// width, so it is one request and then one per attempt. Nothing loops.
	calls, sizes := e.stat()
	assert.Equal(t, 1+vectorNarrowAttempts, calls,
		"a file the endpoint will never take cost %d requests; the attempts are bounded at %d",
		calls, vectorNarrowAttempts)
	t.Logf("one chunk against an endpoint refusing for the credential: %d requests at sizes %v, "+
		"then a failure naming %q", calls, sizes, credential)
}

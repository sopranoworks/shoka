package librariansrc_test

// WHERE THE WAITS IN THIS FILE COME FROM.
//
// DERIVED from the campaign, not from a request. This is an OPT-IN DIAGNOSTIC: no scope runs
// it, it is started by hand with its own build tag or -run pattern, and what it drives is a
// live model over many trials rather than one call. So its budget is the product of two
// things the file itself states — how many trials it runs, and what one trial is bounded by,
// which is `librarian.request_timeout` (pkg/librarian/livecfg's DefaultRequestTimeout, 90 s
// by default, derived from the caller's patience). A budget of hours here is that product and
// not a ceiling anybody chose in the abstract.
//
// It is also the one class of wait in this tree that nothing else can bound: manifest's
// *Stopping* forbids cutting a live run short to find out how long it needed, and an operator
// who started a nine-hour sweep by hand is the only party entitled to end it.

// Does a chunk's several windows differ enough, on REAL PROSE, for the maximum to choose
// between them? (2026-09-04, "the windows on real prose".)
//
// # What this is for
//
// `12edd410` embeds a chunk the endpoint refuses as OVERLAPPING WINDOWS and scores the chunk
// by the best of them (`document.Chunk.Meets`). The rule has run once on real material — a
// generated corpus whose density came from a punctuation run — and there the windows of one
// chunk scored within 0.068 of each other, too alike for a maximum to choose between, so no
// non-first window has ever won and no answer row has ever carried a non-zero
// `WindowOffset` (`open.md` BO). Prose containing a paragraph long enough to fill a chunk is
// the other kind of material: its parts say different things, so an offset inside the chunk
// PREDICTS which window ought to win, and the maximum then has a prediction to be checked
// against rather than an observation to be reported.
//
// # The material is not here, is not named, and is never reproduced
//
// It is one file the operator puts at one fixed place — `os.TempDir()` joined with
// `shoka-longline/source.txt`, resolved and never spelt out, the way `libbench.DatasetCached`
// resolves the benchmark cache. Nothing fetches it, nothing copies it into the tree, and this
// test knows nothing about its contents beyond "UTF-8 text laid out for print".
//
// **Nothing of the text is recorded anywhere** — not in this file, not in a log line, not in
// a failure message. What is recorded is counts, byte offsets, lengths, cosines and ranks. A
// query is a SUBSTRING of the material taken at a computed offset; it is used at run time and
// never printed. `scripts/dev/README.md` says what property a file there must have and
// nothing about where to find one.
//
// # Absent, it fails; it does not skip
//
// `livegate.Unmet` is the ladder's own terms: it fails naming the directory it looked in, the
// filename it wanted and the property the file must have, and an operator who declared
// `SHOKA_GATE_ALLOW_SKIP` gets a skip that still says what went unchecked. Nothing here sets
// that variable. The same rung refuses a file that is PRESENT and does not pose the
// condition, by number — material that cannot produce a window measures nothing, and a green
// over it would be a green of nothing.
//
// # Nothing is instrumented
//
// No production file is touched. Every number is read from a place the product already
// exposes: the requests and the refusals, from an embedder wrapper this test installs which
// delegates every method — Submit included, so the shipped llm.Dispatcher batching is what
// runs; `K` and the windows, from the index as stored, opened after the store is closed; the
// window that won, from `R`'s own `WindowOffset`; and the per-window cosines, recomputed here
// from the stored vectors and printed beside the path's own `Similarity`, which is the number
// they must agree with.
//
// It is a `_diag_test.go`, so `scripts/ci/go-test.sh` does not select it and it is no ladder
// row: it is an investigation an operator starts by putting a file somewhere.

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/chunking"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/internal/storage/storagetest"
	"github.com/sopranoworks/shoka/internal/storage/vectorindex"
	"github.com/sopranoworks/shoka/pkg/document"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/livecfg"
	"github.com/sopranoworks/shoka/pkg/librarian/livegate"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/search"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// longlineDir and longlineFile are the one place and the one name. They are joined onto
// os.TempDir() and never written out: `$TMPDIR` decides where that is, and on a machine that
// names none it is what the standard library answers there.
const (
	longlineDir  = "shoka-longline"
	longlineFile = "source.txt"
)

func longlineSource() string { return filepath.Join(os.TempDir(), longlineDir, longlineFile) }

// longlineProperty is what a file there must have, in one sentence, so the failure message
// and this test's own checks cannot drift apart.
const longlineProperty = "UTF-8 text laid out for print — paragraphs separated by blank lines, " +
	"hard-wrapped inside a paragraph — holding at least one paragraph longer than the chunk bound " +
	"the configured embedder derives, dense enough in tokens that the endpoint refuses a chunk cut " +
	"from it"

// longlineParagraphs is §1a: the unit is a paragraph, not a line.
//
// A file laid out for print wraps one sentence over several lines at a typesetter's column
// width, so the longest LINE says nothing about the longest sentence, and feeding the file as
// it stands gives chunking.SplitHeadings a newline every seventy bytes to divide at — which
// is why nothing would ever exceed the bound. A run of non-empty lines up to a blank line is
// therefore read as one block and JOINED.
//
// The newlines inside a paragraph are joined with a SINGLE SPACE. A hard wrap in print stands
// for the space between two words, so a space is what it is: joining with nothing would fuse
// the words either side, and joining with a newline would leave the splitter exactly the break
// this exists to remove. Each line is trimmed first, because leading spaces are indentation.
//
// A BOM and CRLF endings are layout too and both go before anything is counted: a UTF-8 BOM
// is not a character of the text and a carriage return is not a word separator.
//
// This is a transformation of LAYOUT and not of content. The joined text is what the corpus
// holds and what is measured; it is never recorded.
func longlineParagraphs(raw []byte) []string {
	text := strings.TrimPrefix(string(raw), "\ufeff")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	var out, block []string
	flush := func() {
		if len(block) > 0 {
			out = append(out, strings.Join(block, " "))
			block = nil
		}
	}
	for _, line := range strings.Split(text, "\n") {
		if line = strings.TrimSpace(line); line == "" {
			flush()
			continue
		}
		block = append(block, line)
	}
	flush()
	return out
}

// longlineRequest is one request this test's wrapper saw leave for the endpoint: how many
// texts it carried, their byte lengths, and what came back.
type longlineRequest struct {
	kind  string
	sizes []int
	err   error
}

// longlineCounting wraps the embedder the store would have had. Every method DELEGATES, so
// what is asked of the endpoint is unchanged and the store still takes the llm.Dispatcher
// path; the only addition is a record of each request and its outcome. That record is where
// the widths, the refusals and the cost come from, and it is why no production file needs a
// seam.
type longlineCounting struct {
	inner llm.Embedder

	mu   sync.Mutex
	reqs []longlineRequest
}

func (e *longlineCounting) record(kind string, sizes []int, err error) {
	e.mu.Lock()
	e.reqs = append(e.reqs, longlineRequest{kind: kind, sizes: sizes, err: err})
	e.mu.Unlock()
}

func (e *longlineCounting) all() []longlineRequest {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]longlineRequest(nil), e.reqs...)
}

func (e *longlineCounting) reset() {
	e.mu.Lock()
	e.reqs = nil
	e.mu.Unlock()
}

func (e *longlineCounting) Embed(ctx context.Context, text string) (*vector.EvaluationVector, error) {
	v, err := e.inner.Embed(ctx, text)
	e.record("single", []int{len(text)}, err)
	return v, err
}

func (e *longlineCounting) EmbedBatch(ctx context.Context, texts []string) ([]*vector.EvaluationVector, error) {
	b, ok := e.inner.(llm.BatchEmbedder)
	if !ok {
		return nil, fmt.Errorf("the configured embedder does not batch")
	}
	v, err := b.EmbedBatch(ctx, texts)
	e.record("batch", longlineSizes(texts), err)
	return v, err
}

func (e *longlineCounting) Submit(ctx context.Context, texts []string) llm.Pending {
	d, ok := e.inner.(llm.Dispatcher)
	if !ok {
		return llm.Resolved(nil, fmt.Errorf("the configured embedder does not dispatch"))
	}
	h := d.Submit(ctx, texts)
	return &longlineHandle{Pending: h, owner: e, sizes: longlineSizes(texts)}
}

// longlineHandle records a dispatched request when its outcome arrives, which is the only
// moment its error exists. It adds nothing to the handle's behaviour.
type longlineHandle struct {
	llm.Pending
	owner *longlineCounting
	sizes []int
	once  sync.Once
}

func (h *longlineHandle) Resolve(ctx context.Context) ([]*vector.EvaluationVector, error) {
	v, err := h.Pending.Resolve(ctx)
	h.once.Do(func() { h.owner.record("submit", h.sizes, err) })
	return v, err
}

// StatedInputCapacity and ProbeInputCapacity are forwarded because the store's bound ladder
// asks for them through an OPTIONAL interface (llm.InputCapacityAsker), and a wrapper that
// did not carry them would silently drop the ladder to its blind fallback: measured on the
// first run of this test, which reported `source=fallback` where the shipped embedder gives
// `source=accepted`. A wrapper must forward every interface the value it wraps satisfies, or
// it is not the same value.
func (e *longlineCounting) StatedInputCapacity(ctx context.Context) llm.InputCapacity {
	a, ok := e.inner.(llm.InputCapacityAsker)
	if !ok {
		return llm.InputCapacity{}
	}
	return a.StatedInputCapacity(ctx)
}

func (e *longlineCounting) ProbeInputCapacity(ctx context.Context, probeBytes int) llm.InputCapacity {
	a, ok := e.inner.(llm.InputCapacityAsker)
	if !ok {
		return llm.InputCapacity{}
	}
	return a.ProbeInputCapacity(ctx, probeBytes)
}

func longlineSizes(texts []string) []int {
	out := make([]int, len(texts))
	for i, t := range texts {
		out[i] = len(t)
	}
	return out
}

// longlineWatch keeps the store's own lines about the bound and the narrowing, and every
// WARN. It records no text of the material: the store never logs a chunk's contents.
type longlineWatch struct {
	faults slog.Handler

	mu        sync.Mutex
	boundLine string
	narrowed  []string
	warns     []string
	width     int
}

func (w *longlineWatch) Enabled(context.Context, slog.Level) bool { return true }

func (w *longlineWatch) Handle(ctx context.Context, r slog.Record) error {
	line := r.Message
	r.Attrs(func(a slog.Attr) bool {
		line += fmt.Sprintf("  %s=%v", a.Key, a.Value.Any())
		return true
	})
	switch {
	case strings.HasPrefix(r.Message, "vector index: the embedder's input bound"):
		w.mu.Lock()
		w.boundLine = line
		w.mu.Unlock()
	case strings.HasPrefix(r.Message, "vector index: a file the endpoint refused"):
		got := 0
		r.Attrs(func(a slog.Attr) bool {
			if a.Key == "width" {
				got = int(a.Value.Int64())
			}
			return true
		})
		w.mu.Lock()
		w.narrowed = append(w.narrowed, line)
		if got > 0 {
			w.width = got
		}
		w.mu.Unlock()
	default:
		if r.Level >= slog.LevelWarn {
			w.mu.Lock()
			w.warns = append(w.warns, line)
			w.mu.Unlock()
			return w.faults.Handle(ctx, r)
		}
	}
	return nil
}

func (w *longlineWatch) WithAttrs([]slog.Attr) slog.Handler { return w }
func (w *longlineWatch) WithGroup(string) slog.Handler      { return w }

// narrowWidth is the width the store logged when a narrowing succeeded — the store's own
// number, taken from its own line, and 0 when nothing was narrowed.
func (w *longlineWatch) narrowWidth() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.width
}

func (w *longlineWatch) read() (bound string, narrowed, warns []string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.boundLine, append([]string(nil), w.narrowed...), append([]string(nil), w.warns...)
}

// The OFFLINE prediction of a chunk's windows is chunking.Indexes itself — the store's
// rule, exported — and not a restatement of it. RESTATED 2026-09-06: until then this file
// restated the half-width stride three times (longlineWindowsOf, and the stride and the
// guarantee computed in §2), and every one of those became false when an index began to
// be cut at a sentence (reports/progress/2026-09-06-a-chunk-is-a-paragraph.md §3a). Nothing
// the prediction computes is used as a result: every window reported after the build is
// read from the index as stored, and the prediction exists so §1's verification can say
// how many windows a chunk WILL produce before anything is sent.

// longlineAt is a rune-aligned slice of length about want, starting at or after off. A
// substring cut mid-rune is not text, and the same rule the splitter's last resort applies
// (chunking, TestAnIndivisibleRuneIsNeverCut) applies to a query.
func longlineAt(s string, off, want int) (start, length int) {
	for off > 0 && off < len(s) && !utf8.RuneStart(s[off]) {
		off++
	}
	end := off + want
	if end > len(s) {
		end = len(s)
	}
	for end > off && end < len(s) && !utf8.RuneStart(s[end]) {
		end--
	}
	return off, end - off
}

func TestLongLineWindowsOnRealProse(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLongLineWindowsOnRealProse")()
	const unchecked = "whether a chunk's several windows differ enough on real prose for the " +
		"maximum over them to choose a window other than the first"

	// --- §0/§1: the material, and what it must be ------------------------------------
	path := longlineSource()
	raw, rerr := os.ReadFile(path)
	if rerr != nil {
		livegate.Unmet(t, fmt.Sprintf(
			"no readable file at %s (looked in the directory %s for the file %q): %v. It must be: %s",
			path, filepath.Dir(path), longlineFile, rerr, longlineProperty), unchecked)
		return
	}
	if !utf8.Valid(raw) {
		livegate.Unmet(t, fmt.Sprintf("the file at %s is not valid UTF-8. It must be: %s",
			path, longlineProperty), unchecked)
		return
	}
	longlineRun(t, raw, path, unchecked)
}

// longlineRun is the measurement itself, over ONE piece of material.
//
// It is separated from the test above for one reason: the half of it that follows a REFUSAL
// — the build, `K`, the windows, the queries and the cosines — runs only when the material
// poses the condition, and material that poses it is not something this repository may
// carry. So the entry point reads the one fixed path and this does the work, and an
// instrument can drive the same lines over material that does refuse in order to show that
// they run. Nothing in the committed tree calls it with anything but the file at that path.
func longlineRun(t *testing.T, raw []byte, path, unchecked string) {
	t.Helper()
	paras := longlineParagraphs(raw)
	require.NotEmpty(t, paras, "the file at %s holds no paragraph at all", path)

	longest, longestAt := 0, -1
	total := 0
	for i, p := range paras {
		total += len(p)
		if len(p) > longest {
			longest, longestAt = len(p), i
		}
	}
	t.Logf("§1 THE MATERIAL, in counts alone")
	t.Logf("    resolved path: %s  (os.TempDir()=%s)", path, os.TempDir())
	t.Logf("    file: %d bytes; paragraphs: %d; joined text: %d bytes", len(raw), len(paras), total)
	t.Logf("    longest paragraph: %d bytes, at paragraph index %d", longest, longestAt)

	// --- the bound the configured endpoint gives -------------------------------------
	bcfg, source := testEmbedderBackend(t, unchecked)
	require.NotEmpty(t, bcfg.RerankURL,
		"%s names no rerank_url, so there is no judge and nothing is substituted", source)
	t.Logf("    test configuration %s: provider=%s base_url=%s embed_model=%s rerank_url=%s rerank_model=%q",
		source, bcfg.Provider, bcfg.BaseURL, bcfg.EmbedModel, bcfg.RerankURL, bcfg.RerankModel)

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Minute)
	defer cancel()

	built, eerr := llm.NewEmbedder(llm.LLMConfig{
		Provider: bcfg.EmbedderProvider(), BaseURL: bcfg.EmbedderBaseURL(), Model: bcfg.EmbedModel})
	require.NoError(t, eerr)
	counting := &longlineCounting{inner: built}
	if _, probeErr := counting.Embed(ctx, "probe"); probeErr != nil {
		t.Fatalf("STOP (never.md, Stopping): the embedder %q at %s did not answer a one-word "+
			"embedding: %v", bcfg.EmbedModel, livecfg.Origin(bcfg.BaseURL), probeErr)
	}

	const ns, proj = "longline", "source"
	watch := &longlineWatch{faults: slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})}
	baseDir := t.TempDir()
	s, serr := storage.NewFSGitStorage(baseDir)
	require.NoError(t, serr)
	closed := false
	t.Cleanup(func() {
		if !closed {
			s.Close()
		}
	})
	s.SetLogger(slog.New(watch))
	// The shipped configuration: MaxInputTokens is UNSET. The bound is the one the store
	// derives for itself, and the condition is in the material or it is nowhere.
	s.SetVectorConfig(&storage.VectorIndexConfig{
		Embedder: counting, Model: bcfg.EmbedModel, Provider: bcfg.EmbedderProvider(), BaseURL: bcfg.EmbedderBaseURL()})
	bound := s.VectorStatus().MaxBytes
	require.Positive(t, bound, "the store derived no chunk bound")
	boundLine, _, _ := watch.read()
	t.Logf("    STORE %s", boundLine)

	// --- §1b: the property, verified offline, in counts alone ------------------------
	overBound := 0
	for _, p := range paras {
		if len(p) > bound {
			overBound++
		}
	}
	chunksTotal, atBudget := 0, 0
	type budgetChunk struct {
		para, ordinal, bytes, words int
	}
	var budget []budgetChunk
	for i, p := range paras {
		// The document is the paragraph with its final newline — exactly what is written
		// below — so the offline division and the store's are of the same bytes. Since
		// 2026-09-06 a paragraph is one chunk whatever its length, and "at the budget"
		// means wider than the bound: a chunk the rule embeds as several indexes.
		for _, ch := range chunking.SplitHeadings(p + "\n") {
			chunksTotal++
			if len(ch.Text) > bound {
				atBudget++
				budget = append(budget, budgetChunk{i, ch.Ordinal, len(ch.Text), len(strings.Fields(ch.Text))})
			}
		}
	}
	t.Logf("§1 THE PROPERTY, at the bound the endpoint gave (%d bytes)", bound)
	t.Logf("    paragraphs longer than the bound: %d of %d  — the splitter must divide inside each",
		overBound, len(paras))
	t.Logf("    chunks over the whole file: %d; at the full budget (within 10%%): %d", chunksTotal, atBudget)
	if overBound == 0 || atBudget == 0 {
		livegate.Unmet(t, fmt.Sprintf(
			"the file at %s has %d paragraph(s) longer than the bound %d and %d chunk(s) at the full "+
				"budget, so the splitter never divides inside a paragraph and no chunk can be refused. "+
				"It must be: %s", path, overBound, bound, atBudget, longlineProperty), unchecked)
		return
	}
	// What a chunk WOULD produce if it were refused, from the rule's own arithmetic — the
	// widths a refusal reaches are half the bound, then a quarter, then an eighth.
	widest := budget[0]
	for _, b := range budget {
		if b.bytes > widest.bytes {
			widest = b
		}
	}
	t.Logf("    the widest full-budget chunk: paragraph %d ordinal %d, %d bytes, %d words",
		widest.para, widest.ordinal, widest.bytes, widest.words)
	widestText := ""
	widestSpan := [2]int{}
	for _, ch := range chunking.SplitHeadings(paras[widest.para] + "\n") {
		if ch.Ordinal == widest.ordinal {
			widestText, widestSpan = ch.Text, [2]int{ch.StartByte, ch.EndByte}
		}
	}
	require.Len(t, []byte(widestText), widest.bytes)
	for _, w := range []int{bound / 2, bound / 4, bound / 8} {
		t.Logf("        at width %d it would carry %d windows", w, len(chunking.Indexes(widestText, w)))
	}
	// The token count is the ONE half of the property offline arithmetic cannot settle. A
	// word-piece tokeniser emits at least one token per whitespace-separated word and at most
	// one per byte, so the interval is [words, bytes] and a plausible context sits inside it.
	// The endpoint is asked directly, once, before anything is built.
	t.Logf("    its token count lies in [%d, %d] — at least one token per word, at most one per byte — "+
		"so offline arithmetic cannot say whether a plausible context is exceeded; the endpoint is asked",
		widest.words, widest.bytes)
	counting.reset()
	_, denseErr := counting.Embed(ctx, widestText)
	t.Logf("    the endpoint, asked for that one chunk of %d bytes: err=%v", widest.bytes, denseErr)
	if denseErr == nil {
		// §3 asks what material would settle it, and that is answerable by measurement
		// rather than by arithmetic: ask the endpoint for LONGER stretches of this same
		// prose until it refuses one, and the refusal states the token count of what it
		// refused. That is this material's own density, from the endpoint, and it says how
		// much denser a text would have to be for a chunk at the bound to be refused at
		// all. It costs one request per step and stops at the first refusal.
		//
		// The stretch is consecutive paragraphs joined the way §1a joins lines, so it is
		// the same prose and not a second kind of material.
		longRun := strings.Join(paras[widest.para:], " ")
		t.Logf("    §3 what would settle it, measured: the same prose at increasing lengths")
		for _, mult := range []int{2, 4, 8, 16} {
			want := bound * mult
			if want > len(longRun) {
				want = len(longRun)
			}
			_, ln := longlineAt(longRun, 0, want)
			_, lerr := counting.Embed(ctx, longRun[:ln])
			t.Logf("        %6d bytes (%d x the bound): err=%v", ln, mult, lerr)
			if lerr != nil {
				break
			}
			if ln == len(longRun) {
				break
			}
		}
		livegate.Unmet(t, fmt.Sprintf(
			"the file at %s poses half the condition and not the other half: %d of %d paragraphs are "+
				"longer than the bound %d and %d chunks reach the full budget, but the endpoint ACCEPTED "+
				"the widest of them (%d bytes, %d words) — so no chunk is refused, nothing is narrowed, "+
				"and no chunk carries several windows. It must be: %s",
			path, overBound, len(paras), bound, atBudget, widest.bytes, widest.words, longlineProperty), unchecked)
		return
	}
	t.Logf("    the endpoint REFUSED it, so the condition is posed; llm.InputLimitFrom: %v",
		llm.InputLimitFrom(denseErr) != nil)

	// --- the corpus: the file, laid out one paragraph per document -------------------
	//
	// The paragraph is the unit §1a establishes, so it is also the document: that gives the
	// corpus as many candidates as the file has paragraphs — a ranking with something to
	// order — and it puts each over-bound paragraph in a document of its own, so a chunk cut
	// inside one is a chunk of that document. Nothing else is in the corpus: no generated
	// filler and no second source. The names carry an index and nothing of the text.
	require.NoError(t, s.CreateProject(ns, proj))
	docPath := func(i int) string { return fmt.Sprintf("paragraph-%04d.md", i) }
	writeStart := time.Now()
	for i, p := range paras {
		_, wErr := s.WriteFileVersioned(ns, proj, docPath(i), p+"\n", "")
		require.NoError(t, wErr)
	}
	require.True(t, s.WaitForWAL(storage.WALDrainCeilingBulk), "the WAL did not drain")
	t.Logf("§2 the corpus: %d documents, one per paragraph, written in %s",
		len(paras), time.Since(writeStart).Round(time.Millisecond))

	counting.reset()
	buildStart := time.Now()
	storagetest.StartVectorWorker(t, s, 0)
	wctx, wcancel := context.WithTimeout(ctx, 45*time.Minute)
	defer wcancel()
	unindexed, wvErr := s.WaitVectorReady(wctx, ns, proj)
	enq, drop, embedded, failedEmbed, faildel, rebuilds := s.VectorCounters()
	t.Logf("§2 INDEX BUILD: wait err=%v unindexed=%d enqueued=%d dropped=%d embedded=%d failedEmbed=%d "+
		"failedDelete=%d rebuilds=%d sweepRuns=%d sweepAborts=%d wall=%s",
		wvErr, unindexed, enq, drop, embedded, failedEmbed, faildel, rebuilds, s.VectorSweepRuns(),
		s.VectorSweepAborts(), time.Since(buildStart).Round(time.Millisecond))
	require.NoError(t, wvErr, "the index build did not complete")

	// --- §2: the refusal, the widths, and what the build cost ------------------------
	longlineBuildReport(t, counting, watch)

	// --- the chunk the queries are drawn from, and the prediction --------------------
	//
	// It is the widest full-budget chunk, which §1 already ASKED the endpoint about and which
	// the endpoint refused — so its document is narrowed and its chunks carry windows. It is
	// chosen before the build and before any query.
	//
	// The width is the store's own, taken from the line it logs when a narrowing succeeds,
	// not from an assumption here. The windows follow from it by the rule chunking.Indexes
	// states: whole sentences packed to the width with one sentence repeated at each join,
	// so the windows that can hold a passage at [p, p+L) are those whose stored span
	// contains it. Every one of those is checked against the windows the INDEX holds
	// afterwards, so nothing here is trusted for being computed here. There is no
	// arithmetic guarantee any more: a passage that is not a sentence may lie in no window,
	// and a query below with an empty prediction is reported as that rather than asserted
	// away.
	width := watch.narrowWidth()
	require.Positive(t, width, "no file was narrowed, so there is no width and no window to measure")
	predicted := chunking.Indexes(widestText, width)
	// The substring length, argued from the width and nothing else: an eighth of the width
	// is, at the narrowest width this path can reach — an eighth of the chunk bound — still
	// tens of words, longer than any phrase prose repeats, so it is distinctive in a corpus
	// of this size.
	qlen := width / 8
	targetPath := docPath(widest.para)
	t.Logf("\n§2 THE CHUNK THE QUERIES ARE DRAWN FROM: %s, ordinal %d, %d bytes of text",
		targetPath, widest.ordinal, len(widestText))
	t.Logf("    width=%d, %d windows predicted by the rule; query length = width/8 = %d bytes",
		width, len(predicted), qlen)

	names := []string{"head", "middle", "tail"}
	offsets := []int{0, len(widestText) / 2, len(widestText) - qlen}
	var queries []longlineQuery
	for i, off := range offsets {
		start, ln := longlineAt(widestText, off, qlen)
		var pred []int
		for j, w := range predicted {
			if w.Off <= start && start+ln <= w.End() {
				pred = append(pred, j)
			}
		}
		queries = append(queries, longlineQuery{names[i], start, ln, pred, widestText[start : start+ln]})
		t.Logf("    query %-8q bytes [%d,%d) of the chunk, %d long; by the rule above the windows that "+
			"can hold it are %v — the maximum ought to pick one of those and no other",
			names[i], start, start+ln, ln, pred)
	}

	// --- the judge, and the queries ---------------------------------------------------
	ce := crossEncoderService(t, bcfg.RerankURL, bcfg.RerankModel)
	require.NotNil(t, ce, "the cross-encoder client could not be built from %s", source)
	if _, perr := ce.Rerank(ctx, "probe", []string{"alpha", "beta"}); perr != nil {
		t.Fatalf("STOP (never.md, Stopping): the reranker at %s did not answer a two-passage probe: %v",
			livecfg.Origin(bcfg.RerankURL), perr)
	}
	s.SetRerankJudge(search.Sending(ce))
	require.True(t, s.RerankJudgeInstalled())

	places := librarian.AutoReadPlaces()
	var results []longlineResult
	for _, q := range queries {
		res, qerr := s.SearchFilesForAnswer(ctx, ns, proj, q.text, "content", 10, "", "",
			search.Band(""), places, nil)
		require.NoErrorf(t, qerr, "query %q: the door refused", q.name)
		results = append(results, longlineResult{q, res})
		longlineQueryReport(t, q, res, targetPath)
	}

	// --- the index, read with the store CLOSED ---------------------------------------
	//
	// bbolt holds the file exclusively while the store is open, so everything read off the
	// index comes after the queries. Nothing is re-opened and nothing is rebuilt: the store
	// this closes is the one that built the index and answered the queries.
	indexPath := filepath.Join(baseDir, ns, "@"+proj+".vector.db")
	s.Close()
	closed = true
	longlineIndexReport(t, ctx, indexPath, counting, targetPath, widestSpan, widestText,
		width, predicted, queries, results)
}

// longlineQuery is one query drawn from the material: where in the chunk it was taken, how
// long it is, and which windows the rule says can hold it. `text` is the substring itself and
// is never printed — §0 governs, and every report below names the offset instead.
type longlineQuery struct {
	name      string
	off, ln   int
	predicted []int
	text      string
}

type longlineResult struct {
	q   longlineQuery
	res storage.HybridSearchResult
}

// longlineBuildReport is §2's first half: what the endpoint refused, at what sizes, and what
// the build cost. Every number comes from the wrapper the test installed, which delegates.
func longlineBuildReport(t *testing.T, counting *longlineCounting, watch *longlineWatch) {
	t.Helper()
	reqs := counting.all()
	refused, texts := 0, 0
	var firstRefusal error
	bySize := map[int]int{}
	for _, r := range reqs {
		texts += len(r.sizes)
		if r.err != nil {
			refused++
			if firstRefusal == nil {
				firstRefusal = r.err
			}
		}
		if r.kind == "single" {
			w := 0
			for _, n := range r.sizes {
				if n > w {
					w = n
				}
			}
			bySize[w]++
		}
	}
	t.Logf("\n§2 THE BUILD AGAINST THE ENDPOINT: %d requests carrying %d texts, %d refused",
		len(reqs), texts, refused)
	if firstRefusal != nil {
		t.Logf("    the endpoint's own words for the first refusal, raw:\n        err=%v", firstRefusal)
		t.Logf("    llm.InputLimitFrom on it states a limit: %v", llm.InputLimitFrom(firstRefusal) != nil)
	}
	if len(bySize) > 0 {
		widths := make([]int, 0, len(bySize))
		for w := range bySize {
			widths = append(widths, w)
		}
		sort.Sort(sort.Reverse(sort.IntSlice(widths)))
		t.Logf("    one-per-request widths the narrowing sent, largest text in each: %v", widths)
	}
	_, narrowed, warns := watch.read()
	for _, line := range narrowed {
		t.Logf("    the store's own line: %s", line)
	}
	t.Logf("    files narrowed: %d; WARNs: %d", len(narrowed), len(warns))
	for _, line := range warns {
		t.Logf("    WARN: %s", line)
	}
}

// longlineQueryReport prints R for one query and the row of the document the query was cut
// from. What the maximum DID with it is read off the index afterwards, beside the cosines.
func longlineQueryReport(t *testing.T, q longlineQuery, res storage.HybridSearchResult, targetPath string) {
	t.Helper()
	t.Logf("\n§2 QUERY %q — bytes [%d,%d) of the chunk; R has %d rows, truncated=%v degraded=%v unindexed=%d",
		q.name, q.off, q.off+q.ln, len(res.Matches), res.Truncated, res.Degraded, res.Unindexed)
	for i, m := range res.Matches {
		mark := "  "
		if m.Path == targetPath {
			mark = "=>"
		}
		t.Logf("  %s %2d  sim=%-10s lex=%-12s chunkOffset=%-6s windowOffset=%-6s %s",
			mark, i+1, longlineFloat(m.Similarity), longlineFloat(m.Lexical),
			longlineInt(m.ChunkOffset), longlineInt(m.WindowOffset), m.Path)
	}
}

// longlineIndexReport is §2's second half, read off the index with the store closed: K's
// distribution as stored, the target chunk's windows in full with the overlap guarantee
// checked at every offset of it, every window's cosine to each query, which window won —
// against the prediction the offset made — and whether the maximum changed an order.
//
// The cosines are recomputed here from the stored vectors and the query's own vector, and
// the path's own `Similarity` and `WindowOffset` are printed beside them: they are what the
// recomputation must agree with, and a disagreement is the finding.
func longlineIndexReport(t *testing.T, ctx context.Context, indexPath string,
	counting *longlineCounting, targetPath string, wantSpan [2]int, text string,
	width int, predicted []chunking.IndexSpan, queries []longlineQuery, results []longlineResult) {
	t.Helper()
	st, err := vectorindex.Open(indexPath)
	require.NoError(t, err)
	defer st.Close()

	set, perr := st.FilePaths()
	require.NoError(t, perr)
	paths := make([]string, 0, len(set))
	for p := range set {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	dist := map[int]int{}
	chunks, multi := 0, 0
	for _, p := range paths {
		cs, cerr := st.FileChunks(p)
		require.NoError(t, cerr)
		for _, c := range cs {
			k := 0
			c.EachWindow(func(document.Window) { k++ })
			dist[k]++
			chunks++
			if k > 1 {
				multi++
			}
		}
	}
	t.Logf("\n§2 THE INDEX AS STORED: %d chunks over %d files; %d carry more than one window",
		chunks, len(paths), multi)
	ks := make([]int, 0, len(dist))
	for k := range dist {
		ks = append(ks, k)
	}
	sort.Ints(ks)
	for _, k := range ks {
		t.Logf("§2 STORED WINDOWS PER CHUNK: K=%d — %d chunk(s)", k, dist[k])
	}

	// The target chunk, matched by the SPAN the splitter gave it, so it is the chunk the
	// queries were cut from and not one that merely resembles it.
	targetChunks, cerr := st.FileChunks(targetPath)
	require.NoError(t, cerr)
	var ws []document.Window
	for _, c := range targetChunks {
		sp := c.Span()
		if sp.StartByte == wantSpan[0] && sp.EndByte == wantSpan[1] {
			c.EachWindow(func(w document.Window) { ws = append(ws, w) })
		}
	}
	require.NotEmpty(t, ws, "the index holds no chunk of %s at span [%d,%d)",
		targetPath, wantSpan[0], wantSpan[1])
	t.Logf("\n§2 THE TARGET CHUNK AS STORED: %s span [%d,%d), %d bytes of text, %d windows",
		targetPath, wantSpan[0], wantSpan[1], len(text), len(ws))
	stored := 0
	for i, w := range ws {
		t.Logf("    window %2d  offset=%-6d length=%-6d ends=%d", i, w.Offset, w.Length, w.Offset+w.Length)
		if w.Length > stored {
			stored = w.Length
		}
	}
	require.LessOrEqual(t, stored, width,
		"the widest window the store holds is wider than the width it logged")
	require.Equal(t, 0, ws[0].Offset, "the first window does not start where the chunk does")
	last := ws[len(ws)-1]
	require.Equal(t, len(text), last.Offset+last.Length, "the last window does not end where the chunk does")

	// The stored windows ARE the rule's output over the chunk's text: offset for offset,
	// length for length. This is what replaced the arithmetic guarantee on 2026-09-06 —
	// the spans are read back and compared with the rule, not re-derived from a stride.
	require.Len(t, ws, len(predicted), "the store holds %d windows and the rule predicts %d", len(ws), len(predicted))
	for i, w := range ws {
		require.Equal(t, predicted[i].Off, w.Offset, "window %d: stored offset vs the rule's", i)
		require.Equal(t, predicted[i].Len, w.Length, "window %d: stored length vs the rule's", i)
	}
	t.Logf("    the %d stored windows are the rule's own spans, offset and length alike", len(ws))

	for _, q := range queries {
		var actual []int
		for j, w := range ws {
			if w.Offset <= q.off && q.off+q.ln <= w.Offset+w.Length {
				actual = append(actual, j)
			}
		}
		require.Equal(t, q.predicted, actual,
			"query %q: the windows the rule predicted are not the windows the index holds", q.name)
	}
	t.Logf("    the predicted window sets are the stored ones, for all %d queries", len(queries))

	for _, r := range results {
		qv, qerr := counting.Embed(ctx, r.q.text)
		require.NoErrorf(t, qerr, "query %q could not be embedded for the recomputation", r.q.name)

		cos := make([]float64, len(ws))
		at := 0
		for i, w := range ws {
			v, verr := vector.Cosine(qv, w.Vec)
			require.NoError(t, verr)
			cos[i] = v
			if v > cos[at] {
				at = i
			}
		}
		t.Logf("\n§2 QUERY %q — every window's cosine to it, over the target chunk", r.q.name)
		for i, w := range ws {
			mark := " "
			if i == at {
				mark = "*"
			}
			t.Logf("    %s window %2d offset=%-6d length=%-6d cos=%.6f", mark, i, w.Offset, w.Length, cos[i])
		}
		inPrediction := false
		for _, j := range r.q.predicted {
			if j == at {
				inPrediction = true
			}
		}
		t.Logf("    the window with the LARGEST cosine: %d at offset %d, cos %.6f; the first window's "+
			"cos is %.6f; the spread over the windows is %.6f",
			at, ws[at].Offset, cos[at], cos[0], longlineSpread(cos))
		t.Logf("    the offset predicted windows %v; the maximum is one of them: %v; it is the FIRST "+
			"window: %v", r.q.predicted, inPrediction, at == 0)

		row := -1
		for i, m := range r.res.Matches {
			if m.Path == targetPath {
				row = i
			}
		}
		if row < 0 {
			t.Logf("    the chunk's own document is ABSENT from R for this query, so the path chose no window")
		} else {
			// R reports the DOCUMENT's best chunk, which need not be the target chunk, so
			// the comparison is against the maximum over every window of every chunk of
			// that document — computed here the way document.Chunk.Meets computes it.
			m := r.res.Matches[row]
			docCS, dErr := st.FileChunks(targetPath)
			require.NoError(t, dErr)
			docMax, docOff := math.Inf(-1), -1
			for _, c := range docCS {
				var cws []document.Window
				c.EachWindow(func(w document.Window) { cws = append(cws, w) })
				for _, w := range cws {
					v, vErr := vector.Cosine(qv, w.Vec)
					require.NoError(t, vErr)
					if v > docMax {
						docMax, docOff = v, w.Offset
					}
				}
			}
			t.Logf("    R's row %d for that document: Similarity=%s WindowOffset=%s. Recomputed over "+
				"EVERY window of EVERY chunk of it: maximum %.6f at window offset %d%s",
				row+1, longlineFloat(m.Similarity), longlineInt(m.WindowOffset), docMax, docOff,
				map[bool]string{true: " — the target chunk's own maximum is a different chunk's",
					false: ""}[docOff != ws[at].Offset])
			require.InDelta(t, docMax, *m.Similarity, 1e-9,
				"the path's Similarity is not the maximum over the document's windows")
			require.Equal(t, docOff, *m.WindowOffset,
				"the path's WindowOffset is not the window that produced the maximum")
		}

		// Whether the maximum changed an order: R's rows ranked by the maximum over each
		// document's windows, against the same rows ranked by their FIRST windows alone.
		type rowScore struct {
			path       string
			max, first float64
		}
		var rows []rowScore
		for _, m := range r.res.Matches {
			cs, ferr := st.FileChunks(m.Path)
			require.NoError(t, ferr)
			best, bestFirst := math.Inf(-1), math.Inf(-1)
			for _, c := range cs {
				var cws []document.Window
				c.EachWindow(func(w document.Window) { cws = append(cws, w) })
				if len(cws) == 0 {
					continue
				}
				for i, w := range cws {
					v, verr := vector.Cosine(qv, w.Vec)
					require.NoError(t, verr)
					if v > best {
						best = v
					}
					if i == 0 && v > bestFirst {
						bestFirst = v
					}
				}
			}
			rows = append(rows, rowScore{m.Path, best, bestFirst})
		}
		byMax := append([]rowScore(nil), rows...)
		byFirst := append([]rowScore(nil), rows...)
		sort.SliceStable(byMax, func(a, b int) bool { return byMax[a].max > byMax[b].max })
		sort.SliceStable(byFirst, func(a, b int) bool { return byFirst[a].first > byFirst[b].first })
		changed := 0
		for i := range byMax {
			if byMax[i].path != byFirst[i].path {
				changed++
			}
		}
		t.Logf("    R's rows ordered by the MAXIMUM over each document's windows, against the same rows "+
			"ordered by their FIRST windows: %d position(s) differ", changed)
		for i := range byMax {
			if byMax[i].path == byFirst[i].path {
				continue
			}
			t.Logf("        %2d  max: %-8.6f %-24s   first-window: %-8.6f %s",
				i+1, byMax[i].max, byMax[i].path, byFirst[i].first, byFirst[i].path)
		}
	}
}

func longlineSpread(cos []float64) float64 {
	lo, hi := cos[0], cos[0]
	for _, c := range cos {
		if c < lo {
			lo = c
		}
		if c > hi {
			hi = c
		}
	}
	return hi - lo
}

func longlineFloat(f *float64) string {
	if f == nil {
		return "-"
	}
	return fmt.Sprintf("%.6f", *f)
}

func longlineInt(i *int) string {
	if i == nil {
		return "-"
	}
	return fmt.Sprintf("%d", *i)
}

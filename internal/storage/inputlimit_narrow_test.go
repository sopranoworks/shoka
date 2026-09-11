package storage

// WHERE THE WAITS IN THIS FILE COME FROM.
//
// DERIVED. Every `context.WithTimeout` here bounds a wait for the in-process index worker to
// finish embedding a fixture corpus against a stand-in embedder that answers immediately —
// no network, no model. What it is really waiting for is a goroutine reaching a channel,
// whose worst measured latency in this repository is testspan.InProcessLatency (81µs under
// -race), plus the store's own WAL drain, whose worst measured value is
// storage.walDrainMeasured (9.581s, from 738 instrumented drains). A minute is
// 6.3 times that worst drain and it is a HANG bound, not a budget: a run that is merely slow
// still finishes inside it.

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/chunking"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// The bound follows the endpoint's own statement, not a constant.
//
// # What went wrong
//
// With no answer from the endpoint, `deriveMaxBytes` bounds a chunk at the resting width —
// llm.RestingInputTokens, the widest limit the repository documents — which is an
// assumption about an endpoint that was never asked. When the endpoint serves less than
// the assumption (512 tokens against 2048, say) and nothing reads the refusal, every chunk
// is refused, three consecutive refusals abort the project sweep, and NOTHING indexes. The
// endpoint states its context in the refusal, so the bound has to read it.
//
// # What these pin
//
// That the endpoint's statement reaches the bound, that an endpoint which states nothing
// changes nothing, and that a file which was refused is stored. They are hermetic: the
// stand-in below is the endpoint, and what it enforces is a limit IT declares.
//
// On a refusal the splitter's chunks stay as they are and each is embedded as overlapping
// windows at the narrower width (embedwindows.go, embedNarrowed). Every assertion here is
// about the file being stored and the widths the endpoint accepted;
// windows_narrow_test.go pins what the windows add.
//
// # What they do NOT establish
//
// The stand-in counts tokens by dividing bytes, which no tokenizer does. What that makes
// testable is the DERIVATION — a bound computed from two numbers an endpoint supplied — and
// not any claim about a real tokenizer's counts. No real tokenizer's count is written
// here.

// limitedEmbedder is an endpoint with a context of its own, which it states in the shape
// a real backend states it in.
//
// `bytesPerToken` is how it counts, and it is the stand-in's own property: a caller derives
// a bound from what this reports without ever being told what the ratio is, which is the
// whole point — the ratio is the endpoint's and the caller must not hold one.
type limitedEmbedder struct {
	maxTokens     int
	bytesPerToken int
	dims          int

	// silent makes it refuse WITHOUT stating anything, which is the generic 500 a
	// backend can answer a much larger input with.
	silent bool
	// bare makes it refuse with no JSON at all — not a body this project has seen, which
	// is exactly why it is here: a rule that only works on the shapes somebody has met is
	// a rule nobody can check (narrowandretry_test.go).
	bare bool

	calls   int
	refused int
	sizes   []int
	// tried is the length of EVERY text it was given, refused or accepted, in order, so a
	// caller can be held to the widths it retried at and not only to the ones that worked.
	tried []int
}

func (e *limitedEmbedder) tokens(text string) int {
	n := len(text) / e.bytesPerToken
	if n == 0 && len(text) > 0 {
		n = 1
	}
	return n
}

func (e *limitedEmbedder) Embed(_ context.Context, text string) (*vector.EvaluationVector, error) {
	e.calls++
	e.tried = append(e.tried, len(text))
	if t := e.tokens(text); t > e.maxTokens {
		e.refused++
		if e.bare {
			return nil, fmt.Errorf("embedding request failed")
		}
		if e.silent {
			return nil, fmt.Errorf(`POST "/v1/embeddings": 500 Internal Server Error `+
				`{"error":{"code":500,"message":"input (%d tokens) is too large to process. `+
				`increase the physical batch size (current batch size: 2048)","type":"server_error"}}`, t)
		}
		return nil, fmt.Errorf(`POST "/v1/embeddings": 400 Bad Request `+
			`{"error":{"code":400,"message":"input (%d tokens) is larger than the max context size `+
			`(%d tokens). skipping","type":"exceed_context_size_error","n_prompt_tokens":%d,"n_ctx":%d}}`,
			t, e.maxTokens, t, e.maxTokens)
	}
	e.sizes = append(e.sizes, len(text))
	h := sha256.Sum256([]byte(text))
	out := make([]float64, e.dims)
	for i := range out {
		out[i] = float64(binary.BigEndian.Uint32(h[(i*4)%28:])%1000)/1000 + 0.001
	}
	return vector.New(out)
}

// narrowStore is a store with one project, the given files written, and the vector worker
// not yet started — so the first thing it does is the sweep.
func narrowStore(t *testing.T, e *limitedEmbedder, files map[string]string) *FSGitStorage {
	t.Helper()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	names := make([]string, 0, len(files))
	for p := range files {
		names = append(names, p)
	}
	for _, p := range names {
		_, err := s.WriteFileVersioned("ns", "proj", p, files[p], "")
		require.NoError(t, err)
	}
	require.True(t, s.WaitForWAL(WALDrainCeiling))
	s.SetVectorConfig(&VectorIndexConfig{Embedder: e, Model: "limited", Dimensions: 8})
	return s
}

// oversizedDoc is a document whose every chunk is well past any bound the stand-in will
// take, so the sweep meets the refusal on the first chunk of the first file.
func oversizedDoc(seed string, sections, lineBytes, lines int) string {
	var b strings.Builder
	b.WriteString("# " + seed + "\n\n")
	for s := 0; s < sections; s++ {
		fmt.Fprintf(&b, "## Section %s-%d\n\n", seed, s)
		for l := 0; l < lines; l++ {
			b.WriteString(strings.Repeat(fmt.Sprintf("%s%d ", seed, l), lineBytes/8))
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}
	return b.String()
}

// TestVectorIndex_TheBoundFollowsTheEndpointsStatedLimit pins that an endpoint whose
// context is smaller than the derived bound assumes still indexes the project, because the
// bound is re-derived from what the endpoint itself said.
func TestVectorIndex_TheBoundFollowsTheEndpointsStatedLimit(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestVectorIndex_TheBoundFollowsTheEndpointsStatedLimit")()
	e := &limitedEmbedder{maxTokens: 120, bytesPerToken: 3, dims: 8}
	files := map[string]string{
		"a.md": oversizedDoc("alpha", 3, 60, 40),
		"b.md": oversizedDoc("bravo", 2, 60, 55),
	}
	s := narrowStore(t, e, files)

	derived := s.vectorMaxBytes()
	require.Greater(t, derived, e.maxTokens*e.bytesPerToken,
		"the fixture is not posed: the derived bound already fits this endpoint's context, so "+
			"nothing would be refused and nothing would be re-derived")
	t.Logf("the derived bound is %d bytes; the endpoint takes %d tokens at %d bytes each, so it "+
		"will take about %d bytes", derived, e.maxTokens, e.bytesPerToken, e.maxTokens*e.bytesPerToken)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.StartVectorWorker(ctx, 0)
	wctx, wcancel := context.WithTimeout(ctx, 60*time.Second)
	defer wcancel()
	short, werr := s.WaitVectorReady(wctx, "ns", "proj")
	require.NoError(t, werr)
	// An aborted pass concludes, so the wait RETURNS and
	// says what it left: the assertion names how many
	// documents are missing instead of timing out.
	require.Zero(t, short,
		"%d document(s) are missing from the index: a file the endpoint refused was not embedded "+
			"again at a width the endpoint's own refusal gave", short)

	_, _, embedded, failed, _, _ := s.VectorCounters()
	assert.EqualValues(t, len(files), embedded, "not every file was stored")
	assert.Zero(t, failed, "a file failed to embed although the endpoint stated a limit to derive from")

	st := s.vectorForRead("ns", "proj")
	require.NotNil(t, st)
	stored, err := st.FilePaths()
	require.NoError(t, err)
	for p := range files {
		assert.Contains(t, stored, p, "%s is not in the index", p)
	}

	require.NotEmpty(t, e.sizes)
	widest := 0
	for _, n := range e.sizes {
		if n > widest {
			widest = n
		}
	}
	assert.LessOrEqualf(t, e.tokens(strings.Repeat("x", widest)), e.maxTokens,
		"the widest text the endpoint accepted is %d bytes, which is past the context it stated",
		widest)
	t.Logf("refused %d of %d requests, then every chunk fitted; widest accepted %d bytes (%d tokens "+
		"of the %d this endpoint takes)", e.refused, e.calls, widest,
		e.tokens(strings.Repeat("x", widest)), e.maxTokens)
}

// TestVectorIndex_TheNarrowingUsesTheLengthOfTheTextThatWasRefused pins the DENOMINATOR.
//
// A refusal names a token count. The ratio a bound is derived from needs the byte length of
// the text that earned it, and that is the caller's to know — so the retry embeds one chunk
// per request and attaches it (embedChunksAttributed).
//
// This fixture is where that matters. Its sections are far smaller than the derived bound,
// so the bound is a bad estimate of the refused chunk's length: estimating from it corrects
// by a factor of `margin × MaxTokens / PromptTokens` computed against the WRONG size, which
// converges slowly enough to exhaust `vectorNarrowAttempts`. Attributed, the first
// correction is exact and one attempt is enough.
func TestVectorIndex_TheNarrowingUsesTheLengthOfTheTextThatWasRefused(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestVectorIndex_TheNarrowingUsesTheLengthOfTheTextThatWasRefused")()
	e := &limitedEmbedder{maxTokens: 100, bytesPerToken: 3, dims: 8}
	files := map[string]string{"a.md": oversizedDoc("alpha", 6, 60, 7)}
	s := narrowStore(t, e, files)

	// The widest text SENT: since 2026-09-06 a chunk's indexes at the width, which for
	// sections this far under it are the sections themselves.
	widest := 0
	for _, c := range chunking.SplitHeadings(files["a.md"]) {
		for _, w := range chunking.Indexes(c.Text, s.vectorMaxBytes()) {
			if w.Len > widest {
				widest = w.Len
			}
		}
	}
	require.Greater(t, e.tokens(strings.Repeat("x", widest)), e.maxTokens,
		"the fixture is not posed: no chunk would be refused")
	require.Lessf(t, widest*4, s.vectorMaxBytes(),
		"the fixture is not posed: its widest chunk (%d bytes) is not far enough below the "+
			"derived bound (%d) for the bound to be a bad estimate of it",
		widest, s.vectorMaxBytes())

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.StartVectorWorker(ctx, 0)
	wctx, wcancel := context.WithTimeout(ctx, 60*time.Second)
	defer wcancel()
	short, werr := s.WaitVectorReady(wctx, "ns", "proj")
	require.NoError(t, werr)
	require.Zero(t, short,
		"the file was never stored: the narrowing corrected against a length nobody measured "+
			"instead of the length of the text the endpoint refused")

	_, _, embedded, failed, _, _ := s.VectorCounters()
	assert.EqualValues(t, 1, embedded)
	assert.Zero(t, failed)
	t.Logf("widest chunk at the derived bound %d bytes against a bound of %d; refused %d of %d "+
		"requests and then stored the file", widest, s.vectorMaxBytes(), e.refused, e.calls)
}

// TestVectorIndex_AnEndpointThatStatesNothingIsRetriedAndStillMayFail is the other half of
// the decision.
//
// A refusal which states no limit is not a licence to guess one, and that is asserted
// below: no bound is guessed, and the project's derived bound does not move. The file is
// still retried: not retrying would make a document's searchability depend on whether its
// endpoint spells a refusal the way one backend spells it, and two shapes from one backend
// are not evidence that they are the shapes that exist. So the file is retried at halved
// widths, and what decides whether it INDEXES is arithmetic rather than spelling.
//
// This fixture is the case where the arithmetic does not reach: the endpoint takes 180 bytes
// and three halvings of the derived bound reach 256, so every attempt is refused and the
// file fails as it did — having spent the bounded attempts, which is the price stated in
// embedNarrowed's comment. narrowandretry_test.go is the same endpoint with a limit the
// halving reaches, where the file indexes.
//
// The derived bound is the resting width (8191, the published table's widest figure), and
// the endpoint's limit is set so that an eighth of the bound is still past what this
// endpoint takes; the require below is what says so rather than this comment.
func TestVectorIndex_AnEndpointThatStatesNothingIsRetriedAndStillMayFail(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestVectorIndex_AnEndpointThatStatesNothingIsRetriedAndStillMayFail")()
	e := &limitedEmbedder{maxTokens: 60, bytesPerToken: 3, dims: 8, silent: true}
	files := map[string]string{"a.md": oversizedDoc("alpha", 2, 60, 40)}
	s := narrowStore(t, e, files)
	before := s.vectorMaxBytes()

	// The pose: an eighth of the derived bound is still past what this endpoint takes, so
	// the attempts cannot reach it and the file must fail.
	eighth := before / 8
	require.Greater(t, e.tokens(strings.Repeat("x", eighth)), e.maxTokens,
		"the fixture is not posed: %d bytes (an eighth of the derived bound) is inside this "+
			"endpoint's limit, so the narrowing would succeed and this would assert the wrong half",
		eighth)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.StartVectorWorker(ctx, 0)
	waitForVectorProcessed(t, s, 1)

	_, _, embedded, failed, _, _ := s.VectorCounters()
	assert.Zero(t, embedded, "a file was stored although every width was refused")
	assert.EqualValues(t, 1, failed, "the file did not fail although no width the attempts "+
		"reach is inside this endpoint's limit")
	assert.Equal(t, before, s.vectorMaxBytes(),
		"the project's derived bound moved on a refusal that stated nothing to derive it from; "+
			"the narrowing is per file and per attempt and never rewrites the bound")

	// It is RETRIED. Without a retry the endpoint is
	// asked once per chunk and then not again — embedTexts stops at the first error — so
	// the count of requests against the count of chunks is what says a retry happened,
	// and the widths after that count descend.
	// The first pass is one request per INDEX at the derived bound, which
	// for this document is one per chunk.
	_, first := chunkWindows(chunking.SplitHeadings(files["a.md"]), before)
	require.Greater(t, e.calls, len(first),
		"the endpoint was asked %d time(s) for a document of %d index(es): it was refused once "+
			"and never tried again", e.calls, len(first))
	widest := 0
	for _, n := range e.tried[len(first):] {
		if n > widest {
			widest = n
		}
	}
	assert.Less(t, widest, before,
		"every retry was at the width that was already refused: nothing narrowed")
	t.Logf("the endpoint refused %d of %d requests without stating a limit; the widths tried "+
		"were %v against a derived bound of %d, and the file failed with the attempts spent",
		e.refused, e.calls, e.tried, s.vectorMaxBytes())
}

// wFiveDocuments are five real documents of a size at which an embedding input can be
// refused, COPIED here (never opened in place) so the decision is held against material
// of that kind.
var wFiveDocuments = []string{
	"reports/2026-05-29-sample-00005.md",
	"reports/2026-07-17-sample-00058.md",
	"reports/2026-07-17-sample-00059.md",
	"reports/2026-07-17-sample-00061.md",
	"reports/2026-07-19-sample-00064.md",
}

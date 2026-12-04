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
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/chunking"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// The bound is ASKED FOR, not guessed at (2026-09-02, open.md AC).
//
// # What went wrong
//
// `deriveMaxBytes` had two branches: one official model family got its published limit, and
// every other endpoint in the world got one constant. The configured backend is "everything
// else", and a 113-document project failed to index against it because that constant was
// four times what the endpoint would take. W added a correction — a refused file is re-split
// at a bound its refusal gave — and left the first guess a vendor constant, so the endpoint
// was still consulted only AFTER it had refused a document.
//
// # What these pin
//
// The four shapes an endpoint can respond in, and for each one whether a project indexes:
// it states its limit in metadata; it states nothing until it is asked; it states nothing at
// all and only ever accepts or refuses; and it refuses everything. Plus the published-name
// rung, which must still answer for the family it always answered for.
//
// # They are hermetic, and they are the real client
//
// The endpoint below is an httptest server speaking the embeddings wire format, and what
// asks it is `llm.NewEmbedder` — the same construction the running server uses, queue and
// all. So what is exercised is the whole ladder: the store's rungs, the capability the
// queue forwards, the metadata walk and the refusal parse. What is NOT established is any
// claim about a real tokenizer: this endpoint counts tokens by dividing bytes, which no
// tokenizer does, and every number it states is its own.

// askEndpoint is an embeddings endpoint with a context of its own, a way of refusing, and a
// record of what it was asked.
type askEndpoint struct {
	// bytesPerToken is how this endpoint counts. A caller derives a bound from what it
	// STATES without ever being told the ratio, which is the point.
	bytesPerToken int
	// maxTokens is its context. Zero means it refuses everything, however small.
	maxTokens int
	// window, when set, is served on the models path as the endpoint stating its own
	// limit before anything is sent to it.
	window int
	// silent makes it refuse without naming either number — the generic 500 the
	// configured backend answers a much larger input with.
	silent bool
	// authFail makes it answer 401, which is a fact about the configuration and not
	// about the size.
	authFail bool

	mu       sync.Mutex
	sizes    []int
	refusals int
}

func (e *askEndpoint) tokens(n int) int {
	t := n / e.bytesPerToken
	if t == 0 && n > 0 {
		t = 1
	}
	return t
}

// seen reports the DISTINCT input sizes this endpoint was sent, smallest first. Distinct
// sizes rather than a request count, because the SDK retries a 5xx of its own accord and
// what is being observed is which questions were asked, not how many times the transport
// asked them.
func (e *askEndpoint) seen() []int {
	e.mu.Lock()
	defer e.mu.Unlock()
	uniq := map[int]bool{}
	for _, n := range e.sizes {
		uniq[n] = true
	}
	out := make([]int, 0, len(uniq))
	for n := range uniq {
		out = append(out, n)
	}
	sort.Ints(out)
	return out
}

// reset forgets what the endpoint was asked. The helper below asks the ladder once to read
// its ANSWER and once through SetVectorConfig, which is the product's own path; this makes
// what is observed the second ask alone, so a pin counts the questions the store asks and
// not the test's own.
func (e *askEndpoint) reset() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.sizes, e.refusals = nil, 0
}

func (e *askEndpoint) refusedCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.refusals
}

func (e *askEndpoint) start(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/v1/models"):
			e.serveModels(w)
		case r.URL.Path == "/v1/embeddings":
			e.serveEmbeddings(t, w, r)
		default:
			// Everything else — ollama's /api/show, LM Studio's /api/v0/models —
			// is not served, which is what the configured backend does too.
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/v1"
}

func (e *askEndpoint) serveModels(w http.ResponseWriter) {
	entry := map[string]any{"id": "asked", "object": "model", "owned_by": "test"}
	if e.window > 0 {
		// A field name from the walk's own list, stated by the server about this
		// model. Which of the names it is does not matter to the reader and must not.
		entry["max_model_len"] = e.window
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": []any{entry}})
}

func (e *askEndpoint) serveEmbeddings(t *testing.T, w http.ResponseWriter, r *http.Request) {
	t.Helper()
	raw, rerr := io.ReadAll(r.Body)
	if rerr != nil || r.Context().Err() != nil {
		// The caller left before it had sent the whole request: the worker was stopped, or
		// the test's server was closed, with a request of the store's own in flight (the
		// truncation probe is a fire-and-forget request at the start of a configuration).
		// A request nobody finished sending is not one this endpoint has anything to say
		// about, and asserting on its body made a stopped worker a test failure.
		return
	}
	var req struct {
		Input any `json:"input"`
	}
	require.NoError(t, json.Unmarshal(raw, &req))
	var inputs []string
	switch v := req.Input.(type) {
	case string:
		inputs = []string{v}
	case []any:
		for _, x := range v {
			inputs = append(inputs, x.(string))
		}
	}

	e.mu.Lock()
	for _, in := range inputs {
		e.sizes = append(e.sizes, len(in))
	}
	over := 0
	for _, in := range inputs {
		if t := e.tokens(len(in)); t > e.maxTokens && t > over {
			over = t
		}
	}
	if over > 0 {
		e.refusals++
	}
	e.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	switch {
	case e.authFail:
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"code":401,"message":"invalid api key","type":"authentication_error"}}`))
		return
	case over > 0 && e.silent:
		// The measured 500: a count in prose, a limit that is a batch size and not a
		// context, and no fields at all.
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprintf(w, `{"error":{"code":500,"message":"input (%d tokens) is too large to process. `+
			`increase the physical batch size (current batch size: 2048)","type":"server_error"}}`, over)
		return
	case over > 0:
		// The measured 400: both numbers, in named fields.
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprintf(w, `{"error":{"code":400,"message":"input (%d tokens) is larger than the max context `+
			`size (%d tokens). skipping","type":"exceed_context_size_error","n_prompt_tokens":%d,"n_ctx":%d}}`,
			over, e.maxTokens, over, e.maxTokens)
		return
	}

	data := make([]map[string]any, 0, len(inputs))
	for i, in := range inputs {
		h := sha256.Sum256([]byte(in))
		vals := make([]float64, 8)
		for j := range vals {
			vals[j] = float64(binary.BigEndian.Uint32(h[(j*4)%28:])%1000)/1000 + 0.001
		}
		data = append(data, map[string]any{"object": "embedding", "index": i, "embedding": vals})
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "model": "asked", "data": data})
}

// askedStore builds the real embedder against the endpoint and installs it, which is where
// the ask happens. It returns the store and the bound the ladder settled on.
func askedStore(t *testing.T, e *askEndpoint, files map[string]string) (*FSGitStorage, inputBound) {
	t.Helper()
	t.Setenv("OPENAI_API_KEY", "test")
	base := e.start(t)
	emb, err := llm.NewEmbedder(llm.LLMConfig{Provider: llm.ProviderOpenAI, BaseURL: base, Model: "asked"})
	require.NoError(t, err)
	t.Cleanup(func() {
		if c, ok := emb.(io.Closer); ok {
			_ = c.Close()
		}
	})

	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	for p, body := range files {
		_, werr := s.WriteFileVersioned("ns", "proj", p, body, "")
		require.NoError(t, werr)
	}
	require.True(t, s.WaitForWAL(WALDrainCeiling))

	cfg := &VectorIndexConfig{Embedder: emb, Model: "asked", Dimensions: 8, BaseURL: base, Provider: "openai"}
	bound := deriveInputBound(cfg, 0)
	e.reset()
	s.SetVectorConfig(cfg)
	require.Equal(t, bound.MaxBytes, s.vectorMaxBytes(),
		"the store installed a different bound from the one the ladder derives")
	return s, bound
}

// plainDoc is a document of short lines, so every chunk the splitter makes is bounded by
// the bound it is given, whatever the splitter does with a long one. That was AA — a single
// line longer than the bound was never divided — which is closed at chunking.RuleVersion 3
// and pinned in boundisabound_test.go; these still use short lines so that what they assert
// is the LADDER and not the splitter.
func plainDoc(seed string, sections, lines int) string {
	var b strings.Builder
	b.WriteString("# " + seed + "\n\n")
	for s := 0; s < sections; s++ {
		fmt.Fprintf(&b, "## Section %s-%d\n\n", seed, s)
		for l := 0; l < lines; l++ {
			fmt.Fprintf(&b, "%s line %d carries some ordinary words to fill it out.\n", seed, l)
		}
		b.WriteString("\n")
	}
	return b.String()
}

func indexes(t *testing.T, s *FSGitStorage, files map[string]string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.StartVectorWorker(ctx, 0)
	joinAtCleanup(t, s, cancel)
	wctx, wcancel := context.WithTimeout(ctx, 60*time.Second)
	defer wcancel()
	short, werr := s.WaitVectorReady(wctx, "ns", "proj")
	require.NoError(t, werr,
		"the project never became ready: the bound the endpoint was asked for does not fit it")
	assert.Zero(t, short,
		"the pass concluded with %d document(s) missing from the index: the bound the endpoint was "+
			"asked for does not fit them", short)

	_, _, embedded, failed, _, _ := s.VectorCounters()
	assert.EqualValues(t, len(files), embedded, "not every file was stored")
	assert.Zero(t, failed, "a file failed to embed against an endpoint that had already been asked")
}

// AC §5, shape one: an endpoint that states its limit in metadata. The bound follows it, and
// nothing is sent to be embedded to find that out.
func TestInputBound_AnEndpointThatStatesItsLimitInMetadata(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestInputBound_AnEndpointThatStatesItsLimitInMetadata")()
	e := &askEndpoint{bytesPerToken: 4, maxTokens: 300, window: 300}
	files := map[string]string{"a.md": plainDoc("alpha", 3, 12), "b.md": plainDoc("bravo", 2, 20)}
	s, bound := askedStore(t, e, files)

	assert.Equal(t, llm.InputSourceAPI, bound.Source,
		"the endpoint stated its limit on its own models path and the bound did not come from it")
	assert.Equal(t, 300, bound.Tokens)
	assert.Equal(t, boundBytes(300), bound.MaxBytes)
	assert.Empty(t, e.seen(),
		"the endpoint had already said what it takes, and it was sent something to embed anyway")

	indexes(t, s, files)
	assert.Zero(t, e.refusedCount(), "a document was refused by an endpoint that had stated its limit")
}

// AC §5, shape two: an endpoint that states nothing until it is asked. The probe asks, the
// bound follows the refusal, and NO DOCUMENT is refused on the way — which is the whole
// difference between this and W.
func TestInputBound_AnEndpointThatStatesNothingUntilItIsAsked(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestInputBound_AnEndpointThatStatesNothingUntilItIsAsked")()
	e := &askEndpoint{bytesPerToken: 4, maxTokens: 300}
	files := map[string]string{"a.md": plainDoc("alpha", 3, 12), "b.md": plainDoc("bravo", 2, 20)}
	s, bound := askedStore(t, e, files)

	assert.Equal(t, llm.InputSourceRefusal, bound.Source,
		"the endpoint named its own context in the refusal and the bound did not follow it")
	assert.Equal(t, 300, bound.Tokens, "the bound followed a number the endpoint did not state")
	assert.Equal(t, boundBytes(300), bound.MaxBytes)

	blind := boundBytes(llm.RestingInputTokens())
	assert.Equal(t, []int{blind}, e.seen(),
		"the probe is a probe OF THE RESTING WIDTH: one question, at the widest size the repository documents")
	probeRefusals := e.refusedCount()
	require.Equal(t, 1, probeRefusals, "the one refusal should be the probe's own")

	indexes(t, s, files)
	assert.Equal(t, probeRefusals, e.refusedCount(),
		"a DOCUMENT was refused: the endpoint was asked, answered, and the answer did not reach the bound")
}

// AC §5, shape three: an endpoint that states nothing at all — no metadata, and a refusal
// carrying neither number. It still indexes, because accept-or-refuse is a signal every
// endpoint gives and the probe converges on it.
func TestInputBound_AProjectIndexesAgainstAnEndpointThatStatesNothing(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestInputBound_AProjectIndexesAgainstAnEndpointThatStatesNothing")()
	e := &askEndpoint{bytesPerToken: 4, maxTokens: 500, silent: true}
	// Sections wider than this endpoint takes, so that the bound is what decides whether
	// the project indexes. At the resting width their indexes are the sections whole and
	// every one is refused; at a width the endpoint accepted they are several indexes
	// and every one fits. Verified below before anything is measured with it.
	files := map[string]string{"a.md": plainDoc("alpha", 2, 60), "b.md": plainDoc("bravo", 2, 70)}
	blindWidest := 0
	for _, body := range files {
		for _, c := range chunking.SplitHeadings(body) {
			for _, w := range chunking.Indexes(c.Text, boundBytes(llm.RestingInputTokens())) {
				if w.Len > blindWidest {
					blindWidest = w.Len
				}
			}
		}
	}
	require.Greater(t, e.tokens(blindWidest), e.maxTokens,
		"the fixture is not posed: at the resting width its widest index (%d bytes) already fits "+
			"the %d tokens this endpoint takes, so the project would index without the probe",
		blindWidest, e.maxTokens)

	s, bound := askedStore(t, e, files)

	assert.Equal(t, llm.InputSourceAccepted, bound.Source,
		"nothing the endpoint said could be read, so the bound had to be one it demonstrably took")
	assert.Zero(t, bound.Tokens, "a token limit was reported by an endpoint that stated none")

	blind := boundBytes(llm.RestingInputTokens())
	seen := e.seen()
	// assert, not require: what this pin is FOR is the line after the bound assertions —
	// that the project builds. A break in the narrowing must be seen to cost the index,
	// not merely to change a source string.
	assert.Greater(t, len(seen), 1, "the probe never narrowed: it asked once and gave up")
	assert.Equal(t, blind, seen[len(seen)-1], "the first question was not asked at the resting width")
	assert.Equal(t, bound.MaxBytes, seen[0], "the bound is not the size the endpoint accepted")
	assert.LessOrEqual(t, e.tokens(bound.MaxBytes), e.maxTokens,
		"the bound adopted is past the context this endpoint enforces")

	indexes(t, s, files)
	t.Logf("asked at %v bytes; the endpoint took %d and the project indexed", seen, bound.MaxBytes)
}

// AC §5, shape four: an endpoint that refuses even the smallest probe. Nothing is invented —
// the bound is the blind one it would have been — and the failure carries the endpoint's own
// words rather than a bound derived from them.
func TestInputBound_AnEndpointThatRefusesEvenTheSmallestProbe(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestInputBound_AnEndpointThatRefusesEvenTheSmallestProbe")()
	e := &askEndpoint{bytesPerToken: 4, maxTokens: 0, silent: true}
	files := map[string]string{"a.md": plainDoc("alpha", 2, 8)}
	s, bound := askedStore(t, e, files)

	blind := boundBytes(llm.RestingInputTokens())
	assert.Equal(t, llm.InputSourceFallback, bound.Source,
		"an endpoint that refused every probe produced a bound that claims to have been asked")
	assert.Equal(t, blind, bound.MaxBytes, "a bound was invented from refusals that stated nothing")
	assert.Len(t, e.seen(), 4, "the probe should stop after its attempts rather than halve for ever")

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err := s.vectorEmbed(ctx, "ns", "proj", "a.md", []byte(files["a.md"]))
	require.Error(t, err, "an endpoint that refuses everything indexed a file")
	assert.Contains(t, err.Error(), "increase the physical batch size",
		"the failure does not carry the endpoint's own words, so nobody can act on it")
}

// A status that states a DIFFERENT problem stops the probe instead of narrowing it. Asking
// again with half the text would spend another request to be told the same thing.
func TestInputBound_AProbeDoesNotNarrowOnAProblemThatIsNotSize(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestInputBound_AProbeDoesNotNarrowOnAProblemThatIsNotSize")()
	e := &askEndpoint{bytesPerToken: 4, maxTokens: 300, authFail: true}
	_, bound := askedStore(t, e, map[string]string{"a.md": plainDoc("alpha", 1, 4)})

	assert.Equal(t, llm.InputSourceFallback, bound.Source)
	assert.Len(t, e.seen(), 1,
		"the endpoint said the key was wrong and it was asked again with half the text")
}

// The published-name rung still answers for the family it always answered for, and still
// only where the name is a stable identifier. This is the branch AC §2 removed, and removing
// it must not have removed the answer.
func TestInputBound_ThePublishedNameStillAnswersForAManagedAPI(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestInputBound_ThePublishedNameStillAnswersForAManagedAPI")()
	managed := deriveInputBound(&VectorIndexConfig{Model: "text-embedding-3-large"}, 0)
	assert.Equal(t, llm.InputSourceTable, managed.Source)
	assert.Equal(t, 8191, managed.Tokens)
	assert.Equal(t, boundBytes(8191), managed.MaxBytes)

	// The same NAME on an endpoint whose names are not stable identifiers is not a
	// lookup. It has no embedder to ask either, so it falls where it always fell.
	local := deriveInputBound(&VectorIndexConfig{Model: "text-embedding-3-large", EndpointKind: "local"}, 0)
	assert.Equal(t, llm.InputSourceFallback, local.Source)
	assert.Equal(t, boundBytes(llm.RestingInputTokens()), local.MaxBytes)

	// And the operator's own answer outranks every rung, which is what keeps
	// embedding_input_tokens no harder to use than max_input_tokens was.
	//
	// It is in TOKENS, like every rung around it, and it reaches bytes by the same
	// ceiling: 512 tokens is 512 bytes. This line asserted 1382 until 2026-09-05, when
	// the ratio converted it; it asserted 512 with `Tokens` ZERO for the few hours the
	// key was spelled in bytes and nothing had stated a token count.
	set := deriveInputBound(&VectorIndexConfig{Model: "text-embedding-3-large", MaxInputTokens: 512}, 0)
	assert.Equal(t, llm.InputSourceConfig, set.Source)
	assert.Equal(t, 512, set.MaxBytes)
	assert.Equal(t, 512, set.Tokens,
		"the operator stated a token limit, so the log line must be able to report it")
}

// boundBytes restates deriveInputBound's conversion for the tests that need to say what a
// token limit costs in bytes.
//
// It was `int(float64(tokens) * charsPerToken * maxBytesSafetyMargin)` until 2026-09-05 —
// an assumed 3.0 bytes to the token, discounted 0.9. It is the CEILING now: a token spans
// at least one byte, so N tokens is satisfied by at most N bytes, exactly. Every caller of
// this helper therefore asserts a smaller number than it did, by a factor of 2.7, and that
// factor IS the change.
func boundBytes(tokens int) int {
	if tokens <= 0 {
		return 0
	}
	return tokens
}

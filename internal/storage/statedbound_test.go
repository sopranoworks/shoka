package storage

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// The endpoint said 2048, so the bound is 2048 (2026-09-10, open.md AI/BH/BL).
//
// # What went wrong
//
// The refusal carries the endpoint's own context in a named field, and until now that
// number had exactly one use: `embedNarrowed` divided by it to pick a narrower width for
// the file that had just been refused, and then it was gone. The bound never moved, so the
// NEXT file was cut at the same width, refused for the same reason and rescued the same
// way — every file, every sweep, for ever. Measured on this deployment's own journal over
// twenty-four hours: 5,120 refused requests over twelve or thirteen documents, all of them
// stating the same 2048 (reports/2026-09-10-what-the-servers-log-says.md §1.1).
//
// And the probe cannot find it, which is why it was never found. The probe asks with
// `llm.probeFiller` — ordinary ASCII prose at roughly four and a half bytes to the token —
// so 8191 bytes of it is well under 2048 tokens and the endpoint takes it. An acceptance of
// 8191 bytes of loose text says nothing about 8191 bytes of dense text, and that is
// open.md's BL: a ratio is a property of the MATERIAL. The stand-in below is built around
// exactly that difference and would be pointless without it.
//
// # What these pin
//
// That a stated limit becomes the BOUND and not one file's rescue width; that the SECOND
// file is cut at it, asserted in the bytes the endpoint is handed; that it outlives the
// process; that the endpoint's unit is taken whole, with no ratio and no margin; that a
// refusal stating nothing leaves the bound exactly where it was while the narrowing still
// rescues the file; and that a whole corpus indexes at the cost of one refusal per bound
// change rather than one per document.
//
// They are hermetic. The endpoint is a stand-in in this binary's own process, its tokenizer
// is its own and no real one, and every number any of them states is the stand-in's.

// standinTokens counts tokens the way a tokenizer does and not the way a divider does: a
// run of letters or digits is one, every other visible character is one, and whitespace is
// none.
//
// It exists because the whole failure is that BYTES PER TOKEN IS A PROPERTY OF THE
// MATERIAL. An endpoint whose count is bytes/k accepts and refuses the same texts a caller
// would predict, and against it there is nothing to discover: the probe's acceptance of
// 8191 bytes would be the truth about every 8191 bytes. Under this rule the probe's own
// filler runs about 4.4 bytes to the token and the dense documents below run about 2.6, so
// a bound the endpoint demonstrably accepts still refuses real documents — which is the
// live condition, and the only condition in which any of this matters.
//
// It is NOT a claim about any real tokenizer. No assertion in this file depends on the
// exact ratio; they depend on there being two of them.
func standinTokens(s string) int {
	n, inWord := 0, false
	for _, r := range s {
		switch {
		case r == ' ' || r == '\n' || r == '\t' || r == '\r':
			inWord = false
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9'):
			if !inWord {
				n++
			}
			inWord = true
		default:
			n++
			inWord = false
		}
	}
	return n
}

// standinEndpoint is an embedding endpoint with a context of its own and a record of every
// input it was given. It is not an llm.InputCapacityAsker: it has no metadata surface and
// no probe, so the ladder reaches it at the resting width, which is the deployment's own
// starting condition once the probe has accepted.
type standinEndpoint struct {
	// maxTokens is its context, counted by standinTokens.
	maxTokens int
	// silent makes it refuse without naming either number — the generic 500 the
	// configured backend answers a much larger input with, whose only count is in prose
	// and is about a batch size rather than a context.
	silent bool
	dims   int

	mu       sync.Mutex
	inputs   []string
	refusals int
}

func (e *standinEndpoint) Embed(_ context.Context, text string) (*vector.EvaluationVector, error) {
	e.mu.Lock()
	e.inputs = append(e.inputs, text)
	n := standinTokens(text)
	if n > e.maxTokens {
		e.refusals++
		e.mu.Unlock()
		if e.silent {
			return nil, fmt.Errorf(`500 Internal Server Error {"error":{"code":500,"message":`+
				`"input (%d tokens) is too large to process. increase the physical batch size `+
				`(current batch size: 2048)","type":"server_error"}}`, n)
		}
		return nil, fmt.Errorf(`400 Bad Request {"error":{"code":400,"message":`+
			`"input (%d tokens) is larger than the max context size (%d tokens). skipping",`+
			`"type":"exceed_context_size_error","n_prompt_tokens":%d,"n_ctx":%d}}`,
			n, e.maxTokens, n, e.maxTokens)
	}
	e.mu.Unlock()

	sum := sha256.Sum256([]byte(text))
	v := make([]float64, e.dims)
	for i := range v {
		h := sha256.Sum256(append(sum[:], byte(i)))
		v[i] = float64(binary.BigEndian.Uint32(h[:4])%1000)/1000 + 0.001
	}
	return vector.New(v)
}

// seen returns every input the endpoint was given, in order. The worker calls Embed from
// its own goroutine, so the copy is taken under the lock.
func (e *standinEndpoint) seen() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.inputs...)
}

// count is how many inputs the endpoint has been given so far, so a later assertion can be
// made about ONE pass rather than about everything that has ever been sent.
func (e *standinEndpoint) count() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.inputs)
}

// widestAfter is the longest input, in bytes, among those given after the mark.
func (e *standinEndpoint) widestAfter(mark int) int {
	all := e.seen()
	w := 0
	for _, in := range all[mark:] {
		if len(in) > w {
			w = len(in)
		}
	}
	return w
}

func (e *standinEndpoint) refused() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.refusals
}

// widest is the longest input, in bytes, among those the endpoint was given that carry the
// seed — which is how a document is attributed here. It is the bytes the ENDPOINT saw, not
// a field anybody set.
func (e *standinEndpoint) widest(seed string) int {
	w := 0
	for _, in := range e.seen() {
		if strings.Contains(in, seed) && len(in) > w {
			w = len(in)
		}
	}
	return w
}

// denseDoc is a document whose material tokenizes densely — hyphenated identifiers, which
// standinTokens counts as three tokens to six or seven bytes. Its sections are far wider
// than the resting width on purpose, so the file is embedded as several windows and the
// first of them is a full-width request.
func denseDoc(seed string, sections, lines int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n", seed)
	for s := 0; s < sections; s++ {
		fmt.Fprintf(&b, "## Section %s-%d\n\n", seed, s)
		for l := 0; l < lines; l++ {
			fmt.Fprintf(&b, "%s-%d item-%d value-%d field-%d entry-%d index-%d count-%d.\n",
				seed, l, l, l, l, l, l, l)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// statedBoundStore installs the stand-in and returns the store, its data dir and the bound
// the ladder settled on before anything was embedded.
func statedBoundStore(t *testing.T, e *standinEndpoint, files map[string]string) (*FSGitStorage, string) {
	t.Helper()
	s, dir := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	for p, body := range files {
		_, err := s.WriteFileVersioned("ns", "proj", p, body, "")
		require.NoError(t, err)
	}
	require.True(t, s.WaitForWAL(WALDrainCeiling))
	s.SetVectorConfig(statedBoundConfig(e))
	return s, dir
}

func statedBoundConfig(e *standinEndpoint) *VectorIndexConfig {
	return &VectorIndexConfig{
		Embedder: e, Model: "standin", Dimensions: 8,
		BaseURL: "http://standin.invalid/v1", Provider: "openai", EndpointKind: "local",
	}
}

// §4, first pin and the whole item. A stand-in that refuses with a stated limit, then
// accepts: the SECOND file is cut at the stated limit and not at the bound the first was
// cut at — asserted in the bytes the stand-in receives.
func TestStatedBound_TheSecondFileIsCutAtTheStatedLimit(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestStatedBound_TheSecondFileIsCutAtTheStatedLimit")()
	const stated = 2048
	e := &standinEndpoint{maxTokens: stated, dims: 8}
	alpha, bravo := denseDoc("alpha", 2, 220), denseDoc("bravo", 2, 220)
	s, _ := statedBoundStore(t, e, map[string]string{"a.md": alpha, "b.md": bravo})

	// Where the deployment starts: nothing asked, nothing answered, the resting width.
	require.Equal(t, llm.RestingInputTokens(), s.vectorMaxBytes(),
		"the ladder did not start at the resting width, so this pins nothing about adopting a limit")

	ctx := context.Background()
	_, err := s.vectorEmbed(ctx, "ns", "proj", "a.md", []byte(alpha))
	require.NoError(t, err, "the narrowing did not rescue the first file, so the endpoint never accepted anything")

	require.Equal(t, 1, e.refused(),
		"the first file cost more than one refusal; the narrowing's own rescue was refused too")
	assert.Greater(t, e.widest("alpha"), stated,
		"the first file was never sent an input over the stated limit, so nothing was ever refused for size")
	require.Equal(t, stated, s.vectorMaxBytes(),
		"the endpoint stated its own limit and the bound is still what it was: the number was used to "+
			"rescue one file and thrown away")

	// The second file. Nothing about it differs from the first except when it was sent.
	_, err = s.vectorEmbed(ctx, "ns", "proj", "b.md", []byte(bravo))
	require.NoError(t, err)

	assert.LessOrEqual(t, e.widest("bravo"), stated,
		"the second file was cut at the old bound: the endpoint had already said what it takes and was "+
			"sent %d bytes anyway", e.widest("bravo"))
	assert.Equal(t, 1, e.refused(),
		"the second file was refused too, which is the failure this exists to end")
}

// §4, second pin. The bound survives a store reopen without another refusal — a limit
// discovered by refusal and forgotten at shutdown is a limit rediscovered by the same
// refusal at every start.
func TestStatedBound_SurvivesAStoreReopen(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestStatedBound_SurvivesAStoreReopen")()
	const stated = 2048
	first := &standinEndpoint{maxTokens: stated, dims: 8}
	alpha, bravo := denseDoc("alpha", 2, 220), denseDoc("bravo", 2, 220)
	s, dir := statedBoundStore(t, first, map[string]string{"a.md": alpha, "b.md": bravo})

	ctx := context.Background()
	_, err := s.vectorEmbed(ctx, "ns", "proj", "a.md", []byte(alpha))
	require.NoError(t, err)
	require.Equal(t, stated, s.vectorMaxBytes())
	require.NoError(t, s.Close())

	// A new process against the same data directory and the same endpoint.
	reopened, err := NewFSGitStorageWithOptions(dir, Options{})
	require.NoError(t, err)
	t.Cleanup(func() { _ = reopened.Close() })

	second := &standinEndpoint{maxTokens: stated, dims: 8}
	reopened.SetVectorConfig(statedBoundConfig(second))
	assert.Equal(t, stated, reopened.vectorMaxBytes(),
		"the restart began at the resting width again, so the endpoint is about to be taught the same "+
			"limit by the same refusals")

	_, err = reopened.vectorEmbed(ctx, "ns", "proj", "b.md", []byte(bravo))
	require.NoError(t, err)
	assert.Zero(t, second.refused(),
		"a document was refused after a restart by an endpoint that had already stated its limit")
	assert.LessOrEqual(t, second.widest("bravo"), stated)

	// And it is not carried across a different endpoint.
	elsewhere := &standinEndpoint{maxTokens: stated, dims: 8}
	other := statedBoundConfig(elsewhere)
	other.BaseURL = "http://somewhere-else.invalid/v1"
	reopened.SetVectorConfig(other)
	assert.Equal(t, llm.RestingInputTokens(), reopened.vectorMaxBytes(),
		"one server's stated limit was handed to another server")
}

// §4, third pin. A refusal that states no limit leaves the bound alone, and the narrowing
// still rescues the file — the two decisions were never the same decision, and reading a
// count out of prose is what inputlimit.go refuses to do.
func TestStatedBound_ARefusalThatStatesNoLimitLeavesTheBoundAlone(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestStatedBound_ARefusalThatStatesNoLimitLeavesTheBoundAlone")()
	e := &standinEndpoint{maxTokens: 2048, dims: 8, silent: true}
	alpha := denseDoc("alpha", 2, 220)
	s, dir := statedBoundStore(t, e, map[string]string{"a.md": alpha})

	_, err := s.vectorEmbed(context.Background(), "ns", "proj", "a.md", []byte(alpha))
	require.NoError(t, err, "the narrowing did not rescue a file refused without a stated limit")

	assert.Equal(t, llm.RestingInputTokens(), s.vectorMaxBytes(),
		"a bound was derived from a refusal that stated no limit; the only number in that message is "+
			"about a batch size and not a context")
	_, statErr := os.Stat(s.statedBoundPath())
	assert.True(t, os.IsNotExist(statErr),
		"a limit was recorded for an endpoint that never stated one (%s)",
		filepathJoinForMessage(dir))
}

// §4, fourth pin. The ceiling's arithmetic is unchanged: a stated limit of N tokens sends
// at most N BYTES. No ratio, no margin, no per-model table anywhere on this path.
func TestStatedBound_TheCeilingIsUnchanged(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestStatedBound_TheCeilingIsUnchanged")()
	const stated = 1723 // not 2048, so nothing can be passing by coincidence
	e := &standinEndpoint{maxTokens: stated, dims: 8}
	alpha, bravo := denseDoc("alpha", 2, 220), denseDoc("bravo", 2, 220)
	s, dir := statedBoundStore(t, e, map[string]string{"a.md": alpha, "b.md": bravo})

	ctx := context.Background()
	_, err := s.vectorEmbed(ctx, "ns", "proj", "a.md", []byte(alpha))
	require.NoError(t, err)

	assert.Equal(t, stated, s.vectorMaxBytes(),
		"the endpoint stated %d TOKENS and the bound is not that many bytes: a ratio or a margin was applied",
		stated)

	// What was written down is the endpoint's own unit, unconverted.
	raw, rerr := os.ReadFile(s.statedBoundPath())
	require.NoError(t, rerr, "the stated limit was adopted and not kept")
	var rec statedBoundRecord
	require.NoError(t, json.Unmarshal(raw, &rec))
	assert.Equal(t, stated, rec.Tokens, "the record holds a converted number and not the endpoint's own")
	assert.Equal(t, "http://standin.invalid/v1", rec.Endpoint.BaseURL)

	// And the rung it comes back on states both numbers, so the log line can name it.
	bound := deriveInputBound(statedBoundConfig(e), s.rememberedInputLimit(rec.Endpoint))
	assert.Equal(t, llm.InputSourceRemembered, bound.Source)
	assert.Equal(t, stated, bound.MaxBytes)
	assert.Equal(t, stated, bound.Tokens)

	_, err = s.vectorEmbed(ctx, "ns", "proj", "b.md", []byte(bravo))
	require.NoError(t, err)
	assert.LessOrEqual(t, e.widest("bravo"), stated)
	_ = dir
}

// §4, fifth pin, and the corpus-level statement the live server is failing. A build against
// an endpoint that refuses over its own limit completes with EVERY document indexed, at the
// cost of one refusal per bound change and not one per document.
//
// The second pass is part of the pin. Lowering the bound changes a build condition, so the
// stores built at the old one are stale and the sweep discards and rebuilds them — at the
// new bound, against an endpoint that no longer refuses. That is the whole cost of a wrong
// first guess: one refusal and one rebuild, once.
func TestStatedBound_ABuildCompletesWithEveryDocumentIndexed(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestStatedBound_ABuildCompletesWithEveryDocumentIndexed")()
	const stated = 2048
	e := &standinEndpoint{maxTokens: stated, dims: 8}
	files := map[string]string{}
	for i := 0; i < 12; i++ {
		files[fmt.Sprintf("doc-%02d.md", i)] = denseDoc(fmt.Sprintf("seed%02d", i), 2, 220)
	}
	s, _ := statedBoundStore(t, e, files)

	ctx := context.Background()
	s.reconcileAllVectors(ctx)

	short, err := s.WaitVectorReady(ctx, "ns", "proj")
	require.NoError(t, err)
	assert.Zero(t, short, "the pass concluded with %d document(s) missing from the index", short)
	_, _, embedded, failed, _, _ := s.VectorCounters()
	assert.EqualValues(t, len(files), embedded, "not every document was stored")
	assert.Zero(t, failed, "a document failed to embed against an endpoint that had stated its limit")
	assert.Equal(t, 1, e.refused(),
		"the endpoint refused %d times for %d documents: the bound is not being adopted and every "+
			"document pays the same refusal", e.refused(), len(files))
	require.Equal(t, stated, s.vectorMaxBytes())

	// The rebuild the changed bound asks for, and nothing refused during it.
	before := e.refused()
	s.reconcileAllVectors(ctx)
	short, err = s.WaitVectorReady(ctx, "ns", "proj")
	require.NoError(t, err)
	assert.Zero(t, short, "the rebuild at the adopted bound left %d document(s) out", short)
	assert.Equal(t, before, e.refused(),
		"the rebuild refused again, so the bound it rebuilt at is not the one the endpoint stated")
}

// filepathJoinForMessage keeps the assertion message above readable without importing
// path/filepath for one line.
func filepathJoinForMessage(dir string) string { return dir + "/.shoka/vector-input-limit.json" }

// §4, fifth pin, second ordering — and the one the live server is in. Most documents fit and
// a few do not, so the project's store is CREATED at the old bound and is already on disk when
// the limit arrives. Lowering the bound changes a build condition, so the next sweep discards
// that store and rebuilds it — at the adopted bound, against an endpoint that no longer
// refuses. One refusal and one rebuild, once, for the whole corpus.
func TestStatedBound_TheStoreBuiltAtTheOldBoundIsRebuilt(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestStatedBound_TheStoreBuiltAtTheOldBoundIsRebuilt")()
	const stated = 2048
	e := &standinEndpoint{maxTokens: stated, dims: 8}
	files := map[string]string{}
	for i := 0; i < 4; i++ {
		// Loose prose: at the resting width it is well under the endpoint's context, so
		// it is taken, exactly as the probe's own filler is.
		files[fmt.Sprintf("loose-%02d.md", i)] = plainDoc(fmt.Sprintf("loose%02d", i), 2, 200)
	}
	s, _ := statedBoundStore(t, e, files)

	ctx := context.Background()
	s.reconcileAllVectors(ctx)
	short, err := s.WaitVectorReady(ctx, "ns", "proj")
	require.NoError(t, err)
	require.Zero(t, short)
	require.Zero(t, e.refused(), "loose prose was refused; this fixture does not set up the case")
	require.Equal(t, llm.RestingInputTokens(), storedBuildConditions(s.vectorForRead("ns", "proj")).MaxBytes,
		"the store was not built at the resting width, so there is no old bound to be rebuilt from")
	_, _, _, _, _, rebuilds := s.VectorCounters()
	require.Zero(t, rebuilds)

	// One dense document arrives. It is refused once, rescued, and the endpoint's limit
	// becomes the bound — with the store already on disk at the old one.
	dense := denseDoc("dense", 2, 220)
	_, err = s.WriteFileVersioned("ns", "proj", "dense.md", dense, "")
	require.NoError(t, err)
	require.True(t, s.WaitForWAL(WALDrainCeiling))
	s.reconcileAllVectors(ctx)
	short, err = s.WaitVectorReady(ctx, "ns", "proj")
	require.NoError(t, err)
	require.Zero(t, short)
	require.Equal(t, 1, e.refused())
	require.Equal(t, stated, s.vectorMaxBytes())

	// The pass that finds the stale condition.
	mark := e.count()
	s.reconcileAllVectors(ctx)
	short, err = s.WaitVectorReady(ctx, "ns", "proj")
	require.NoError(t, err)

	_, _, _, _, _, rebuilds = s.VectorCounters()
	assert.EqualValues(t, 1, rebuilds,
		"the store built at the old bound was not rebuilt, so the index holds vectors of texts "+
			"cut at a width the endpoint refuses while its own conditions claim otherwise")
	assert.Zero(t, short, "the rebuild at the adopted bound left %d document(s) out", short)
	assert.Equal(t, stated, storedBuildConditions(s.vectorForRead("ns", "proj")).MaxBytes)
	assert.Equal(t, 1, e.refused(), "the rebuild refused again")
	assert.LessOrEqual(t, e.widestAfter(mark), stated,
		"the rebuild sent an input of %d bytes, wider than the limit the endpoint stated",
		e.widestAfter(mark))
}

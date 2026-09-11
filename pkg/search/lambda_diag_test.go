package search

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

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/document"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// The lambda measurement (2026-08-22 directive §3).
//
// `n` follows from the seats — a half is opened at the window and MMR selects the seats
// out of it. `lambda` follows from nothing, so it is measured here rather than
// picked, and what is reported is what each value DOES to the selected set on one fixed
// query over a corpus with real redundancy: which candidate is dropped, and which takes
// its place.
//
// # What is real and what is a fixture
//
// Real: the documents (test_data's own corpus, read and never written), the embeddings
// (the endpoint the deployment is configured with, asked as a client), every cosine, and
// the selection — this calls the same C.MMR the path calls, over a half built exactly as
// ToCvec builds it, except for the half's width: this instrument opens the set at
// noBound so that what the SELECTION does is not confounded by what a bound did.
//
// A fixture: the retrieval plumbing. The corpus here yields the documents this test read
// instead of a store yielding what it indexed, and one vector stands for a document
// rather than one per chunk — the shipped partition is the embedder's derived byte bound,
// and a head of each document is what this embeds. So the RANKING this measures is a
// ranking of documents by their heads, which is what makes the near-copies in test_data
// legible as near-copies; it is not a claim about where in a document an answer sits.
//
// # Why there is no score in the output
//
// There is no scored quality instrument here that survives the backend's nondeterminism,
// and averaging over runs would be counting. What is reported is the selection itself:
// the set at each lambda, the drops and the takes, and the cosine between a dropped
// candidate and the already-selected candidate it resembles. A reader decides from that.
//
// INERT unless SHOKA_LAMBDA is set:
//
//	SHOKA_LAMBDA=1 SHOKA_LAMBDA_EMBED_URL=http://.../v1/embeddings \
//	SHOKA_LAMBDA_EMBED_MODEL=... \
//	  go test ./pkg/search/ -run TestLambdaSelectionSweep -v -count=1
func TestLambdaSelectionSweep(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLambdaSelectionSweep")()
	if os.Getenv("SHOKA_LAMBDA") == "" {
		t.Skip("SHOKA_LAMBDA unset — the lambda measurement, not part of the gate")
	}
	url := os.Getenv("SHOKA_LAMBDA_EMBED_URL")
	require.NotEmpty(t, url, "SHOKA_LAMBDA_EMBED_URL names the embedding endpoint; nothing here has a default")
	model := os.Getenv("SHOKA_LAMBDA_EMBED_MODEL")
	root := os.Getenv("SHOKA_LAMBDA_CORPUS")
	require.NotEmpty(t, root, "SHOKA_LAMBDA_CORPUS names the corpus directory to read")
	query := os.Getenv("SHOKA_LAMBDA_QUERY")
	require.NotEmpty(t, query, "SHOKA_LAMBDA_QUERY is the fixed query")

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()

	docs := lambdaCorpus(t, root)
	t.Logf("corpus: %d documents under %s", len(docs), root)
	t.Logf("query : %q", query)

	texts := make([]string, 0, len(docs)+1)
	texts = append(texts, query)
	for _, d := range docs {
		texts = append(texts, d.head)
	}
	vecs := lambdaEmbed(t, ctx, url, model, texts)
	t.Logf("embedded %d texts at %s (model %q)", len(vecs), url, model)

	qv, err := vector.New(vecs[0])
	require.NoError(t, err)

	// The half, built the way ToCvec builds it: a set under NO bound — MMR's input is
	// the retrieval — each document admitted with the question's own measurement of it.
	corpus := &testCorpus{name: "lambda", vec: qv}
	q := askOf(t, corpus, query, 0)
	q = q.embedded(qv)
	cvec := q.candidates(noBound, aPool)
	all := make([]lambdaScored, 0, len(docs))
	for i, d := range docs {
		ev, verr := vector.New(vecs[i+1])
		require.NoError(t, verr)
		ch, cerr := document.NewStoredChunk(document.NewFileRef(d.path), 0, document.Span{}, []document.Window{{Vec: ev}}, d.head, false)
		require.NoError(t, cerr)
		sim, serr := document.Cosine(q, ch)
		require.NoError(t, serr)
		all = append(all, lambdaScored{d.path, ch, sim})
	}
	// The retrieval's own order: cosine, best first. The gate holds all of it.
	sort.SliceStable(all, func(i, j int) bool { return all[i].sim > all[j].sim })
	for _, s := range all {
		if aerr := cvec.admit(s.chunk, s.sim); aerr != nil {
			break
		}
	}
	seats := additions(q.in.limit)
	t.Logf("\n[1] the half: %d retrieved, %d to select", cvec.Len(), seats)
	for i, k := range cvec.Keys() {
		t.Logf("    %2d  cos=%.4f  %s", i+1, all[i].sim, k)
	}

	byKey := map[string]lambdaScored{}
	for _, s := range all {
		byKey[s.path] = s
	}

	base := ""
	var prev []string
	for _, lam := range lambdaValues() {
		picks, perr := cvec.MMR(lam, seats)
		require.NoError(t, perr)
		got := picks.Keys()
		t.Logf("\n[2] lambda=%.2f — %d selected of %d", lam, len(got), cvec.Len())
		if base == "" {
			base = strings.Join(got, "\n")
			for i, k := range got {
				t.Logf("    %2d  %s", i+1, k)
			}
			prev = got
			continue
		}
		dropped, taken := lambdaDiff(prev, got)
		if len(dropped) == 0 && len(taken) == 0 {
			t.Logf("    identical membership to the previous lambda")
		}
		for _, d := range dropped {
			// Which already-selected candidate does the dropped one resemble? That is
			// the whole of why MMR declined it, so it is reported with the number.
			near, cos := lambdaNearest(byKey, got, byKey[d])
			t.Logf("    DROPPED %s  (cos %.4f with the selected %s)", d, cos, near)
		}
		for _, k := range taken {
			t.Logf("    TAKEN   %s  (cos %.4f with the question)", k, byKey[k].sim)
		}
		if !equalOrder(prev, got) {
			t.Logf("    order  : %s", strings.Join(got[:min(10, len(got))], " "))
		}
		prev = got
	}
}

func lambdaValues() []float64 {
	if v := os.Getenv("SHOKA_LAMBDA_VALUES"); v != "" {
		var out []float64
		for _, p := range strings.Split(v, ",") {
			f, err := strconv.ParseFloat(strings.TrimSpace(p), 64)
			if err == nil {
				out = append(out, f)
			}
		}
		return out
	}
	return []float64{1.0, 0.9, 0.8, 0.7, 0.5, 0.3, 0.0}
}

type lambdaDoc struct {
	path string
	head string
}

// lambdaCorpus reads the markdown under root, in path order, and takes a bounded head of
// each. Read only: nothing here writes to the corpus it measures on.
func lambdaCorpus(t *testing.T, root string) []lambdaDoc {
	t.Helper()
	const headBytes = 4000
	var out []lambdaDoc
	require.NoError(t, filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".md") {
			return nil
		}
		data, rerr := os.ReadFile(p)
		if rerr != nil {
			return nil
		}
		head := string(data)
		if len(head) > headBytes {
			head = head[:headBytes]
		}
		rel, _ := filepath.Rel(root, p)
		out = append(out, lambdaDoc{path: rel, head: head})
		return nil
	}))
	sort.Slice(out, func(i, j int) bool { return out[i].path < out[j].path })
	if v := os.Getenv("SHOKA_LAMBDA_DOCS"); v != "" {
		n, err := strconv.Atoi(v)
		require.NoError(t, err)
		if n < len(out) {
			out = out[:n]
		}
	}
	return out
}

// lambdaEmbed asks the already-running endpoint, one request per text. It starts nothing,
// loads nothing and unloads nothing: it is an HTTP client.
func lambdaEmbed(t *testing.T, ctx context.Context, url, model string, texts []string) [][]float64 {
	t.Helper()
	out := make([][]float64, 0, len(texts))
	for i, txt := range texts {
		body := map[string]any{"input": txt}
		if model != "" {
			body["model"] = model
		}
		blob, err := json.Marshal(body)
		require.NoError(t, err)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(blob))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		resp, err := testspan.Client(t, "lambda").Do(req)
		require.NoError(t, err, "embedding text %d", i)
		var parsed struct {
			Data []struct {
				Embedding []float64 `json:"embedding"`
			} `json:"data"`
		}
		derr := json.NewDecoder(resp.Body).Decode(&parsed)
		resp.Body.Close()
		require.NoError(t, derr, "embedding text %d", i)
		require.Equal(t, http.StatusOK, resp.StatusCode, "embedding text %d", i)
		require.Len(t, parsed.Data, 1, "embedding text %d", i)
		require.NotEmpty(t, parsed.Data[0].Embedding, "embedding text %d", i)
		out = append(out, parsed.Data[0].Embedding)
	}
	return out
}

func lambdaDiff(prev, got []string) (dropped, taken []string) {
	in := func(ss []string, s string) bool {
		for _, x := range ss {
			if x == s {
				return true
			}
		}
		return false
	}
	for _, p := range prev {
		if !in(got, p) {
			dropped = append(dropped, p)
		}
	}
	for _, g := range got {
		if !in(prev, g) {
			taken = append(taken, g)
		}
	}
	return dropped, taken
}

// lambdaScored is one document as the retrieval left it: its path, the chunk carrying its
// vector, and the question's own measurement of it.
type lambdaScored struct {
	path  string
	chunk document.Chunk
	sim   float64
}

func lambdaNearest(byKey map[string]lambdaScored, selected []string, of lambdaScored) (string, float64) {
	best, bestCos := "", -2.0
	for _, k := range selected {
		s, ok := byKey[k]
		if !ok {
			continue
		}
		cos, err := document.Cosine(of.chunk, s.chunk)
		if err != nil {
			continue
		}
		if cos > bestCos {
			best, bestCos = k, cos
		}
	}
	return best, bestCos
}

func equalOrder(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

package llm

// EmbedBatch's contract (2026-08-09).
//
// The embeddings endpoint takes an array and returns one datum per input, each carrying
// the INDEX of the input it belongs to. Order of arrival is not part of that contract, so
// an implementation that trusted it would be relying on something the API does not
// promise — and a silent mis-association is the worst possible failure here: one
// document's vector stored under another document's chunk, indistinguishable from a
// correct index until a search returns the wrong file.
//
// These pin the placement, and every way the response can fail to describe the request.

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// embedServer serves /v1/embeddings from a caller-supplied response builder, and records
// the inputs it was sent so "did this travel in ONE request" is checkable.
type embedServer struct {
	got    [][]string
	body   func(inputs []string) any
	status int
}

func (e *embedServer) start(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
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
		e.got = append(e.got, inputs)
		w.Header().Set("Content-Type", "application/json")
		if e.status != 0 {
			w.WriteHeader(e.status)
		}
		require.NoError(t, json.NewEncoder(w).Encode(e.body(inputs)))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// datum builds one response entry: a vector whose first value identifies the text, so a
// mis-association is visible rather than merely possible.
func datum(index int, mark float64) map[string]any {
	return map[string]any{"object": "embedding", "index": index, "embedding": []float64{mark, 0.5}}
}

func okBody(order []int) func([]string) any {
	return func(inputs []string) any {
		data := make([]map[string]any, 0, len(inputs))
		for _, i := range order {
			data = append(data, datum(i, float64(i)))
		}
		return map[string]any{"object": "list", "model": "m", "data": data}
	}
}

func batchEmbedder(t *testing.T, url string) BatchEmbedder {
	t.Helper()
	t.Setenv("OPENAI_API_KEY", "test")
	e, err := NewEmbedder(LLMConfig{Provider: ProviderOpenAI, BaseURL: url, Model: "m"})
	require.NoError(t, err)
	b, ok := e.(BatchEmbedder)
	require.True(t, ok, "the openai embedder must offer batch embedding")
	return b
}

// THE CONTRACT: one request, and entry i is the embedding of texts[i].
func TestEmbedBatch_OneRequestInInputOrder(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEmbedBatch_OneRequestInInputOrder")()
	srv := &embedServer{body: okBody([]int{0, 1, 2, 3})}
	e := batchEmbedder(t, srv.start(t))

	texts := []string{"alpha", "beta", "gamma", "delta"}
	out, err := e.EmbedBatch(context.Background(), texts)
	require.NoError(t, err)

	require.Len(t, srv.got, 1, "every text must travel in ONE request")
	assert.Equal(t, texts, srv.got[0], "and in the order given")
	require.Len(t, out, len(texts))
	for i, v := range out {
		assert.Equal(t, float64(i), v.Values()[0], "entry %d must be the embedding of texts[%d]", i, i)
		assert.Equal(t, 2, v.Width())
	}
}

// The response is placed by INDEX, not by arrival order. This is the failure that would
// otherwise be invisible: a backend free to answer out of order would silently swap two
// documents' vectors.
func TestEmbedBatch_PlacesByIndexNotByArrivalOrder(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEmbedBatch_PlacesByIndexNotByArrivalOrder")()
	srv := &embedServer{body: okBody([]int{3, 0, 2, 1})}
	e := batchEmbedder(t, srv.start(t))

	out, err := e.EmbedBatch(context.Background(), []string{"a", "b", "c", "d"})
	require.NoError(t, err)
	require.Len(t, out, 4)
	for i, v := range out {
		assert.Equal(t, float64(i), v.Values()[0],
			"a shuffled response must still land each vector on its own input")
	}
}

// A response that does not describe the request is an error, never a guess.
func TestEmbedBatch_RejectsAResponseThatDoesNotDescribeTheRequest(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEmbedBatch_RejectsAResponseThatDoesNotDescribeTheRequest")()
	cases := map[string]struct {
		body func([]string) any
		want string
	}{
		"too few vectors": {
			body: func(in []string) any {
				return map[string]any{"data": []map[string]any{datum(0, 0)}}
			},
			want: "carried 1 vectors for 3 inputs",
		},
		"index out of range": {
			body: func(in []string) any {
				return map[string]any{"data": []map[string]any{datum(0, 0), datum(1, 1), datum(9, 9)}}
			},
			want: "outside the 3 inputs",
		},
		"repeated index": {
			body: func(in []string) any {
				return map[string]any{"data": []map[string]any{datum(0, 0), datum(1, 1), datum(1, 1)}}
			},
			want: "repeated index 1",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			srv := &embedServer{body: tc.body}
			e := batchEmbedder(t, srv.start(t))
			_, err := e.EmbedBatch(context.Background(), []string{"a", "b", "c"})
			require.Error(t, err)
			assert.True(t, strings.Contains(err.Error(), tc.want),
				"want an error naming %q, got %v", tc.want, err)
		})
	}
}

// An empty batch makes no request. A caller looping over groups must not have to guard it.
func TestEmbedBatch_EmptyMakesNoRequest(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEmbedBatch_EmptyMakesNoRequest")()
	srv := &embedServer{body: okBody(nil)}
	e := batchEmbedder(t, srv.start(t))
	out, err := e.EmbedBatch(context.Background(), nil)
	require.NoError(t, err)
	assert.Empty(t, out)
	assert.Empty(t, srv.got, "no texts, no request")
}

// Embed and EmbedBatch send the same text and read the same vector out, so a caller can
// use either without knowing which it got.
func TestEmbedBatch_AgreesWithEmbedOnOneText(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEmbedBatch_AgreesWithEmbedOnOneText")()
	srv := &embedServer{body: okBody([]int{0})}
	e := batchEmbedder(t, srv.start(t))

	single, err := e.Embed(context.Background(), "only")
	require.NoError(t, err)
	batched, err := e.EmbedBatch(context.Background(), []string{"only"})
	require.NoError(t, err)
	require.Len(t, batched, 1)
	assert.Equal(t, single.Values(), batched[0].Values())
	assert.Equal(t, single.Width(), batched[0].Width())
	require.Len(t, srv.got, 2)
	assert.Equal(t, []string{"only"}, srv.got[0])
	assert.Equal(t, []string{"only"}, srv.got[1])
}

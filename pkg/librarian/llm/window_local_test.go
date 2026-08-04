package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// localRuntime fakes ollama's two metadata endpoints. ps carries the models the
// runtime has LOADED; show carries a model's trained length.
type localRuntime struct {
	ps    map[string]int // model -> the loaded runner's context_length
	show  map[string]int // model -> trained context_length
	calls map[string]int
}

func (r *localRuntime) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/ps", func(w http.ResponseWriter, _ *http.Request) {
		r.calls["ps"]++
		models := []map[string]any{}
		for m, n := range r.ps {
			models = append(models, map[string]any{"name": m, "model": m, "context_length": n})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"models": models})
	})
	mux.HandleFunc("/api/show", func(w http.ResponseWriter, req *http.Request) {
		r.calls["show"]++
		var body struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(req.Body).Decode(&body)
		n, ok := r.show[body.Model]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model_info": map[string]any{"llama.context_length": n},
		})
	})
	return mux
}

func newLocalRuntime(t *testing.T, ps, show map[string]int) string {
	t.Helper()
	rt := &localRuntime{ps: ps, show: show, calls: map[string]int{}}
	srv := httptest.NewServer(rt.handler())
	t.Cleanup(srv.Close)
	return srv.URL + "/v1"
}

// A LOADED model's window comes from /api/ps — the runner's own number, and the
// only one that describes what will actually be served.
func TestLocalRuntimeWindow_ResidentModelUsesPS(t *testing.T) {
	base := newLocalRuntime(t,
		map[string]int{"gpt-oss:20b": 65536},
		map[string]int{"gpt-oss:20b": 131072})

	n, src, err := localRuntimeWindow(context.Background(), base, "gpt-oss:20b")
	require.NoError(t, err)
	assert.Equal(t, 65536, n)
	assert.Equal(t, WindowSourceAPI, src)
}

// TestLocalRuntimeWindow_NonResidentModelDoesNotAdoptTheTrainedLength is the
// never-widen-on-a-guess rule at its sharpest. /api/show reports 131072 — twice the
// window this runtime actually serves — and the derivation must not take it. It
// clamps to the floor and labels the result "ceiling", which is a PLACEHOLDER: the
// caller re-derives once the model is loaded (Librarian.refreshProvisionalWindow).
func TestLocalRuntimeWindow_NonResidentModelDoesNotAdoptTheTrainedLength(t *testing.T) {
	base := newLocalRuntime(t,
		map[string]int{"some-other-model": 8192}, // gpt-oss:20b is NOT loaded
		map[string]int{"gpt-oss:20b": 131072})

	n, src, err := localRuntimeWindow(context.Background(), base, "gpt-oss:20b")
	require.NoError(t, err)
	assert.Equal(t, FloorLocal, n, "the trained length is never adopted as the served window")
	assert.NotEqual(t, 131072, n)
	assert.Equal(t, WindowSourceCeiling, src)
}

// The same model, once it becomes resident, derives the real window — which is the
// transition the whole fix turns on.
func TestLocalRuntimeWindow_BecomingResidentChangesTheAnswer(t *testing.T) {
	rt := &localRuntime{
		ps:    map[string]int{},
		show:  map[string]int{"gpt-oss:20b": 131072},
		calls: map[string]int{},
	}
	srv := httptest.NewServer(rt.handler())
	t.Cleanup(srv.Close)
	base := srv.URL + "/v1"

	n, src, err := localRuntimeWindow(context.Background(), base, "gpt-oss:20b")
	require.NoError(t, err)
	require.Equal(t, FloorLocal, n)
	require.Equal(t, WindowSourceCeiling, src)

	// A chat call loads the runner; that is what the librarian's first round-trip
	// does, and it is why re-deriving after it works.
	rt.ps["gpt-oss:20b"] = 65536

	n, src, err = localRuntimeWindow(context.Background(), base, "gpt-oss:20b")
	require.NoError(t, err)
	assert.Equal(t, 65536, n)
	assert.Equal(t, WindowSourceAPI, src)
}

// Nothing answers: no number is invented.
func TestLocalRuntimeWindow_NothingReportedIsAnError(t *testing.T) {
	base := newLocalRuntime(t, map[string]int{}, map[string]int{})
	n, src, err := localRuntimeWindow(context.Background(), base, "gpt-oss:20b")
	assert.Error(t, err)
	assert.Zero(t, n)
	assert.Equal(t, WindowSourceFallback, src)
}

// A trained length at or below the floor is reported as-is rather than raised to
// it — a runtime genuinely serving 2048 must not be told it has 4096.
func TestLocalRuntimeWindow_SmallTrainedLengthIsNotRaisedToTheFloor(t *testing.T) {
	base := newLocalRuntime(t, map[string]int{}, map[string]int{"tiny": 2048})
	n, src, err := localRuntimeWindow(context.Background(), base, "tiny")
	require.NoError(t, err)
	assert.Equal(t, 2048, n)
	assert.Equal(t, WindowSourceCeiling, src)
}

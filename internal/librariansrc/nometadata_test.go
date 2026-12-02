package librariansrc_test

// A diagnostic's store never asks the endpoint's metadata (directives 2026-10-16-the-new-models
// and 2026-10-17-questions-over-the-datasets, "no /v1/models").
//
// The vector store derives how much text one embedding request may carry, and one rung of that
// derivation (storage.deriveInputBound, llm.InputCapacityAsker.StatedInputCapacity) reads the
// endpoint's metadata: GET <base>/models/<id>, GET <base>/models, POST /api/show and GET
// /api/v0/models. Separately the store derives the model's IDENTITY (storage.deriveModelIdentity)
// and, unless one is declared (VectorIndexConfig.ModelIdentity), reads GET /api/tags for it. A diagnostic that hands the store the embedder it built asks all four of the
// operator's endpoint. Two diagnostics of this branch did exactly that (TestDiagRealCorpora,
// TestDiagRankersOnDatasets) while their reports said no /v1/models had been called; measured
// against a stand-in server, the unwrapped embedder asks the four and the wrapped one asks none.
//
// Two pins, neither of which reaches a backend:
//
//  1. the wrapper (dmNoMetadataEmbedder) keeps the four paths from a stand-in server;
//  2. every diagnostic that builds a store over an embedder it constructed hands the store the
//     wrapper's value, by name. The files are listed here, so a diagnostic added to this family
//     is added to the list, and the list is checked against the files that exist.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/internal/storage/storagetest"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// metadataPaths are the paths the store's metadata rung asks.
var metadataPaths = []string{"/v1/models", "/v1/models/m", "/api/show", "/api/v0/models", "/api/tags"}

// noMetadataDiagFiles are the diagnostics that build a store over an embedder of their own.
var noMetadataDiagFiles = []string{
	"realcorpora_diag_test.go",
	"datasetquestions_rank_diag_test.go",
	"fusedscores_diag_test.go",
	"wherefails_diag_test.go",
	"systemonelabels_diag_test.go",
}

func TestTheWrapperKeepsTheStoreFromTheEndpointsMetadata(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheWrapperKeepsTheStoreFromTheEndpointsMetadata")()
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.Path)
		mu.Unlock()
		if r.URL.Path != "/v1/embeddings" {
			http.NotFound(w, r)
			return
		}
		var req struct{ Input any }
		_ = json.NewDecoder(r.Body).Decode(&req)
		n := 1
		if l, ok := req.Input.([]any); ok {
			n = len(l)
		}
		data := make([]map[string]any, n)
		for i := range data {
			data[i] = map[string]any{"object": "embedding", "index": i, "embedding": []float64{0.1, 0.2, 0.3}}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": data, "model": "m",
			"usage": map[string]int{"prompt_tokens": 1, "total_tokens": 1}})
	}))
	defer srv.Close()

	built, err := llm.NewEmbedder(llm.LLMConfig{Provider: "openai", BaseURL: srv.URL + "/v1", Model: "m", RequestTimeout: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	s, err := storage.NewFSGitStorage(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.CreateProject("ns", "p"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.WriteFileVersioned("ns", "p", "a.md", "# a\n\nhello world\n", ""); err != nil {
		t.Fatal(err)
	}
	s.WaitForWAL(storage.WALDrainCeiling)
	ctx := context.Background()
	s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: dmNoMetadataEmbedder{inner: built}, Model: "m", Provider: "openai", BaseURL: srv.URL + "/v1",
		ModelIdentity: "diagnostic:m"})
	storagetest.StartVectorWorker(t, s, 0)
	if _, err := s.WaitVectorReady(ctx, "ns", "p"); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	embedded := 0
	for _, r := range seen {
		for _, p := range metadataPaths {
			if r == "GET "+p || r == "POST "+p {
				t.Errorf("the store asked the endpoint's metadata: %s (all requests: %v)", r, seen)
			}
		}
		if r == "POST /v1/embeddings" {
			embedded++
		}
	}
	if embedded == 0 {
		t.Errorf("the stand-in saw no embedding request, so this pin proved nothing: %v", seen)
	}
}

func TestEveryDiagnosticThatBuildsAStoreOverItsOwnEmbedderHandsItTheWrapper(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEveryDiagnosticThatBuildsAStoreOverItsOwnEmbedderHandsItTheWrapper")()
	cfgEmbedder := regexp.MustCompile(`VectorIndexConfig\{Embedder:\s*([A-Za-z0-9_.]+)`)
	listed := map[string]bool{}
	for _, f := range noMetadataDiagFiles {
		listed[f] = true
		b, err := os.ReadFile(f)
		if err != nil {
			if os.IsNotExist(err) {
				continue // a diagnostic of this family not written yet: listed so that it cannot be written unpinned
			}
			t.Fatal(err)
		}
		ms := cfgEmbedder.FindAllStringSubmatch(string(b), -1)
		if len(ms) == 0 {
			t.Errorf("%s builds no store over an embedder; take it off the list", f)
		}
		for _, m := range ms {
			if m[1] != "storeEmbedder" {
				t.Errorf("%s hands the store %q, not the wrapper's value storeEmbedder", f, m[1])
			}
		}
		if !strings.Contains(string(b), "dmNoMetadataEmbedder{inner:") {
			t.Errorf("%s never builds the wrapper", f)
		}
		if got, want := strings.Count(string(b), `ModelIdentity: "diagnostic:" + E`), len(ms); got != want {
			t.Errorf("%s sets a declared ModelIdentity on %d of its %d vector configs; without one the store reads GET /api/tags", f, got, want)
		}
	}
	if len(listed) != len(noMetadataDiagFiles) {
		t.Errorf("a file is listed twice")
	}
}

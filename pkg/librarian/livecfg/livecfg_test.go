package livecfg_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/librarian/livecfg"
)

// liveDoc is a config document of the shape a deployment actually has: the
// librarian block is one section among several, and the others are keys this
// package must ignore rather than reject.
const liveDoc = `
storage:
  base_dir: "./data"
server:
  http:
    listen: "0.0.0.0:8088"
librarian:
  provider: "openai"
  model: "a-model:20b"
  base_url: "http://127.0.0.1:65500/v1"
  max_steps: 4
  classifier:
    enabled: true
    embedding_model: an-embedder
`

func write(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	return p
}

func TestReadTakesTheLibrarianBlockOutOfAWholeDocument(t *testing.T) {
	b, err := livecfg.Read(write(t, liveDoc))
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if b.Provider != "openai" || b.Model != "a-model:20b" || b.BaseURL != "http://127.0.0.1:65500/v1" || b.MaxSteps != 4 {
		t.Errorf("backend = %+v", b)
	}
	// The classifier's endpoint and provider are omitted in the document and
	// resolve to the librarian's own, as they do for the server.
	if !b.Classifier.Enabled || b.Classifier.Model != "an-embedder" {
		t.Errorf("classifier = %+v", b.Classifier)
	}
	if b.Classifier.Provider != "openai" || b.Classifier.BaseURL != "http://127.0.0.1:65500/v1" {
		t.Errorf("classifier did not inherit the librarian's endpoint: %+v", b.Classifier)
	}
}

// A document that names no model is a skip that names the file, never a default.
// This is the assertion that makes "no fallback chain" a property rather than a
// claim: if any default model name were compiled in, Read would return it here.
func TestAConfigThatNamesNoModelIsNotADefault(t *testing.T) {
	_, err := livecfg.Read(write(t, "storage:\n  base_dir: \"./data\"\n"))
	if !errors.Is(err, livecfg.ErrNoModel) {
		t.Fatalf("err = %v, want ErrNoModel", err)
	}
	// A mistyped key is the same case, not a silently wrong backend.
	_, err = livecfg.Read(write(t, "librarian:\n  provider: openai\n  mdoel: a-model:20b\n"))
	if !errors.Is(err, livecfg.ErrNoModel) {
		t.Fatalf("typo'd key: err = %v, want ErrNoModel", err)
	}
}

func TestResolveWithoutAPathNamesTheVariable(t *testing.T) {
	t.Setenv(livecfg.PathEnv, "")
	_, err := livecfg.Resolve()
	if !errors.Is(err, livecfg.ErrNoPath) {
		t.Fatalf("err = %v, want ErrNoPath", err)
	}
	if !strings.Contains(err.Error(), livecfg.PathEnv) {
		t.Errorf("the error must name %s: %v", livecfg.PathEnv, err)
	}
}

func TestResolveReadsThePathTheVariableNames(t *testing.T) {
	p := write(t, liveDoc)
	t.Setenv(livecfg.PathEnv, p)
	b, err := livecfg.Resolve()
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if b.Source != p || b.Model != "a-model:20b" {
		t.Errorf("backend = %+v, want source %s", b, p)
	}
}

func TestKeyEnvsFollowTheProvider(t *testing.T) {
	for _, tc := range []struct {
		provider string
		want     []string
	}{
		{"anthropic", []string{"ANTHROPIC_API_KEY"}},
		{"openai", []string{"OPENAI_API_KEY"}},
		{"gemini", []string{"GEMINI_API_KEY", "GOOGLE_API_KEY"}},
		{"", nil},
	} {
		got := livecfg.Backend{Provider: tc.provider}.KeyEnvs()
		if strings.Join(got, ",") != strings.Join(tc.want, ",") {
			t.Errorf("provider %q: KeyEnvs = %v, want %v", tc.provider, got, tc.want)
		}
	}
}

func TestHostPortAndOrigin(t *testing.T) {
	for _, tc := range []struct{ in, host, origin string }{
		{"http://localhost:11434/v1", "localhost:11434", "http://localhost:11434"},
		{"http://localhost:11434", "localhost:11434", "http://localhost:11434"},
		{"https://api.example.com/v1", "api.example.com:443", "https://api.example.com"},
		{"http://example.com/v1/chat/completions", "example.com:80", "http://example.com"},
	} {
		if got := livecfg.HostPort(tc.in); got != tc.host {
			t.Errorf("HostPort(%q) = %q, want %q", tc.in, got, tc.host)
		}
		if got := livecfg.Origin(tc.in); got != tc.origin {
			t.Errorf("Origin(%q) = %q, want %q", tc.in, got, tc.origin)
		}
	}
}

func TestSameTagTreatsAnAbsentTagAsLatest(t *testing.T) {
	if !livecfg.SameTag("nomic-embed-text", "nomic-embed-text:latest") {
		t.Error("an untagged name and its :latest are the same model")
	}
	if livecfg.SameTag("a:20b", "a:7b") {
		t.Error("different tags are different models")
	}
	if livecfg.SameTag("", "") {
		t.Error("nothing is not resident")
	}
}

// Residency is read off the endpoint's own listing. The three cases the gates
// distinguish: it says the model is held, it says it is not, and it does not
// speak residency at all.
func TestResidencyIsReadOffTheEndpointsListing(t *testing.T) {
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.Method+" "+r.URL.Path)
		if r.URL.Path != "/api/ps" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{"models":[{"model":"a-model:20b","name":"a-model:20b"},{"model":"an-embedder:latest","name":"an-embedder:latest"}]}`))
	}))
	defer srv.Close()

	ctx := context.Background()
	loaded, known, err := livecfg.Resident(ctx, srv.URL+"/v1", "a-model:20b")
	if err != nil || !known || !loaded {
		t.Errorf("resident model: loaded=%v known=%v err=%v", loaded, known, err)
	}
	// An untagged configured name still matches what the endpoint tags :latest.
	if loaded, known, _ = livecfg.Resident(ctx, srv.URL+"/v1", "an-embedder"); !known || !loaded {
		t.Errorf("untagged name: loaded=%v known=%v", loaded, known)
	}
	if loaded, known, _ = livecfg.Resident(ctx, srv.URL+"/v1", "not-loaded:1b"); !known || loaded {
		t.Errorf("absent model: loaded=%v known=%v", loaded, known)
	}
	// Only the listing was ever asked for — a residency check issues no generation.
	for _, a := range asked {
		if a != "GET /api/ps" {
			t.Errorf("residency asked for %q; it must only read the listing", a)
		}
	}
}

func TestAnEndpointThatDoesNotSpeakResidencyIsNotAnAnswer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	loaded, known, err := livecfg.Resident(context.Background(), srv.URL+"/v1", "a-model:20b")
	if err != nil {
		t.Fatalf("Resident: %v", err)
	}
	if known || loaded {
		t.Errorf("a 404 states no residency: loaded=%v known=%v", loaded, known)
	}
}

package livecfg_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/librarian/livecfg"
	"github.com/sopranoworks/shoka/pkg/testspan"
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
  embedding:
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
	defer testspan.Open(t, testspan.Assert, "TestReadTakesTheLibrarianBlockOutOfAWholeDocument")()
	b, err := livecfg.Read(write(t, liveDoc))
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if b.Provider != "openai" || b.Model != "a-model:20b" || b.BaseURL != "http://127.0.0.1:65500/v1" {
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
	defer testspan.Open(t, testspan.Assert, "TestAConfigThatNamesNoModelIsNotADefault")()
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
	defer testspan.Open(t, testspan.Assert, "TestResolveWithoutAPathNamesTheVariable")()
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
	defer testspan.Open(t, testspan.Assert, "TestResolveReadsThePathTheVariableNames")()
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
	defer testspan.Open(t, testspan.Assert, "TestKeyEnvsFollowTheProvider")()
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
	defer testspan.Open(t, testspan.Assert, "TestHostPortAndOrigin")()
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

// # Three residency tests stood here — REMOVED 2026-09-03 (open.md item AO)
//
// `TestSameTagTreatsAnAbsentTagAsLatest`, `TestResidencyIsReadOffTheEndpointsListing`
// and `TestAnEndpointThatDoesNotSpeakResidencyIsNotAnAnswer`, with the functions they
// covered: `SameTag`, `normTag`, `Resident` and `ResidentNames`.
//
// **What they asserted**: that a listing at `GET {origin}/api/ps` was read rather than
// generated from, that an untagged configured name matched what the endpoint tags
// `:latest`, and that an endpoint answering 404 states no residency rather than an empty
// one. All three were true of the code they covered.
//
// **Why the subject is gone**: the reading existed to stop a gate causing a load, on the
// premise that a load evicts what the deployment is serving. The premise does not hold —
// an endpoint evicting in order to serve the model it is configured for is doing what it
// was configured to do, and one that refuses instead states its reason in the response.
// Deleting the tests with the functions rather than leaving them over a dead route is the
// point of the item; the record of what they held is here so it is not lost with them.

// TestTheCeilingIsResolvedNotPassedThrough is the pin for the gap that made every
// live quality result on this branch a result about an unbounded generation: until
// 2026-08-26 livecfg did not decode request_timeout at all, libbench built its client
// without one, and llm.LLMConfig documents a zero RequestTimeout as no ceiling.
//
// A gate must not run unbounded because a deployment left a key out, so an absent,
// zero or negative value resolves here exactly as it does in the server's
// applyDefaults. internal/config's TestLivecfgResolvesTheSameRequestTimeoutDefault
// holds the two resolutions to the same number.
func TestTheCeilingIsResolvedNotPassedThrough(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheCeilingIsResolvedNotPassedThrough")()
	t.Run("absent is the default, not zero", func(t *testing.T) {
		b, err := livecfg.Read(write(t, liveDoc)) // liveDoc states no request_timeout
		if err != nil {
			t.Fatalf("Read: %v", err)
		}
		if b.RequestTimeout != livecfg.DefaultRequestTimeout {
			t.Errorf("an absent request_timeout resolved to %v, not the default %v — a gate "+
				"would then grade a generation the server would have cut off",
				b.RequestTimeout, livecfg.DefaultRequestTimeout)
		}
	})

	t.Run("a stated value is that value", func(t *testing.T) {
		b, err := livecfg.Read(write(t, strings.Replace(liveDoc,
			"  base_url: \"http://127.0.0.1:65500/v1\"\n", "  base_url: \"http://127.0.0.1:65500/v1\"\n  request_timeout: \"7s\"\n", 1)))
		if err != nil {
			t.Fatalf("Read: %v", err)
		}
		if b.RequestTimeout != 7*time.Second {
			t.Errorf("request_timeout: \"7s\" resolved to %v", b.RequestTimeout)
		}
	})

	t.Run("zero and negative resolve like absent", func(t *testing.T) {
		for _, spelling := range []string{"0", "\"0s\"", "\"-1s\""} {
			b, err := livecfg.Read(write(t, strings.Replace(liveDoc,
				"  base_url: \"http://127.0.0.1:65500/v1\"\n", "  base_url: \"http://127.0.0.1:65500/v1\"\n  request_timeout: "+spelling+"\n", 1)))
			if err != nil {
				t.Fatalf("Read(%s): %v", spelling, err)
			}
			if b.RequestTimeout != livecfg.DefaultRequestTimeout {
				t.Errorf("request_timeout: %s resolved to %v, not the default %v",
					spelling, b.RequestTimeout, livecfg.DefaultRequestTimeout)
			}
		}
	})

	t.Run("the reranker is read as written, with no default", func(t *testing.T) {
		b, err := livecfg.Read(write(t, liveDoc))
		if err != nil {
			t.Fatalf("Read: %v", err)
		}
		if b.RerankURL != "" || b.RerankModel != "" {
			t.Errorf("a document naming no reranker produced %q/%q; absent must stay absent, "+
				"because a nil judge is a deployment's own shipped ranking", b.RerankURL, b.RerankModel)
		}
		withCE := strings.Replace(liveDoc, "  base_url: \"http://127.0.0.1:65500/v1\"\n",
			"  base_url: \"http://127.0.0.1:65500/v1\"\n  rerank_url: \"http://127.0.0.1:65501/v1/rerank\"\n  rerank_model: \"a-judge\"\n", 1)
		b2, err2 := livecfg.Read(write(t, withCE))
		if err2 != nil {
			t.Fatalf("Read: %v", err2)
		}
		if b2.RerankURL != "http://127.0.0.1:65501/v1/rerank" || b2.RerankModel != "a-judge" {
			t.Errorf("reranker = %q/%q", b2.RerankURL, b2.RerankModel)
		}
	})
}

func TestKeyIsOptionalAtAnOperatorsAddress(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestKeyIsOptionalAtAnOperatorsAddress")()
	t.Setenv("OPENAI_API_KEY", "")
	if ok, _ := (livecfg.Backend{Provider: "openai", BaseURL: "http://localhost:1/v1"}).KeyPresent(); !ok {
		t.Error("openai at an operator's base_url was reported as missing a key")
	}
	if ok, _ := (livecfg.Backend{Provider: "openai"}).KeyPresent(); ok {
		t.Error("hosted openai with no key was reported as having one")
	}
}

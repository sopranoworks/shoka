package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"time"
)

var (
	buildOnce sync.Once
	builtBin  string
	buildErr  error
)

// cliRefusalDeadline bounds the three runs of the built binary below. Each of them is a
// REFUSAL path: the binary exits 2, 3 or 4 after at most one request to an httptest server
// running inside this same test process, so there is no remote endpoint for it to wait on.
//
// DERIVED only as far as it can be: the refusals are sub-second and the smallest honest
// bound is the floor cmd/shoka-test's own deadlineFor applies to every derived deadline —
// thirty seconds, below which a loaded machine turns into a failure rather than a delay.
const cliRefusalDeadline = 30 * time.Second

// benchBinary builds cmd/librarian-bench ONCE per test process (so -count=30 does
// not rebuild it thirty times) and returns the binary path.
func benchBinary(t *testing.T) string {
	t.Helper()
	buildOnce.Do(func() {
		builtBin = filepath.Join(os.TempDir(), "librarian-bench-clitest")
		// BOUNDED. DERIVED as in cmd/shoka's own build helper: 16.38 s measured against an
		// empty GOCACHE on this machine on 2026-09-11, four times that is 65.5 s, and the
		// constant is the next whole minute above it.
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		out, err := exec.CommandContext(ctx, "go", "build", "-o", builtBin, ".").CombinedOutput()
		if err != nil {
			buildErr = err
			t.Logf("build output:\n%s", out)
		}
	})
	if buildErr != nil {
		t.Fatalf("build: %v", buildErr)
	}
	return builtBin
}

// backendServer is an OpenAI-compatible endpoint that answers a chat completion for the models
// it holds and 404s the rest, and records every request line it was sent. It serves NO listing:
// a request to any other path is recorded and answered 404, which is how the tests below show
// the preflight asks nothing but the model.
type backendServer struct {
	*httptest.Server
	mu    sync.Mutex
	paths []string
}

func newBackend(t *testing.T, models ...string) *backendServer {
	t.Helper()
	b := &backendServer{}
	have := map[string]bool{}
	for _, m := range models {
		have[m] = true
	}
	b.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		b.paths = append(b.paths, r.Method+" "+r.URL.Path)
		b.mu.Unlock()
		if r.Method != http.MethodPost || r.URL.Path != "/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var body struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		if !have[body.Model] {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{
				"message": "model not found", "type": "invalid_request_error", "code": "model_not_found"}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "p", "object": "chat.completion", "model": body.Model,
			"choices": []map[string]any{{"index": 0, "message": map[string]string{"role": "assistant", "content": "pong"}, "finish_reason": "stop"}},
			"usage":   map[string]int{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2},
		})
	}))
	t.Cleanup(b.Close)
	return b
}

func (b *backendServer) seen() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.paths...)
}

// TestPreflight covers the gate directly with the product's own checks: a model that answers
// => 0, one that does not => 3. The server below has no listing and no pull, and every
// request it saw must be a chat completion: the preflight asks the model, not the catalogue.
func TestPreflight(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestPreflight")()
	t.Setenv("OPENAI_API_KEY", "placeholder")
	srv := newBackend(t, "present-model")
	ctx := context.Background()

	present := []libbench.Config{{Provider: "openai", BaseURL: srv.URL, Model: "present-model"}}
	if code := preflight(ctx, present, llm.CheckHealth, llm.CheckEmbedHealth); code != 0 {
		t.Errorf("preflight(present) = %d, want 0", code)
	}

	absent := []libbench.Config{{Provider: "openai", BaseURL: srv.URL, Model: "absent-model"}}
	if code := preflight(ctx, absent, llm.CheckHealth, llm.CheckEmbedHealth); code != 3 {
		t.Errorf("preflight(absent) = %d, want 3 (refuse, never pull)", code)
	}
	for _, p := range srv.seen() {
		if p != "POST /chat/completions" {
			t.Errorf("the preflight sent %q; it must send one chat completion per model and nothing else", p)
		}
	}
}

// One request per distinct model, whatever the number of cells that use it; the embedder is
// checked at ITS endpoint with the embedding check, and a cell without Vector asks no embedder.
func TestPreflight_AsksEachDistinctModelOnceAtItsOwnEndpoint(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestPreflight_AsksEachDistinctModelOnceAtItsOwnEndpoint")()
	var chat, embed []llm.LLMConfig
	okChat := func(_ context.Context, c llm.LLMConfig) llm.HealthResult {
		chat = append(chat, c)
		return llm.HealthResult{Kind: llm.HealthReady}
	}
	okEmbed := func(_ context.Context, c llm.LLMConfig) llm.HealthResult {
		embed = append(embed, c)
		return llm.HealthResult{Kind: llm.HealthReady}
	}
	cfgs := []libbench.Config{
		{Provider: "anthropic", Model: "m", Vector: true, EmbedModel: "e", EmbedProvider: "openai", EmbedBaseURL: "http://emb/v1"},
		{Provider: "anthropic", Model: "m", Vector: true, EmbedModel: "e", EmbedProvider: "openai", EmbedBaseURL: "http://emb/v1"},
		{Provider: "anthropic", Model: "m2", EmbedModel: "e"},
	}
	if code := preflight(context.Background(), cfgs, okChat, okEmbed); code != 0 {
		t.Fatalf("preflight = %d, want 0", code)
	}
	if len(chat) != 2 || chat[0].Model != "m" || chat[1].Model != "m2" {
		t.Errorf("chat checks = %+v, want one each for m and m2", chat)
	}
	if len(embed) != 1 || embed[0].Provider != "openai" || embed[0].BaseURL != "http://emb/v1" || embed[0].Model != "e" {
		t.Errorf("embedding checks = %+v, want exactly one, at the embedder's own provider and address", embed)
	}
}

// TestCLIRefusals proves the end-to-end exit codes by building the binary and running it: exit
// 2 without the acknowledgement flag, and exit 3 for a model that does not answer — whether it
// is absent or the credential its provider reads is unset (against a local stub backend: no
// real inference, no pull, no listing).
//
// There is no exit 4. It was "OPENAI_API_KEY is unset", demanded whichever provider the arm
// named. A HOSTED provider's missing credential is that provider's check's auth_failed,
// reported by the variable's NAME under exit 3; an operator's address takes the key optionally.
func TestCLIRefusals(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCLIRefusals")()
	if testing.Short() {
		t.Skip("builds the binary; skipped in -short")
	}
	bin := benchBinary(t)

	t.Run("exit 2 without ack", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), cliRefusalDeadline)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, "--cases", "smoke")
		err := cmd.Run()
		if code := exitCode(err); code != 2 {
			t.Errorf("exit = %d, want 2", code)
		}
	})

	run := func(t *testing.T, srv *backendServer, model, key string) (int, string) {
		t.Helper()
		cfgYAML := "configs:\n  - name: t\n    provider: openai\n    base_url: " + srv.URL + "\n    model: " + model + "\n    max_steps: 4\n"
		cfgPath := filepath.Join(t.TempDir(), "bench.yaml")
		if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o644); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), cliRefusalDeadline)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, "--i-understand-this-hits-a-live-backend", "--configs", cfgPath, "--cases", "smoke")
		cmd.Env = append(os.Environ(), "OPENAI_API_KEY="+key)
		var stderr strings.Builder
		cmd.Stderr = &stderr
		return exitCode(cmd.Run()), stderr.String()
	}

	t.Run("exit 3 for a model that does not answer", func(t *testing.T) {
		srv := newBackend(t, "some-other-model")
		if code, _ := run(t, srv, "absent-model", "placeholder"); code != 3 {
			t.Errorf("exit = %d, want 3", code)
		}
	})

	// An operator's address takes the key optionally (2026-10-22), so no key at a base_url is no
	// refusal: the request is made, and what refuses is the endpoint's answer. The variable is
	// not named, because nothing about it was wrong.
	t.Run("exit 3 for an absent model at an operator's address with no key, after the request", func(t *testing.T) {
		srv := newBackend(t, "some-other-model")
		code, stderr := run(t, srv, "absent-model", "")
		if code != 3 {
			t.Errorf("exit = %d, want 3 (the endpoint does not answer for the model)", code)
		}
		if strings.Contains(stderr, "OPENAI_API_KEY") {
			t.Errorf("stderr names a variable nothing demanded:\n%s", stderr)
		}
		if got := srv.seen(); len(got) != 1 || got[0] != "POST /chat/completions" {
			t.Errorf("the preflight must make exactly one chat request with no key, saw %v", got)
		}
	})
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	if ee, ok := err.(*exec.ExitError); ok {
		return ee.ExitCode()
	}
	return -1
}

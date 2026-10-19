package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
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

// modelsServer serves the OpenAI-compatible /v1/models list with the given ids.
func modelsServer(t *testing.T, ids ...string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/models", func(w http.ResponseWriter, r *http.Request) {
		data := make([]map[string]string, 0, len(ids))
		for _, id := range ids {
			data = append(data, map[string]string{"id": id})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": data})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// TestPreflight covers the model-presence gate directly: present => 0, absent => 3.
// The stub never offers a pull endpoint, proving the preflight only reads the list.
func TestPreflight(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestPreflight")()
	srv := modelsServer(t, "present-model")
	ctx := context.Background()

	present := []libbench.Config{{Provider: "openai", BaseURL: srv.URL, Model: "present-model"}}
	if code := preflight(ctx, present); code != 0 {
		t.Errorf("preflight(present) = %d, want 0", code)
	}

	absent := []libbench.Config{{Provider: "openai", BaseURL: srv.URL, Model: "absent-model"}}
	if code := preflight(ctx, absent); code != 3 {
		t.Errorf("preflight(absent) = %d, want 3 (refuse, never pull)", code)
	}
}

// TestCLIRefusals proves the end-to-end exit codes by building the binary and
// running it: exit 2 without the acknowledgement flag, exit 3 for an absent model
// (against a local stub backend — no real inference, no pull), and exit 4 with no
// bearer token in the environment.
//
// The exit-4 case is new with 2026-08-20: the bench used to SET
// OPENAI_API_KEY="bench" over whatever the operator had exported, which is a value
// written into source that reaches a live request. It refuses instead. The order
// matters and is pinned by the exit-3 case running with no key set: presence is
// the more specific refusal, so it wins.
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

	t.Run("exit 3 for absent model", func(t *testing.T) {
		srv := modelsServer(t, "some-other-model")
		cfgYAML := "configs:\n  - name: t\n    provider: openai\n    base_url: " + srv.URL + "\n    model: absent-model\n    max_steps: 4\n"
		cfgPath := filepath.Join(t.TempDir(), "bench.yaml")
		if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o644); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), cliRefusalDeadline)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, "--i-understand-this-hits-a-live-backend", "--configs", cfgPath, "--cases", "smoke")
		err := cmd.Run()
		if code := exitCode(err); code != 3 {
			t.Errorf("exit = %d, want 3", code)
		}
	})

	t.Run("exit 4 with no bearer token", func(t *testing.T) {
		srv := modelsServer(t, "present-model")
		cfgYAML := "configs:\n  - name: t\n    provider: openai\n    base_url: " + srv.URL + "\n    model: present-model\n    max_steps: 4\n"
		cfgPath := filepath.Join(t.TempDir(), "bench.yaml")
		if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o644); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), cliRefusalDeadline)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, "--i-understand-this-hits-a-live-backend", "--configs", cfgPath, "--cases", "smoke")
		cmd.Env = append(os.Environ(), "OPENAI_API_KEY=")
		err := cmd.Run()
		if code := exitCode(err); code != 4 {
			t.Errorf("exit = %d, want 4 (no bearer token, model present)", code)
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

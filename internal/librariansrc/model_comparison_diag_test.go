package librariansrc_test

// Four synthesis models, one question (2026-08-05).
//
// Everything built over the past week was tuned with gpt-oss:20b as the synthesis
// model, because until today nothing else could be reached. This drives the SAME
// Shoka build, the SAME corpus copy, the SAME question, the SAME embedding model and
// the SAME max_steps against a different synthesis model, so that only synthesis
// varies.
//
// Every outgoing request and response is captured through a recording proxy — the
// same instrument for all four, so the capture itself cannot differ between them.
// The proxy NEVER writes a credential: it redacts every credential header and every
// query value before anything reaches disk.
//
// INERT unless SHOKA_CMP_CORPUS and SHOKA_CMP_OUT are set. Run:
//
//	SHOKA_CMP_CORPUS=<copy>/data SHOKA_CMP_OUT=/tmp/run \
//	SHOKA_CMP_PROVIDER=openai SHOKA_CMP_MODEL=gpt-oss:20b \
//	SHOKA_CMP_UPSTREAM=http://localhost:11434 SHOKA_CMP_STYLE=/v1 \
//	  go test ./internal/librariansrc/ -run TestModelComparison -v -count=1 -timeout 90m

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/librariansrc"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
)

// cmpRedact are the headers whose VALUES must never reach disk.
var cmpRedact = []string{"authorization", "x-api-key", "x-goog-api-key", "api-key"}

type cmpProxy struct {
	mu       sync.Mutex
	n        int
	outDir   string
	upstream string
	srv      *httptest.Server
}

func newCmpProxy(t *testing.T, upstream, outDir string) *cmpProxy {
	t.Helper()
	p := &cmpProxy{upstream: upstream, outDir: outDir}
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 8<<20))
		req, err := http.NewRequestWithContext(r.Context(), r.Method, p.upstream+r.URL.RequestURI(),
			strings.NewReader(string(body)))
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		for k, vs := range r.Header {
			if strings.EqualFold(k, "Host") || strings.EqualFold(k, "Accept-Encoding") {
				continue
			}
			for _, v := range vs {
				req.Header.Add(k, v)
			}
		}
		resp, err := (&http.Client{Timeout: 30 * time.Minute}).Do(req)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, err.Error())
			return
		}
		defer resp.Body.Close()
		rb, _ := io.ReadAll(resp.Body)

		// Record only the exchanges that are actual generation calls; metadata reads
		// are recorded too but numbered separately by their path.
		p.mu.Lock()
		p.n++
		n := p.n
		p.mu.Unlock()
		if p.outDir != "" {
			hdr := map[string]any{"method": r.Method, "path": r.URL.EscapedPath(), "status": resp.StatusCode}
			var creds []string
			for _, h := range cmpRedact {
				if r.Header.Get(h) != "" {
					creds = append(creds, h)
				}
			}
			hdr["credential_headers_present"] = creds
			meta, _ := json.MarshalIndent(hdr, "", " ")
			_ = os.WriteFile(filepath.Join(p.outDir, fmt.Sprintf("%03d-meta.json", n)), meta, 0o644)
			_ = os.WriteFile(filepath.Join(p.outDir, fmt.Sprintf("%03d-req.json", n)), body, 0o644)
			_ = os.WriteFile(filepath.Join(p.outDir, fmt.Sprintf("%03d-resp.json", n)), rb, 0o644)
		}
		for k, vs := range resp.Header {
			for _, v := range vs {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(rb)
	}))
	t.Cleanup(p.srv.Close)
	return p
}

func TestModelComparison(t *testing.T) {
	base := os.Getenv("SHOKA_CMP_CORPUS")
	outRoot := os.Getenv("SHOKA_CMP_OUT")
	if base == "" || outRoot == "" {
		t.Skip("SHOKA_CMP_CORPUS / SHOKA_CMP_OUT unset — diagnostic harness, not part of the gate")
	}
	provider := denv("SHOKA_CMP_PROVIDER", "openai")
	model := denv("SHOKA_CMP_MODEL", "gpt-oss:20b")
	upstream := denv("SHOKA_CMP_UPSTREAM", "http://localhost:11434")
	style := denv("SHOKA_CMP_STYLE", "/v1") // appended to the proxy URL to form base_url
	if style == "none" {
		// denv treats an empty value as unset, so an explicit sentinel is needed for
		// the gemini style, whose SDK appends /v1beta itself. Without it the base
		// became proxy+/v1 and the SDK produced /v1/v1beta/... — caught by the §1
		// parity step, which is what that step is for.
		style = ""
	}
	ns := denv("SHOKA_CMP_NS", "rohrpost")
	proj := denv("SHOKA_CMP_PROJECT", "rohrpost-dev")
	question := denv("SHOKA_CMP_QUESTION",
		"Is the Handler agent selectable per Order, or is it a single fixed configuration?")
	runs := 5
	if v := os.Getenv("SHOKA_CMP_RUNS"); v != "" {
		_, _ = fmt.Sscanf(v, "%d", &runs)
	}
	maxSteps := 8
	if v := os.Getenv("SHOKA_CMP_MAX_STEPS"); v != "" {
		_, _ = fmt.Sscanf(v, "%d", &maxSteps)
	}
	require.NoError(t, os.MkdirAll(outRoot, 0o755))

	// The EMBEDDER is held constant across every model: nomic-embed-text on the local
	// ollama, addressed directly rather than through the proxy, so retrieval is
	// byte-identical whatever the synthesis model is.
	const embedBase = "http://localhost:11434/v1"
	t.Setenv("OPENAI_API_KEY", denv("SHOKA_CMP_OPENAI_KEY", os.Getenv("OPENAI_API_KEY")))

	ctx, cancel := context.WithTimeout(context.Background(), 85*time.Minute)
	defer cancel()

	s, err := storage.NewFSGitStorage(base)
	require.NoError(t, err)
	defer s.Close()
	embedder, err := llm.NewEmbedder(llm.LLMConfig{Provider: "openai", BaseURL: embedBase, Model: "nomic-embed-text"})
	require.NoError(t, err)
	s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: embedder, Model: "nomic-embed-text",
		Provider: "openai", BaseURL: embedBase})
	root, err := s.ProjectPath(ns, proj)
	require.NoError(t, err)

	for i := 1; i <= runs; i++ {
		runDir := filepath.Join(outRoot, fmt.Sprintf("r%02d", i))
		require.NoError(t, os.MkdirAll(runDir, 0o755))
		p := newCmpProxy(t, upstream, runDir)

		c, cerr := llm.NewClient(llm.LLMConfig{Provider: provider, BaseURL: p.srv.URL + style, Model: model})
		require.NoError(t, cerr)
		lib := librarian.New(c, maxSteps).
			WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))
		lib.SetFingerprint(librarian.Fingerprint{Provider: provider, BaseURL: p.srv.URL + style, Model: model})
		lib.DeriveWindow(ctx)

		corpus := librariansrc.NewCorpus(s, ns, proj).WithVectorSearch(s)
		corpus.WithChunkFilter(detEmbed{embedder}, question)

		start := time.Now()
		res, askErr := lib.Ask(ctx, librarian.Request{
			Question: question, Root: root, IgnorePatterns: []string{".shoka*"}, Corpus: corpus,
		})
		took := time.Since(start)

		var calls []string
		for _, c := range res.Calls {
			calls = append(calls, c.Tool+" "+c.Path)
		}
		summary := fmt.Sprintf(
			"provider=%s model=%s run=%d\nbudget_tokens=%d budget_source=%s budget_attempts=%d\n"+
				"steps=%d tool_calls=%d forced_final=%v strategy=%s\n"+
				"answer_len=%d err=%v wall=%s\n",
			provider, model, i,
			res.Trace.BudgetTokens, res.Trace.BudgetSource, res.Trace.BudgetAttempts,
			res.Trace.Steps, len(res.Calls), res.Trace.ForcedFinal, res.Trace.Strategy,
			len(res.Answer), askErr, took.Round(time.Millisecond))
		require.NoError(t, os.WriteFile(filepath.Join(runDir, "summary.txt"), []byte(summary), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(runDir, "answer.txt"), []byte(res.Answer), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(runDir, "calls.txt"), []byte(strings.Join(calls, "\n")), 0o644))
		t.Logf("run %d: %s", i, strings.ReplaceAll(strings.TrimSpace(summary), "\n", " | "))
	}
}

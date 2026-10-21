package librariansrc_test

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

// Determinism harness for the 2026-08-04 "answer every time" directive. It runs
// ask_the_librarian once against a corpus copy with EVERY outgoing HTTP request
// and response body captured verbatim, and writes them to a directory so two runs
// can be diffed byte for byte.
//
// INERT unless SHOKA_DET_CORPUS and SHOKA_DET_OUT are set. Run:
//
//	SHOKA_DET_CORPUS=<copy>/data SHOKA_DET_OUT=/tmp/run1 OPENAI_API_KEY=ollama \
//	  go test ./internal/librariansrc/ -run TestDeterminismCapture -v -count=1 -timeout 30m

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/librariansrc"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

func denv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func TestDeterminismCapture(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDeterminismCapture")()
	base := os.Getenv("SHOKA_DET_CORPUS")
	outDir := os.Getenv("SHOKA_DET_OUT")
	if base == "" || outDir == "" {
		t.Skip("SHOKA_DET_CORPUS / SHOKA_DET_OUT unset — diagnostic harness, not part of the gate")
	}
	ns := denv("SHOKA_DET_NS", "rohrpost")
	proj := denv("SHOKA_DET_PROJECT", "rohrpost-dev")
	baseURL := denv("SHOKA_DET_BASE_URL", diagBase())
	model := denv("SHOKA_DET_MODEL", diagModel())
	embedModel := denv("SHOKA_DET_EMBED_MODEL", diagEmbed())
	question := denv("SHOKA_DET_QUESTION",
		"Is the Handler agent selectable per Order, or is it a single fixed configuration?")
	maxSteps := 8
	if v := os.Getenv("SHOKA_DET_MAX_STEPS"); v != "" {
		_, _ = fmt.Sscanf(v, "%d", &maxSteps)
	}
	require.NoError(t, os.MkdirAll(outDir, 0o755))
	diagKey(t)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()

	s, err := storage.NewFSGitStorage(base)
	require.NoError(t, err)
	defer s.Close()

	embedder, err := llm.NewEmbedder(llm.LLMConfig{Provider: "openai", BaseURL: baseURL, Model: embedModel})
	require.NoError(t, err)
	_, err = embedder.Embed(ctx, "probe")
	require.NoError(t, err)
	s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: embedder, Model: embedModel, Provider: "openai", BaseURL: baseURL})

	corpus := librariansrc.NewCorpus(s, ns, proj).WithVectorSearch(s)

	cc := llm.NewCapturingClient(llm.LLMConfig{Provider: "openai", BaseURL: baseURL, Model: model})
	lib := librarian.New(cc, maxSteps).WithLogger(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})))
	lib.SetFingerprint(librarian.Fingerprint{Provider: "openai", BaseURL: baseURL, Model: model})
	// The window is DECLARED, never derived: an explicit window is the documented override and
	// is what keeps a cross-model comparison about the MODEL rather than about two different
	// budgets, and deriving one would read the backend's model metadata (diagwindow_test.go).
	// SHOKA_DET_CONTEXT_TOKENS is this diagnostic's own spelling and wins; otherwise the
	// shared SHOKA_DIAG_CONTEXT_TOKENS declares it, and an absent declaration stops the run.
	if v := os.Getenv("SHOKA_DET_CONTEXT_TOKENS"); v != "" {
		var tok int
		_, _ = fmt.Sscanf(v, "%d", &tok)
		if tok > 0 {
			lib.SetContextWindow(tok, model)
		} else {
			declareDiagWindow(t, lib)
		}
	} else {
		declareDiagWindow(t, lib)
	}
	// The judge is the STORE's, exactly as the server installs it.
	if os.Getenv("SHOKA_DET_RERANK") == "1" {
		s.SetRerankJudge(crossEncoderJudge(t, os.Getenv("SHOKA_DET_RERANK_URL"), os.Getenv("SHOKA_DET_RERANK_MODEL")))
	}

	root, err := s.ProjectPath(ns, proj)
	require.NoError(t, err)

	res, askErr := lib.Ask(ctx, librarian.Request{
		Question: question, Root: root, IgnorePatterns: []string{".shoka*"}, Corpus: corpus,
	})

	// One file per exchange, request and response pretty-printed so a diff points
	// at a field rather than at a 40 KB line.
	n := 0
	for _, ex := range cc.Exchanges {
		if !strings.Contains(ex.URL, "chat/completions") {
			continue
		}
		n++
		write := func(suffix string, body []byte) {
			var v any
			out := body
			if json.Unmarshal(body, &v) == nil {
				if pretty, e := json.MarshalIndent(v, "", " "); e == nil {
					out = pretty
				}
			}
			require.NoError(t, os.WriteFile(filepath.Join(outDir, fmt.Sprintf("%02d-%s.json", n, suffix)), out, 0o644))
		}
		write("req", ex.RequestBody)
		write("resp", ex.ResponseBody)
	}

	summary := fmt.Sprintf("exchanges=%d steps=%d budget_tokens=%d budget_source=%s strategy=%s "+
		"forced_final=%v tool_calls=%d answer_len=%d err=%v\n",
		n, res.Trace.Steps, res.Trace.BudgetTokens, res.Trace.BudgetSource, res.Trace.Strategy,
		res.Trace.ForcedFinal, len(res.Calls), len(res.RawAnswer), askErr)
	require.NoError(t, os.WriteFile(filepath.Join(outDir, "summary.txt"), []byte(summary), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(outDir, "answer.txt"), []byte(res.Answer), 0o644))
	var calls []string
	for i, c := range res.Calls {
		calls = append(calls, fmt.Sprintf("%02d %s %s", i, c.Tool, c.Path))
	}
	require.NoError(t, os.WriteFile(filepath.Join(outDir, "calls.txt"), []byte(strings.Join(calls, "\n")), 0o644))
	t.Log(summary)
}

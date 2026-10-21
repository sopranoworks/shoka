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

// End-to-end verification of the overflow correction against the real backend
// (2026-08-04). 9524047 derives 131,072 on this host where 65,536 is served, so the
// first overflow is expected by design; this drives several queries in ONE process
// and reports what each one derived, whether it overflowed, and what the budget
// became.
//
// INERT unless SHOKA_CONV_CORPUS is set. Run:
//
//	SHOKA_CONV_CORPUS=<copy>/data OPENAI_API_KEY=ollama \
//	  go test ./internal/librariansrc/ -run TestOverflowConvergence -v -count=1 -timeout 60m

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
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

func TestOverflowConvergence(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestOverflowConvergence")()
	base := os.Getenv("SHOKA_CONV_CORPUS")
	outDir := os.Getenv("SHOKA_CONV_OUT")
	if base == "" || outDir == "" {
		t.Skip("SHOKA_CONV_CORPUS / SHOKA_CONV_OUT unset — diagnostic harness, not part of the gate")
	}
	ns, proj := "rohrpost", "rohrpost-dev"
	baseURL := diagBase()
	model := denv("SHOKA_CONV_MODEL", diagModel())
	question := denv("SHOKA_CONV_QUESTION",
		"Summarise everything the corpus records about the Handler: how it is launched, "+
			"which model it runs, how Orders reach it, and every change made to it.")
	firstSteps := 60
	if v := os.Getenv("SHOKA_CONV_FIRST_STEPS"); v != "" {
		_, _ = fmt.Sscanf(v, "%d", &firstSteps)
	}
	require.NoError(t, os.MkdirAll(outDir, 0o755))
	diagKey(t)

	ctx, cancel := context.WithTimeout(context.Background(), 55*time.Minute)
	defer cancel()

	s, err := storage.NewFSGitStorage(base)
	require.NoError(t, err)
	defer s.Close()
	embedder, err := llm.NewEmbedder(llm.LLMConfig{Provider: "openai", BaseURL: baseURL, Model: diagEmbed()})
	require.NoError(t, err)
	s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: embedder, Model: diagEmbed(), Provider: "openai", BaseURL: baseURL})

	cc := llm.NewCapturingClient(llm.LLMConfig{Provider: "openai", BaseURL: baseURL, Model: model})
	lib := librarian.New(cc, firstSteps).WithLogger(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})))
	lib.SetFingerprint(librarian.Fingerprint{Provider: "openai", BaseURL: baseURL, Model: model})

	// §1: the derivation, before any query.
	declareDiagWindow(t, lib)
	t.Logf("=== §1 DERIVED (before any query) ===")
	t.Logf("  the harness asserts nothing here; the value is reported from the trace below")

	root, err := s.ProjectPath(ns, proj)
	require.NoError(t, err)

	ask := func(label string, steps int, padChars int) {
		lib.SetMaxSteps(steps)
		q := question
		if padChars > 0 {
			// Construct a request that exceeds the SERVED window on its first call
			// while sitting under the DERIVED one. The loop's own transcript does not
			// reach 65,536 tokens on this corpus — the model answers first — so the
			// stimulus is put in the question, which is sent verbatim in every
			// request. This exercises exactly the path under test: a request the
			// backend refuses for size, its error, and what the budget does with it.
			q = question + "\n\nContext the caller supplied:\n" + strings.Repeat(
				"The Handler is launched by DoveHopper with a fixed command line. ", padChars/64)
		}
		corpus := librariansrc.NewCorpus(s, ns, proj).WithVectorSearch(s)
		start := time.Now()
		res, askErr := lib.Ask(ctx, librarian.Request{
			Question: q, Root: root, IgnorePatterns: []string{".shoka*"}, Corpus: corpus,
		})
		took := time.Since(start)
		t.Logf("--- %s (max_steps=%d, question_chars=%d) ---", label, steps, len(q))
		t.Logf("  budget_tokens=%d source=%s strategy=%s steps=%d max_context_chars=%d",
			res.Trace.BudgetTokens, res.Trace.BudgetSource, res.Trace.Strategy,
			res.Trace.Steps, res.Trace.MaxContextChars)
		t.Logf("  overflow=%s  answer_len=%d  err=%v  wall=%s",
			res.Trace.Overflow.String(), len(res.RawAnswer), askErr, took.Round(time.Millisecond))
	}

	ask("QUERY 1 (constructed to exceed the served window)", 4, 280000)
	ask("QUERY 2 (must run on the corrected budget)", 8, 0)
	ask("QUERY 3 (the corrected value must persist)", 8, 0)

	// Every exchange, verbatim, so the refusal and what it stated can be quoted.
	n := 0
	for _, ex := range cc.Exchanges {
		if !strings.Contains(ex.URL, "chat/completions") {
			continue
		}
		n++
		name := fmt.Sprintf("%03d-%d", n, ex.StatusCode)
		_ = os.WriteFile(filepath.Join(outDir, name+"-req.json"), compactOrRaw(ex.RequestBody), 0o644)
		_ = os.WriteFile(filepath.Join(outDir, name+"-resp.json"), compactOrRaw(ex.ResponseBody), 0o644)
	}
	t.Logf("captured %d chat exchanges to %s", n, outDir)
}

// TestBlindCorrectionOnThisHost is §4 of the 2026-08-04 blind-correction directive:
// against the REAL backend and a copy of the corpus, a query whose assembled context
// exceeds what is served must be ANSWERED, not come back empty.
//
// The stimulus is built from both ends, because only one of them is reducible. The
// question is padded to raise the FIXED cost — that part no budget can shrink, since
// the caller's question is sent verbatim in every request — and the corpus supplies
// the rest through documents the model reads, which IS what the budget bounds. So
// the first attempt overflows and the retry, running at a smaller window, admits
// less and fits.
//
// INERT unless SHOKA_BLIND_CORPUS is set. Run:
//
//	SHOKA_BLIND_CORPUS=<copy>/data OPENAI_API_KEY=ollama \
//	  go test ./internal/librariansrc/ -run TestBlindCorrectionOnThisHost -v -count=1 -timeout 60m
func TestBlindCorrectionOnThisHost(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBlindCorrectionOnThisHost")()
	base := os.Getenv("SHOKA_BLIND_CORPUS")
	if base == "" {
		t.Skip("SHOKA_BLIND_CORPUS unset — diagnostic harness, not part of the gate")
	}
	ns, proj := denv("SHOKA_BLIND_NS", "rohrpost"), denv("SHOKA_BLIND_PROJECT", "rohrpost-dev")
	baseURL := denv("SHOKA_BLIND_BASE_URL", diagBase())
	model := denv("SHOKA_BLIND_MODEL", diagModel())
	steps := 40
	if v := os.Getenv("SHOKA_BLIND_STEPS"); v != "" {
		_, _ = fmt.Sscanf(v, "%d", &steps)
	}
	padChars := 100000
	if v := os.Getenv("SHOKA_BLIND_PAD"); v != "" {
		_, _ = fmt.Sscanf(v, "%d", &padChars)
	}
	diagKey(t)

	ctx, cancel := context.WithTimeout(context.Background(), 55*time.Minute)
	defer cancel()

	s, err := storage.NewFSGitStorage(base)
	require.NoError(t, err)
	defer s.Close()
	embedder, err := llm.NewEmbedder(llm.LLMConfig{Provider: "openai", BaseURL: baseURL, Model: diagEmbed()})
	require.NoError(t, err)
	s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: embedder, Model: diagEmbed(), Provider: "openai", BaseURL: baseURL})

	c, err := llm.NewClient(llm.LLMConfig{Provider: "openai", BaseURL: baseURL, Model: model})
	require.NoError(t, err)
	lib := librarian.New(c, steps).WithLogger(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})))
	lib.SetFingerprint(librarian.Fingerprint{Provider: "openai", BaseURL: baseURL, Model: model})
	declareDiagWindow(t, lib)

	root, err := s.ProjectPath(ns, proj)
	require.NoError(t, err)

	// The stimulus has to come from BOTH halves. Padding alone cannot be used: a
	// question large enough to overflow on its own is also large enough that the
	// retry, whose admissible room is what shrinks, has nothing left to admit — and
	// nothing in the budget can shrink the caller's question. So the padding is kept
	// moderate and the corpus supplies the rest, which means the model has to be
	// asked for breadth explicitly; left to itself it answers after a handful of
	// documents and never approaches the window.
	// The documents are NAMED. "Read widely" leaves the size of the stimulus entirely
	// to the model, and measured across five runs it varied from 276 to 163,631
	// admitted characters — three orders of magnitude, which cannot be aimed at a
	// window. Naming the largest documents makes the material deterministic and
	// leaves only compliance to the model.
	//
	// The target band is narrow at both ends and worth stating. Admitted material has
	// to exceed what the backend SERVES (65,536 tokens) while staying under what the
	// derived budget ADMITS (~443,000 chars): above that, Layer 2 summarises the
	// transcript and would rescue the query for an unrelated reason, proving nothing.
	nFiles := 10
	if v := os.Getenv("SHOKA_BLIND_FILES"); v != "" {
		_, _ = fmt.Sscanf(v, "%d", &nFiles)
	}
	picked, pickedChars := largestDocs(t, root, nFiles)
	q := "Summarise everything the corpus records about the Handler: how it is launched, " +
		"which model it runs, how Orders reach it, and every change made to it. " +
		"Read each of these files IN FULL with the read tool, one call per file, before " +
		"you answer:\n  " + strings.Join(picked, "\n  ") +
		"\nDo not answer until you have read all of them."
	if padChars > 0 {
		q += "\n\nBackground the caller supplied:\n" +
			strings.Repeat("The Handler is launched by DoveHopper with a fixed command line. ", padChars/64)
	}
	t.Logf("named %d documents totalling %d chars", len(picked), pickedChars)

	start := time.Now()
	res, askErr := lib.Ask(ctx, librarian.Request{
		Question: q, Root: root, IgnorePatterns: []string{".shoka*"},
		Corpus: librariansrc.NewCorpus(s, ns, proj).WithVectorSearch(s),
	})
	t.Logf("question_chars=%d max_steps=%d wall=%s", len(q), steps, time.Since(start).Round(time.Second))
	t.Logf("attempts=%d reduced_from=%d reason=%q", res.Trace.BudgetAttempts,
		res.Trace.BudgetReducedFrom, res.Trace.BudgetReduceReason)
	t.Logf("budget_tokens=%d source=%s strategy=%s steps=%d max_context_chars=%d admitted_chars=%d",
		res.Trace.BudgetTokens, res.Trace.BudgetSource, res.Trace.Strategy, res.Trace.Steps,
		res.Trace.MaxContextChars, res.Trace.AdmittedChars)
	t.Logf("overflow=%s answer_len=%d err=%v", res.Trace.Overflow.String(), len(res.RawAnswer), askErr)
	if len(res.Answer) > 0 {
		t.Logf("answer_head=%q", res.Answer[:min(400, len(res.Answer))])
	}
	require.NoError(t, askErr, "the query must be ANSWERED, not returned empty")
	require.NotEmpty(t, strings.TrimSpace(res.Answer))
}

// largestDocs returns the n largest markdown files under root, as project-relative
// paths, plus their total size — the deterministic half of the stimulus.
func largestDocs(t *testing.T, root string, n int) ([]string, int) {
	t.Helper()
	type doc struct {
		path string
		size int
	}
	var docs []doc
	require.NoError(t, filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || !strings.HasSuffix(p, ".md") || strings.Contains(p, "/.shoka") {
			return nil
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return nil
		}
		docs = append(docs, doc{rel, int(info.Size())})
		return nil
	}))
	sort.Slice(docs, func(i, j int) bool { return docs[i].size > docs[j].size })
	if n > len(docs) {
		n = len(docs)
	}
	out, total := make([]string, 0, n), 0
	for _, d := range docs[:n] {
		out = append(out, d.path)
		total += d.size
	}
	return out, total
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func compactOrRaw(b []byte) []byte {
	var v any
	if json.Unmarshal(b, &v) != nil {
		return b
	}
	out, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return b
	}
	return out
}

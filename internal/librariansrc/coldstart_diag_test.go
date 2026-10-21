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

// One cold process, one question, one answer (2026-08-07).
//
// The measurement this directive requires and that no previous harness performed: a FRESH
// process asks the question ONCE and the answer is printed verbatim. No warm-up, no
// discards, no fingerprint protocol — those describe a laboratory, and the operator asks
// once. Repeating the run means running this binary again, which is the point: each
// invocation is a first question.
//
// INERT unless SHOKA_COLDSTART is set.
//
//	SHOKA_COLDSTART=1 SHOKA_DIAG_DATA=/path/to/copy \
//	  go test ./internal/librariansrc/ -run TestColdStartDiag -v -count=1 -timeout 30m

import (
	"context"
	"os"
	"strconv"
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

func TestColdStartDiag(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestColdStartDiag")()
	if os.Getenv("SHOKA_COLDSTART") == "" {
		t.Skip("SHOKA_COLDSTART unset — cold-start harness, not part of the gate")
	}
	dataDir := os.Getenv("SHOKA_DIAG_DATA")
	require.NotEmpty(t, dataDir, "SHOKA_DIAG_DATA must point at a COPY of a data directory")

	ns := slotEnv("SHOKA_DIAG_NS", "rohrpost")
	proj := slotEnv("SHOKA_DIAG_PROJ", "rohrpost-dev")
	baseURL := slotEnv("SHOKA_DIAG_BASE", diagBase())
	model := slotEnv("SHOKA_DIAG_MODEL", diagModel())
	embedModel := slotEnv("SHOKA_DIAG_EMBED", diagEmbed())
	question := slotEnv("SHOKA_DIAG_QUESTION",
		"What format does a rohrpost Order ID have, and does the minter handle collisions?")
	diagKey(t)

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Minute)
	defer cancel()

	s, err := storage.NewFSGitStorage(dataDir)
	require.NoError(t, err)
	defer s.Close()

	emb, err := llm.NewEmbedder(llm.LLMConfig{Provider: "openai", BaseURL: baseURL, Model: embedModel})
	require.NoError(t, err)
	_, err = emb.Embed(ctx, "probe")
	require.NoError(t, err)
	s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: emb, Model: embedModel,
		Provider: "openai", BaseURL: baseURL})

	cc := llm.NewCapturingClient(llm.LLMConfig{Provider: "openai", BaseURL: baseURL, Model: model})
	corpus := librariansrc.NewCorpus(s, ns, proj).WithVectorSearch(s)
	lib := librarian.New(cc, 8)
	lib.SetFingerprint(librarian.Fingerprint{Provider: "openai", BaseURL: baseURL, Model: model})
	if v := os.Getenv("SHOKA_DIAG_CTX"); v != "" {
		if tok, cerr := strconv.Atoi(v); cerr == nil && tok > 0 {
			lib.SetContextWindow(tok, model)
		}
	} else {
		declareDiagWindow(t, lib)
	}

	start := time.Now()
	res, aerr := lib.Ask(ctx, librarian.Request{Question: question, Root: ".", Corpus: corpus})
	elapsed := time.Since(start)
	if aerr != nil {
		t.Logf("Ask error: %v", aerr)
	}

	t.Logf("=== TRACE ===")
	t.Logf("  requests=%d steps=%d forced_final=%v budget_exhausted=%v search_exhausted=%v converged=%v",
		len(cc.Exchanges), res.Trace.Steps, res.Trace.ForcedFinal, res.Trace.BudgetExhausted,
		res.Trace.SearchExhausted, res.Trace.RetrievalConverged)
	t.Logf("  strategy=%s reduce_depth=%d admitted=%d searches=%d distinct_docs=%d redundant=%d elapsed=%.1fs",
		res.Trace.Strategy, res.Trace.ReduceDepth, res.Trace.AdmittedChars, res.Trace.Searches,
		res.Trace.DistinctDocs, res.Trace.RedundantAdmissions, elapsed.Seconds())
	var calls []string
	for _, c := range res.Calls {
		calls = append(calls, c.Tool+":"+c.Path)
	}
	t.Logf("  calls: %s", strings.Join(calls, " | "))

	t.Logf("  references: %s (uncited=%v)", referenceSummary(res.References), res.Uncited)
	t.Logf("\n=== ANSWER (%d chars, sha %s) ===\n%s", len(res.Answer), sha([]byte(res.Answer)), res.Answer)
}

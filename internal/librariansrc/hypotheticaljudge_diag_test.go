package librariansrc_test

// TestDiagHypotheticalJudgeVerdictOrderUnderRepetition is open.md item DG: the chat-wire
// judge's (search.Hypothetical) verdicts were observed to be near-ties — a whole score
// spread of 0.0812 to 0.2557 (cosine) against the cross-encoder's 6.33 to 15.05 (logits) on
// identical pools — and nothing had ever asked whether that narrow spread makes the ORDER
// unstable: the same query, against the same index, asked more than once.
//
// No harness in the tree drove search.Hypothetical's Writer against a real chat model at
// all — pkg/search/hypothetical_test.go is hermetic, and internal/libconfig's own wiring
// (chatWriter) is unexported to this package. This builds the judge directly from the
// configured backend's real chat client and embedder (bypassing internal/libconfig's
// provider-name gate entirely, since search.Hypothetical itself needs only a Writer and an
// Embedding, not a particular provider name) and installs it via
// storage.FSGitStorage.SetRerankJudge — the same seam internal/libconfig's owner uses.
//
// pkg/search's own Q allocates a FRESH, empty verdict cache per question (question.go,
// `verdicts: &verdicts{}`), so two separate top-level SearchFilesHybrid calls each ask the
// judge for real; nothing here needs to defeat a cross-call cache.
//
// One deployment, one run, one query. manifest/never.md's *One deployment's shape is not
// the product's* and *Numbers and measurement* govern the reading and the reporting: this
// states what happened — whether the order held — and not a verdict on the judge's fitness.

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/internal/storage/storagetest"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/search"
)

// diagChatWriter adapts an llm.Client to search.Writer — the same one call, one system
// prompt, one question shape internal/libconfig's own (unexported) chatWriter uses, copied
// rather than imported because that adapter is private to its own package.
type diagChatWriter struct{ to llm.Client }

func (w diagChatWriter) Write(ctx context.Context, system, question string) (string, error) {
	msg, err := w.to.CreateMessage(ctx, llm.CreateMessageParams{
		System: system,
		Messages: []llm.Message{{
			Role:    llm.RoleUser,
			Content: []llm.Block{{Type: llm.BlockText, Text: question}},
		}},
	})
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, blk := range msg.Content {
		if blk.Type == llm.BlockText {
			b.WriteString(blk.Text)
		}
	}
	return b.String(), nil
}

func TestDiagHypotheticalJudgeVerdictOrderUnderRepetition(t *testing.T) {
	cfg := gateBenchConfig(t)

	chatClient, err := llm.NewClient(llm.LLMConfig{
		Provider: cfg.Provider, BaseURL: cfg.BaseURL, Model: cfg.Model, RequestTimeout: cfg.RequestTimeout,
	})
	if err != nil {
		t.Fatalf("DIAG FAIL: building the chat client: %v", err)
	}
	embedder, err := llm.NewEmbedder(llm.LLMConfig{
		Provider: cfg.EmbedderProvider(), BaseURL: cfg.EmbedderBaseURL(), Model: cfg.EmbedModel,
	})
	if err != nil {
		t.Fatalf("DIAG FAIL: building the embedder: %v", err)
	}
	judge, err := search.Hypothetical(diagChatWriter{to: chatClient}, embedder)
	if err != nil {
		t.Fatalf("DIAG FAIL: building the hypothetical judge: %v", err)
	}

	// DERIVED: a hang bound over the live probe embed and the repeated judge calls that share this context; the
	// diagnostic fails rather than waits longer.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if _, perr := embedder.Embed(ctx, "probe"); perr != nil {
		t.Fatalf("DIAG FAIL: the embedder %q would not answer a one-word probe: %v", cfg.EmbedModel, perr)
	}

	// A small corpus of related-but-distinct short documents, so the judge's ranking is a
	// real question and not a landslide — the same kind of "commonest words" tightness
	// DG's own recorded spread was narrowest on.
	docs := map[string]string{
		"queue.md":  "# Queue\n\nA queue holds items in the order they arrived and releases the oldest first.\n",
		"cache.md":  "# Cache\n\nA cache stores a copy of a value so a later request for it is answered faster.\n",
		"stack.md":  "# Stack\n\nA stack holds items so the most recently added one is released first.\n",
		"index.md":  "# Index\n\nAn index maps a key to where the value it names can be found.\n",
		"buffer.md": "# Buffer\n\nA buffer holds data temporarily while it moves from one place to another.\n",
	}
	const ns, proj, query = "diag", "hypojudge", "What does a queue do?"

	baseDir := t.TempDir()
	s, serr := storage.NewFSGitStorage(baseDir)
	if serr != nil {
		t.Fatalf("DIAG FAIL: new storage: %v", serr)
	}
	t.Cleanup(func() { s.Close() })
	if cerr := s.CreateProject(ns, proj); cerr != nil {
		t.Fatalf("DIAG FAIL: create project: %v", cerr)
	}
	for path, body := range docs {
		if _, werr := s.WriteFileVersioned(ns, proj, path, body, ""); werr != nil {
			t.Fatalf("DIAG FAIL: write %s: %v", path, werr)
		}
	}
	if !s.WaitForWAL(storage.WALDrainCeiling) {
		t.Fatalf("DIAG FAIL: WAL drain timeout")
	}

	s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: embedder, Model: cfg.EmbedModel})
	workerCtx, stopWorker := context.WithCancel(context.Background())
	defer stopWorker()
	s.StartVectorWorker(workerCtx, 0)
	storagetest.JoinAtCleanup(t, s, stopWorker)
	// DERIVED: a hang bound for the live embedder to index the corpus (derived from ctx above, so never longer than it);
	// WaitVectorReady returns the moment the index is ready.
	rctx, rcancel := context.WithTimeout(ctx, 2*time.Minute)
	short, rerr := s.WaitVectorReady(rctx, ns, proj)
	rcancel()
	if rerr != nil || short != 0 {
		t.Fatalf("DIAG FAIL: vector index not ready: err=%v short=%d", rerr, short)
	}

	s.SetRerankJudge(judge)

	order := func(run int) []string {
		res, serr := s.SearchFilesHybrid(ctx, ns, proj, query, "both", 10, "", "")
		if serr != nil {
			t.Fatalf("DIAG FAIL: search run %d: %v", run, serr)
		}
		if res.Degraded {
			t.Fatalf("DIAG FAIL: search run %d degraded: %s", run, res.Notice)
		}
		var paths []string
		for _, m := range res.Matches {
			paths = append(paths, fmt.Sprintf("%s(%.4f)", m.Path, safeSim(m.Similarity)))
		}
		return paths
	}

	first := order(1)
	second := order(2)
	t.Logf("run 1: %v", first)
	t.Logf("run 2: %v", second)

	stable := len(first) == len(second)
	if stable {
		for i := range first {
			if first[i] != second[i] {
				stable = false
				break
			}
		}
	}
	if stable {
		t.Logf("MEASURED: the hypothetical judge's verdict order over %q held across two independent "+
			"asks of the same query against the same index: %v", query, first)
	} else {
		t.Logf("MEASURED: the hypothetical judge's verdict order over %q DID NOT hold across two "+
			"independent asks of the same query against the same index — run 1: %v, run 2: %v. "+
			"This is what a spread of hundredths (open.md DG's own recorded figures) predicts: a "+
			"small numeric change in the writer's own generation reorders the set.", query, first, second)
	}
}

func safeSim(p *float64) float64 {
	if p == nil {
		return 0
	}
	return *p
}

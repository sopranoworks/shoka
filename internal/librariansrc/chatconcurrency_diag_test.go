package librariansrc_test

// TestDiagChatWireTimingsAtConcurrencyOneAndTwo is open.md item EQ: DefaultChatInFlight = 2
// was argued partly on "the smallest count at which a second client's question is at the
// endpoint beside a running call", while conceding a one-slot server queues the second
// request itself, at the endpoint's own cost rather than Shoka's pool. Confirmed structurally
// (this deployment's /slots surface shows exactly one chat slot), but what a real request
// actually experiences at concurrency 2 on this server family had never been measured — only
// asserted from the slot count. This sends the SAME request once, then twice at once,
// straight to the endpoint (bypassing Shoka's own pool entirely, so what is measured is the
// SERVER's behaviour, not Shoka's InFlight throttling), and times each.
//
// One deployment, one run. manifest/never.md's *One deployment's shape is not the product's*
// governs the reading (this cannot argue for or against the shipped default for a server
// FAMILY) and *Numbers and measurement* governs the reporting (what happened, not a rate).

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"
)

// chatConcurrencyRequest sends one minimal, real chat completion directly to the
// deployment's own chat endpoint (no Shoka pool, no retry, no ceiling but ctx's own) and
// returns how long the round trip took.
func chatConcurrencyRequest(ctx context.Context, baseURL, model, question string) (time.Duration, error) {
	body, err := json.Marshal(map[string]any{
		"model":       model,
		"messages":    []map[string]string{{"role": "user", "content": question}},
		"max_tokens":  64,
		"temperature": 0,
	})
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	start := time.Now()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return time.Since(start), err
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return time.Since(start), fmt.Errorf("status %d: %s", resp.StatusCode, string(respBody))
	}
	return time.Since(start), nil
}

func TestDiagChatWireTimingsAtConcurrencyOneAndTwo(t *testing.T) {
	cfg := gateBenchConfig(t)
	if cfg.BaseURL == "" || cfg.Model == "" {
		t.Skip("NOT CHECKED: this deployment's configuration names no chat backend to measure")
	}
	// Two DIFFERENT questions, so a server that reuses a prompt cache across identical
	// requests is not mistaken for one that parallelises: each pays its own real
	// generation, and the two are otherwise as alike as two real questions can be.
	const qA = "In one short sentence, what does a queue do?"
	const qB = "In one short sentence, what does a cache do?"

	// DERIVED: a hang bound for the live chat endpoint, covering the single call and the pair of concurrent calls
	// measured below; a one-slot server queues the second, so it is the sum of two generations, and past it the diagnostic fails.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	// Concurrency 1: baseline, sequential.
	base1, err := chatConcurrencyRequest(ctx, cfg.BaseURL, cfg.Model, qA)
	if err != nil {
		t.Fatalf("DIAG FAIL: concurrency-1 request A: %v", err)
	}
	base2, err := chatConcurrencyRequest(ctx, cfg.BaseURL, cfg.Model, qB)
	if err != nil {
		t.Fatalf("DIAG FAIL: concurrency-1 request B: %v", err)
	}
	sequentialTotal := base1 + base2
	t.Logf("concurrency 1: A=%s B=%s (sequential total %s)", base1.Round(time.Millisecond), base2.Round(time.Millisecond), sequentialTotal.Round(time.Millisecond))

	// Concurrency 2: both fired at once, straight at the endpoint.
	var wg sync.WaitGroup
	var tA, tB time.Duration
	var errA, errB error
	wallStart := time.Now()
	wg.Add(2)
	go func() { defer wg.Done(); tA, errA = chatConcurrencyRequest(ctx, cfg.BaseURL, cfg.Model, qA) }()
	go func() { defer wg.Done(); tB, errB = chatConcurrencyRequest(ctx, cfg.BaseURL, cfg.Model, qB) }()
	wg.Wait()
	wallElapsed := time.Since(wallStart)

	if errA != nil {
		t.Fatalf("DIAG FAIL: concurrency-2 request A: %v", errA)
	}
	if errB != nil {
		t.Fatalf("DIAG FAIL: concurrency-2 request B: %v", errB)
	}
	t.Logf("concurrency 2: A=%s B=%s (wall elapsed for both %s)", tA.Round(time.Millisecond), tB.Round(time.Millisecond), wallElapsed.Round(time.Millisecond))

	// The measurement itself: is the wall-clock cost of two-at-once close to the
	// sequential total (this server serialises a second request internally, at its own
	// cost, matching the /slots finding) or close to one request's own time (it truly
	// ran them beside each other)?
	nearSequential := wallElapsed > sequentialTotal*7/10
	nearSingle := wallElapsed < sequentialTotal*6/10
	switch {
	case nearSequential:
		t.Logf("MEASURED: two concurrent requests cost %s wall-clock against a %s sequential "+
			"total — close to SEQUENTIAL. This server family serialises a second chat request "+
			"internally, at its own queueing cost, consistent with the one-slot /slots finding: "+
			"a second request is not genuinely beside the first.", wallElapsed.Round(time.Millisecond), sequentialTotal.Round(time.Millisecond))
	case nearSingle:
		t.Logf("MEASURED: two concurrent requests cost %s wall-clock against a %s sequential "+
			"total — close to ONE REQUEST's own time. This server family genuinely ran the two "+
			"beside each other.", wallElapsed.Round(time.Millisecond), sequentialTotal.Round(time.Millisecond))
	default:
		t.Logf("MEASURED: two concurrent requests cost %s wall-clock against a %s sequential "+
			"total — between the two extremes, neither cleanly serial nor cleanly parallel. "+
			"Reported as measured, not forced into either reading.", wallElapsed.Round(time.Millisecond), sequentialTotal.Round(time.Millisecond))
	}
	t.Logf("STATEMENT (this deployment only, per manifest/never.md's *One deployment's shape is not the product's*): "+
		"a second chat request beside a running one on THIS server costs wall-clock time %s of the sequential total "+
		"(%.0f%%); this settles the measurement for this deployment and is not an argument for or against "+
		"DefaultChatInFlight for a server family.", wallElapsed.Round(time.Millisecond), 100*float64(wallElapsed)/float64(sequentialTotal))
}

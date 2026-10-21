package librariansrc_test

// WHERE THE WAIT IN THIS FILE COMES FROM.
//
// DERIVED. The one wait is the context passed to the arm's window derivation: four of the arm's
// own per-round-trip ceiling (livecfg.DefaultRequestTimeout, 90 s, the caller's patience) —
// the derivation is a ladder of at most four metadata reads, and each is bounded by that
// ceiling in the client — so the total is the product of two numbers stated beside it.

// What window the product would use for the arm's model, and where it comes from (the
// 2026-10-22 "two windows" directive, § 1). Entered by name through the orchestrator's diag
// scope:
//
//	shoka-test -scope diag -diag TestDiagOwnWindow -i-understand-this-reaches-a-backend ...
//
// It asks what Librarian.DeriveWindow asks — the arm's client, through the optional
// llm.ContextWindower capability — and prints the answer: the tokens, the source the client
// names, or the error. When the arm declares `context_tokens` NOTHING is asked, exactly as
// DeriveWindow itself asks nothing then, and the declared value is what is printed. The one
// request this makes per arm is the product's own derivation, not a listing of this
// diagnostic's.

import (
	"context"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

func TestDiagOwnWindow(t *testing.T) {
	cfg := gateBenchConfig(t) // a ladder head: refuses in the hermetic scope by construction
	defer testspan.Open(t, testspan.Assert, "TestDiagOwnWindow")()
	if cfg.ContextTokens > 0 {
		t.Logf("OWN-WINDOW arm=%s provider=%s model=%s declared=%d source=configured (nothing asked)",
			cfg.Name, cfg.Provider, cfg.Model, cfg.ContextTokens)
		return
	}
	client, err := llm.NewClient(llm.LLMConfig{Provider: cfg.Provider, BaseURL: cfg.BaseURL, Model: cfg.Model, RequestTimeout: cfg.RequestTimeout})
	if err != nil {
		t.Fatalf("DIAG FAIL: new client: %v", err)
	}
	w, ok := client.(llm.ContextWindower)
	if !ok {
		t.Logf("OWN-WINDOW arm=%s provider=%s model=%s derived=none (the client implements no ContextWindower: the floor stays)", cfg.Name, cfg.Provider, cfg.Model)
		return
	}
	// BOUNDED. The derivation is one metadata read per rung of a ladder of at most a few; the
	// arm's own request ceiling (livecfg's DefaultRequestTimeout, 90 s, the caller's patience)
	// bounds one round trip, and the ladder is four of them at most.
	ctx, cancel := context.WithTimeout(context.Background(), 4*90*time.Second)
	defer cancel()
	tokens, source, derr := w.ContextWindow(ctx)
	t.Logf("OWN-WINDOW arm=%s provider=%s model=%s derived=%d source=%s err=%v", cfg.Name, cfg.Provider, cfg.Model, tokens, source, derr)
}

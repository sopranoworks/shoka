package librariansrc_test

// The diagnostics' reranker address, declared once.
//
// `http://localhost:11444/v1/rerank` was written out FOURTEEN times across thirteen
// diagnostic files as the fallback beside an environment override — while `diagRerankURL`
// (librarian_livegate_test.go) sat in the same package reading the address from a
// configuration. Three answers to one question, in one test package.
//
// Its history is why this is not tidiness. `89756a5` deleted `SHOKA_GATE_RERANK_URL` without
// giving the value anywhere else to live; four sessions then searched git for the address,
// concluded it had never existed, invented `127.0.0.1:18123`, and dismissed `11444` as "a
// diagnostic's default" — with fourteen literals of it in this package the whole time. A
// value in fourteen places is a value with no home, and a value with no home is one nobody
// can look up.

import (
	"github.com/sopranoworks/shoka/pkg/testspan"
	"testing"
)

// TestTheDiagnosticsRerankAddressHasOneHome pins that the configuration supplies it, so a
// file that loses the key does not silently turn every diagnostic into an un-reranked run
// that still reports itself as reranked.
func TestTheDiagnosticsRerankAddressHasOneHome(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheDiagnosticsRerankAddressHasOneHome")()
	if got := testConfigRerankURL(); got == "" {
		t.Fatalf("%s no longer supplies rerank_url; every diagnostic that used to fall back "+
			"to a literal now falls back to no reranker at all", testBackendConfigPath)
	} else {
		t.Logf("the diagnostics' reranker address comes from %s: %s", testBackendConfigPath, got)
	}

	// The per-diagnostic environment override still wins, which is what an operator types.
	const override = "http://example.invalid/v1/rerank"
	t.Setenv("SHOKA_TEST_RERANK_OVERRIDE", override)
	if got := slotEnv("SHOKA_TEST_RERANK_OVERRIDE", diagRerankURL()); got != override {
		t.Errorf("the environment override no longer wins: got %q, want %q", got, override)
	}
}

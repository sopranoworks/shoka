package librariansrc_test

// The diagnostics' reranker address, declared once.
//
// `http://localhost:11444/v1/rerank` was written out FOURTEEN times across thirteen
// diagnostic files as the fallback beside an environment override — while `diagRerankURL`
// (librarian_livegate_test.go) sat in the same package reading the address from a
// configuration. Three answers to one question, in one test package.
//
// Its history is why this is not tidiness. `da13a50` deleted `SHOKA_GATE_RERANK_URL` without
// giving the value anywhere else to live; four sessions then searched git for the address,
// concluded it had never existed, invented `127.0.0.1:18123`, and dismissed `11444` as "a
// diagnostic's default" — with fourteen literals of it in this package the whole time. A
// value in fourteen places is a value with no home, and a value with no home is one nobody
// can look up.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/pkg/testspan"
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

// TestTheShippedRankerIsTheDecisionModelDecisionYamlNames pins the test configuration's two
// rankers (2026-10-19): the entry's own rerank_* keys are the product's default ranker, the
// decision model, at the address and model testdata/decision.yaml names (one home for them,
// stated twice and held equal), and the cross_encoder block is the /v1/rerank server the
// cross-encoder rows and diagnostics ask. Every row that ranks without being about the
// cross-encoder therefore ranks with what the product ships.
func TestTheShippedRankerIsTheDecisionModelDecisionYamlNames(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheShippedRankerIsTheDecisionModelDecisionYamlNames")()
	configs, err := libbench.LoadConfigs(testBackendConfigPath)
	if err != nil || len(configs) != 1 {
		t.Fatalf("test configuration: %v (%d configs)", err, len(configs))
	}
	c := configs[0]
	raw, rerr := os.ReadFile(filepath.Join("testdata", "decision.yaml"))
	if rerr != nil {
		t.Fatal(rerr)
	}
	var d struct {
		URL   string `yaml:"url"`
		Model string `yaml:"model"`
	}
	if uerr := yaml.Unmarshal(raw, &d); uerr != nil {
		t.Fatal(uerr)
	}
	if c.RerankProvider != "systemone" || c.RerankURL != d.URL || c.RerankModel != d.Model {
		t.Errorf("the entry's ranker = (%q, %q, %q), want (systemone, %q, %q) - decision.yaml's",
			c.RerankProvider, c.RerankURL, c.RerankModel, d.URL, d.Model)
	}
	if c.CrossEncoder.Provider != "crossencoder" || !strings.HasSuffix(c.CrossEncoder.URL, "/v1/rerank") {
		t.Errorf("the cross_encoder block = %+v, want the crossencoder wire at a /v1/rerank address", c.CrossEncoder)
	}
	if diagRerankURL() != c.CrossEncoder.URL || diagRerankProvider() != c.CrossEncoder.Provider {
		t.Errorf("the /v1/rerank diagnostics must ask the cross_encoder block, not the shipped ranker")
	}
}

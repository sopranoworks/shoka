package llm

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

// TestCheckRankHealth_ChatWireIsRefused: a CHAT-wire judge sends no ranking request at
// all, so handing its provider name to CheckRankHealth is a configuration error, not a
// network outcome — the caller (internal/libconfig, Owner.CheckRankBackend) is
// responsible for routing a chat wire to CheckHealth against its own resolved writer
// configuration instead.
func TestCheckRankHealth_ChatWireIsRefused(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCheckRankHealth_ChatWireIsRefused")()
	got := CheckRankHealth(context.Background(), LLMConfig{Provider: ProviderOpenAI, Model: "gpt-x"})
	if got.Kind != HealthMisconfigured {
		t.Fatalf("a chat wire handed to CheckRankHealth must be misconfigured, got %q", got.Kind)
	}
}

// TestCheckRankHealth_NoRoundTripCases: a ranking service NewRanker cannot even build
// classifies without spending a call — the same property CheckEmbedHealth's own
// no-round-trip cases pin for the embedding role.
func TestCheckRankHealth_NoRoundTripCases(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCheckRankHealth_NoRoundTripCases")()
	got := CheckRankHealth(context.Background(), LLMConfig{Provider: RankProviderCrossEncoder})
	if got.Kind != HealthMisconfigured {
		t.Fatalf("crossencoder with no address must be misconfigured, got %q", got.Kind)
	}
	got = CheckRankHealth(context.Background(), LLMConfig{Provider: RankProviderVoyage})
	if got.Kind != HealthMisconfigured {
		t.Fatalf("voyage with no model must be misconfigured, got %q", got.Kind)
	}
}

// TestCheckRankHealth_ReadyAndUnreachable exercises the one real round trip a probe
// spends: a server that answers is ready, and one that refuses the connection is
// unreachable — the same taxonomy CheckHealth and CheckEmbedHealth already use, reached
// here through classifyError exactly as a real ranking's failure would be.
func TestCheckRankHealth_ReadyAndUnreachable(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCheckRankHealth_ReadyAndUnreachable")()
	t.Setenv(RerankKeyEnv, "")

	srv := newRerankServer(t)
	got := CheckRankHealth(context.Background(), LLMConfig{Provider: RankProviderCrossEncoder, BaseURL: srv.URL})
	if got.Kind != HealthReady {
		t.Fatalf("a server that answers must be ready, got %q (detail=%q)", got.Kind, got.Detail)
	}
	if srv.calls == 0 {
		t.Fatalf("the probe must have made a real request")
	}

	dead := httptest.NewServer(nil)
	url := dead.URL
	dead.Close()
	got = CheckRankHealth(context.Background(), LLMConfig{Provider: RankProviderCrossEncoder, BaseURL: url})
	if got.Kind != HealthUnreachable {
		t.Fatalf("a closed server must be unreachable, got %q (detail=%q)", got.Kind, got.Detail)
	}
}

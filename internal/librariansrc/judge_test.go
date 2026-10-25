package librariansrc_test

import (
	"testing"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
)

// crossEncoderService is the same server behind the seam the SERVICE speaks — a query and
// passages in, a score per passage out — for the two callers that need it: one that probes
// the endpoint before running an arm, and one that records what the server was asked. Both
// predate the stage's seam being the candidates and neither can build a candidate; what
// they are about is the service, so this is the seam they take.
//
// Anything installed with this one is wrapped in search.Sending, which is what production
// does with the same value.
func crossEncoderService(t testing.TB, url, model string) llm.Ranker {
	t.Helper()
	svc, err := libbench.RankingService(libbench.Config{RerankProvider: llm.RankProviderCrossEncoder, RerankURL: url, RerankModel: model})
	if err != nil {
		t.Fatalf("crossEncoderService: %v", err)
	}
	return svc
}

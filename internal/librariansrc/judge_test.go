package librariansrc_test

import (
	"testing"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/search"
)

// crossEncoderJudge is the ranking judge a diagnostic or a gate installs for the
// cross-encoder server the test configuration names: the `crossencoder` provider of the
// ranking role, built through the bench's own constructor (libbench.Judge) exactly as a
// trial builds it, so that every test in this package asks the same judge the same way.
//
// An empty url is NO judge — nil — which is what a test configuration that names no
// reranker means, and what every caller here already handles. Until 2026-09-07 this was
// `crossEncoderJudge(t, url, model)` at every site; the constructor is the ranking
// role's now and takes a configuration, and a test that could not build one has no judge to
// measure, which is fatal here rather than a nil the run would read as "reranker off".
func crossEncoderJudge(t testing.TB, url, model string) search.Judge {
	t.Helper()
	judge, err := libbench.Judge(libbench.Config{RerankProvider: llm.RankProviderCrossEncoder, RerankURL: url, RerankModel: model})
	if err != nil {
		t.Fatalf("crossEncoderJudge: %v", err)
	}
	return judge
}

// crossEncoderService is the same server behind the seam the SERVICE speaks — a query and
// passages in, a score per passage out — for the two callers that need it: one that probes
// the endpoint before running an arm, and one that records what the server was asked. Both
// predate the stage's seam being the candidates and neither can build a candidate; what
// they are about is the service, so this is the seam they take.
//
// The store takes crossEncoderJudge; anything installed with this one is wrapped in
// search.Sending, which is what production does with the same value.
func crossEncoderService(t testing.TB, url, model string) llm.Ranker {
	t.Helper()
	svc, err := libbench.RankingService(libbench.Config{RerankProvider: llm.RankProviderCrossEncoder, RerankURL: url, RerankModel: model})
	if err != nil {
		t.Fatalf("crossEncoderService: %v", err)
	}
	return svc
}

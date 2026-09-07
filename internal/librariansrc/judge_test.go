package librariansrc_test

import (
	"testing"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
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
func crossEncoderJudge(t testing.TB, url, model string) llm.Ranker {
	t.Helper()
	judge, err := libbench.Judge(libbench.Config{RerankURL: url, RerankModel: model})
	if err != nil {
		t.Fatalf("crossEncoderJudge: %v", err)
	}
	return judge
}

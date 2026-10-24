package librariansrc_test

// The shared plumbing of the opt-in diagnostics of this package: which endpoint a
// diagnostic is pointed at, and the small environment readers they share. It was spread
// over the ladder rows that graded composed answers; those are gone, and these stayed
// because the diagnostics of the search, the ranking and the embedding use them.

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sopranoworks/shoka/internal/librariansrc"
	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/livecfg"
	"github.com/sopranoworks/shoka/pkg/librarian/livegate"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/vector"
	"github.com/stretchr/testify/require"
)

// defaultBenchConfig is the bench's default arm — the CONFIGURED backend — for the
// opt-in diagnostics that build on it. It applies only the resolution, not the
// residency precondition the gates apply: a diagnostic is entered deliberately,
// with its own env flag, and some of them exist precisely to measure a model other
// than the resident one. Resolution itself is still a precondition, so its absence
// is a failure under the same declaration.
func defaultBenchConfig(t *testing.T) libbench.Config {
	t.Helper()
	cfg, err := libbench.DefaultConfig()
	if err != nil {
		// A diagnostic reaches this only after the operator turned it on with its
		// own switch. Having asked for a measurement and got no backend to measure,
		// a quiet skip reports the absence of the answer as if it were the answer.
		livegate.Unmet(t, fmt.Sprintf("no configured librarian backend for the bench's default arm (%v)", err),
			"this diagnostic's measurement of the deployment's configured backend")
	}
	return cfg
}

func denv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func diagBase() string { return diagBackendOnce().BaseURL }

func diagEmbed() string { return diagBackendOnce().Classifier.Model }

// diagKey supplies the bearer token a diagnostic's SDK client needs.
//
// The diagnostics used to STAMP a literal ("ollama", "ablate", "seats", …) over
// whatever the operator had exported. That is a value written into source that
// reaches a live request, and it silently broke any run pointed at an endpoint
// that checks the token. This never overwrites an exported key; it supplies an
// inert placeholder only when there is none, which is what a local endpoint
// ignores. It is not a credential and grants nothing.
func diagKey(t *testing.T) {
	t.Helper()
	if os.Getenv("OPENAI_API_KEY") == "" {
		t.Setenv("OPENAI_API_KEY", "local-endpoint-placeholder")
	}
}

func diagModel() string { return diagBackendOnce().Model }

func diagOrigin() string { return livecfg.Origin(diagBackendOnce().BaseURL) }

// The diagnostics that speak /v1/rerank ask the test configuration's CROSS-ENCODER block
// (libbench.Config.CrossEncoder), whatever the entry's own rerank_* keys name: since
// 2026-10-19 those are the shipped ranker, the decision model.
func diagRerankModel() string { return testCrossEncoder().Model }

// diagRerankProvider is the ranking wire the cross-encoder block names for diagRerankURL's
// address. The diagnostics name it from the file rather than leaning on the default.
func diagRerankProvider() string { return testCrossEncoder().Provider }

// The reranker is a THIRD endpoint with its own address in the config; a
// diagnostic that compares rerankers reads it from there rather than from a port
// number typed into a test file. (The one that was typed in — 127.0.0.1:18123 —
// is not the port this deployment configures, which is the same class of drift
// this whole change is about, in a place nobody had looked.)
//
// FOURTEEN literals of `http://localhost:11444/v1/rerank` stood in thirteen other files in
// this package as the fallback beside an environment override, while this function sat here
// reading the address properly (2026-08-28). That is the same drift one layer up: the
// paragraph above says the port typed into a test file is not the port this deployment
// configures, and it was right, and the literal it was written about had thirteen siblings
// it did not know about. The fallback is now this function's, so there is one answer to
// "which reranker does a diagnostic ask" instead of three.
//
// The order is: the deployment's configuration if an operator entered one, then the
// repository's own test configuration, then nothing. The middle rung is what replaced the
// literals — `testdata/embedder.yaml` carries `rerank_url` with the provenance beside it,
// which is where manifest/never.md's *The model* section says an endpoint belongs. Nothing
// means no reranker, which every caller already handles; a diagnostic is not a gate and must
// not fail a run over an absent optional endpoint.
//
// CHANGED 2026-10-19: the deployment-configuration rung is gone from this function. The
// address, the provider and the model of a /v1/rerank diagnostic are one ranker and come
// from one block of one file; a deployment's rerank_url is the shipped ranker's, not this one.
func diagRerankURL() string { return testCrossEncoder().URL }

// gateBenchConfig is the eval config of the diagnostics that measure the search and its ranking:
// the repository's own test configuration's arm, with the vector index on, through the
// EMBEDDER's ladder head (testEmbedderBackend), which refuses in the hermetic scope and contacts
// the embedding endpoint only. It asks no chat model; a diagnostic that does (the generation of
// test material) builds its own client from the arm's chat keys and fails at its first request
// if the model is not there.
func gateBenchConfig(t *testing.T) libbench.Config {
	t.Helper()
	const unchecked = "the diagnostic's measurement over the PRODUCTION corpus (vector index + chunk filter)"
	cfg, source := testEmbedderBackend(t, unchecked)
	cfg.Name = cfg.Provider + "/" + cfg.Model
	cfg.Vector = true
	// A ceiling on one round trip, resolved the way the server resolves an omitted one: a
	// generation or an embedding the server would have cut off is not one a diagnostic should
	// wait on.
	if cfg.RequestTimeout <= 0 {
		cfg.RequestTimeout = livecfg.DefaultRequestTimeout
	}
	_ = source
	return cfg
}

// slotAutoReadN was `const slotAutoReadN = 3`, with the comment "mirrors pkg/librarian's
// autoReadCount" — a copy that said it was a copy. It is the one declaration now
// (2026-08-28); librarian.AutoReadPlaces exists so that a check and the loop cannot disagree
// about how many rows are served.
var slotAutoReadN = librarian.AutoReadPlaces()

func slotDiagCorpus(t *testing.T) (*storage.FSGitStorage, *librariansrc.Corpus, string, string) {
	t.Helper()
	dataDir := os.Getenv("SHOKA_DIAG_DATA")
	require.NotEmpty(t, dataDir, "SHOKA_DIAG_DATA must point at a COPY of a data directory")
	ns := slotEnv("SHOKA_DIAG_NS", "rohrpost")
	proj := slotEnv("SHOKA_DIAG_PROJ", "rohrpost-dev")

	s, err := storage.NewFSGitStorage(dataDir)
	require.NoError(t, err)

	if os.Getenv("SHOKA_DIAG_NOVEC") == "" {
		e, eerr := llm.NewEmbedder(llm.LLMConfig{Provider: "openai",
			BaseURL: slotEnv("SHOKA_DIAG_BASE", diagBase()),
			Model:   slotEnv("SHOKA_DIAG_EMBED", diagEmbed())})
		if eerr == nil {
			s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: e,
				Model: slotEnv("SHOKA_DIAG_EMBED", diagEmbed())})
		} else {
			t.Logf("embedder unavailable: %v", eerr)
		}
	}
	return s, librariansrc.NewCorpus(s, ns, proj).WithVectorSearch(s), ns, proj
}

func slotEnv(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

// slotQueries is the twelve-query set the bisection measured, so before/after numbers are
// comparable to the report's 4 -> 8 -> 8 -> 8, plus the two reproduction-pair queries.
var slotQueries = []string{
	"requeue", "timeline", "bearer", "confirm decline",
	"switch agent retry", "merge conflict", "how are agent failures recovered",
	"what happens when a handler fails", "auto-confirm", "vendoring",
	"message consumption tracking", "usual agent marker",
}

// testConfigRerankURL is the cross-encoder block's address.
func testConfigRerankURL() string { return testCrossEncoder().URL }

// testCrossEncoder reads the repository's own test configuration's cross-encoder block.
// Memoised for the same reason diagBackendOnce is: these run inside loops.
var testCrossEncoder = sync.OnceValue(func() libbench.Ranker {
	configs, err := libbench.LoadConfigs(testBackendConfigPath)
	if err != nil || len(configs) != 1 {
		return libbench.Ranker{}
	}
	return configs[0].CrossEncoder
})

func truncateLive(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func vecSha(v *vector.EvaluationVector) string {
	var b strings.Builder
	for _, f := range v.Values() {
		b.WriteString(strconv.FormatFloat(f, 'g', -1, 64))
		b.WriteByte(',')
	}
	return sha([]byte(b.String()))
}

// --- The diagnostics' backend comes from configuration too -------------------
//
// Every opt-in harness in this package used to carry its own copy of
// "gpt-oss:20b", "nomic-embed-text" and "http://localhost:11434/v1" as the
// fallback of a per-field environment variable. That is the live gate's defect
// one scope down: a hundred independent declarations of which backend this
// machine runs, none of which anything kept true. They read the deployment's
// config file now.
//
// The per-field environment variables went with the literals. There is one knob —
// SHOKA_CONFIG, the config FILE — so an operator who wants a diagnostic pointed at
// a different model writes a config naming it, which is also how the deployment
// says it. A diagnostic entered with nothing configured resolves an empty endpoint
// and fails on its first call, which is louder than measuring a backend nobody
// chose.
//
// Resolution is memoised: these run inside loops and the file does not change
// mid-run.
var diagBackendOnce = sync.OnceValue(func() livecfg.Backend {
	b, _ := livecfg.Resolve()
	return b
})

func sha(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])[:12]
}

func extSweepSpec(seed uint64) libbench.Spec {
	s := libbench.DefaultSpec()
	s.Seed = seed
	s.Documents = extSweepDocuments
	s.Questions = extSweepQuestions
	s.NotFoundFraction = 0
	s.SupersededFraction = 0
	s.RedundancyFraction = 0.5
	// The identical case FIRST, per §2: it is the simplest input on which the logic must
	// behave correctly. `single` is the same question shape with no duplication, which is
	// what the extreme cell is compared against.
	s.RedundancyDuplication = []string{libbench.RedDupSingle, libbench.RedDupIdentical}
	s.RedundancyCompleteness = []string{libbench.RedSplit}
	s.RedundancyProximity = []string{libbench.RedNear}
	s.RedundancyDuplicates = 4
	s.RedundancyIdenticalCopies = extSweepCopies
	return s
}

// supSweepSpec is the factorial. Every axis carries both levels, so one corpus is one
// complete replicate.
func supSweepSpec(seed uint64) libbench.Spec {
	s := libbench.DefaultSpec()
	s.Seed = seed
	s.Documents = supSweepDocuments
	s.Questions = supSweepQuestions
	s.NotFoundFraction = 0 // unanswerable questions are a different study
	s.SupersededFraction = 0.5
	s.SupersededDateRelations = []string{libbench.SupDateEarlier, libbench.SupDateSameDay}
	s.SupersededRetractions = []bool{false, true}
	s.SupersededBalances = []string{libbench.SupBalanceEqual, libbench.SupBalanceSkewed}
	s.SupersededRestateEach = supSweepRestate
	s.SupersededSkewFactor = supSweepSkew
	return s
}

func redSweepSpec(seed uint64) libbench.Spec {
	s := libbench.DefaultSpec()
	s.Seed = seed
	s.Documents = redSweepDocuments
	s.Questions = redSweepQuestions
	s.NotFoundFraction = 0
	// Supersession OFF. Two planted structures on one corpus would let a subject carry
	// both, and a number from such a subject belongs to neither condition.
	s.SupersededFraction = 0
	s.RedundancyFraction = 0.5
	s.RedundancyDuplication = []string{libbench.RedDupSingle, libbench.RedDupDuplicated}
	s.RedundancyCompleteness = []string{libbench.RedWhole, libbench.RedSplit}
	s.RedundancyProximity = []string{libbench.RedNear, libbench.RedFar}
	s.RedundancyDuplicates = redSweepDuplicates
	return s
}

// The sizes of the generated lands the land-building and rank-check diagnostics rebuild.
const (
	extSweepDocuments = 400
	extSweepQuestions = 32
	extSweepCopies    = 12

	supSweepDocuments = 400
	supSweepQuestions = 48
	supSweepRestate   = 1
	supSweepSkew      = 4

	redSweepDocuments  = 400
	redSweepQuestions  = 36
	redSweepDuplicates = 4
)

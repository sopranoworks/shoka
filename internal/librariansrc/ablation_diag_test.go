package librariansrc_test

// WHERE THE WAITS IN THIS FILE COME FROM.
//
// DERIVED from the campaign, not from a request. This is an OPT-IN DIAGNOSTIC: no scope runs
// it, it is started by hand with its own build tag or -run pattern, and what it drives is a
// live model over many trials rather than one call. So its budget is the product of two
// things the file itself states — how many trials it runs, and what one trial is bounded by,
// which is `librarian.request_timeout` (pkg/librarian/livecfg's DefaultRequestTimeout, 90 s
// by default, derived from the caller's patience). A budget of hours here is that product and
// not a ceiling anybody chose in the abstract.
//
// It is also the one class of wait in this tree that nothing else can bound: manifest's
// *Stopping* forbids cutting a live run short to find out how long it needed, and an operator
// who started a nine-hour sweep by hand is the only party entitled to end it.

// What does each mechanism actually buy? (2026-08-09)
//
// Every mechanism in the retrieval path was justified on ONE corpus. This measures them by
// REMOVAL on generated corpora, one arm at a time with everything else fixed.
//
// The arms share a corpus AND a vector cache, which is what makes this affordable: the first
// arm of a seed pays the embedding cost, every later arm re-uses the vectors for identical
// chunk text, so the only per-arm cost is inference. Without that, six mechanisms over three
// seeds is a day of embedding the same documents over and over.
//
// ALL arms run in ONE process, back to back. See the comment in the loop: this is required
// for the comparison to mean anything, not merely convenient.
//
//	SHOKA_ABLATE=baseline,rerank,novector SHOKA_ABLATE_SEED=0x51EED01 \
//	  go test ./internal/librariansrc/ -run TestAblationLive -v -count=1 -timeout 40m
//
// Arms:
//
//	baseline   — the path as shipped: hybrid retrieval, no cross-encoder rerank
//	rerank     — + the cross-encoder reranker (§1.1, the most expensive thing in the path)
//	novector   — BM25 only: no embeddings in the search path at all (§1.2)
//
// There is deliberately NO "semantic only" arm. Config carries no switch that turns the
// lexical half of the fusion off, and inventing one here would mean an arm that reports a
// mechanism it does not actually disable. §1.2 is therefore measured on one side only, and
// the report says so rather than showing a column that was never computed.
//
// Each writes a recording, so the arms are compared offline afterwards and re-graded without
// being re-run.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// ablationArm is one configuration under test, expressed as a diff from the shipped path.
type ablationArm struct {
	name   string
	mutate func(*libbench.Config)
}

func ablationArms() map[string]ablationArm {
	return map[string]ablationArm{
		"baseline": {"baseline", func(c *libbench.Config) {
			c.RerankURL = "" // no judge is the whole of "reranker off" now
		}},
		// The default names the ENDPOINT PATH, not the server root. The 2026-08-10 replay
		// found the previous default ("http://localhost:11444") 404-ing on every call:
		// the shipped client degrades silently by design, so the arm ran with a judge
		// that was never consulted and reported the widened-fetch trajectory as the
		// cross-encoder's doing. The probe in the loop below is what makes that
		// impossible to repeat.
		"rerank": {"rerank", func(c *libbench.Config) {
			if c.RerankURL == "" {
				c.RerankURL = slotEnv("SHOKA_DIAG_RERANK_URL", diagRerankURL())
				c.RerankProvider = diagRerankProvider()
			}
		}},
		"nonotfound": {"nonotfound", func(c *libbench.Config) {
			c.RerankURL = ""     // no judge is the whole of "reranker off" now
			c.NotFoundOff = true // §1.5: the search-exhaustion refusal, removed
		}},
		"novector": {"novector", func(c *libbench.Config) {
			c.RerankURL = "" // no judge is the whole of "reranker off" now
			c.Vector = false // no embeddings in the search path at all
		}},
	}
}

func TestAblationLive(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAblationLive")()
	list := os.Getenv("SHOKA_ABLATE")
	if list == "" {
		t.Skip("SHOKA_ABLATE unset — mechanism ablation, not part of the gate")
	}

	// EVERY ARM IN ONE PROCESS, back to back, against the same corpus and the same shared
	// vector cache. That is not an optimisation, it is the measurement's validity:
	// design/2026-08-08-rejected-mechanisms.md §4 records that the cross-encoder's aggregate
	// is stable WITHIN a process and has taken two different values ACROSS processes on an
	// unchanged tree, so a one-row difference measured by a cross-process A/B cannot be
	// attributed to the change. It also happens to be what keeps a run short enough to
	// watch: the first arm pays the embedding cost and the rest re-use the vectors.
	names := strings.Split(list, ",")
	arms := make([]ablationArm, 0, len(names))
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n == "" {
			continue
		}
		a, ok := ablationArms()[n]
		require.True(t, ok, "unknown arm %q", n)
		arms = append(arms, a)
	}
	require.NotEmpty(t, arms)

	spec := libbench.DefaultSpec()
	spec.Documents = ablInt("SHOKA_ABLATE_DOCS", 300)
	spec.Questions = ablInt("SHOKA_ABLATE_Q", 12)
	seed, err := strconv.ParseUint(ablStr("SHOKA_ABLATE_SEED", "0x51EED01"), 0, 64)
	require.NoError(t, err)
	spec.Seed = seed

	if os.Getenv("OPENAI_API_KEY") == "" {
		diagKey(t)
	}
	// Shared across every arm: identical chunk text embeds once, and the arms after the
	// first pay inference only.
	cache := libbench.NewVectorCache()
	outDir := ablStr("SHOKA_ABLATE_OUT", "")

	for _, arm := range arms {
		cfg := defaultBenchConfig(t)
		cfg.Vector = true
		cfg.EmbedModel = ablStr("SHOKA_ABLATE_EMBED", diagEmbed())
		arm.mutate(&cfg)
		cfg.Name = arm.name
		// Every arm asks from the same canonical backend state. Without this, a
		// byte-identical request can return different completions depending on the
		// KV-prefix state the preceding asks left (measured 2026-08-10, full capture),
		// and a one-question difference between arms cannot be attributed to the arm.
		cfg.CanonicalizeState = true

		// Prove the arm's backend answers BEFORE measuring, and fail naming what was
		// configured — the same rule the xrerank harness has always enforced. An arm
		// whose judge silently degrades on every call is not a rerank arm; it is the
		// baseline trajectory shape reported under the wrong name, which is exactly
		// what happened to every ablation before 2026-08-10.
		if cfg.RerankURL != "" {
			probeCtx, probeCancel := context.WithTimeout(context.Background(), time.Minute)
			probe, perr := crossEncoderService(t, cfg.RerankURL, cfg.RerankModel).
				Rerank(probeCtx, "probe", []string{"alpha", "beta"})
			probeCancel()
			require.NoError(t, perr, "arm %s: reranker at %s did not answer — nothing is substituted for it",
				arm.name, cfg.RerankURL)
			require.Len(t, probe, 2, "arm %s: reranker at %s scored the wrong number of passages",
				arm.name, cfg.RerankURL)
		}

		// trials > 1 REPLICATES every cell under the canonicalized state. Two runs of a
		// deterministic computation from the same state agree; a cell whose replicates
		// disagree is bistable at the instrument's resolution and must be reported as
		// undecidable, not averaged — measured 2026-08-10, one question stayed bistable
		// even from a canonicalized state.
		trials := ablInt("SHOKA_ABLATE_TRIALS", 1)
		ctx, cancel := context.WithTimeout(context.Background(), time.Duration(trials)*30*time.Minute)
		done := 0
		start := time.Now()
		rep, err := libbench.RunGenerated(ctx, cfg, spec, trials, libbench.GenRunOptions{
			Cache:      cache,
			AskTimeout: 8 * time.Minute,
			Progress: func(row libbench.GenRow) {
				done++
				t.Logf("  [%s %2d/%d] %s trial=%d answerable=%v correct=%v %dms",
					arm.name, done, spec.Questions*trials, row.QuestionID,
					row.Trial, row.Answerable, row.Correct, row.WallMS)
			},
		})
		cancel()
		require.NoError(t, err, "arm %s", arm.name)

		// Per-cell stability: the verdict may use a cell only if its replicates agree.
		if trials > 1 {
			grades := map[string][]bool{}
			for _, row := range rep.Rows {
				if !row.Excluded {
					grades[row.QuestionID] = append(grades[row.QuestionID], row.Correct)
				}
			}
			var unstable []string
			for qid, gs := range grades {
				for _, g := range gs[1:] {
					if g != gs[0] {
						unstable = append(unstable, qid)
						break
					}
				}
			}
			sort.Strings(unstable)
			t.Logf("STABILITY %-10s unstable cells: %d %v", arm.name, len(unstable), unstable)
		}

		if outDir != "" {
			blob, mErr := json.MarshalIndent(rep, "", " ")
			require.NoError(t, mErr)
			require.NoError(t, os.WriteFile(
				fmt.Sprintf("%s/%016x-%s.json", outDir, rep.Seed, arm.name), blob, 0o600))
		}

		// The measurement-side complement of the probe used to be here: the judge must
		// have been CONSULTED and never have degraded, read off the trace's per-row
		// counters. Those counters were the LIBRARIAN's, and the librarian no longer
		// reranks — the judge is a stage of the search derivation now
		// (pkg/search.C.rerank) and what it did is in the door's log
		// (search.RerankOutcome), not in a row. The probe above still proves the
		// endpoint answers; what an arm cannot re-derive from a recording, it does not
		// claim.

		c := rep.Classify()
		ac, at, dec, nf, exc := rep.Summary()
		t.Logf("ARM      %-10s seed %016x  %d docs  %d questions",
			arm.name, rep.Seed, rep.Documents, rep.Questions)
		t.Logf("GRADES   %-10s answerable %d/%d   not-found declined %d/%d   excluded %d",
			arm.name, ac, at, dec, nf, exc)
		t.Logf("DELIVER  %-10s %d/%d answerable rows read the answering document",
			arm.name, c.DeliveredAnswerable, c.Answerable)
		t.Logf("FAILS    %-10s rubric %d  retrieval %d  synthesis %d",
			arm.name, c.Rubric, c.Retrieval, c.Synthesis)
		t.Logf("COST     %-10s index %.1fs  inference %.1fs  wall %.1fs  embeddings computed %d",
			arm.name, rep.IndexWall.Seconds(), rep.InferWall.Seconds(),
			time.Since(start).Seconds(), rep.EmbedComputed)
	}
}

func ablStr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func ablInt(k string, def int) int {
	v := os.Getenv(k)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		panic(fmt.Sprintf("%s: %v", k, err))
	}
	return n
}

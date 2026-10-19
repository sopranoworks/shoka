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

// Where does the complementary document actually land? (2026-08-12 directive "rank check")
//
// Retrieval only. This harness generates a corpus, indexes it, searches it once per factorial
// question and prints where every planted document came out. **It asks no question, calls no
// cross-encoder, and constructs no LLM client** — `libbench.RankProbe` has no field one could
// be passed through. A full sweep on a corpus that fails this check has now been run three
// times; this is the five-minute version that would have stopped each of them.
//
// INERT unless SHOKA_RANKCHECK is set.
//
//	SHOKA_RANKCHECK=1 go test ./internal/librariansrc/ -run TestRankCheck -v -count=1 -timeout 90m

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// The pass condition, fixed here before any corpus was built (directive §2):
//
//	the complement's fused rank is BELOW THE SEAT CUT in the substantial majority of
//	questions, while REMAINING IN THE CANDIDATE SET.
//
// "Substantial majority" is three quarters. It is written down as a constant rather than
// applied by eye at the end, because a threshold chosen after seeing the distribution is not a
// threshold.
//
// STATED 2026-09-11 (open.md item BV): this certifies that a CORPUS is hard enough to study
// diversification on — not a quality score comparing two ranking pipelines. It prefers the
// arm that ranks the answering document LOWER, so a higher pass count between two indexes is
// not a claim that one ranks better.
const rankPassFraction = 0.75

// rankAttempt is one corpus to try. Each names what it changes and why, so the report can say
// what was tried rather than only what worked.
type rankAttempt struct {
	name  string
	what  string
	build func(seed uint64) libbench.Spec
}

// Attempt 0 reproduces the corpus of the recorded extreme run. It exists as a CALIBRATION:
// this harness searches with the question verbatim while a sweep searches with whatever the
// model decided to ask, and unless attempt 0 lands where the sweep recorded — the complement
// at fused rank 1 — no later attempt's number can be compared with anything.
func rankAttemptCalibration(seed uint64) libbench.Spec {
	s := libbench.DefaultSpec()
	s.Seed = seed
	s.Documents = 400
	s.Questions = 32
	s.NotFoundFraction = 0
	s.SupersededFraction = 0
	s.RedundancyFraction = 0.5
	s.RedundancyDuplication = []string{libbench.RedDupIdentical}
	s.RedundancyCompleteness = []string{libbench.RedSplit}
	s.RedundancyProximity = []string{libbench.RedNear}
	s.RedundancyIdenticalCopies = 12
	return s
}

// Attempt 1 varies WHERE the fact lives: the same statement, once in a document about the
// subject and once inside a document about another subject entirely. Both levels are in ONE
// corpus, so the comparison is across cells and not across corpora.
func rankAttemptHost(seed uint64) libbench.Spec {
	s := rankAttemptCalibration(seed)
	s.RedundancyProximity = []string{libbench.RedFar}
	s.RedundancyHost = []string{libbench.RedHostOwn, libbench.RedHostForeign}
	return s
}

// Attempt 2 adds dilution: the foreign host grows by forty lines of its own subject's text
// around the one line carrying the fact.
func rankAttemptDiluted(seed uint64) libbench.Spec {
	s := rankAttemptHost(seed)
	s.RedundancyComplementFiller = 40
	return s
}

// Attempt 3 adds competition: six documents per subject that discuss the qualifier without
// settling it. Until now the complement has been the corpus's ONLY document about the half of
// the question it answers, which is a property of the corpus rather than of the pipeline.
func rankAttemptCrowded(seed uint64) libbench.Spec {
	s := rankAttemptDiluted(seed)
	s.Documents = 560
	s.RedundancyComplementDecoys = 6
	return s
}

// rankExtremeLandFingerprint is the fingerprint the 2026-08-12 extreme run recorded for the
// land `ext-0e0001` it measured. The calibration attempt below rebuilds that corpus and
// asserts it, so the comparison against the recorded ranks is a comparison against the SAME
// DOCUMENTS and the query is the only thing that differs.
const rankExtremeLandFingerprint = "8753f95a9171386b"

// Attempt 4 re-runs the ONE cell that met the condition, at twice the questions. Six of eight
// is 75 % and the threshold is 75 %, which is exactly the width at which a distribution should
// not be believed: n = 8 puts the pass and the failure one question apart.
func rankAttemptFarOwnWide(seed uint64) libbench.Spec {
	s := rankAttemptCalibration(seed)
	s.Documents = 800
	s.Questions = 64
	s.RedundancyProximity = []string{libbench.RedFar}
	s.RedundancyHost = []string{libbench.RedHostOwn}
	return s
}

// Attempts 5 and 6 return to the ONE knob that measurably moved the rank — competition for
// the half of the query the complement uniquely matched — at a smaller dose than `crowded`
// used. Six decoys took the complement out of the candidate set entirely in two questions of
// eight, which fails the second half of the condition; two and four are the doses between
// "nothing contests it" and "it is gone".
func rankAttemptDecoysWide(decoys int) func(uint64) libbench.Spec {
	return func(seed uint64) libbench.Spec {
		s := rankAttemptFarOwnWide(seed)
		s.RedundancyComplementDecoys = decoys
		return s
	}
}

func rankAttempts() []rankAttempt {
	return []rankAttempt{
		{"calibration-land", "the exact corpus of the recorded extreme run, searched with the question verbatim", nil},
		{"calibration", "the same condition at this check's own seed", rankAttemptCalibration},
		{"host", "the fact moved into a document about ANOTHER subject", rankAttemptHost},
		{"diluted", "foreign host, grown by 40 lines around the fact", rankAttemptDiluted},
		{"crowded", "foreign host, diluted, plus 6 decoys discussing the qualifier", rankAttemptCrowded},
		{"far-own-wide", "the cell that met the condition, at n=32 instead of n=8", rankAttemptFarOwnWide},
		{"decoys-2-wide", "two documents per subject contesting the qualifier, n=32", rankAttemptDecoysWide(2)},
		{"decoys-4-wide", "four documents per subject contesting the qualifier, n=32", rankAttemptDecoysWide(4)},
	}
}

// rankVerdict is one cell's outcome under the fixed condition.
type rankVerdict struct {
	cell          string
	n             int
	belowCut      int // fused rank strictly greater than the seat cut
	inSet         int // returned at all
	belowAndInSet int
	atRank1       int
	ranks         []int
	groupBest     []int
	decoyBest     []int
}

func (v rankVerdict) passes() bool {
	if v.n == 0 {
		return false
	}
	return float64(v.belowAndInSet) >= rankPassFraction*float64(v.n)
}

func rankFmtInts(v []int) string {
	s := append([]int(nil), v...)
	sort.Ints(s)
	parts := make([]string, 0, len(s))
	for _, x := range s {
		if x == 0 {
			parts = append(parts, "-")
			continue
		}
		parts = append(parts, fmt.Sprintf("%d", x))
	}
	return "[" + strings.Join(parts, " ") + "]"
}

func TestRankCheck(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRankCheck")()
	if os.Getenv("SHOKA_RANKCHECK") == "" {
		t.Skip("SHOKA_RANKCHECK unset — retrieval check, not part of the gate")
	}
	outDir := slotEnv("SHOKA_RANKCHECK_OUT", t.TempDir())
	require.NoError(t, os.MkdirAll(outDir, 0o755))

	cfg := defaultBenchConfig(t)
	cfg.Name = "rank-check"
	cfg.Vector = true
	cfg.EmbedModel = slotEnv("SHOKA_DIAG_EMBED", diagEmbed())
	cfg.BaseURL = slotEnv("SHOKA_DIAG_BASE", diagBase())
	// No Model, no Rerank, no RerankURL: this run has no use for either and naming them
	// would suggest it might.
	cfg.Model = ""
	cfg.RerankURL = ""
	diagKey(t)

	seed := uint64(0x2A11C4)
	t.Logf("rank check: seat cut %d, candidate set %d, pass at %.0f%% of questions below the cut and still in the set",
		libbench.RankSeatCut(), libbench.RankLimit(), 100*rankPassFraction)
	t.Logf("QUERY: the question verbatim. A sweep searches with whatever the model asks; that is not")
	t.Logf("       reproducible without running the model, so attempt 'calibration' exists to say whether it matters.")

	for _, att := range rankAttempts() {
		t.Run(att.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Minute)
			defer cancel()

			build := att.build
			if build == nil {
				// The recorded run's own spec and seed, taken from the sweep file rather
				// than restated, so this is that corpus and not a corpus like it.
				build = func(uint64) libbench.Spec { return extSweepSpec(0x0E0001) }
			}
			corpus, err := libbench.Generate(build(seed))
			require.NoError(t, err, "the generator refuses a corpus it cannot vouch for")
			if att.build == nil {
				require.Equal(t, rankExtremeLandFingerprint, corpus.Fingerprint(),
					"this must be the corpus the extreme run measured, byte for byte")
			}

			t.Logf("\n================ ATTEMPT %s ================", att.name)
			t.Logf("what it changes: %s", att.what)
			t.Logf("corpus: %d documents, seed %#x, fingerprint %s", len(corpus.Docs), corpus.Seed, corpus.Fingerprint())
			for _, line := range corpus.ConditionReport() {
				if strings.HasPrefix(line, "q.red") || strings.HasPrefix(line, "kind") {
					t.Logf("  %s", line)
				}
			}

			// The corpus properties the directive requires checked and reported, checked
			// HERE as well as in the generator: a self-check and the report agreeing is
			// worth more than either alone.
			rankReportCorpusProperties(t, corpus)

			rep, err := libbench.RankProbe(ctx, cfg, corpus, libbench.RankOptions{
				IndexTimeout: 30 * time.Minute,
			})
			require.NoError(t, err)
			t.Logf("indexed %d documents in %s; %d searches in %s",
				rep.Documents, rep.IndexWall.Round(time.Second), len(rep.Rows), rep.SearchWall.Round(time.Second))

			blob, merr := json.MarshalIndent(rep, "", " ")
			require.NoError(t, merr)
			require.NoError(t, os.WriteFile(filepath.Join(outDir, "rank-"+att.name+".json"), blob, 0o644))

			rankReportDistribution(t, rep)
		})
	}
}

// rankReportCorpusProperties checks and prints the three corpus properties §2 requires,
// independently of the generator's own self-check.
//
// The group-size requirement is applied to the DUPLICATED cells only. A `single` cell has one
// document by construction and is a reference, not a group; requiring it to exceed the seat
// count would reject the recorded corpus this check calibrates against, which contains both.
func rankReportCorpusProperties(t *testing.T, corpus *libbench.GenCorpus) {
	t.Helper()
	byPath := map[string]libbench.GenDocument{}
	for _, d := range corpus.Docs {
		byPath[d.Path] = d
	}
	both, groups, missing := 0, 0, 0
	minDupGroup, singles := 0, 0
	for _, q := range corpus.Questions {
		if q.RedCell == "" {
			continue
		}
		groups++
		if q.RedDuplication == libbench.RedDupSingle {
			singles++
		} else if minDupGroup == 0 || len(q.DuplicatePaths) < minDupGroup {
			minDupGroup = len(q.DuplicatePaths)
		}
		// Checked over EVERY document, not only the planted ones: a filler that happened to
		// carry both values would break the condition just as thoroughly.
		for _, d := range corpus.Docs {
			text := d.Text()
			if strings.Contains(text, q.GroupValue) && strings.Contains(text, q.ComplementValue) {
				both++
				t.Errorf("%s: %s carries BOTH facts", q.ID, d.Path)
			}
		}
		if comp, ok := byPath[q.ComplementPath]; !ok || !strings.Contains(comp.Text(), q.ComplementValue) {
			missing++
			t.Errorf("%s: the complement does not carry its value", q.ID)
		}
	}
	t.Logf("corpus properties: %d factorial subjects (%d of them single-document references) | "+
		"documents carrying both facts: %d | smallest DUPLICATED group: %d (seat cut %d) | "+
		"complements missing their value: %d",
		groups, singles, both, minDupGroup, libbench.RankSeatCut(), missing)
	if minDupGroup > 0 {
		require.Greater(t, minDupGroup, libbench.RankSeatCut(),
			"a duplicated group must be larger than the seat count")
	}
}

// rankReportDistribution prints EVERY rank, not a mean, and applies the fixed condition.
func rankReportDistribution(t *testing.T, rep *libbench.RankReport) {
	t.Helper()
	seatCut := rep.SeatCut
	_ = seatCut

	cells := map[string]*rankVerdict{}
	order := []string{}
	for _, row := range rep.Rows {
		v, ok := cells[row.RedCell]
		if !ok {
			v = &rankVerdict{cell: row.RedCell}
			cells[row.RedCell] = v
			order = append(order, row.RedCell)
		}
		v.n++
		v.ranks = append(v.ranks, row.ComplementRank)
		v.groupBest = append(v.groupBest, row.GroupBestRank)
		v.decoyBest = append(v.decoyBest, row.DecoyBestRank)
		if row.ComplementRank > 0 {
			v.inSet++
		}
		if row.ComplementRank == 1 {
			v.atRank1++
		}
		// A rank is a POSITION IN THE RETURNED LIST, so a rank above the cut is by
		// construction still in the candidate set; the two are counted separately anyway
		// because "never returned" also reads as "not above the cut" if one is careless.
		if row.ComplementRank > seatCut {
			v.belowCut++
			v.belowAndInSet++
		}
	}
	sort.Strings(order)

	t.Logf("\nper question: cell | complement fused rank | its half-ranks | group best | decoy best | returned")
	for _, row := range rep.Rows {
		t.Logf("  %-6s %-28s comp=%-3d (sim %-3d lex %-3d)  group=%-3d decoy=%-3d  returned=%d",
			row.QuestionID, row.RedCell, row.ComplementRank, row.ComplementSim, row.ComplementLex,
			row.GroupBestRank, row.DecoyBestRank, row.Returned)
	}

	t.Logf("\nDISTRIBUTION (every value, sorted; '-' means never returned)")
	for _, name := range order {
		v := cells[name]
		t.Logf("  %-28s n=%-3d complement ranks %s", name, v.n, rankFmtInts(v.ranks))
		t.Logf("  %-28s     group best     %s", "", rankFmtInts(v.groupBest))
		if hasNonZero(v.decoyBest) {
			t.Logf("  %-28s     decoy best     %s", "", rankFmtInts(v.decoyBest))
		}
		t.Logf("  %-28s     in the candidate set: %d/%d | at rank 1: %d/%d | below the cut AND in the set: %d/%d | %s",
			"", v.inSet, v.n, v.atRank1, v.n, v.belowAndInSet, v.n, passWord(v.passes()))
	}
}

func hasNonZero(v []int) bool {
	for _, x := range v {
		if x != 0 {
			return true
		}
	}
	return false
}

func passWord(ok bool) string {
	if ok {
		return "PASS"
	}
	return "NOT MET"
}

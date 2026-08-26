package librariansrc_test

// The element-ambiguity check over the DOWNLOADED haystack (the 2026-08-26 directive
// "A rubric element must be satisfiable only by its own subject", §2).
//
// # Why it is here and not beside the check
//
// `libbench`'s own TestEveryElementIsSatisfiedOnlyByItsSubject holds out the four cases
// whose Build fetches MMLU, QuALITY and legalbench from HuggingFace, because a test in
// the ordinary suite must not fetch — and the libbench package runs in full in CI's
// first leg, so there is no file in it that CI will not run.
//
// internal/librariansrc has the classification for exactly this: *_diag_test.go is an
// opt-in diagnostic, excluded from the gate's -run pattern by scripts/ci/go-test.sh,
// which derives the pattern from the filenames. So this is where a check that needs the
// downloaded corpus goes.
//
// # What it does to the network
//
// Nothing, when the datasets are already cached — corpus.go caches each dataset's JSON
// under os.TempDir() and loadCache accepts it only at full row count. On a cold cache it
// downloads, which is why it is opt-in rather than in the gate.
//
// # How to run it
//
//	TMPDIR=<where the cache is> go test ./internal/librariansrc/ -run TestDiagElementAmbiguityOverTheDownloadedHaystack -v

import (
	"context"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/stretchr/testify/require"
)

func TestDiagElementAmbiguityOverTheDownloadedHaystack(t *testing.T) {
	ctx := context.Background()
	ran := 0
	for _, name := range libbench.CaseNames() {
		c := libbench.Cases[name]
		if c.Tier() != libbench.TierMMLU {
			continue
		}
		ran++
		t.Run(name, func(t *testing.T) {
			findings, man, err := libbench.CheckElements(ctx, c)
			require.NoError(t, err)
			t.Logf("corpus: %d documents, %s", man.Docs, man.Hash)
			for _, f := range findings {
				t.Log(f.String())
				require.Falsef(t, f.Unsatisfiable(),
					"element %q is satisfied by NOTHING in %d documents", f.Element, f.Docs)
				require.Falsef(t, f.Ambiguous(),
					"element %q is satisfied by %d documents (%s), not by its subject %s alone",
					f.Element, len(f.Satisfy), strings.Join(f.Satisfy, ", "), f.Subject)
				require.Truef(t, f.OnSubject(),
					"element %q is satisfied by %s, which is not its declared subject %s",
					f.Element, f.Satisfy[0], f.Subject)
			}
		})
	}
	require.NotZero(t, ran, "no downloaded-tier case ran: the tier is empty or was renamed")
}

// TestDiagSubjectReachOverTheDownloadedHaystack is the reach half of the same check, over
// the corpus `principles/gate-test-acceptance.md` §4 requires.
//
// libbench's own TestEverySubjectReachesTheAnswerer holds the downloaded tier out for the
// same reason the ambiguity check does — their Build fetches — so this is where the four
// downloaded cases are asked whether their element subjects reach the answerer.
//
// It reads the dataset cache and makes no network request; run it with the same TMPDIR the
// cache is under:
//
//	TMPDIR=<where the cache is> go test ./internal/librariansrc/ -run TestDiagSubjectReachOverTheDownloadedHaystack -v
func TestDiagSubjectReachOverTheDownloadedHaystack(t *testing.T) {
	cached, what := libbench.DatasetCached()
	if !cached {
		t.Fatalf("NOT RUN, and a check that could not run is not a check that passed.\n"+
			"  missing:     the downloaded haystack — %s\n"+
			"  NOT CHECKED: that every subject element of the four downloaded cases has a subject "+
			"the case's own question serves to the answerer.", what)
	}
	t.Logf("downloaded haystack: %s", what)

	ctx := context.Background()
	cfg := standInConfig("downloaded-reach", false)
	in := libbench.StandInOf(&libbench.ServedReader{})
	ran := 0
	for _, name := range libbench.CaseNames() {
		c := libbench.Cases[name]
		if c.Tier() != libbench.TierMMLU {
			continue
		}
		ran++
		t.Run(name, func(t *testing.T) {
			for _, q := range libbench.QuestionFamily(c) {
				findings, man, err := libbench.CheckSubjectsReach(ctx, cfg, c, in, q, 10)
				require.NoError(t, err)
				if len(findings) == 0 {
					t.Logf("no subject elements")
					return
				}
				t.Logf("corpus: %d documents, %s", man.Docs, man.Hash)
				t.Logf("%q served %v", q, findings[0].Served)
				for _, f := range findings {
					t.Log(f.String())
					// Errorf and not require: a diag that stops at the first INERT row
					// reports one phrasing when the reader needs the whole table, and the
					// table is what says whether a family member or a case is at fault.
					if f.Inert() {
						t.Errorf("element %q of case %q is INERT over the DOWNLOADED haystack under %q: "+
							"its subject %s is at rank %d of %d and the answerer is served %v, so no answer "+
							"this case can produce was written from it",
							f.Element, f.Case, q, f.Subject, f.Rank, f.Retrieved, f.Served)
					}
				}
			}
		})
	}
	require.NotZero(t, ran, "no downloaded-tier case ran")
}

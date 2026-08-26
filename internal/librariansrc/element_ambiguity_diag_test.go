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

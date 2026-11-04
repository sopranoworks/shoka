package librariansrc_test

// The reach of the answering documents over the DOWNLOADED haystack: opt-in diagnostics for the
// four downloaded-tier cases, whose Build fetches MMLU, QuALITY and legalbench and so cannot be
// in the ordinary suite. *_diag_test.go is the classification for exactly this: excluded from
// the gate's -run pattern by scripts/ci/go-test.sh, which derives the pattern from the filenames.
//
// They read the dataset cache and make no network request when it is cached (corpus.go caches
// each dataset's JSON under libbench.DatasetRoot() and loadCache accepts it only at full row
// count); on a cold cache they fetch it (libbench.EnsureDatasets), which is why they are
// opt-in rather than in the gate.

import (
	"context"
	"testing"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// TestDiagSubjectReachOverTheDownloadedHaystack asks the four downloaded cases whether the
// documents that answer their questions are among the rows that are read, over the corpus
// `principles/gate-test-acceptance.md` §4 requires.
//
// It reads the dataset cache under libbench.DatasetRoot(), and a cache that is not there is
// fetched into it first (libbench.EnsureDatasets), so it makes a network request once per
// machine and none after:
//
//	go test ./internal/librariansrc/ -run TestDiagSubjectReachOverTheDownloadedHaystack -v
func TestDiagSubjectReachOverTheDownloadedHaystack(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDiagSubjectReachOverTheDownloadedHaystack")()
	cached, what := ensureDatasets(t)
	if !cached {
		t.Fatalf("NOT RUN, and a check that could not run is not a check that passed.\n"+
			"  missing:     the downloaded haystack — %s\n"+
			"  NOT CHECKED: that every answering document of the four downloaded cases is among the "+
			"rows the case's own question reads.", what)
	}
	t.Logf("downloaded haystack: %s", what)

	ctx := context.Background()
	cfg := standInConfig("downloaded-reach", false)
	in := standInOnly()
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
					t.Logf("no needed documents")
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
						t.Errorf("the document %s of case %q is INERT over the DOWNLOADED haystack under %q: "+
							"it is at rank %d of %d and the rows that are read are %v, so the question is "+
							"not posed against the document it is meant to be answered from",
							f.Subject, f.Case, q, f.Rank, f.Retrieved, f.Served)
					}
				}
			}
		})
	}
	require.NotZero(t, ran, "no downloaded-tier case ran")
}

// TestDiagSubjectReachOnBothRoutesOverTheDownloadedHaystack is the fused-route half of the
// reach measurement, over the corpus `principles/gate-test-acceptance.md` §4 requires.
//
// `92f8fb1` §6.1 named what was missing: both reach tables — this file's and libbench's —
// were built where no embedder was configured, so `search.Q.ToCvec` returned
// `ErrNotEmbedded`, the door ran `ToClex`, and every rank came from the term derivation.
// This runs the same four downloaded-tier cases on both routes and reports them side by
// side.
//
// It CANNOT say where a real embedder would put anything: the embedder here is
// `libbench.HashEmbedder`, whose cosine is token overlap. What it can say is whether the
// two halves select the same window over REAL English, which the generated haystack — whose
// invented vocabulary competes for none of a question's words — cannot answer.
//
// It reads the dataset cache under libbench.DatasetRoot(), fetching it first when it is not
// there (libbench.EnsureDatasets):
//
//	go test ./internal/librariansrc/ -run TestDiagSubjectReachOnBothRoutesOverTheDownloadedHaystack -v
func TestDiagSubjectReachOnBothRoutesOverTheDownloadedHaystack(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDiagSubjectReachOnBothRoutesOverTheDownloadedHaystack")()
	cached, what := ensureDatasets(t)
	if !cached {
		t.Fatalf("NOT RUN, and a check that could not run is not a check that passed.\n"+
			"  missing:     the downloaded haystack — %s\n"+
			"  NOT CHECKED: whether the fused route reads the four downloaded cases' answering "+
			"documents the way the term route does.", what)
	}
	t.Logf("downloaded haystack: %s", what)
	t.Logf("embedder: %s — a stand-in, whose cosine is token overlap and not meaning; "+
		"no model contacted, no endpoint, no credential", libbench.HashEmbedderModel)

	ctx := context.Background()
	cfg := standInConfig("downloaded-reach-both", false)
	in := standInOnly()
	var moved []string
	ran, rows := 0, 0
	for _, name := range libbench.CaseNames() {
		c := libbench.Cases[name]
		if c.Tier() != libbench.TierMMLU {
			continue
		}
		ran++
		t.Run(name, func(t *testing.T) {
			for _, q := range libbench.QuestionFamily(c) {
				pairs, termCorpus, fusedCorpus, err := libbench.CheckSubjectsReachOnBothRoutes(ctx, cfg, c, in, q, 10)
				require.NoError(t, err)
				if len(pairs) == 0 {
					t.Logf("no needed documents")
					return
				}
				require.Equal(t, termCorpus.Hash, fusedCorpus.Hash,
					"the two routes ranked different corpora, so the table is not a comparison")
				t.Logf("corpus: %d documents, %s", termCorpus.Docs, termCorpus.Hash)
				t.Logf("%q term served  %v", q, pairs[0].Term.Served)
				t.Logf("%q fused served %v", q, pairs[0].Fused.Served)
				for _, p := range pairs {
					t.Log(p.String())
					rows++
					// Errorf and not require, for the same reason the term-route diag above
					// uses it: the reader needs the whole table, and a stop at the first row
					// reports one phrasing.
					if p.Fused.Scored == 0 {
						cause := p.Fused.DegradeCause
						if cause == "" {
							cause = "no cause recorded"
						}
						t.Errorf("the fused route carried no scored hit for %q of %q: the door "+
							"degraded to the term derivation and this table is the term table twice (%s)",
							p.Fused.Subject, p.Fused.Case, cause)
					}
					if p.Moved() {
						moved = append(moved, p.String())
					}
				}
			}
		})
	}
	require.NotZero(t, ran, "no downloaded-tier case ran")
	t.Logf("%d document rows over the downloaded haystack", rows)
	t.Logf("DOCUMENTS THAT MOVED BETWEEN THE ROUTES (%d):", len(moved))
	for _, m := range moved {
		t.Logf("  %s", m)
	}
}

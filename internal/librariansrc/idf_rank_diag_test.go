package librariansrc_test

// §1 of 2026-08-08-rank-terms-by-informativeness: MEASURE BEFORE IMPLEMENTING.
//
// The proposed rule is a comparison, not a threshold: order the query's terms by idf and
// ask whether the MOST INFORMATIVE one is present. The question is whether that survives
// nf-poor-rank — the answerable case whose answering document shares no term with its
// question, which reads 1 of 2. If the ranked rule refuses it, the rule is dead and this
// measurement was cheap.
//
// Model-free and deterministic: each planted corpus is built exactly as libbench builds it
// for a trial, and the df table is read directly. No trial is run and no model is called.
//
//	SHOKA_IDFRANK=1 go test ./internal/librariansrc/ -run TestIDFRankDiag -v -count=1 -timeout 30m
//
// The seven real-corpus queries need a corpus copy:
//
//	SHOKA_IDFRANK_DATA=<copy>/data SHOKA_IDFRANK_NS=shoka SHOKA_IDFRANK_PROJ=maintenance

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// idfPlantedCorpus builds one planted case's corpus into a temp store and returns it.
type idfWriter struct {
	s        *storage.FSGitStorage
	ns, proj string
	n        int
}

func (w *idfWriter) Write(path, content string) error {
	_, err := w.s.WriteFileVersioned(w.ns, w.proj, path, content, "")
	if err == nil {
		w.n++
	}
	return err
}
func (w *idfWriter) Count() int { return w.n }

// idfVerdict renders what the ranked rule would decide, and what the per-term rule decides
// today, so the two are comparable on one line.
func idfVerdict(terms []storage.TermStat) string {
	if len(terms) == 0 {
		return "no terms"
	}
	present := 0
	for _, t := range terms {
		if t.Present {
			present++
		}
	}
	today := "covered"
	if present == 0 {
		today = "UNCOVERED"
	}
	ranked := "covered"
	if !terms[0].Present {
		ranked = "UNCOVERED"
	}
	return fmt.Sprintf("today=%-9s ranked=%-9s (top=%q df=%d idf=%.3f present=%v)",
		today, ranked, terms[0].Term, terms[0].DF, terms[0].IDF, terms[0].Present)
}

func idfTermLine(terms []storage.TermStat) string {
	parts := make([]string, 0, len(terms))
	for _, t := range terms {
		mark := "+"
		if !t.Present {
			mark = "-"
		}
		parts = append(parts, fmt.Sprintf("%s%s(df=%d,idf=%.3f)", mark, t.Term, t.DF, t.IDF))
	}
	return strings.Join(parts, " ")
}

func TestIDFRankDiag(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestIDFRankDiag")()
	if os.Getenv("SHOKA_IDFRANK") == "" {
		t.Skip("SHOKA_IDFRANK unset — measurement diagnostic, not part of the gate")
	}

	// nf-poor-rank FIRST and by name: it decides this.
	cases := libbench.NotFoundCases()
	ordered := make([]libbench.Case, 0, len(cases))
	for _, c := range cases {
		if c.Name() == "nf-poor-rank" {
			ordered = append(ordered, c)
		}
	}
	for _, c := range cases {
		if c.Name() != "nf-poor-rank" {
			ordered = append(ordered, c)
		}
	}

	t.Logf("=== planted cases: the QUESTION's terms, most informative first ===")
	answerableUncovered := 0
	for _, c := range ordered {
		dir := t.TempDir()
		s, err := storage.NewFSGitStorage(dir)
		require.NoError(t, err)
		require.NoError(t, s.CreateProject("ns", "proj"))
		w := &idfWriter{s: s, ns: "ns", proj: "proj"}
		require.NoError(t, c.Build(context.Background(), w))

		terms, terr := s.QueryTermStats("ns", "proj", c.Question())
		require.NoError(t, terr)
		side := "unanswerable"
		if a, ok := c.(interface{ Answerable() bool }); ok && a.Answerable() {
			side = "ANSWERABLE"
		}
		t.Logf("  %-26s %-12s docs=%d  %s", c.Name(), side, w.Count(), idfVerdict(terms))
		t.Logf("      %s", idfTermLine(terms))
		if side == "ANSWERABLE" && len(terms) > 0 && !terms[0].Present {
			answerableUncovered++
			t.Logf("      ^^ FALSE REFUSAL under the ranked rule")
		}
		_ = s.Close()
	}
	t.Logf("\n  answerable questions the ranked rule would call UNCOVERED: %d (zero is the requirement)",
		answerableUncovered)

	// The seven real-corpus queries.
	data := os.Getenv("SHOKA_IDFRANK_DATA")
	if data == "" {
		t.Logf("\nSHOKA_IDFRANK_DATA unset — skipping the seven real-corpus queries")
		return
	}
	s, err := storage.NewFSGitStorage(data)
	require.NoError(t, err)
	defer s.Close()
	ns := slotEnv("SHOKA_IDFRANK_NS", "shoka")
	proj := slotEnv("SHOKA_IDFRANK_PROJ", "maintenance")

	t.Logf("\n=== the seven queries of 6b657b3 §1.3, on %s/%s ===", ns, proj)
	for _, q := range []string{"Shoka", "kubernetes", "helm", "Helm Shoka", "Helm chart shoka",
		"helm shoka", "kubernetes shoka helm", "Shoka kubernetes"} {
		terms, terr := s.QueryTermStats(ns, proj, q)
		require.NoError(t, terr)
		t.Logf("  %-24q %s", q, idfVerdict(terms))
		t.Logf("      %s", idfTermLine(terms))
	}
}

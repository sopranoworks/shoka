package librarian

// The fix, measured on the answers that motivated it (2026-08-09).
//
// The hermetic tests prove the RULE. They do not prove the rule meets the prose a real model
// really produced, and a fix verified only against examples its author invented is a fix
// verified against its author's imagination. This replays recorded answers — the model's own
// text, with the previous build's markers stripped — through the citation check as it now
// stands, and counts how many documents the run demonstrably READ are still reported as
// "no such document in this project".
//
// The corpus is built from each answer's own read paths, which is exactly the population the
// question is about: a path the run read is a document that exists, so marking it absent is
// a false positive by construction and needs no other ground truth.
//
//	SHOKA_CITEFIX=/path/to/citefixture.json go test ./librarian/ \
//	  -run TestCitationsRecordedAnswers -v -count=1

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

type recordedAnswer struct {
	QuestionID  string   `json:"question_id"`
	Answer      string   `json:"answer"`
	MarksBefore int      `json:"marks_before"`
	ReadPaths   []string `json:"read_paths"`
}

func TestCitationsRecordedAnswers(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCitationsRecordedAnswers")()
	path := os.Getenv("SHOKA_CITEFIX")
	if path == "" {
		t.Skip("SHOKA_CITEFIX unset — replay of recorded answers, not part of the gate")
	}
	blob, err := os.ReadFile(path)
	require.NoError(t, err)
	var fixture struct {
		Rows []recordedAnswer `json:"rows"`
	}
	require.NoError(t, json.Unmarshal(blob, &fixture))
	require.NotEmpty(t, fixture.Rows)

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	before, after, falseAfter, checked := 0, 0, 0, 0

	for _, row := range fixture.Rows {
		before += row.MarksBefore
		if len(row.ReadPaths) == 0 {
			continue
		}
		// A corpus holding exactly the documents this answer's run read, and the
		// provenance a run over it would have built: each document admitted with the
		// body the corpus holds, which is what the recorded fixture can supply.
		root := t.TempDir()
		read := map[string]bool{}
		prov := NewProvenance()
		for _, p := range row.ReadPaths {
			require.NoError(t, os.MkdirAll(filepath.Join(root, filepath.Dir(p)), 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(root, p), []byte("# doc\n"), 0o644))
			read[p] = true
			prov.Admit(p, "# doc\n")
		}

		marked, cites := verifyCitations(context.Background(), NewFSCorpus(root),
			NewGuard(root, nil), row.Answer, prov, log)
		after += strings.Count(marked, citationMarker)
		for _, c := range cites {
			checked++
			if c.Status == CitationAbsent && read[c.Path] {
				falseAfter++
				t.Errorf("%s: %s was READ by this run and is still marked absent",
					row.QuestionID, c.Path)
			}
		}
	}

	t.Logf("RECORDED %d answers", len(fixture.Rows))
	t.Logf("MARKERS  inserted by the previous build: %d", before)
	t.Logf("MARKERS  inserted by this build:         %d", after)
	t.Logf("CITATIONS checked: %d; documents the run READ that are still marked absent: %d",
		checked, falseAfter)

	require.Zero(t, falseAfter,
		"a document the run read must never be reported as absent")
}

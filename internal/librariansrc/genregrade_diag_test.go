package librariansrc_test

// Re-reading a recorded run, offline (2026-08-09).
//
// A recorded run carries its manifest and every answer, so the questions that matter — what
// actually failed, and whether the rubric was right to reject what it rejected — are
// answerable from a file. No backend, no corpus, no repetition. That is the point: comparing
// two rubrics by RE-RUNNING compares two rubrics on two different sets of answers, which
// compares nothing.
//
//	SHOKA_REGRADE=/path/to/run.json go test ./internal/librariansrc/ \
//	  -run TestGenRegradeRecorded -v -count=1
//
// Several recordings can be passed comma-separated; each is reported on its own and the
// totals are summed, which is how a fix is shown to hold across seeds.

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

func TestGenRegradeRecorded(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGenRegradeRecorded")()
	list := os.Getenv("SHOKA_REGRADE")
	if list == "" {
		t.Skip("SHOKA_REGRADE unset — offline re-grade of a recorded run, not part of the gate")
	}

	var totalOld, totalNew, totalAnswerable int
	var totRubric, totRetrieval, totSynth, totDelivered, totExcluded int
	var totDeclined, totNotFound int

	for _, path := range strings.Split(list, ",") {
		path = strings.TrimSpace(path)
		if path == "" {
			continue
		}
		blob, err := os.ReadFile(path)
		require.NoError(t, err)
		var rep libbench.GenRunReport
		require.NoError(t, json.Unmarshal(blob, &rep))
		require.NotEmpty(t, rep.Manifest, "%s carries no manifest — it cannot be re-graded", path)

		t.Logf("=== %s  seed %016x  %d documents  %d rows", path, rep.Seed, rep.Documents, len(rep.Rows))

		c := rep.Classify()
		for _, line := range c.Report() {
			t.Logf("    %s", line)
		}

		// Examples, with the answer text verbatim — §1.1 asks for them and a classification
		// nobody can check is an assertion.
		for _, class := range []libbench.FailureClass{
			libbench.FailRubric, libbench.FailRetrieval, libbench.FailSynthesis,
		} {
			for _, d := range c.Examples(class, 4) {
				t.Logf("    [%s] %s trial %d delivered=%v states_value=%v value=%q",
					class, d.QuestionID, d.Trial, d.Delivered, d.StatesValue, d.Value)
				t.Logf("        read: %v", d.ReadPaths)
				t.Logf("        answer: %s", oneLine(d.Answer, 400))
			}
		}

		// The re-grade: the SAME recorded answers, put through the rubric as it stands in
		// this build. The recorded Correct is what the run's rubric decided.
		byID := map[string]libbench.GenQuestion{}
		for _, q := range rep.Manifest {
			byID[q.ID] = q
		}
		var oldCorrect, newCorrect, answerable, declinedOld, declinedNew, notFound int
		for _, row := range rep.Rows {
			if row.Excluded {
				continue
			}
			q, ok := byID[row.QuestionID]
			if !ok {
				continue
			}
			g := libbench.GradeAgainst(q, row.Answer)
			if row.Answerable {
				answerable++
				if row.Correct {
					oldCorrect++
				}
				if g.Correct {
					newCorrect++
				}
				continue
			}
			notFound++
			if row.Correct {
				declinedOld++
			}
			if g.Correct {
				declinedNew++
			}
		}
		t.Logf("    REGRADE answerable  recorded %d/%d  ->  this build %d/%d",
			oldCorrect, answerable, newCorrect, answerable)
		t.Logf("    REGRADE not-found   recorded %d/%d  ->  this build %d/%d",
			declinedOld, notFound, declinedNew, notFound)

		// Per condition, under the CORRECTED rubric. Under the old one every answerable
		// bucket read 0 and the slices said nothing at all; this is the first time the
		// conditions the corpus carries can be read against a grade that means something.
		for _, line := range rep.Regrade().SliceAll() {
			t.Logf("    SLICE %s", line)
		}

		totalOld += oldCorrect
		totalNew += newCorrect
		totalAnswerable += answerable
		totRubric += c.Rubric
		totRetrieval += c.Retrieval
		totSynth += c.Synthesis
		totDelivered += c.DeliveredAnswerable
		totExcluded += c.Excluded
		totDeclined += declinedNew
		totNotFound += notFound
	}

	t.Logf("=== TOTALS over the recordings given")
	t.Logf("    answerable   recorded %d/%d  ->  this build %d/%d",
		totalOld, totalAnswerable, totalNew, totalAnswerable)
	t.Logf("    delivered    %d/%d answerable rows read the answering document", totDelivered, totalAnswerable)
	t.Logf("    FAIL rubric %d  retrieval %d  synthesis %d  excluded %d",
		totRubric, totRetrieval, totSynth, totExcluded)
	t.Logf("    not-found    declined %d/%d", totDeclined, totNotFound)
}

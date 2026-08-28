package libbench

// Why a question failed: rubric, retrieval, or synthesis (2026-08-09).
//
// "0 of 89 answerable" is not a finding, it is three findings wearing one number, and they
// need three different fixes:
//
//   - RUBRIC     — the answer states the planted fact and the grading rule rejected it.
//     Fixing anything else first would be tuning a mechanism to satisfy a broken ruler.
//   - RETRIEVAL  — the answering document never reached synthesis. No prompt, no reranker
//     and no synthesis change can help a passage that was never delivered.
//   - SYNTHESIS  — the answering document WAS delivered and the answer is still wrong or
//     absent. This is the only class where the model is what failed.
//
// The classification reads a recorded run: the manifest says where the answer was planted,
// the row says which documents the run read and what it finally said. It opens no document
// and needs no backend, so it can be re-run over a recording as often as a question needs
// asking — which is the whole reason the recording exists.

import (
	"fmt"
	"sort"
	"strings"

	"github.com/sopranoworks/shoka/pkg/librarian/textfold"
)

// FailureClass is why one row failed. An empty class means the row did not fail.
type FailureClass string

const (
	FailNone      FailureClass = ""
	FailRubric    FailureClass = "rubric"
	FailRetrieval FailureClass = "retrieval"
	FailSynthesis FailureClass = "synthesis"
	FailExcluded  FailureClass = "excluded"
)

// RowDiagnosis is one row's verdict and the evidence for it.
type RowDiagnosis struct {
	QuestionID string       `json:"question_id"`
	Trial      int          `json:"trial"`
	Answerable bool         `json:"answerable"`
	Class      FailureClass `json:"class"`

	// Delivered reports whether the ANSWERING document was among the paths the run read.
	// It is the single fact that separates a retrieval failure from a synthesis one.
	Delivered bool `json:"delivered"`
	// StatesValue reports whether the answer contains the planted value under a LENIENT
	// reading — see valueStated. When this is true and the row was graded wrong, the rubric
	// is what failed.
	StatesValue bool `json:"states_value"`
	// GradedCorrect is what the recorded run's rubric decided.
	GradedCorrect bool `json:"graded_correct"`

	AnswerPath string   `json:"answer_path"`
	ReadPaths  []string `json:"read_paths"`
	Value      string   `json:"value"`
	Answer     string   `json:"answer"`
}

// Classification is a whole run's verdict.
type Classification struct {
	Rows []RowDiagnosis `json:"rows"`

	Answerable        int `json:"answerable"`
	AnswerableCorrect int `json:"answerable_correct"`
	Rubric            int `json:"rubric"`
	Retrieval         int `json:"retrieval"`
	Synthesis         int `json:"synthesis"`
	Excluded          int `json:"excluded"`

	// DeliveredAnswerable is §1.3's single number: of the answerable rows, how many had the
	// answering document in the read set at all. It decides where the work is.
	DeliveredAnswerable int `json:"delivered_answerable"`
}

// Classify diagnoses every row of a recorded run against its manifest.
func (r *GenRunReport) Classify() Classification {
	byID := make(map[string]GenQuestion, len(r.Manifest))
	for _, q := range r.Manifest {
		byID[q.ID] = q
	}

	var c Classification
	for _, row := range r.Rows {
		q, ok := byID[row.QuestionID]
		if !ok {
			continue
		}
		d := RowDiagnosis{
			QuestionID: row.QuestionID, Trial: row.Trial, Answerable: row.Answerable,
			AnswerPath: q.AnswerPath, ReadPaths: row.ReadPaths,
			GradedCorrect: row.Correct, Answer: row.Answer,
		}
		if len(q.MustContain) > 0 {
			d.Value = q.MustContain[0]
		}
		if row.Excluded {
			d.Class = FailExcluded
			c.Excluded++
			c.Rows = append(c.Rows, d)
			continue
		}
		if !row.Answerable {
			// The not-found side is graded by a different rule and is classified elsewhere;
			// it is carried here so the row counts add up rather than quietly excluding it.
			c.Rows = append(c.Rows, d)
			continue
		}

		c.Answerable++
		d.Delivered = pathRead(row.ReadPaths, q.AnswerPath)
		d.StatesValue = valueStated(row.Answer, d.Value)
		if d.Delivered {
			c.DeliveredAnswerable++
		}
		switch {
		case row.Correct:
			c.AnswerableCorrect++
		case d.StatesValue:
			// The answer says the planted value and the rubric said no. Whatever else is
			// true, the ruler is wrong, and it must be fixed before any mechanism is judged.
			d.Class = FailRubric
			c.Rubric++
		case !d.Delivered:
			d.Class = FailRetrieval
			c.Retrieval++
		default:
			d.Class = FailSynthesis
			c.Synthesis++
		}
		c.Rows = append(c.Rows, d)
	}
	return c
}

// Regrade returns a copy of the report with every row re-graded by the rubric in THIS
// build, leaving the recorded answers untouched. It exists so a condition slice can be read
// under a corrected rubric without re-running: SliceBy reads Correct, and comparing two
// rubrics means comparing them on the SAME answers or comparing nothing.
func (r *GenRunReport) Regrade() *GenRunReport {
	byID := make(map[string]GenQuestion, len(r.Manifest))
	for _, q := range r.Manifest {
		byID[q.ID] = q
	}
	out := *r
	out.Rows = make([]GenRow, len(r.Rows))
	copy(out.Rows, r.Rows)
	for i := range out.Rows {
		row := &out.Rows[i]
		if row.Excluded {
			continue
		}
		q, ok := byID[row.QuestionID]
		if !ok {
			continue
		}
		g := GradeAgainst(q, row.Answer)
		row.Correct, row.Score, row.Details = g.Correct, g.Score, g.Details
	}
	return &out
}

// pathRead reports whether want is among the read paths, comparing on the path as recorded
// and on its basename. A run may read "notes/2026-03-04-x-y.md" or be recorded against a
// path that differs only in a leading directory component, and a comparison that missed
// that would report a delivered document as never retrieved — which would send the work to
// exactly the wrong place.
func pathRead(read []string, want string) bool {
	if want == "" {
		return false
	}
	wantBase := want
	if i := strings.LastIndex(want, "/"); i >= 0 {
		wantBase = want[i+1:]
	}
	for _, p := range read {
		if p == want {
			return true
		}
		base := p
		if i := strings.LastIndex(p, "/"); i >= 0 {
			base = p[i+1:]
		}
		if base == wantBase {
			return true
		}
	}
	return false
}

// valueStated is the LENIENT reading of "does this answer state the planted value", and it
// is deliberately more generous than any rubric should be. Its job is not to grade — it is
// to detect that a rubric REJECTED an answer which a fair reader would accept, so it has to
// forgive everything a fair reader would forgive: case, the markdown a model wraps a token
// in, a typographic hyphen substituted for the ASCII one, and whitespace inserted around
// the hyphen by wrapping.
//
// A value like "siala-8978" is an opaque identifier: it cannot be paraphrased, so stating
// it IS the only way to answer. That is why leniency here is about TRANSCRIPTION and not
// about meaning.
func valueStated(answer, value string) bool {
	if value == "" {
		return false
	}
	return strings.Contains(loosen(answer), loosen(value))
}

// loosen reduces prose to the form a transcription comparison should happen in: lower case,
// ASCII hyphens, and no spaces or markdown at all. Removing every space is what makes
// "siala- 8978" and "siala -8978" compare equal to "siala-8978"; it cannot create a false
// match against a corpus of invented tokens, because the value carries a numeric tail that
// no vocabulary word has.
// Its dash family is isDashFamily's (score.go) as of 2026-08-28, where the list used to be
// inline here. That move changed nothing — the same six runes, the same drop set, the same
// lower case — and it was made so that the rubric normalizers could fold what this folds
// without a second copy of the list for somebody to keep true.
//
// # The quote family, and the one behaviour change (2026-08-28)
//
// It now folds through quoteFold (score.go) as well, and THAT one is a behaviour change:
// until this commit `loosen` dropped the ASCII apostrophe and both curly DOUBLE quotes and
// kept U+2019, so
//
//	loosen("don't")  ->  "dont"
//	loosen("don’t")  ->  "don’t"
//
// and valueStated — strings.Contains(loosen(answer), loosen(value)) — read two spellings of
// one word as different strings. That is the third appearance of the defect whose FIRST fix
// this function is: 5c52393 closed it in lowerNorm and normTemporal, 45921af closed it in
// MissingDocStated and gave the package the quote family, and this was the one place still
// carrying it — in the function whose own comment records the 2026-08-09 measurement that
// started the whole line of work.
//
// # Folded and THEN dropped, not dropped directly
//
// The result is identical either way: ‘ and ’ fold to ASCII ', “ and ” fold to ASCII ",
// and all four of those were already in the drop set. What the ordering buys is that there
// is still exactly ONE declaration of which runes are in the quote family — quoteFold's
// table — as isDashFamily is the one declaration of the dash family. Adding '‘' and '’'
// to the drop list below would have been a second copy of half that table, sitting in a
// different file from the half that says why each rune is in it, and the way these three
// commits found each other is that the copies disagreed.
//
// For the same reason '“' and '”' are GONE from the drop list: they now arrive here as
// ASCII '"', which the list already drops. Leaving them would have been dead cases that
// read like a policy.
//
// U+2018 LEFT SINGLE QUOTATION MARK comes with U+2019 on the pairing argument stated at
// quoteFold, and here that argument is stronger than it is for the rubric normalizers: this
// function ALREADY dropped the ASCII apostrophe, so an opening curly quote left standing
// would have survived a comparison from which its ASCII spelling had been removed —
// loosen("'a'") is "a" and loosen("‘a’") would have been "‘a’".
func loosen(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if f, ok := textfold.QuoteFold(r); ok {
			r = f
		}
		switch {
		case textfold.IsDash(r):
			b.WriteRune('-')
		case r == ' ', r == '\t', r == '\n', r == '\r', r == '*', r == '_', r == '`',
			r == '"', r == '\'':
			// dropped
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// Report renders the classification as sorted lines.
func (c Classification) Report() []string {
	out := []string{
		fmt.Sprintf("answerable      %d rows, %d graded correct", c.Answerable, c.AnswerableCorrect),
		fmt.Sprintf("delivered       %d/%d answerable rows read the answering document (%.1f%%)",
			c.DeliveredAnswerable, c.Answerable, pct(c.DeliveredAnswerable, c.Answerable)),
		fmt.Sprintf("FAIL rubric     %d", c.Rubric),
		fmt.Sprintf("FAIL retrieval  %d", c.Retrieval),
		fmt.Sprintf("FAIL synthesis  %d", c.Synthesis),
		fmt.Sprintf("excluded        %d", c.Excluded),
	}
	return out
}

func pct(a, b int) float64 {
	if b == 0 {
		return 0
	}
	return 100 * float64(a) / float64(b)
}

// Examples returns up to n rows of one class, sorted by question and trial so the same
// recording always yields the same examples.
func (c Classification) Examples(class FailureClass, n int) []RowDiagnosis {
	var out []RowDiagnosis
	for _, d := range c.Rows {
		if d.Class == class {
			out = append(out, d)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].QuestionID != out[j].QuestionID {
			return out[i].QuestionID < out[j].QuestionID
		}
		return out[i].Trial < out[j].Trial
	})
	if len(out) > n {
		out = out[:n]
	}
	return out
}

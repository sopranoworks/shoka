package libbench

// The dataset question set as a bench case (directive 2026-10-17-questions-over-the-datasets, 1).
//
// A [Case] poses ONE question and grades the librarian's answer; this is a different shape - one
// corpus and many questions, each with the documents that answer it, asked of the SEARCH (the
// ranking is the subject) - so it has its own registry, [SetCases], beside [Cases] and
// [NotFoundCases], and joins neither. The registry of Cases is the fixed set a baseline is diffed
// against (genrunner_test.go, TestGenRunner_CasesRegistryUnchanged) and stays so.
//
// WHERE IT SITS, AND WHY THE HERMETIC SCOPE DOES NOT REACH IT
//
//   - The corpus is built from downloaded datasets READ from the cache under os.TempDir()
//     (QuestionSetDocs); a cache that is not there is [ErrNotCached] and never a fetch -
//     cmd/bench-datasets is the setup step. Nothing in this file touches the network.
//   - The questions are saved in testdata/dataset-questions.json, embedded in the package, so the
//     bench reads them again without regenerating. The file records, for every document that
//     answers a question, the SHA-256 of the document as rendered, and Build refuses a corpus that
//     does not hold the same bytes: a question set is a statement about THOSE documents.
//   - The hermetic tests of this package cover only what needs no download: the renderers on
//     fixture rows, the shape of the saved file, and the refusal on a corpus that differs. The
//     diagnostics that BUILD the corpus into a store and ASK it (internal/librariansrc,
//     TestDiagRankersOnDatasetQuestions) begin at a ladder head, so the hermetic scope refuses
//     them (hermeticrefusal_test.go).
//
// The file is written by TestDiagGenerateDatasetQuestions (generated questions) and
// TestDiagAssembleDatasetQuestions (the whole set); nothing in the bench writes it.

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/search"
)

//go:embed testdata/dataset-questions.json
var datasetQuestionsFile []byte

// SetQuestion is one question of a set: what is asked, which dataset it comes from, whether the
// dataset gave it or a model wrote it, and the paths of the documents that answer it.
type SetQuestion struct {
	ID      string   `json:"id"`
	Source  string   `json:"source"` // wikipedia | squad | quality | legalbench
	Origin  string   `json:"origin"` // given | generated
	Query   string   `json:"query"`
	Answers []string `json:"answers"`
}

// QuestionSetFile is testdata/dataset-questions.json.
type QuestionSetFile struct {
	Version int `json:"version"`
	// About says in words what the set is and how it was made; the reports carry the figures.
	About string `json:"about"`
	// AnswerDocsSHA256 is the hash of each answering document as rendered, by path.
	AnswerDocsSHA256 map[string]string `json:"answer_docs_sha256"`
	Questions        []SetQuestion     `json:"questions"`
}

// SetCase is a corpus and the questions asked of it.
type SetCase interface {
	Name() string
	// Build writes the corpus, in path order, after checking it is the one the questions were made for.
	Build(ctx context.Context, w CorpusWriter) error
	// Questions are the saved questions.
	Questions() ([]SetQuestion, error)
}

// SetCases is the registry of set cases, separate from Cases.
func SetCases() map[string]SetCase {
	return map[string]SetCase{
		datasetQuestions{}.Name():             datasetQuestions{},
		whereRetrievalFails{}.Name():          whereRetrievalFails{},
		whereRetrievalFails{six: true}.Name(): whereRetrievalFails{six: true},
	}
}

// SetCaseNames returns the registry keys, sorted.
func SetCaseNames() []string {
	var n []string
	for k := range SetCases() {
		n = append(n, k)
	}
	sort.Strings(n)
	return n
}

type datasetQuestions struct{}

func (datasetQuestions) Name() string { return "dataset-questions" }

// LoadQuestionSet parses and validates the saved file.
func LoadQuestionSet() (QuestionSetFile, error) { return parseQuestionSet(datasetQuestionsFile) }

func parseQuestionSet(b []byte) (QuestionSetFile, error) {
	var f QuestionSetFile
	if err := json.Unmarshal(b, &f); err != nil {
		return f, fmt.Errorf("dataset-questions.json: %w", err)
	}
	return f, ValidateQuestionSet(f)
}

// ValidateQuestionSet checks the shape of a set: unique ids, a query and an answer for every
// question, the origin the source implies, and a recorded hash for every answering document.
func ValidateQuestionSet(f QuestionSetFile) error {
	if f.Version != 1 {
		return fmt.Errorf("question set version %d, want 1", f.Version)
	}
	ids := map[string]bool{}
	for _, q := range f.Questions {
		if q.ID == "" || strings.TrimSpace(q.Query) == "" {
			return fmt.Errorf("question %q: an id and a query are required", q.ID)
		}
		if ids[q.Source+"/"+q.ID] {
			return fmt.Errorf("question %s/%s appears twice", q.Source, q.ID)
		}
		ids[q.Source+"/"+q.ID] = true
		wantOrigin := map[string]string{"squad": "given", "quality": "given", "wikipedia": "generated", "legalbench": "generated"}[q.Source]
		if wantOrigin == "" {
			return fmt.Errorf("question %s: source %q is not a source of questions", q.ID, q.Source)
		}
		if q.Origin != wantOrigin {
			return fmt.Errorf("question %s/%s: origin %q, but %s questions are %s", q.Source, q.ID, q.Origin, q.Source, wantOrigin)
		}
		if len(q.Answers) == 0 {
			return fmt.Errorf("question %s/%s has no answering document", q.Source, q.ID)
		}
		for _, a := range q.Answers {
			if !strings.HasPrefix(a, q.Source+"/") {
				return fmt.Errorf("question %s/%s: answer %q is not a %s document", q.Source, q.ID, a, q.Source)
			}
			if f.AnswerDocsSHA256[a] == "" {
				return fmt.Errorf("question %s/%s: no hash recorded for %s", q.Source, q.ID, a)
			}
		}
	}
	return nil
}

func (datasetQuestions) Questions() ([]SetQuestion, error) {
	f, err := LoadQuestionSet()
	if err != nil {
		return nil, err
	}
	if len(f.Questions) == 0 {
		return nil, fmt.Errorf("dataset-questions.json holds no question: it is written by TestDiagAssembleDatasetQuestions")
	}
	return f.Questions, nil
}

func (datasetQuestions) Build(_ context.Context, w CorpusWriter) error {
	f, err := LoadQuestionSet()
	if err != nil {
		return err
	}
	docs, err := QuestionSetDocs()
	if err != nil {
		return err
	}
	if err := checkAnswerDocs(f, docs); err != nil {
		return err
	}
	for _, d := range docs {
		if err := w.Write(d.Path, d.Content); err != nil {
			return err
		}
	}
	return nil
}

// checkAnswerDocs refuses a corpus whose answering documents are not the ones the questions were
// made for.
func checkAnswerDocs(f QuestionSetFile, docs []PassageDoc) error {
	byPath := make(map[string]PassageDoc, len(docs))
	for _, d := range docs {
		byPath[d.Path] = d
	}
	var wrong []string
	for p, want := range f.AnswerDocsSHA256 {
		d, ok := byPath[p]
		switch {
		case !ok:
			wrong = append(wrong, p+" (absent)")
		case d.SHA256() != want:
			wrong = append(wrong, p+" (different bytes)")
		}
	}
	if len(wrong) > 0 {
		sort.Strings(wrong)
		return fmt.Errorf("the cached datasets do not give the documents the question set was made for: %d of %d differ, first %s",
			len(wrong), len(f.AnswerDocsSHA256), wrong[0])
	}
	return nil
}

// SetAnswer is what one question's search returned.
type SetAnswer struct {
	Paths    []string // the rows returned, in order
	AnswerAt int      // 1-based rank of the best answering document among Paths; 0 = not returned
	Read     []string // the paths the answer says to read
	Degraded bool
	Notice   string
	Err      string
}

// AskSetQuestion asks one question of a store through the path's own door, SearchFilesForAnswer,
// the call Corpus.hybridSearch makes. The store's ranking judge is whatever its owner installed;
// this installs none.
func AskSetQuestion(ctx context.Context, s *storage.FSGitStorage, ns, proj string, q SetQuestion) SetAnswer {
	res, err := s.SearchFilesForAnswer(ctx, ns, proj, q.Query, "content", RankLimit(), "", "", search.Band(""), librarian.AutoReadPlaces(), nil)
	a := SetAnswer{Degraded: res.Degraded, Notice: res.Notice}
	if err != nil {
		a.Err = err.Error()
	}
	isAnswer := map[string]bool{}
	for _, p := range q.Answers {
		isAnswer[p] = true
	}
	for i, m := range res.Matches {
		a.Paths = append(a.Paths, m.Path)
		if isAnswer[m.Path] && a.AnswerAt == 0 {
			a.AnswerAt = i + 1
		}
	}
	for _, i := range res.Reading {
		if i >= 0 && i < len(res.Matches) {
			a.Read = append(a.Read, res.Matches[i].Path)
		}
	}
	return a
}

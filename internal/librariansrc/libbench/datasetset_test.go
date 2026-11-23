package libbench

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// The dataset question set (datasetset.go, passages.go). Nothing here reaches a dataset host or a
// backend, and nothing reads the cached rows on this machine: rows are fixtures, and the loaders
// that fetch are pointed at a local server in a temporary TMPDIR.

func TestWikiPassageDocsKeepTheWindowAndUseOpaquePaths(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWikiPassageDocsKeepTheWindowAndUseOpaquePaths")()
	rows := []wikiRow{
		{ID: "11", Title: "Too short", Text: strings.Repeat("a", wikiMinChars-1)},
		{ID: "12", Title: "Just long enough", Text: strings.Repeat("b", wikiMinChars)},
		{ID: "13", Title: "Longest kept", Text: strings.Repeat("c", wikiMaxChars)},
		{ID: "14", Title: "Too long", Text: strings.Repeat("d", wikiMaxChars+1)},
	}
	docs := wikiPassageDocs(rows)
	require.Len(t, docs, 2)
	require.Equal(t, "wikipedia/w12.md", docs[0].Path)
	require.Equal(t, "wikipedia/w13.md", docs[1].Path)
	for _, d := range docs {
		require.NotContains(t, d.Path, strings.ToLower(d.Title), "a path that carried the title would put the subject in the indexed path")
		require.True(t, strings.HasPrefix(d.Content, "# "+d.Title+"\n\n"), "the document is the title and the article's text")
	}
	require.Equal(t, docs[0].SHA256(), wikiPassageDocs(rows)[0].SHA256(), "the hash is of the bytes written, and stable")
}

func TestSquadPassageDocsAreOneDocumentPerParagraphWithNoQuestion(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSquadPassageDocsAreOneDocumentPerParagraphWithNoQuestion")()
	rows := []squadRow{
		{ID: "a", Title: "T1", Context: "First paragraph.", Question: "Which paragraph is first?"},
		{ID: "b", Title: "T1", Context: "First paragraph.", Question: "Is this the first paragraph again?"},
		{ID: "c", Title: "T1", Context: "Second paragraph.", Question: "Which paragraph is second?"},
	}
	docs, paths := squadPassageDocs(rows)
	require.Len(t, docs, 2, "two distinct paragraphs, three questions")
	require.Equal(t, []string{"squad/s001.md", "squad/s001.md", "squad/s002.md"}, paths)
	for _, d := range docs {
		for _, r := range rows {
			require.NotContains(t, d.Content, r.Question, "a document holds its paragraph and not a question")
		}
		require.NotContains(t, d.Content, "T1", "no title: the paragraph alone")
	}
}

func TestQualityPassageDocsHoldOnlyTheArticleAndOneDocumentPerArticle(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestQualityPassageDocsHoldOnlyTheArticleAndOneDocumentPerArticle")()
	rows := []qualityRow{
		{Article: "Article one text.", Question: "Q-one?", Options: []string{"opt-a", "opt-b", "opt-c", "opt-d"}, Answer: 2},
		{Article: "Article one text.", Question: "Q-two?", Options: []string{"opt-e", "opt-f", "opt-g", "opt-h"}, Answer: 0},
		{Article: "Article two text.", Question: "Q-three?", Options: []string{"opt-i", "opt-j", "opt-k", "opt-l"}, Answer: 1},
	}
	docs, paths := qualityPassageDocs(rows)
	require.Len(t, docs, 2)
	require.Equal(t, []string{"quality/article01.md", "quality/article01.md", "quality/article02.md"}, paths)
	for _, d := range docs {
		for _, banned := range []string{"Q-", "opt-", "Answer", "Comprehension Question"} {
			require.NotContains(t, d.Content, banned, "the document is the article, without the row's question, options or answer")
		}
	}
}

func TestLegalPassageDocsDropTheLabel(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLegalPassageDocsDropTheLabel")()
	docs := legalPassageDocs([]legalRow{{BillTitle: "Bill X", BillSummary: "It does a thing.", CompanyName: "Acme", CompanyDescription: "Makes anvils.", Answer: "Yes"}})
	require.Len(t, docs, 1)
	require.Equal(t, "legalbench/doc001.md", docs[0].Path)
	require.NotContains(t, docs[0].Content, "Lobbying Position")
	require.NotContains(t, docs[0].Content, "Yes")
	require.Contains(t, docs[0].Content, "It does a thing.")
	require.Contains(t, docs[0].Content, "Makes anvils.")
}

func TestPagedRowsRefusesAShortPageAndNamesIt(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestPagedRowsRefusesAShortPageAndNamesIt")()
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		n := 3
		if calls == 2 {
			n = 2 // the second page is short
		}
		_, _ = w.Write([]byte(rowsBody(t, n, wikiRow{ID: "1"})))
	}))
	defer srv.Close()
	_, err := pagedRows[wikiRow](isolate(t, srv), "d/x", "c", "s", 3, 3, 10)
	require.ErrorIs(t, err, ErrShortCorpus)
	require.Contains(t, err.Error(), "offset 10")
	require.Equal(t, 2, calls, "it stops at the short page")
}

func TestTheQuestionSetCaseRefusesWhenTheDatasetsAreNotCached(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheQuestionSetCaseRefusesWhenTheDatasetsAreNotCached")()
	t.Setenv(DatasetRootEnv, t.TempDir())
	_, err := QuestionSetDocs()
	require.ErrorIs(t, err, ErrNotCached)
	require.Contains(t, err.Error(), "tools/bench-datasets")
	_, err = GivenQuestions()
	require.ErrorIs(t, err, ErrNotCached)
}

func TestSetCasesAreTheirOwnRegistry(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSetCasesAreTheirOwnRegistry")()
	require.Equal(t, []string{"dataset-questions", "where-retrieval-fails", "where-retrieval-fails-latest-of-six"}, SetCaseNames())
	for _, n := range SetCaseNames() {
		_, joined := Cases[n]
		require.Falsef(t, joined, "%s is a set case; Cases is the fixed registry a baseline is diffed against", n)
	}
}

func TestValidateQuestionSetRefusesWhatIsNotAQuestionSet(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestValidateQuestionSetRefusesWhatIsNotAQuestionSet")()
	good := QuestionSetFile{
		Version:          1,
		AnswerDocsSHA256: map[string]string{"wikipedia/w1.md": "h1", "squad/s001.md": "h2"},
		Questions: []SetQuestion{
			{ID: "w1", Source: "wikipedia", Origin: "generated", Query: "q?", Answers: []string{"wikipedia/w1.md"}},
			{ID: "x1", Source: "squad", Origin: "given", Query: "q2?", Answers: []string{"squad/s001.md"}},
		},
	}
	require.NoError(t, ValidateQuestionSet(good))
	mut := func(f func(*QuestionSetFile)) QuestionSetFile {
		c := good
		c.Questions = append([]SetQuestion(nil), good.Questions...)
		c.AnswerDocsSHA256 = map[string]string{}
		for k, v := range good.AnswerDocsSHA256 {
			c.AnswerDocsSHA256[k] = v
		}
		f(&c)
		return c
	}
	for name, f := range map[string]QuestionSetFile{
		"version": mut(func(c *QuestionSetFile) { c.Version = 2 }),
		"duplicate id": mut(func(c *QuestionSetFile) {
			c.Questions[1].ID = "w1"
			c.Questions[1].Source = "wikipedia"
			c.Questions[1].Origin = "generated"
			c.Questions[1].Answers = []string{"wikipedia/w1.md"}
		}),
		"empty query":         mut(func(c *QuestionSetFile) { c.Questions[0].Query = "  " }),
		"wrong origin":        mut(func(c *QuestionSetFile) { c.Questions[0].Origin = "given" }),
		"mmlu is no source":   mut(func(c *QuestionSetFile) { c.Questions[0].Source = "mmlu" }),
		"no answer":           mut(func(c *QuestionSetFile) { c.Questions[0].Answers = nil }),
		"answer elsewhere":    mut(func(c *QuestionSetFile) { c.Questions[0].Answers = []string{"squad/s001.md"} }),
		"answer without hash": mut(func(c *QuestionSetFile) { delete(c.AnswerDocsSHA256, "wikipedia/w1.md") }),
	} {
		require.Errorf(t, ValidateQuestionSet(f), "%s must be refused", name)
	}
}

func TestACorpusThatIsNotTheOneTheQuestionsWereMadeForIsRefused(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestACorpusThatIsNotTheOneTheQuestionsWereMadeForIsRefused")()
	doc := PassageDoc{Path: "wikipedia/w1.md", Source: "wikipedia", Content: "# T\n\nbody\n"}
	f := QuestionSetFile{AnswerDocsSHA256: map[string]string{doc.Path: doc.SHA256()}}
	require.NoError(t, checkAnswerDocs(f, []PassageDoc{doc}))

	err := checkAnswerDocs(f, []PassageDoc{{Path: doc.Path, Content: "# T\n\nbody, edited\n"}})
	require.ErrorContains(t, err, "different bytes")
	err = checkAnswerDocs(f, []PassageDoc{{Path: "wikipedia/w2.md", Content: "x"}})
	require.ErrorContains(t, err, "absent")
}

func TestTheSavedQuestionSetIsWellFormed(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheSavedQuestionSetIsWellFormed")()
	f, err := LoadQuestionSet()
	require.NoError(t, err, "testdata/dataset-questions.json must parse and validate")
	bySource := map[string]int{}
	for _, q := range f.Questions {
		bySource[q.Source]++
	}
	t.Log(fmt.Sprintf("the saved set: %d questions %v, %d answering documents hashed", len(f.Questions), bySource, len(f.AnswerDocsSHA256)))
	// Every hash is of a document some question names: a hash for a document nothing asks about is a
	// corpus constraint with no question behind it.
	named := map[string]bool{}
	for _, q := range f.Questions {
		for _, a := range q.Answers {
			named[a] = true
		}
	}
	for p := range f.AnswerDocsSHA256 {
		require.Truef(t, named[p], "%s is hashed and no question names it", p)
	}
}

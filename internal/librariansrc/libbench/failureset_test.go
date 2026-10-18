package libbench

import (
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

func TestTheSavedFailureMaterialIsAWellFormedSet(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheSavedFailureMaterialIsAWellFormedSet")()
	f, err := LoadFailureSet()
	require.NoError(t, err)
	require.NotEmpty(t, f.Questions)
	kinds := map[string]int{}
	for _, q := range f.Questions {
		k := q.Kind
		if q.Variant != "" {
			k += "-" + q.Variant
		}
		kinds[k]++
	}
	for _, k := range []string{"1-text", "1-commit", "2", "3", "4a", "4b", "5"} {
		require.NotZerof(t, kinds[k], "the saved material has no question of kind %s", k)
	}
	qs, err := whereRetrievalFails{}.Questions()
	require.NoError(t, err)
	require.Len(t, qs, len(f.Questions))
}

func TestTheSavedLatestOfSixMaterialIsAWellFormedSet(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheSavedLatestOfSixMaterialIsAWellFormedSet")()
	f, err := LoadLatestOfSixSet()
	require.NoError(t, err)
	require.NotEmpty(t, f.Questions)
	for _, q := range f.Questions {
		require.Equal(t, "1x", q.Kind)
		require.Len(t, q.Group, 6)
	}
	qs, err := whereRetrievalFails{six: true}.Questions()
	require.NoError(t, err)
	require.Len(t, qs, len(f.Questions))
}

func TestValidateFailureSetRefusesWhatIsNotTheMaterial(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestValidateFailureSetRefusesWhatIsNotTheMaterial")()
	note := func(p, date, body string, round int) FailureDoc {
		return FailureDoc{Path: p, Content: "# T\n\nDate: " + date + "\n\n" + body + "\n", Kind: "1-text", Round: round, Date: date}
	}
	good := FailureSetFile{
		Version: 1,
		Docs: []FailureDoc{
			note("latest-text/a/x.md", "2025-01-01", "one", 1),
			note("latest-text/b/x.md", "2025-02-01", "two", 2),
			note("latest-text/c/x.md", "2025-03-01", "three", 3),
		},
		Questions: []FailureQuestion{{ID: "k1", Kind: "1", Variant: "text", Query: "What is the latest fix?",
			Answers: []string{"latest-text/c/x.md"}, Group: []string{"latest-text/a/x.md", "latest-text/b/x.md", "latest-text/c/x.md"}, Latest: "latest-text/c/x.md"}},
	}
	require.NoError(t, ValidateFailureSet(good))

	bad := good
	bad.Questions = []FailureQuestion{good.Questions[0]}
	bad.Questions[0].Latest = "latest-text/a/x.md"
	require.Error(t, ValidateFailureSet(bad), "the latest must be the last of the group")

	bad = good
	bad.Docs = append([]FailureDoc(nil), good.Docs...)
	bad.Docs[2] = note("latest-text/c/x.md", "2024-12-01", "three", 3)
	require.Error(t, ValidateFailureSet(bad), "the dates must increase")

	bad = good
	bad.Docs = append([]FailureDoc(nil), good.Docs...)
	bad.Docs[1] = note("latest-text/a/y.md", "2025-02-01", "two", 2)
	bad.Questions = []FailureQuestion{good.Questions[0]}
	bad.Questions[0].Group = []string{"latest-text/a/x.md", "latest-text/a/y.md", "latest-text/c/x.md"}
	require.Error(t, ValidateFailureSet(bad), "the three notes must be in three directories")

	commit := good
	commit.Docs = []FailureDoc{
		{Path: "latest-commit/a/x.md", Content: "# T\n\none\n", Kind: "1-commit", Round: 2, Date: "2025-01-01"},
		{Path: "latest-commit/b/x.md", Content: "# T\n\ntwo\n", Kind: "1-commit", Round: 1, Date: "2025-02-01"},
		{Path: "latest-commit/c/x.md", Content: "# T\n\nthree\n", Kind: "1-commit", Round: 3, Date: "2025-03-01"},
	}
	commit.Questions = []FailureQuestion{{ID: "k1", Kind: "1", Variant: "commit", Query: "q?", Answers: []string{"latest-commit/c/x.md"},
		Group: []string{"latest-commit/a/x.md", "latest-commit/b/x.md", "latest-commit/c/x.md"}, Latest: "latest-commit/c/x.md"}}
	require.Error(t, ValidateFailureSet(commit), "the rounds must increase with the dates, or the commit instant does not say which is latest")
	commit.Docs[0].Round, commit.Docs[1].Round = 1, 2
	require.NoError(t, ValidateFailureSet(commit))
	commit.Docs[0].Content = "# T\n\nDate: 2025-01-01\n\none\n"
	require.Error(t, ValidateFailureSet(commit), "a commit-variant note must carry no date")

	dup := good
	dup.Questions = append(append([]FailureQuestion(nil), good.Questions...), good.Questions[0])
	require.Error(t, ValidateFailureSet(dup), "a question id appears once")
}

package storage

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/internal/storage/index"
	"github.com/sopranoworks/shoka/pkg/recency"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The term half after the seam landed (2026-09-09): what a question's terms are, which of
// them each consumer reads, and what did NOT change.

// preNGrams is lexicalNGrams exactly as it stood before the seam: the overlapping rune
// bigrams of one run, and the run itself for a run of one. Every assertion that a script
// with no analyser is untouched is made against this rather than against a hand-written
// expectation, so it cannot drift.
func preNGrams(run []rune) []string {
	if len(run) < 2 {
		return []string{string(run)}
	}
	out := make([]string, 0, len(run)-1)
	for i := 0; i+1 < len(run); i++ {
		out = append(out, string(run[i:i+2]))
	}
	return out
}

// TestAScriptNoAnalyserAnswersForIsByteIdentical is the §3 constraint: the bigram rule is
// unchanged and reached by every run no analyser answers for.
//
// WHICH runs those are has moved twice since it was written, and the test means what it
// always meant rather than what its rows happened to be: a run the analysers decline is
// what it was before any analyser existed. It is a narrower set now — the claim test is the
// script property, so a run is declined only when the dictionary itself returns it unknown —
// and the scripts below are the ones where that is still true end to end.
//
// The scripts are pinned through lexicalTokens — the function the index actually calls —
// rather than through the run rule in isolation, because the claim is about what is STORED
// for these corpora and not about an internal helper.
func TestAScriptNoAnalyserAnswersForIsByteIdentical(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAScriptNoAnalyserAnswersForIsByteIdentical")()
	for _, tc := range []struct {
		name string
		// runs is the text, already divided at the separators it contains, so the
		// expectation below is built from the OLD rule alone and does not consult the
		// classification it is checking.
		runs []string
	}{
		{"Thai", []string{"ระบบค้นหาเอกสารของโครงการ"}},
		{"Thai, a phrase with a space", []string{"ระบบ", "ค้นหาเอกสาร"}},
		{"Lao", []string{"ກອງປະຊຸມແລະບົດລາຍງານ"}},
		{"Khmer", []string{"ឯកសារនិងរបាយការណ៍"}},
		{"Myanmar", []string{"စာရွက်စာတမ်းများနှင့်အစီရင်ခံစာ"}},
		// RE-PINNED 2026-09-09 (any non-delimiting character claims the run).
		// {"Han with no kana", []string{"保持期間運用記録"}} was a row here, and
		// it asserted the seven bigrams of that run. Han is no longer a script no
		// analyser answers for: the claim test is the script property rather than
		// kana, so the run reaches IPADIC and comes back as its four compounds.
		// The row is not deleted — it is the wrong table for it now, and what it
		// asserted about Han is pinned as words in
		// internal/lexeme.TestARunWithNoKanaReachesTheAnalyser and as the cost of
		// reading Chinese with a Japanese dictionary in
		// internal/lexeme.TestAHanRunIPADICReadsAsJapaneseIsWordsAndUnigrams.
		{"a single character", []string{"ก"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var want []string
			for _, r := range tc.runs {
				want = append(want, preNGrams([]rune(strings.ToLower(r)))...)
			}
			assert.Equal(t, want, lexicalTokens(strings.Join(tc.runs, " ")),
				"a run no analyser answers for is what it always was, byte for byte")
		})
	}
}

// TestEveryTokenIsStillIndexed is the decision that makes editing the rule free: ordinary
// terms are INDEXED, and the flag is read on the question side only.
//
// If they were not indexed, df("the") would be 0 in every corpus and "the" would be
// indistinguishable from "kubernetes" in a corpus holding neither — a fact about Shoka's
// rule reported as a fact about the operator's corpus. It would also make every edit to the
// surface list invalidate every posting of every project.
func TestEveryTokenIsStillIndexed(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEveryTokenIsStillIndexed")()
	s := idfProject(t, map[string]string{
		"a.md": "# A\n\nThe scheduler retries the failed job.\n",
		"b.md": "# B\n\nThe reranker reads what the index holds.\n",
	})

	terms, err := s.QueryTermStats("ns", "proj", "the reranker")
	require.NoError(t, err)
	byTerm := map[string]TermStat{}
	for _, tm := range terms {
		byTerm[tm.Term] = tm
	}
	require.Contains(t, byTerm, "the")
	assert.Equal(t, 2, byTerm["the"].DF,
		`df("the") is 2 because both documents use it: an ordinary term is written down`)
	assert.Equal(t, 1, byTerm["reranker"].DF)
	assert.Greater(t, byTerm["reranker"].IDF, byTerm["the"].IDF,
		"and idf, not the flag, is what says which of them tells the documents apart")

	// The document side does not consult the flag at all: a Japanese particle is a term
	// with a count, like any other.
	doc := lexicalDoc("j.md", []byte("この文書の保持期間"), recency.Unlanded())
	got := map[string]int{}
	for _, term := range doc.Terms {
		got[term.Term] = term.Count
	}
	assert.Equal(t, 1, got["の"], "the particle is indexed")
	assert.Equal(t, 1, got["文書"])
}

// TestTheFlagDecidesNothingOnTheDocumentSide is the other half of the same decision, stated
// where it would be violated: lexicalDoc's output must not depend on the surface list.
func TestTheFlagDecidesNothingOnTheDocumentSide(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheFlagDecidesNothingOnTheDocumentSide")()
	const body = "The retention policy for the audit trail is annual."
	doc := lexicalDoc("x.md", []byte(body), recency.Unlanded())
	for _, term := range doc.Terms {
		assert.NotEqual(t, 0, term.Count, "%q is stored with a count", term.Term)
	}
	stored := map[string]bool{}
	for _, term := range doc.Terms {
		stored[term.Term] = true
	}
	for _, w := range []string{"the", "for", "is"} {
		assert.Truef(t, stored[w], "%q is ordinary and is still in the record", w)
	}
}

// TestTheQuestionIsDerivedOnceAndEveryConsumerReadsIt is the §1 requirement, in both the
// forms it can be broken.
//
// The behavioural half: the coverage record names exactly the terms the search used, so a
// reader debugging a miss is looking at the question that missed. Before the flag, a corpus
// holding English covered "the", so CoveredFraction acquired a floor equal to the
// question's function-word share and Covered == 0 — "no term of the question is present
// anywhere" — was unreachable for any corpus containing prose.
func TestTheQuestionIsDerivedOnceAndEveryConsumerReadsIt(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheQuestionIsDerivedOnceAndEveryConsumerReadsIt")()
	s := idfProject(t, map[string]string{
		"a.md": "# A\n\nBeekeeping notes; orchard rotation; kiln temperatures.\n",
		"b.md": "# B\n\nWhat is the thing for? It is the one that was here.\n",
	})

	q, corpus := askProject(t, s, "ns", "proj", "what is the rollback procedure for deployment", 0)
	_, cov := corpus.Terms(q)

	named := map[string]bool{}
	for _, term := range append(append([]string{}, cov.Present...), cov.Absent...) {
		named[term] = true
	}
	for _, w := range []string{"rollback", "procedure", "deployment"} {
		assert.Truef(t, named[w], "the coverage names %q, which the search is about", w)
	}
	for _, w := range []string{"what", "is", "the", "for"} {
		assert.Falsef(t, named[w],
			"the coverage must not name %q: the search did not use it, and a record of a "+
				"search that was not run is what this correction removes", w)
	}
	assert.Empty(t, cov.Present,
		"the corpus holds none of the words this question is about, so Covered is 0 — which "+
			"is reachable again")
}

// TestTheQuestionIsSplitExactlyOnce is the structural half of the same requirement. The
// behavioural test above cannot see a second derivation that happens to agree; this can.
func TestTheQuestionIsSplitExactlyOnce(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheQuestionIsSplitExactlyOnce")()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "corpus.go", nil, 0)
	require.NoError(t, err)

	found := false
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "Terms" || fn.Body == nil {
			continue
		}
		found = true
		splits := 0
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if id, ok := call.Fun.(*ast.Ident); ok {
				switch id.Name {
				case "lexicalQuery", "lexicalTokens":
					splits++
				}
			}
			return true
		})
		assert.Equal(t, 1, splits,
			"projectCorpus.Terms splits the question exactly once; every consumer below is "+
				"handed that derivation")
	}
	require.True(t, found, "projectCorpus.Terms is in corpus.go; the walker is broken")
}

// TestK1Is1Point2 pins the constant, because a constant nobody chose is exactly the kind
// that drifts back.
func TestK1Is1Point2(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestK1Is1Point2")()
	assert.Equal(t, 1.2, float64(bm25K1),
		"k1 is the field's default (Lucene, Elasticsearch, Robertson & Zaragoza) and not a "+
			"Python harness's; see lexical.go for why the argument reaches the band and stops")
	assert.Equal(t, 0.75, float64(bm25B), "b is the standard value and is unchanged")
}

// TestTheBigramIndexIsUntouched is the §3 hold. index.Bigrams is exact's contiguity feature
// and has nothing to do with the term half's bigrams: two things called bigrams, two
// different sets, two different jobs.
//
// Asserted against the definition rather than against a stored constant, so it pins the
// SEMANTICS and not one corpus's bytes.
func TestTheBigramIndexIsUntouched(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheBigramIndexIsUntouched")()
	const body = "この文書の保持期間\nThe audit trail.\n"

	want := map[string]bool{}
	runes := []rune(strings.ToLower(body))
	for i := 0; i+1 < len(runes); i++ {
		want[string(runes[i:i+2])] = true
	}
	got := index.Bigrams(body)
	assert.Equal(t, len(want), len(got),
		"every consecutive rune pair of the WHOLE file, deduplicated — separators, "+
			"newlines and script boundaries included")
	for _, b := range got {
		assert.Truef(t, want[b], "%q is a consecutive rune pair of the file", b)
	}
	assert.True(t, sortedStrings(got), "and the set is sorted, which is what the lookup needs")

	// The record the write path stores carries that set, and the term half's change did
	// not reach it.
	rec := index.IndexRecord{Bigrams: got}
	assert.True(t, rec.ContainsAllBigrams(index.Bigrams("保持期間")),
		"a query the file contains is admitted")
	assert.False(t, rec.ContainsAllBigrams(index.Bigrams("保持期限")),
		"and one it does not is narrowed away")
}

func sortedStrings(in []string) bool {
	for i := 1; i < len(in); i++ {
		if in[i-1] > in[i] {
			return false
		}
	}
	return true
}

// TestExactSearchIsByteIdentical is the other half of the §3 hold: mode:"exact" is a
// substring walk over the document's own lines and never consulted the tokenizer.
func TestExactSearchIsByteIdentical(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestExactSearchIsByteIdentical")()
	const body = "# title\n\nfiller line\nこの文書の保持期間は運用の記録に設定されている\nand more filler\n"

	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	nsWrite(t, s, "ns", "proj", "doc.md", body)

	// A query that is a substring of the Japanese sentence but NOT a word of it: the
	// analyser segments 保持 and 期間 apart, and exact does not care.
	res, err := exactSearch(s, "ns", "proj", textQuery(t, "持期間は"), "content")
	require.NoError(t, err)
	require.Len(t, res, 1, "the literal substring is found, whatever the tokenizer thinks")
	assert.Contains(t, res[0].Snippet, "保持期間")
	assert.Equal(t, 3, res[0].Offset, "on the line the walk read it on")

	// And a substring that straddles a word boundary the analyser DID make.
	res, err = exactSearch(s, "ns", "proj", textQuery(t, "文書の保持"), "content")
	require.NoError(t, err)
	require.Len(t, res, 1)
}

package storage

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/recency"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// A document's lexical record must encode the same way every time it is derived (the
// 2026-08-21 "zero or one hundred" directive, § 1).
//
// The term slice is built by ranging over the count map, and the lex_docs value
// serialises that slice in order, so before this was sorted the SAME document produced
// different index bytes on two indexings of the same corpus. No reader depends on the
// order — the record is used as a set — so this pins reproducibility of the index, not
// a ranking. It is here because "nothing reads it in order" is exactly the argument
// that stops being true quietly.
func TestLexicalDocTermsAreSorted(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLexicalDocTermsAreSorted")()
	// Enough distinct terms that Go's map randomisation cannot coincide with sorted
	// order by luck, and deliberately not written in sorted order in the source.
	const body = "zulu yankee xray whiskey victor uniform tango sierra romeo quebec " +
		"papa oscar november mike lima kilo juliet india hotel golf foxtrot echo " +
		"delta charlie bravo alpha"
	var first []string
	for i := 0; i < 8; i++ {
		doc := lexicalDoc("notes/phonetic.md", []byte(body), recency.Unlanded())
		got := make([]string, 0, len(doc.Terms))
		for _, term := range doc.Terms {
			got = append(got, term.Term)
		}
		require.NotEmpty(t, got)
		if i == 0 {
			first = got
			require.IsIncreasing(t, got, "lexicalDoc emitted its terms out of order")
			continue
		}
		require.Equal(t, first, got, "derivation %d ordered the same document's terms differently", i+1)
	}
}

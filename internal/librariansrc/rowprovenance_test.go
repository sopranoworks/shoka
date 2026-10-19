package librariansrc

// The row's provenance crosses the adapter (2026-08-26).
//
// `search.Match.Match` is the field the path's own comments call a row's provenance —
// which retrieval found this document. It was read here to reshape a semantic snippet and
// then dropped, so past this boundary nothing on the librarian side could say by which
// retrieval a document had arrived. `Resembles` is carried across this same seam with the
// stated reason that a fact must not be lost at a boundary; this is the same rule applied
// to the field that names itself.
//
// The conversion still exists, and hitsFromMatches says why: `pkg/` is a separate module
// that does not require the root module, so librarian.Hit cannot be an alias of
// search.Match the way storage.SearchMatch is. That makes this test the thing standing in
// for the compiler — an alias cannot lose a field, and a conversion can.

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/search"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

func TestRowProvenanceCrossesIntoTheHit(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRowProvenanceCrossesIntoTheHit")()
	lex, sim := 3.5, 0.75
	chunk, window := 11, 700
	rows := []storage.SearchMatch{
		{Path: "a.md", Snippet: "the literal", Offset: 4, Match: "exact",
			Lexical: &lex, Similarity: &sim, ChunkOffset: &chunk, WindowOffset: &window},
		{Path: "b.md", Snippet: "term hit", Offset: 0, Match: "lexical", Lexical: &lex},
		{Path: "c.md", Snippet: "both ways", Offset: 9, Match: "both",
			Lexical: &lex, Similarity: &sim},
		{Path: "d.md", Snippet: "a\npassage\nover lines", Offset: 2, Match: "semantic",
			Similarity: &sim},
		// A row the term retrieval measured (Lexical present) that the meaning
		// retrieval also admitted, with no phrase walk (open.md item GP): the
		// term half's own fact must stay visible in Match rather than being
		// silently overwritten by the meaning half's "semantic".
		{Path: "e.md", Snippet: "raw\nchunk\ntext", Offset: 5, Match: "lexical_semantic",
			Lexical: &lex, Similarity: &sim},
	}

	hits := hitsFromMatches(rows)
	require.Len(t, hits, len(rows))

	for i, want := range []string{"exact", "lexical", "both", "semantic", "lexical_semantic"} {
		assert.Equal(t, want, hits[i].Match,
			"row %d: which retrieval found %s must survive the conversion", i, rows[i].Path)
	}

	// The rest of the row, so this is a pin on the conversion and not only on one field.
	assert.Equal(t, "a.md", hits[0].Path)
	assert.Equal(t, 4, hits[0].Offset)
	assert.Equal(t, &lex, hits[0].Lexical)
	assert.Equal(t, &sim, hits[0].Similarity)
	assert.Equal(t, &chunk, hits[0].ChunkOffset)
	// And where within that chunk the passage that scored it begins (2026-09-02, one
	// chunk, several vectors): carried on the same terms as ChunkOffset, and nil where
	// the row carries nil.
	assert.Equal(t, &window, hits[0].WindowOffset)
	assert.Nil(t, hits[1].WindowOffset, "a row nothing measured crosses as absence")

	// And the one transformation this function is allowed to make is unchanged: a
	// semantic snippet is collapsed to one line, because "Other results" renders one hit
	// per line and an embedded newline would read as two.
	assert.Equal(t, "a passage over lines", hits[3].Snippet)
	assert.Equal(t, "semantic", hits[3].Match, "collapsing the snippet must not consume the provenance")

	// A lexical_semantic row's snippet comes from the same raw-chunk source as a
	// semantic-only row's (no phrase walk touched it), so it collapses the same way
	// — and the term half's fact (Lexical) and the distinguishing label both survive.
	assert.Equal(t, "raw chunk text", hits[4].Snippet)
	assert.Equal(t, "lexical_semantic", hits[4].Match,
		"collapsing the snippet must not consume the term retrieval's own fact")
	assert.Equal(t, &lex, hits[4].Lexical, "the term half's measured score stays visible")
}

// TestRowProvenanceIsAbsentWhenTheCorpusHasNone: an empty Match is a corpus with no such
// notion, and it is not a retrieval named "".
func TestRowProvenanceIsAbsentWhenTheCorpusHasNone(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRowProvenanceIsAbsentWhenTheCorpusHasNone")()
	hits := hitsFromMatches([]storage.SearchMatch{{Path: "a.md", Snippet: "x"}})
	require.Len(t, hits, 1)
	assert.Empty(t, hits[0].Match)

	// The row type this converts from is the one the path makes and the one both the MCP
	// payload and the WebSocket frame carry — an alias, not a copy. Stated here so a
	// change that introduces a second row type has to change this line.
	var _ search.Match = storage.SearchMatch{}
}

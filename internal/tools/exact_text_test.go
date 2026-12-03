package tools

import (
	"context"
	"testing"

	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// TestExactModeTextIsUnchanged compares the TEXT of a mode:"exact" answer.
//
// docs/contracts/mcp-v1.md#clause-search-exact-output documents that this answer omits the
// match kind (an exact row prints `path[:line]` and nothing after it) and no scores. The golden
// below is a CHANGE DETECTOR: the derivation moved - exact mode is the path's own
// ToCexact().MakeResult(), so its rows carry the provenance the substring walk gave them - and
// where that provenance is dropped is here, at the boundary (storage.ExactRows), before the
// text is made. It was a byte comparison of the JSON rows before the results became text; the
// promise it keeps is the same: which fields a row has and which it has not.
//
// The fixture is deliberately a corpus and not one file: a content match with a non-zero
// offset, a match on the FILENAME only (no words in the text, so no snippet and no
// position - docs/contracts/mcp-v1.md#clause-search-exact-output), and a file that matches neither.
func TestExactModeTextIsUnchanged(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestExactModeTextIsUnchanged")()
	s, emb := newSearchStorage(t)
	ctx := context.Background()
	// A content match whose words are not on the first line.
	_, err := s.Write(ctx, "sess", "ns", "proj", "notes.md",
		"nothing on this line\nnor on this one\nthe beacon burns here\ntrailing", nil)
	require.NoError(t, err)
	// A filename match with no occurrence in the text at all.
	_, err = s.Write(ctx, "sess", "ns", "proj", "beacon-log.md", "unrelated prose entirely", nil)
	require.NoError(t, err)
	// And a document that matches neither side.
	_, err = s.Write(ctx, "sess", "ns", "proj", "other.md", "unrelated prose entirely", nil)
	require.NoError(t, err)

	in := SearchFilesInput{Namespace: "ns", ProjectName: "proj", Query: "beacon"}
	_, out, err := SearchFilesHandler(s)(ctx, nil, in)
	require.NoError(t, err)

	const want = "beacon-log.md\nnotes.md:2\n  nothing on this line\n  nor on this one\n  the beacon burns here\n  trailing"
	require.Equal(t, want, RenderSearchFiles(in, out),
		"mode:\"exact\" must print its rows as it did before the derivation moved")
	require.Equal(t, 0, emb.callCount(), "and it must still make no embedding call")

	// An empty answer says so, and carries the hint to retry in hybrid mode.
	in.Query = "zzz-no-such-thing"
	_, empty, err := SearchFilesHandler(s)(ctx, nil, in)
	require.NoError(t, err)
	require.Equal(t,
		"no matches\nnotice No exact matches. Retry with mode:\"hybrid\" to include semantically related (non-substring) files.",
		RenderSearchFiles(in, empty))
}

// TestExactModeRowsCarryTheirProvenance is the other side of the division above: the
// ANSWER says which derivation found a document, because that is a fact about the
// answer's content, and only the response omits it.
//
// If this ever fails while TestExactModeTextIsUnchanged still passes, the omission has
// moved into the path — which would make R's content depend on the door's mode, and that
// is the thing HybridSearchResult's split exists to prevent.
func TestExactModeRowsCarryTheirProvenance(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestExactModeRowsCarryTheirProvenance")()
	s, _ := newSearchStorage(t)
	ctx := context.Background()
	_, err := s.Write(ctx, "sess", "ns", "proj", "notes.md", "the beacon burns here", nil)
	require.NoError(t, err)

	answer, err := s.SearchFiles("ns", "proj", "beacon", "both", "", "")
	require.NoError(t, err)
	require.Len(t, answer.Matches, 1)
	require.Equal(t, "exact", answer.Matches[0].Match,
		"the substring walk found it and the row says so")
	require.False(t, answer.Terms.Known,
		"no term retrieval ran on this route, so no coverage is claimed")

	require.Empty(t, storage.ExactRows(answer.Matches)[0].Match,
		"and the boundary is what drops it")
}

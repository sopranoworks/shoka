package tools

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// TestExactModeJSONIsUnchanged compares the BYTES of a mode:"exact" response.
//
// docs/contracts/mcp-v1.md#clause-search-exact-output documents that this response
// omits `match`. The golden below is a CHANGE DETECTOR authored 2026-08-19, not a
// record of the v1 bytes — the clause was corrected on 2026-08-20 to say so. The
// derivation moved — exact mode is now the path's own
// ToCexact().MakeResult(), so its rows carry the provenance the substring walk gave them
// — and where that provenance is dropped is here, at the boundary (storage.ExactRows).
//
// A byte comparison rather than JSONEq, because the promise is about bytes: field order,
// which keys are absent, and the empty-list shape are all part of what a client parsed
// before this change. json.Marshal emits struct fields in declaration order, so a field
// gaining a value shows up here as a diff rather than as an equal JSON document.
//
// The fixture is deliberately a corpus and not one file: a content match with a non-zero
// offset, a match on the FILENAME only (no words in the text, so no snippet and no
// position — docs/contracts/mcp-v1.md#clause-search-exact-output), and a file that matches neither.
func TestExactModeJSONIsUnchanged(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestExactModeJSONIsUnchanged")()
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

	_, out, err := SearchFilesHandler(s)(ctx, nil,
		SearchFilesInput{Namespace: "ns", ProjectName: "proj", Query: "beacon"})
	require.NoError(t, err)

	got, err := json.Marshal(out)
	require.NoError(t, err)

	const want = `{"matches":[{"path":"beacon-log.md"},{"path":"notes.md","snippet":"nothing on this line\nnor on this one\nthe beacon burns here\ntrailing","offset":2}]}`
	require.Equal(t, want, string(got),
		"mode:\"exact\" must serialize byte for byte as it did before the derivation moved")
	require.Equal(t, 0, emb.callCount(), "and it must still make no embedding call")

	// An empty answer is an empty LIST and not a null, which is the other half of the
	// shape a v1 client parsed.
	_, empty, err := SearchFilesHandler(s)(ctx, nil,
		SearchFilesInput{Namespace: "ns", ProjectName: "proj", Query: "zzz-no-such-thing"})
	require.NoError(t, err)
	emptyJSON, err := json.Marshal(empty)
	require.NoError(t, err)
	require.Equal(t,
		`{"matches":[],"notice":"No exact matches. Retry with mode:\"hybrid\" to include semantically related (non-substring) files."}`,
		string(emptyJSON))
}

// TestExactModeRowsCarryTheirProvenance is the other side of the division above: the
// ANSWER says which derivation found a document, because that is a fact about the
// answer's content, and only the response omits it.
//
// If this ever fails while TestExactModeJSONIsUnchanged still passes, the omission has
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

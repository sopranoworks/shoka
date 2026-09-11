package librariansrc_test

// The citation check through the PRODUCT path (2026-08-07).
//
// pkg/librarian's own tests cover the rule against a filesystem corpus. This covers the
// corpus a Shoka server actually uses — storage-backed, git-backed, index-backed — because
// the check's one external dependency is "ask the corpus whether this path resolves", and
// that answer comes from a different implementation here. A store that returned empty
// content instead of an error for a missing file would classify every fabrication as real,
// and nothing in the pkg tests would notice.
//
// Hermetic: a stub LLM, no network, no model, no environment.

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/librariansrc"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// citingClient searches once (so the loop admits a document and the corpus teaches its
// extension), then answers with the text it was given.
type citingClient struct {
	answer string
	calls  int
}

func (c *citingClient) CreateMessage(_ context.Context, _ llm.CreateMessageParams) (llm.Message, error) {
	c.calls++
	if c.calls == 1 {
		return llm.Message{Role: llm.RoleAssistant, Content: []llm.Block{{
			Type: llm.BlockToolUse, ID: "t1", Name: "search",
			Input: json.RawMessage(`{"query":"redaction dump","limit":10}`),
		}}}, nil
	}
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.Block{
		{Type: llm.BlockText, Text: c.answer},
	}}, nil
}

func citationProductCorpus(t *testing.T) (*storage.FSGitStorage, string, string) {
	t.Helper()
	const ns, proj = "cite", "corpus"
	s, err := storage.NewFSGitStorage(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, s.CreateProject(ns, proj))
	for _, p := range []string{
		"reports/2026-06-12-shoka-b59-dump-everything-no-redaction-complete.md",
		"reports/progress/2026-06-12-b60-sse-inventory-and-premise-mismatch.md",
	} {
		_, werr := s.WriteFileVersioned(ns, proj, p,
			"# doc\n\nredaction dump body of "+p+"\n", "")
		require.NoError(t, werr)
	}
	require.True(t, s.WaitForWAL(storage.WALDrainCeiling))
	return s, ns, proj
}

func askCiting(t *testing.T, answer string) librarian.Result {
	t.Helper()
	s, ns, proj := citationProductCorpus(t)
	defer s.Close()
	c := librariansrc.NewCorpus(s, ns, proj)
	l := librarian.New(&citingClient{answer: answer}, 4).
		WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))
	res, err := l.Ask(context.Background(), librarian.Request{
		Question: "is redaction applied?", Root: ".", Corpus: c})
	require.NoError(t, err)
	return res
}

// TestProductCitations_AbsentPathIsCaughtAndMarked is the recorded fabrication, run
// through the storage-backed corpus a server uses.
func TestProductCitations_AbsentPathIsCaughtAndMarked(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestProductCitations_AbsentPathIsCaughtAndMarked")()
	res := askCiting(t, "Redaction was removed; see docs/OPERATIONS.md for the switch.")

	var found bool
	for _, c := range res.Citations {
		if c.Path == "docs/OPERATIONS.md" {
			found = true
			assert.Equal(t, librarian.CitationAbsent, c.Status)
			// And FABRICATED, which is the verdict the gates and the rubric read
			// (2026-08-26). The answer offers the path as where to look, in its own
			// sentence, and nothing this run admitted contains those words — so the
			// 2026-08-05 shape is caught by the narrower question too, on the
			// storage-backed corpus a server actually uses.
			assert.True(t, c.Fabricated,
				"a source claimed in the answer's own voice that the project does not hold")
		}
	}
	assert.True(t, found, "the cited path must appear in the verdicts: %s",
		librarian.CitationSummary(res.Citations))
	assert.Contains(t, res.Answer, "docs/OPERATIONS.md [unverified",
		"the caller must not receive it as a citation")
}

// TestProductCitations_RealPathSurvives: a document that IS in the project is untouched,
// through the same path. Without this, "catches fabrications" could be satisfied by a
// corpus that reports everything missing.
func TestProductCitations_RealPathSurvives(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestProductCitations_RealPathSurvives")()
	answer := "See reports/2026-06-12-shoka-b59-dump-everything-no-redaction-complete.md."
	res := askCiting(t, answer)

	assert.Equal(t, answer, res.Answer, "a real citation is returned unchanged")
	require.Len(t, res.Citations, 1)
	assert.NotEqual(t, librarian.CitationAbsent, res.Citations[0].Status)
}

// TestProductCitations_TheDirectoryNearMiss is the second recorded fabrication and the
// harder one: `reports/progress/` is a REAL directory in this project and holds a real
// document, so the invented sibling differs from a genuine citation only in the filename.
// Nothing short of asking the corpus separates them.
func TestProductCitations_TheDirectoryNearMiss(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestProductCitations_TheDirectoryNearMiss")()
	res := askCiting(t,
		"Confirmed in reports/progress/2026-06-12-b60-remove-dead-sse-leftovers-complete.md, "+
			"alongside reports/progress/2026-06-12-b60-sse-inventory-and-premise-mismatch.md.")

	got := map[string]librarian.CitationStatus{}
	for _, c := range res.Citations {
		got[c.Path] = c.Status
	}
	assert.Equal(t, librarian.CitationAbsent,
		got["reports/progress/2026-06-12-b60-remove-dead-sse-leftovers-complete.md"])
	assert.NotEqual(t, librarian.CitationAbsent,
		got["reports/progress/2026-06-12-b60-sse-inventory-and-premise-mismatch.md"],
		"the real document in the SAME directory must not be tarred with it")
	assert.Contains(t, res.Answer, "remove-dead-sse-leftovers-complete.md [unverified")
	assert.NotContains(t, res.Answer, "premise-mismatch.md [unverified")
}

// TestProductCitations_ALeadingSeparatorIsStillTheSameDocument runs both halves of the
// 2026-08-26 fault through the storage-backed corpus, because both halves turn on how a
// PATH is resolved and the store resolves it differently from a filesystem walk.
//
// A model writes a project file as `/x.md` as readily as `x.md`, and the extraction used to
// refuse the token outright: the recorded fabrication went out with no citation, no marker
// and nothing for a caller branching on `fabricated` to read. One separator and the check
// did not run. The other half is the same fault inverted — a real document, read by this
// run, reported `absent` or unread because the spelling missed an exact map key while the
// store's own relWithin cleaned it and found the file.
func TestProductCitations_ALeadingSeparatorIsStillTheSameDocument(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestProductCitations_ALeadingSeparatorIsStillTheSameDocument")()
	// The fabrication, spelled with a leading separator: caught, and marked where the
	// reader sees it, with the separator the answer wrote.
	res := askCiting(t, "Redaction was removed; see /docs/OPERATIONS.md for the switch.")
	var found bool
	for _, c := range res.Citations {
		if c.Path == "docs/OPERATIONS.md" {
			found = true
			assert.Equal(t, librarian.CitationAbsent, c.Status)
			assert.True(t, c.Fabricated, "one separator must not hide a claimed source")
		}
	}
	assert.True(t, found, "the verdict names the document, not the spelling: %s",
		librarian.CitationSummary(res.Citations))
	assert.Contains(t, res.Answer, "/docs/OPERATIONS.md [unverified")

	// And a real document this run read, written the same way: not an invention, and not
	// a document the loop never opened either.
	const real = "reports/2026-06-12-shoka-b59-dump-everything-no-redaction-complete.md"
	for _, wrote := range []string{"/" + real, "./" + real} {
		got := askCiting(t, "See "+wrote+" for the detail.")
		require.Len(t, got.Citations, 1, "%s: %s", wrote, librarian.CitationSummary(got.Citations))
		assert.Equal(t, real, got.Citations[0].Path, "%s", wrote)
		assert.NotEqual(t, librarian.CitationAbsent, got.Citations[0].Status, "%s", wrote)
		assert.False(t, got.Citations[0].Fabricated, "%s", wrote)
		assert.NotContains(t, got.Answer, "[unverified", "%s: a real citation is returned unchanged", wrote)
	}
}

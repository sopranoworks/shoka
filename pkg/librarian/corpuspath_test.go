package librarian

// What a written path names (2026-08-26).
//
// corpusPath is the one definition of which document a written path names. The marker table
// keys by it, so `./README.md` and `README.md` are one document with one marker.
// These pin the rule and every case around it, hermetically: no model, no network.
//
// The tests that put a written name through the citation check - the match being exact and
// not by basename, a leading separator, the ambiguity of a shared name - went with the check
// on 2026-10-21 (references.go): no name is cut out of an answer, matched or resolved.

import (
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
)

// TestCorpusPath_TheRule states what corpusPath folds and what it refuses to.
//
// Each "not folded" row is there for one reason: folding it would name a DIFFERENT
// document, which is the one thing this must never do.
func TestCorpusPath_TheRule(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCorpusPath_TheRule")()
	for _, c := range []struct{ wrote, names, why string }{
		{"README.md", "README.md", "the ordinary spelling is untouched"},
		{"/README.md", "README.md", "a project path carries no leading separator"},
		{"./README.md", "README.md", "a relative marker names the same document"},
		{"docs/./README.md", "docs/README.md", "and so does an interior one"},
		{"docs/../README.md", "README.md", "which is what relWithin resolves it to on the corpus side"},
		{"//README.md", "README.md", "total, though the extraction refuses this token before it arrives"},
	} {
		assert.Equal(t, c.names, corpusPath(c.wrote), "%s: %s", c.wrote, c.why)
	}

	// NOT folded. Each would name another document.
	assert.NotEqual(t, "README.md", corpusPath("readme.md"),
		"case is a document's identity: a store may hold both")
	assert.NotEqual(t, "docs/README.md", corpusPath(`docs\README.md`),
		`a backslash is not a separator here; making it one would make "and\or" path-shaped`)
	assert.Equal(t, "../other/x.md", corpusPath("../other/x.md"),
		"a traversal is left as written; the extraction refuses it and the guard refuses it")
	assert.Equal(t, "", corpusPath(""), "and nothing names nothing")
}

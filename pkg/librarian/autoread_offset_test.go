package librarian

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// offsetCorpus serves one document and records the reads it was asked for.
type offsetCorpus struct {
	inner Corpus
	hits  []Hit
	reads []readArgs
}

func (c *offsetCorpus) List(ctx context.Context, dir string) ([]Entry, error) {
	return c.inner.List(ctx, dir)
}

func (c *offsetCorpus) Search(context.Context, string, int) ([]Hit, error) { return c.hits, nil }

func (c *offsetCorpus) Read(ctx context.Context, path string, offset, limit int) ([]byte, error) {
	c.reads = append(c.reads, readArgs{Path: path, Offset: offset, Limit: limit})
	return c.inner.Read(ctx, path, offset, limit)
}

// TestAutoRead_ReadsAtTheMatchNotFromTheTop is the defect the 2026-08-04
// determinism capture caught, in miniature.
//
// Search ranked the right document, gave it the right offset, and quoted the right
// section beside it — and then the auto-read read the file from character zero and
// cut at autoReadMaxChars, so what reached the model was the title page. On the
// measured corpus the answering sentence sat ~5,500 characters in and was never in
// the synthesis context at all, across every run of a week of investigation.
func TestAutoRead_ReadsAtTheMatchNotFromTheTop(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAutoRead_ReadsAtTheMatchNotFromTheTop")()
	root := t.TempDir()
	const needle = "the launch command pins --model haiku"
	var b strings.Builder
	b.WriteString("---\ntitle: a long report\nstatus: superseded\n---\n\n")
	for i := 0; i < 400; i++ {
		b.WriteString(fmt.Sprintf("filler line %d that says nothing about the question at all\n", i))
	}
	needleLine := 405 // 5 frontmatter/blank lines + 400 filler
	b.WriteString(needle + "\n")
	require.NoError(t, os.WriteFile(filepath.Join(root, "big.md"), []byte(b.String()), 0o644))
	require.Greater(t, strings.Index(b.String(), needle), autoReadMaxChars,
		"the needle must be beyond the truncation point, or this proves nothing")

	c := &offsetCorpus{inner: NewFSCorpus(root), hits: []Hit{{Path: "big.md", Offset: needleLine, Snippet: needle}}}
	search := searchDispatch(NewGuard(root, nil), c, nil)
	res := search(context.Background(), json.RawMessage(`{"query":"haiku"}`))

	assert.False(t, res.isError)
	assert.Contains(t, res.content, needle,
		"the auto-read must deliver the passage the hit points at")
	require.NotEmpty(t, c.reads)
	require.Len(t, c.reads, 3, "whole-document read, then the seek, then the head for the status")
	assert.Equal(t, 0, c.reads[0].Offset, "the whole document is tried first")
	assert.Equal(t, needleLine, c.reads[1].Offset, "it did not fit, so seek to the match")

	// The annotation still carries the frontmatter status, which a ranged read
	// starts past — a superseded document must still say so.
	assert.Contains(t, res.content, "status: superseded")
}

// A hit with no determined position keeps the whole-document read: offset 0 means
// "nothing is known about where", and that is also the shape that lets a corpus
// apply relevance filtering.
func TestAutoRead_ZeroOffsetStillReadsTheWholeDocument(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAutoRead_ZeroOffsetStillReadsTheWholeDocument")()
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "a.md"), []byte("---\nstatus: active\n---\nbody text here\n"), 0o644))

	c := &offsetCorpus{inner: NewFSCorpus(root), hits: []Hit{{Path: "a.md", Offset: 0, Snippet: "body"}}}
	search := searchDispatch(NewGuard(root, nil), c, nil)
	res := search(context.Background(), json.RawMessage(`{"query":"body"}`))

	require.NotEmpty(t, c.reads)
	assert.Equal(t, 0, c.reads[0].Offset)
	assert.Equal(t, 0, c.reads[0].Limit, "whole document, so a corpus can filter it")
	assert.Contains(t, res.content, "body text here")
	assert.Contains(t, res.content, "status: active")
	assert.Len(t, c.reads, 1, "a document that fits is read once, whole")
}

// A document that FITS is never seeked into, even when the hit has an offset:
// seeking would discard its opening for no gain, and for a short corrective note
// the opening is often the statement that matters.
func TestAutoRead_DocumentThatFitsIsKeptWholeEvenWithAnOffset(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAutoRead_DocumentThatFitsIsKeptWholeEvenWithAnOffset")()
	root := t.TempDir()
	body := "---\nstatus: active\n---\n# Correction\n\nThe current layout is bare.\n\nmore lines here\nand here\n"
	require.NoError(t, os.WriteFile(filepath.Join(root, "small.md"), []byte(body), 0o644))
	require.Less(t, len(body), autoReadMaxChars)

	c := &offsetCorpus{inner: NewFSCorpus(root), hits: []Hit{{Path: "small.md", Offset: 5, Snippet: "more lines"}}}
	search := searchDispatch(NewGuard(root, nil), c, nil)
	res := search(context.Background(), json.RawMessage(`{"query":"layout"}`))

	assert.Contains(t, res.content, "The current layout is bare.", "the opening survives")
	assert.Contains(t, res.content, "status: active")
	require.Len(t, c.reads, 1, "one whole read; no seek, no head re-read")
	assert.Equal(t, 0, c.reads[0].Offset)
}

// ProjectDocuments: this stand-in's project holds no documents.
func (c *offsetCorpus) ProjectDocuments(context.Context) ([]string, error) { return nil, nil }

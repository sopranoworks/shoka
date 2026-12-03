package tools

import (
	"context"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// read_file and read_summary refuse a path that cannot be a file in the words the other tools use.
func TestRead_APathThatCannotBeAFile(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRead_APathThatCannotBeAFile")()
	s := newWriteStorage(t)
	require.NoError(t, s.CreateProject("ns", "p"))
	_, err := s.Write(context.Background(), "", "ns", "p", "dir/a.md", "x\n", nil)
	require.NoError(t, err)

	read := func(path string) string {
		in := ReadFileInput{Namespace: "ns", ProjectName: "p", Path: path}
		res, out, _ := ReadFileHandler(s)(superUser, nil, in)
		return said(res, out.Content)
	}
	summary := func(path string) string {
		res, out, _ := ReadSummaryHandler(s)(superUser, nil, ReadSummaryInput{Namespace: "ns", ProjectName: "p", Path: path})
		return said(res, out.Excerpt)
	}
	for _, c := range []struct {
		tool string
		call func(string) string
	}{{"read_file", read}, {"read_summary", summary}} {
		assert.Equal(t, "refused: failed to read file: ns/p/dir is a directory ("+c.tool+" takes a file)", c.call("dir"))
		assert.Equal(t, "refused: failed to read file: file not found: ns/p/dir/a.md/b.md (the path runs through a file)", c.call("dir/a.md/b.md"))
	}
}

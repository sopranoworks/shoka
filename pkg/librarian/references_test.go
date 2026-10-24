package librarian

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Markers (references.go). Nothing here consults a model: a marker is a number, a row is its
// reference, and the table is the search's own.

var markerForm = regexp.MustCompile(`^\[\[ref:[1-9][0-9]*\]\]$`)

// TestMarkers_TheFormIsExact: `[[ref:` then the digits with no leading zero, then `]]`.
func TestMarkers_TheFormIsExact(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMarkers_TheFormIsExact")()
	for n := 1; n <= 120; n += 7 {
		assert.Regexp(t, markerForm, MarkerOf(n))
	}
	assert.Equal(t, "[[ref:1]]", MarkerOf(1))
	assert.Equal(t, "[[ref:12]]", MarkerOf(12))
}

// TestMarkers_ADocumentKeepsItsMarkerWhicheverWayItIsSpelled: the table is keyed by which
// document the path names, so `./x.md` and `x.md` are one document with one marker, assigned
// the first time and the same afterwards.
func TestMarkers_ADocumentKeepsItsMarkerWhicheverWayItIsSpelled(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMarkers_ADocumentKeepsItsMarkerWhicheverWayItIsSpelled")()
	var m markers
	a := m.mark("docs/x.md")
	b := m.mark("./docs/y.md")
	assert.Equal(t, "[[ref:1]]", a)
	assert.Equal(t, "[[ref:2]]", b)
	assert.Equal(t, a, m.mark("./docs/x.md"))
	assert.Equal(t, a, m.mark("/docs/x.md"))
	assert.Equal(t, b, m.mark("docs/y.md"))
	assert.Empty(t, m.mark(""), "nothing is named by an empty path")

	var none *markers
	assert.Empty(t, none.mark("x.md"), "a nil table hands out no marker")
}

// TestMarkers_ADocumentsOwnTextThatHasTheFormIsNotMistakenForAMarker: a document that holds the
// form is rewritten on its way out (`[[ref:` becomes `[[ ref:`), so nothing in a row's text can
// be mistaken for a marker Shoka attached.
func TestMarkers_ADocumentsOwnTextThatHasTheFormIsNotMistakenForAMarker(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMarkers_ADocumentsOwnTextThatHasTheFormIsNotMistakenForAMarker")()
	assert.Equal(t, "see [[ ref:9]] there", EscapeMarkers("see [[ref:9]] there"))
	assert.Equal(t, "no marker here", EscapeMarkers("no marker here"))

	root := t.TempDir()
	writeFile(t, filepath.Join(root, "tricky.md"), "# Tricky\nthe orchid cites [[ref:7]] in its own text\n")
	found, err := Search(context.Background(), Request{Question: "orchid", Root: root})
	require.NoError(t, err)
	require.Len(t, found.Passages, 1)
	p := found.Passages[0]
	assert.Contains(t, p.Text, "[[ ref:7]]", "the document's own form was rewritten")
	assert.NotContains(t, p.Text, "[[ref:7]]", "and no longer has the form")
	assert.Equal(t, "[[ref:1]]", p.Marker, "while the marker the search attached is intact")
}

// TestMarkers_TheNumberingFollowsTheOrderDocumentsAreFirstNamed: the read places are named
// first, in the order they are read, then the listed rows in rank order, and every row has a
// marker no other row has.
func TestMarkers_TheNumberingFollowsTheOrderDocumentsAreFirstNamed(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMarkers_TheNumberingFollowsTheOrderDocumentsAreFirstNamed")()
	root := t.TempDir()
	for i := 0; i < 6; i++ {
		writeFile(t, filepath.Join(root, fmt.Sprintf("d%d.md", i)),
			fmt.Sprintf("# D%d\nthe orchid is documented here, part %d.\n", i, i))
	}
	found, err := Search(context.Background(), Request{Question: "orchid", Root: root})
	require.NoError(t, err)
	require.Len(t, found.Passages, 6)
	seen := map[string]bool{}
	for _, p := range found.Passages {
		assert.Regexp(t, markerForm, p.Marker)
		assert.False(t, seen[p.Marker], "marker %s is on two rows", p.Marker)
		seen[p.Marker] = true
		assert.False(t, strings.Contains(p.Marker, " "), p.Marker)
	}
	// With the corpus's top places read in order, the markers run in rank order.
	for i, p := range found.Passages {
		assert.Equal(t, MarkerOf(i+1), p.Marker, "row %d", i+1)
	}
}

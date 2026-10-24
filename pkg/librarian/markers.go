package librarian

import (
	"path"
	"strings"
)

// markers is the table of markers a search hands out: every document a result names carries a
// marker `[[ref:N]]` (references.go), N counting the documents in the order each was first
// named, and the same for the rest of the result however the path is spelled.
//
// It is keyed by which document the path names (corpusPath), so `./x.md` and `x.md` are one
// document with one marker. The zero value is ready to use; a nil table hands out none.
type markers struct {
	handed []string
	marked map[string]int
}

// mark is the marker of a document the result is naming, assigned the first time and the same
// afterwards. A nil table, or an empty path, hands out no marker and returns "".
func (m *markers) mark(docPath string) string {
	if m == nil || docPath == "" {
		return ""
	}
	k := corpusPath(docPath)
	if m.marked == nil {
		m.marked = map[string]int{}
	}
	n, ok := m.marked[k]
	if !ok {
		m.handed = append(m.handed, k)
		n = len(m.handed)
		m.marked[k] = n
	}
	return MarkerOf(n)
}

// corpusPath is which document a path names: the path cleaned and made relative to the corpus
// root. Two spellings of one document (`./x.md`, `/x.md`, `x.md`) are one document.
func corpusPath(s string) string {
	if s == "" {
		return ""
	}
	return path.Clean(strings.TrimLeft(s, "/"))
}

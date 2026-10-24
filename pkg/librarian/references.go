package librarian

import (
	"strconv"
	"strings"
)

// Markers (2026-10-21).
//
// Every document the search names in a result carries a marker `[[ref:N]]`, N the digits of the
// number with no leading zero, assigned the first time the document is named and the same for the
// rest of the result. A row of the result is its reference: the marker, the path, and whether the
// text beside it is a read of the document or only the snippet the row was listed with.
//
// # The form, and why
//
// A plain `[3]` is what markdown footnotes, array indexes and copied passages are made of, so a
// reader of the result and a parser would disagree about what it is. This form is ASCII, which is
// copied faithfully, and it opens with `[[ref:`, which neither markdown nor wiki links write
// (`[[Page]]` has no `ref:`). It is not impossible for a document to contain it, and what happens
// then is the next section.
//
// # A document's own text that has the form
//
// It is rewritten on its way out: the opening `[[ref:` becomes `[[ ref:` (one space inserted) in
// every piece of document-derived text a result carries - a body, a snippet, a path. A rewritten
// piece no longer has the form, so nothing in the material can be mistaken for a marker Shoka
// attached. The cost is stated: the bytes a reader gets differ from the document's by that one
// space where, and only where, the document held the form.

const (
	markerOpen  = "[[ref:"
	markerClose = "]]"
)

// MarkerOf is the marker of the n'th document handed out in a run, as it is written.
func MarkerOf(n int) string { return markerOpen + strconv.Itoa(n) + markerClose }

// EscapeMarkers rewrites the form out of a piece of a document's own text, so that no text of
// the material is mistaken for a marker Shoka attached. See the comment above.
func EscapeMarkers(s string) string {
	if !strings.Contains(s, markerOpen) {
		return s
	}
	return strings.ReplaceAll(s, markerOpen, "[[ ref:")
}

// ReferenceStatus is whether a row's text is a read of its document.
type ReferenceStatus string

const (
	// ReferenceRead: the row's text is the excerpt found in the document.
	ReferenceRead ReferenceStatus = "read"
	// ReferenceListed: the row's text is only the snippet the row was listed with.
	ReferenceListed ReferenceStatus = "listed"
)

// Reference is one row's reference: the marker the document was handed, the document, and
// whether the row's text is a read of it.
type Reference struct {
	Marker string          `json:"marker"`
	Path   string          `json:"path"`
	Status ReferenceStatus `json:"status"`
}

package librarian

import (
	"regexp"
	"strconv"
	"strings"
)

// Citations as in a paper (2026-10-21).
//
// # What is protected
//
// The claim "this came from that document", and nothing else. A file name written into the
// answer's prose is not that claim: it can be an instruction ("add this to README.md"), a
// name carried from the material, a suggestion, a name in another script. Every design that
// read names out of the prose and judged them met a case it could not tell, so none is
// made. Nothing here cuts a file name out of an answer, matches it, resolves it or asks a
// model about it.
//
// # How it is done
//
// Every document the answering model is handed carries a marker, the first time it is handed
// (Provenance.Mark), in a search result, in a read and in a listing; the marker is the same
// for the rest of the run. The answering model is told to cite the source of a statement with
// that marker (systemPrompt). The machine builds the reference list from the markers the
// answer contains, and a marker the run never handed out is a false citation: exact, from the
// run's own table.
//
// # The form, and why
//
// `[[ref:N]]`, N the digits of the number with no leading zero.
//
// A plain `[3]` is what markdown footnotes, array indexes and copied passages are made of,
// so a reader of the answer and the parser would disagree about what it is. This form is
// ASCII, which a model copies more faithfully than a bracket from another script, and it
// opens with `[[ref:`, which neither markdown nor wiki links write (`[[Page]]` has no `ref:`).
// It is not impossible for a document to contain it, and what happens then is the next
// section.
//
// # A document's own text that has the form
//
// It is rewritten on its way to the model: the opening `[[ref:` becomes `[[ ref:` (one space
// inserted) in every piece of document-derived text a tool hands out - a body, a snippet, a
// path, a listing entry. A rewritten piece no longer has the form, so nothing in the material
// can be mistaken for a marker Shoka attached, and the parser needs no context to decide:
// every occurrence of the form in an answer is one the model wrote. The cost is stated: the
// bytes the model reads differ from the document's by that one space where, and only where,
// the document held the form. The provenance object keeps the document's own text.
//
// What the rewrite cannot do is stop the model writing the form itself. An answer that
// writes `[[ref:7]]` has cited marker 7, and it is true or false by the table. The question
// is not rewritten (it is the caller's, not a document): a question containing the form can
// make an answer that quotes it carry a marker the run did not hand out, and that is
// reported as false, exactly.
//
// # What the machine does not know
//
// Whether the statement a marker follows is supported by the document it names. That is a
// claim about meaning, and this check is a claim about provenance: the document is one the
// run handed out, and the table says whether its text was read or only listed.

const (
	markerOpen  = "[[ref:"
	markerClose = "]]"
)

// markerPattern is the form, as the parser reads it. The digits begin at 1: `[[ref:0]]` and
// `[[ref:03]]` are not what Shoka writes, so they are not markers and are not read as ones.
var markerPattern = regexp.MustCompile(`\[\[ref:([1-9][0-9]*)\]\]`)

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

// named is a document's name as a tool result writes it: the path, rewritten if it holds the
// form, then the marker the run handed out for it. With no marker (a result built where no
// run is keeping a table) it is the path alone.
func named(path, ref string) string {
	if ref == "" {
		return EscapeMarkers(path)
	}
	return EscapeMarkers(path) + " " + ref
}

// ReferenceStatus is what the run's table says of a marker an answer carries.
type ReferenceStatus string

const (
	// ReferenceRead: the marker was handed out and the document's text was put in front of the
	// model in this run.
	ReferenceRead ReferenceStatus = "read"
	// ReferenceListed: the marker was handed out and the document's text was not: the model
	// was given its name in a search result or a listing and read nothing of it.
	ReferenceListed ReferenceStatus = "listed"
	// ReferenceFalse: the run never handed this marker out. The only verdict there is.
	ReferenceFalse ReferenceStatus = "false"
)

// Reference is one entry of the reference list the machine writes: a marker the answer
// carries, the document it stands for, and whether that document's text was read.
//
// Marker is the text as the answer carries it, so a caller can find it in the answer by
// string comparison. Path is empty for a false citation, which stands for nothing.
type Reference struct {
	Marker string          `json:"marker"`
	Path   string          `json:"path,omitempty"`
	Status ReferenceStatus `json:"status"`
}

// ReferencesOf builds the reference list of an answer from the markers it contains, in order
// of first appearance, each marker once. It parses a format Shoka defined; it reads no prose.
//
// An answer with no marker has no references: it is "uncited", which is not "false" and is
// not an all-clear - it says the answer made no claim of this kind, and
// the reader of the answer decides what that means for it.
func ReferencesOf(answer string, p *Provenance) []Reference {
	found := markerPattern.FindAllStringSubmatch(answer, -1)
	if len(found) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var out []Reference
	for _, m := range found {
		if seen[m[0]] {
			continue
		}
		seen[m[0]] = true
		path, ok := p.Handed(m[0])
		switch {
		case !ok:
			out = append(out, Reference{Marker: m[0], Status: ReferenceFalse})
		case p.Holds(path):
			out = append(out, Reference{Marker: m[0], Path: path, Status: ReferenceRead})
		default:
			out = append(out, Reference{Marker: m[0], Path: path, Status: ReferenceListed})
		}
	}
	return out
}

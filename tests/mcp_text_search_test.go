package tests

// Readers for the search_files and ask_the_librarian text forms, built on the shared helpers in
// mcp_text_helpers_test.go. A row's `Rest` is `MATCH sim S bm25 B chunk N window N resembles S PATH`
// with every part optional; a part that is not printed means what its omission always meant.

import (
	"strconv"
	"strings"
	"testing"
)

// restKeys are the labels that can follow the match kind on a search_files row.
var restKeys = map[string]bool{"sim": true, "bm25": true, "chunk": true, "window": true, "resembles": true}

// matchKind is the row's provenance word (exact, term, meaning, ...), "" when the row has none.
func (r searchRow) matchKind() string {
	f := strings.Fields(r.Rest)
	if len(f) == 0 || restKeys[f[0]] {
		return ""
	}
	return f[0]
}

// has reports whether the row prints the label.
func (r searchRow) has(label string) bool {
	_, ok := r.val(label)
	return ok
}

// val is the first token after the label (`sim 0.81` -> "0.81").
func (r searchRow) val(label string) (string, bool) {
	f := strings.Fields(r.Rest)
	for i, tok := range f {
		if tok == label && restKeys[tok] && i+1 < len(f) {
			return f[i+1], true
		}
	}
	return "", false
}

// num is val read as a number.
func (r searchRow) num(t testing.TB, label string) float64 {
	t.Helper()
	v, ok := r.val(label)
	if !ok {
		t.Fatalf("row %q prints no %s", r.Path+" "+r.Rest, label)
	}
	n, err := strconv.ParseFloat(v, 64)
	if err != nil {
		t.Fatalf("row %q: %s %q is not a number", r.Path+" "+r.Rest, label, v)
	}
	return n
}

// resemblesPath is the path a `resembles S PATH` part names.
func (r searchRow) resemblesPath() (string, bool) {
	f := strings.Fields(r.Rest)
	for i, tok := range f {
		if tok == "resembles" && i+2 < len(f) {
			return f[i+2], true
		}
	}
	return "", false
}

// trailer returns the value of the first trailer line `word VALUE` (or "" for a bare word) and
// whether the trailer is there.
func trailer(trailers []string, word string) (string, bool) {
	for _, l := range trailers {
		if l == word {
			return "", true
		}
		if strings.HasPrefix(l, word+" ") {
			return strings.TrimPrefix(l, word+" "), true
		}
	}
	return "", false
}

// askPassage is one passage of an ask_the_librarian answer.
type askPassage struct{ Marker, Path, Status, Text string }

// askAnswer splits an ask_the_librarian result into its passages and trailer lines
// (`searched and found nothing`, `unindexed N`).
func askAnswer(text string) (passages []askPassage, trailers []string) {
	for _, l := range textLines(text) {
		switch {
		case strings.HasPrefix(l, "  "):
			if len(passages) > 0 {
				p := &passages[len(passages)-1]
				if p.Text != "" {
					p.Text += "\n"
				}
				p.Text += l[2:]
			}
		case l == "searched and found nothing", strings.HasPrefix(l, "unindexed "):
			trailers = append(trailers, l)
		default:
			marker, rest, _ := strings.Cut(l, " ")
			path, status, _ := strings.Cut(rest, " (")
			passages = append(passages, askPassage{Marker: marker, Path: path, Status: strings.TrimSuffix(status, ")")})
		}
	}
	return passages, trailers
}

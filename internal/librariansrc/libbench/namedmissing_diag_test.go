package libbench

import (
	"context"
	"fmt"
	"os"
	"path"
	"sort"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// The inventory the 2026-08-22 directive § 4 asks for: which bench corpora hold a
// document that NAMES a path the corpus itself does not contain.
//
// It adds no fixture and changes none. It builds each registered case's corpus with a
// recording writer, reads every document as the citation checker would read an answer —
// a path-shaped token whose extension the corpus uses — and reports the tokens that do
// not resolve. Those are the places the librarian will meet the ordinary case.
//
// Opt-in, because building the mmlu-* corpora reads the dataset cache and, cold, would
// reach HuggingFace; the ordinary test run of this package touches neither.
//
//	SHOKA_NAMEDMISSING=1 go test ./internal/librariansrc/libbench/ -run TestCorpusDocumentsNamingAbsentPaths -v
func TestCorpusDocumentsNamingAbsentPaths(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCorpusDocumentsNamingAbsentPaths")()
	if os.Getenv("SHOKA_NAMEDMISSING") == "" {
		t.Skip("SHOKA_NAMEDMISSING unset — corpus inventory, not part of the gate")
	}
	for _, name := range CaseNames() {
		w := &inventoryWriter{docs: map[string]string{}}
		require.NoErrorf(t, Cases[name].Build(context.Background(), w), "build %s", name)
		exts := map[string]bool{}
		for p := range w.docs {
			if e := strings.ToLower(strings.TrimPrefix(path.Ext(p), ".")); e != "" {
				exts[e] = true
			}
		}
		var lines []string
		for _, p := range w.order {
			for _, tok := range namedPaths(w.docs[p], exts) {
				if _, ok := w.docs[tok]; ok {
					continue
				}
				lines = append(lines, fmt.Sprintf("    %s names %q — not in this corpus", p, tok))
			}
		}
		sort.Strings(lines)
		t.Logf("case=%s docs=%d documents-naming-absent-paths=%d\n%s",
			name, len(w.docs), len(lines), strings.Join(lines, "\n"))
	}
}

type inventoryWriter struct {
	docs  map[string]string
	order []string
}

func (i *inventoryWriter) Write(p, content string) error {
	i.docs[p] = content
	i.order = append(i.order, p)
	return nil
}
func (i *inventoryWriter) Count() int { return len(i.docs) }

// namedPaths extracts the path-shaped tokens of a DOCUMENT the same way the citation
// checker extracts them from an ANSWER: a token made of path runes, carrying an extension
// the corpus uses. Kept deliberately close to pkg/librarian's extractCitedPaths — the
// question is which names would be treated as citations if a model repeated them.
func namedPaths(content string, exts map[string]bool) []string {
	var out []string
	seen := map[string]bool{}
	for _, tok := range strings.FieldsFunc(content, func(r rune) bool {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return false
		case r == '/', r == '.', r == '-', r == '_':
			return false
		}
		return true
	}) {
		tok = strings.TrimRight(tok, "./-_")
		if tok == "" || strings.Contains(tok, "..") || strings.HasPrefix(tok, "/") {
			continue
		}
		ext := strings.ToLower(strings.TrimPrefix(path.Ext(tok), "."))
		if ext == "" || !exts[ext] || len(tok) <= len(ext)+1 || seen[tok] {
			continue
		}
		seen[tok] = true
		out = append(out, tok)
	}
	return out
}

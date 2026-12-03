package archlint

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

// TestNothingAReaderSeesCallsTheEmbeddingRoleAClassifier (directive 2026-12-02-embedding-not-classifier).
//
// The config key was renamed `librarian.classifier` -> `librarian.embedding` and the role kept its
// old name in the startup log, the Web UI's status page, the /ws/ui status message and a metric
// label. Every text a person, an agent or a program reads now names the role `embedding`. This
// fails if the word appears in:
//
//   - a string literal of non-test Go code under cmd/, internal/ and pkg/ (log messages and keys,
//     error text, JSON tags, metric and subsystem names, MCP descriptions);
//   - the Web UI's source under web/src (labels, test ids, field names; tests included, since
//     they name what the page names);
//   - the documentation and example configuration (README.md, docs/, shoka.example.yaml,
//     packaging/shoka.yaml);
//
// outside the two places that keep the word on purpose: the legacy-key reader
// (acceptLegacyClassifierKey in internal/config/config.go) and the upgrade notes (the region of
// docs/OPERATIONS.md between the legacy-classifier-note markers, and a legacy KEY quoted in code
// formatting, such as `librarian.classifier` or `classifier:`).
//
// Not covered, because they are different things: the HTTP health classifier (classifyStatus),
// the commit classifier and the orphan classifier, which classify errors, commits and project
// directories and are named in comments only.
func TestNothingAReaderSeesCallsTheEmbeddingRoleAClassifier(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNothingAReaderSeesCallsTheEmbeddingRoleAClassifier")()
	root := moduleRoot(t)
	var found []string

	// 1. Go string literals.
	for _, top := range []string{"cmd", "internal", "pkg"} {
		_ = filepath.WalkDir(filepath.Join(root, top), func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			fset := token.NewFileSet()
			f, perr := parser.ParseFile(fset, path, nil, 0)
			if perr != nil {
				return nil
			}
			for _, decl := range f.Decls {
				if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == "acceptLegacyClassifierKey" {
					continue // the legacy-key reader
				}
				ast.Inspect(decl, func(n ast.Node) bool {
					if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING && strings.Contains(strings.ToLower(lit.Value), "classifier") {
						rel, _ := filepath.Rel(root, path)
						found = append(found, rel+":"+itoaLine(fset.Position(lit.Pos()).Line)+": "+lit.Value)
					}
					return true
				})
			}
			return nil
		})
	}

	// 2. The Web UI's source.
	_ = filepath.WalkDir(filepath.Join(root, "web", "src"), func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if ext := filepath.Ext(path); ext != ".ts" && ext != ".tsx" && ext != ".css" {
			return nil
		}
		found = append(found, wordLines(t, root, path, false)...)
		return nil
	})

	// 3. Documentation and example configuration.
	for _, rel := range []string{"README.md", "shoka.example.yaml", "packaging/shoka.yaml"} {
		found = append(found, wordLines(t, root, filepath.Join(root, rel), true)...)
	}
	_ = filepath.WalkDir(filepath.Join(root, "docs"), func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(path) != ".md" {
			return nil
		}
		found = append(found, wordLines(t, root, path, true)...)
		return nil
	})

	if len(found) > 0 {
		t.Fatalf("the embedding role is called a classifier where a reader or a program sees it:\n  %s", strings.Join(found, "\n  "))
	}
}

var legacyKeyInCode = regexp.MustCompile("`(librarian\\.)?classifier[A-Za-z0-9_.:]*`")

// wordLines returns the lines of a file that carry the word. In a document, a legacy key quoted in
// code formatting and the region between the legacy-classifier-note markers are not counted.
func wordLines(t *testing.T, root, path string, document bool) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	rel, _ := filepath.Rel(root, path)
	var out []string
	inNote := false
	for i, line := range strings.Split(string(data), "\n") {
		if document {
			if strings.Contains(line, "<!-- legacy-classifier-note -->") {
				inNote = true
			}
			if strings.Contains(line, "<!-- /legacy-classifier-note -->") {
				inNote = false
				continue
			}
			if inNote {
				continue
			}
			line = legacyKeyInCode.ReplaceAllString(line, "")
		}
		if strings.Contains(strings.ToLower(line), "classifier") {
			out = append(out, rel+":"+itoaLine(i+1)+": "+strings.TrimSpace(line))
		}
	}
	return out
}

func itoaLine(n int) string {
	const digits = "0123456789"
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{digits[n%10]}, b...)
		n /= 10
	}
	return string(b)
}

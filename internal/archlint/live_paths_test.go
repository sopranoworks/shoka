package archlint

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

// placeholderHome is the account the usage text and its tests write.
const placeholderHome = "/home/me"

var homePath = regexp.MustCompile(`(/home/|/Users/)[A-Za-z0-9._-]+`)

// No Go file names a path under somebody's home directory. A program or a test that holds one
// reads, behind whatever gate, what is on one machine and outside the repository: the live
// server's data was reached by two opt-in tests that way.
func TestNoSourceNamesAPathInAHomeDirectory(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNoSourceNamesAPathInAHomeDirectory")()
	root := moduleRoot(t)
	var found []string
	read := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if path != root && (strings.HasPrefix(name, ".") || name == "node_modules" || name == "_to_delete") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		fset := token.NewFileSet()
		f, perr := parser.ParseFile(fset, path, nil, 0)
		if perr != nil {
			return nil // a fixture that is not Go
		}
		read++
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			for _, m := range homePath.FindAllString(lit.Value, -1) {
				if m != placeholderHome {
					rel, _ := filepath.Rel(root, path)
					found = append(found, rel+":"+itoaLine(fset.Position(lit.Pos()).Line)+": "+m)
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if read == 0 {
		t.Fatal("no Go file was read")
	}
	report(t, found)
}

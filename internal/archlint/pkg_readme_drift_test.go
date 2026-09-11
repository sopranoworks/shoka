package archlint

// The pkg/README.md index drift guard.
//
// pkg/README.md exists because the directory listing alone is misleading: it looks
// like a folder of shared packages and is in fact a separate Go module with two
// external consumers (see the file itself). An index that silently goes stale is
// worse than no index, because it is trusted — so this test derives the truth from
// the filesystem and fails when the document falls behind, the same discipline
// cmd/shoka's TestToolCatalogHasNoDrift applies to the mcp-v1.md tool catalog after
// that catalog fell ~13 tools behind registration unnoticed.
//
// The rule it enforces: EVERY immediate subdirectory of pkg/ that directly contains
// Go files must have a table row in pkg/README.md. Nested sub-packages
// (librarian/llm, librarian/classifier, librarian/classifier/util) are deliberately
// NOT required to have their own rows — they are their parent package's internals
// rather than independent surfaces a consumer chooses, and nesting under pkg/ is
// reserved for exactly that. A package may have MORE than one row (authapi appears
// under both Identity and Web); duplicates are fine, absence is not.

import (
	"github.com/sopranoworks/shoka/pkg/testspan"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// readmeRowRe matches a package row: a table line whose first cell is a
// backticked lowercase package name, e.g. "| `oauthstore` | Durable bbolt …".
var readmeRowRe = regexp.MustCompile("(?m)^\\|\\s*`([a-z][a-z0-9]*)`\\s*\\|")

// minReadmeRows guards against a vacuous pass: 17 packages had rows when this was
// written. A matcher that silently stops matching would otherwise report "no drift"
// on an empty set.
const minReadmeRows = 15

// pkgDirsWithGoFiles returns the names of pkg/'s immediate subdirectories that
// directly contain .go files — the set a consumer can import as a unit.
func pkgDirsWithGoFiles(t *testing.T, pkgDir string) []string {
	t.Helper()
	entries, err := os.ReadDir(pkgDir)
	if err != nil {
		t.Fatalf("read %s: %v", pkgDir, err)
	}
	var dirs []string
	for _, e := range entries {
		if !e.IsDir() || skipDirs[e.Name()] {
			continue
		}
		files, err := os.ReadDir(filepath.Join(pkgDir, e.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", filepath.Join(pkgDir, e.Name()), err)
		}
		for _, f := range files {
			if !f.IsDir() && strings.HasSuffix(f.Name(), ".go") {
				dirs = append(dirs, e.Name())
				break
			}
		}
	}
	sort.Strings(dirs)
	return dirs
}

// TestPkgReadmeHasNoDrift asserts every package directory under pkg/ is documented
// in pkg/README.md's tables. It is pure filesystem + regex work — no build, no
// network — so it runs in the ordinary suite where a drift failure is immediate and
// cheap.
func TestPkgReadmeHasNoDrift(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestPkgReadmeHasNoDrift")()
	root := moduleRoot(t)
	pkgDir := filepath.Join(root, "pkg")

	dirs := pkgDirsWithGoFiles(t, pkgDir)
	if len(dirs) < minReadmeRows {
		t.Fatalf("found only %d package directories under pkg/ (expected at least %d) — the "+
			"directory scan likely broke; refusing to pass vacuously", len(dirs), minReadmeRows)
	}

	data, err := os.ReadFile(filepath.Join(pkgDir, "README.md"))
	if err != nil {
		t.Fatalf("read pkg/README.md: %v — the index is required; see the file's own "+
			"\"If you are adding a package here\" section", err)
	}
	documented := map[string]bool{}
	for _, m := range readmeRowRe.FindAllStringSubmatch(string(data), -1) {
		documented[m[1]] = true
	}
	if len(documented) < minReadmeRows {
		t.Fatalf("parsed only %d package rows from pkg/README.md (expected at least %d) — the "+
			"row matcher likely broke; refusing to pass vacuously", len(documented), minReadmeRows)
	}

	var missing []string
	for _, d := range dirs {
		if !documented[d] {
			missing = append(missing, d)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("these pkg/ packages have no row in pkg/README.md: %v\n\n"+
			"Add a row with the package's purpose AND the distinguishing clause that separates it "+
			"from its confusable neighbours — that clause is what the index is for. Nested "+
			"sub-packages are covered by their parent's row and need none of their own.", missing)
	}
}

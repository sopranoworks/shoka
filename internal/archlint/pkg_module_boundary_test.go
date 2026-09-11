package archlint

// pkg/ is a separate Go module and must stay independently buildable.
//
// pkg/ is not a directory of shared packages — it is its own Go module
// (github.com/sopranoworks/shoka/pkg), with consumers of its own. The
// property that makes that work is that it imports NOTHING from the root module.
//
// Without this rule the invariant holds only because it happens to; one
// convenience import breaks it silently, and nothing fails until someone
// runs GOWORK=off or attempts the extraction.

import (
	"github.com/sopranoworks/shoka/pkg/testspan"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const (
	// rootModulePath is Shoka's root module. Anything under it is off-limits to
	// pkg/ — internal/, cmd/, and the root package alike.
	rootModulePath = "github.com/sopranoworks/shoka"

	// pkgModulePath is the submodule itself. Its own packages are the ONE
	// permitted prefix under rootModulePath, since intra-module imports carry no
	// cross-module dependency.
	pkgModulePath = "github.com/sopranoworks/shoka/pkg"

	// minPkgFilesScanned guards against a vacuous pass. pkg/ held 123 .go files
	// when this rule was written; a scan finding far fewer means the walker or the
	// parser broke, not that the module shrank. Deliberately well below the real
	// count so ordinary churn never trips it.
	minPkgFilesScanned = 60
)

// crossesModuleBoundary reports whether an import path reaches from pkg/ into the
// root module. github.com/sopranoworks/shoka/pkg/... is intra-module and fine;
// github.com/sopranoworks/shoka itself, and every other path beneath it, is not.
func crossesModuleBoundary(p string) bool {
	if p == pkgModulePath || strings.HasPrefix(p, pkgModulePath+"/") {
		return false
	}
	return p == rootModulePath || strings.HasPrefix(p, rootModulePath+"/")
}

// scanRootModuleImports walks walkRoot and returns "<relpath>:<line> <import>" for
// every .go file importing the root module, plus the number of .go files scanned
// (the non-vacuity signal). It mirrors scanGoGitImports/scanLLMSDKImports: the
// "which tree" question is answered by the caller's choice of walkRoot, not by a
// path filter, so the self-test can point it at a fixture. There is deliberately no
// _test.go exemption — a test file under pkg/ that imports the root module breaks
// independent buildability exactly as a production file does.
func scanRootModuleImports(t *testing.T, walkRoot, modRoot string) (violations []string, scanned int) {
	t.Helper()
	fset := token.NewFileSet()
	err := filepath.WalkDir(walkRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != walkRoot && skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		f, perr := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if perr != nil {
			return nil // the compiler reports unparseable files
		}
		scanned++
		rel, rerr := filepath.Rel(modRoot, path)
		if rerr != nil {
			return rerr
		}
		rel = filepath.ToSlash(rel)
		for _, imp := range f.Imports {
			p := strings.Trim(imp.Path.Value, `"`)
			if !crossesModuleBoundary(p) {
				continue
			}
			line := fset.Position(imp.Pos()).Line
			violations = append(violations, rel+":"+strconv.Itoa(line)+" "+p)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", walkRoot, err)
	}
	return violations, scanned
}

// TestPkgModuleImportsNothingFromRootModule is the module-boundary guarantee: no
// file under pkg/ may import the root module. A violation fails the `go test ./...`
// gate — before it can fail the far less obvious way, which is `go build` inside
// pkg/ with GOWORK=off, or a consumer's `go mod tidy`.
func TestPkgModuleImportsNothingFromRootModule(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestPkgModuleImportsNothingFromRootModule")()
	root := moduleRoot(t)
	pkgDir := filepath.Join(root, "pkg")
	violations, scanned := scanRootModuleImports(t, pkgDir, root)
	if scanned < minPkgFilesScanned {
		t.Fatalf("scanned only %d .go files under pkg/ (expected at least %d) — the walker or "+
			"the parser likely broke; refusing to pass vacuously", scanned, minPkgFilesScanned)
	}
	if len(violations) > 0 {
		t.Fatalf("pkg/ imports the root module (Anchor 4 violation):\n  %s\n\n"+
			"pkg/ is a SEPARATE Go module (%s), not a directory of shared packages: it has its own "+
			"go.mod and has consumers of its own. An import from pkg/ into the root "+
			"module (%s/...) forces pkg/go.mod to require the root module, which is a CIRCULAR "+
			"module dependency: pkg/ stops building on its own (GOWORK=off), `go mod tidy` inside "+
			"pkg/ cannot resolve the unpublished root, and every consumer drags the entire Shoka "+
			"application in to obtain one package.\n\n"+
			"To fix it, do not add that requirement: a package that "+
			"pkg/ needs belongs in pkg/, as with "+
			"pkg/reqtrace. Do the same here — move the dependency into pkg/ if it belongs to the "+
			"shared foundation, or keep the importing code in the root module if it does not. "+
			"Do not delete this rule; see pkg/README.md.",
			strings.Join(violations, "\n  "), pkgModulePath, rootModulePath)
	}
}

// TestPkgBoundaryScannerDetectsViolation is the module-boundary rule's self-test.
// The deliberately-bad fixture under testdata/badpkgimport imports the root module
// as a pkg/ file reaching into internal/ would. The go tool ignores testdata, so the
// fixture never breaks a build and the pkg/ scan never reaches it — scanning it
// explicitly here MUST flag it, and MUST NOT flag the intra-module import sitting
// beside it. A green boundary rule would be meaningless if the detector could not
// tell the two apart.
func TestPkgBoundaryScannerDetectsViolation(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestPkgBoundaryScannerDetectsViolation")()
	root := moduleRoot(t)
	fixture := filepath.Join(root, "internal", "archlint", "testdata", "badpkgimport")
	violations, scanned := scanRootModuleImports(t, fixture, root)
	if scanned == 0 {
		t.Fatal("self-test: scanner parsed no files in the fixture directory")
	}
	if len(violations) == 0 {
		t.Fatal("self-test: scanner failed to flag the deliberately-bad root-module import fixture under testdata/badpkgimport")
	}
	for _, v := range violations {
		if strings.Contains(v, pkgModulePath+"/") {
			t.Fatalf("self-test: scanner wrongly flagged an intra-module import as a boundary crossing: %s", v)
		}
	}
}

// TestCrossesModuleBoundaryClassification pins the prefix arithmetic directly. The
// dangerous case is a path that merely starts with the pkg prefix without being
// under it (a hypothetical sibling module "…/pkgtools"), which must be treated as a
// root-module path, not waved through.
func TestCrossesModuleBoundaryClassification(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCrossesModuleBoundaryClassification")()
	cases := map[string]bool{
		"github.com/sopranoworks/shoka/pkg/auth":         false,
		"github.com/sopranoworks/shoka/pkg":              false,
		"github.com/sopranoworks/shoka":                  true,
		"github.com/sopranoworks/shoka/internal/storage": true,
		"github.com/sopranoworks/shoka/cmd/shoka":        true,
		"github.com/sopranoworks/shoka/pkgtools":         true,
		"github.com/sopranoworks/shokaother/pkg":         false,
		"net/http":                                       false,
		"github.com/modelcontextprotocol/go-sdk/mcp":     false,
	}
	for p, want := range cases {
		if got := crossesModuleBoundary(p); got != want {
			t.Errorf("crossesModuleBoundary(%q) = %v, want %v", p, got, want)
		}
	}
}

package archlint

// The derivation is a package Shoka uses.
//
// `search` moved out of internal/storage into the pkg module because it is not part of
// the store: it derives an answer from a corpus and knows nothing about how Shoka stores
// one, serves one or reloads one. What makes that true rather than aspirational is that
// it declares what it needs — `Corpus`, `Judge`, `Writer`, `Embedding` — and Shoka
// satisfies them, so nothing in it ever reaches for a client.
//
// The module-boundary rule already forbids it importing the root module. What that cannot
// say is the half this rule is for: a package inside the SAME module reaching for an
// inference client. `pkg/librarian/llm` is where the chat, embedding and ranking clients
// are built, and the derivation must never name one — if it could, "the stage issues a
// request through what it was given" would be a habit rather than a property.
//
// The second half is the field. Every stage reaches outward through CTX (the field, held
// by the set), so a package-level variable holding a judge, an embedder or a corpus would
// be a second way in: one that no question opened, that no reload replaces, and that a
// caller outside Q → C → R could write. There is no such variable, and this says so.
//
// What this cannot see, stated so a green is not read as more than it is: a dynamic
// dispatch through an interface, and anything a consumer does with the values it hands
// in. The compiler covers the other direction — a stage, a field and a candidate's
// interior are unexported, and `C` exposes no mutator, so no caller CAN reach into one.

import (
	"github.com/sopranoworks/shoka/pkg/testspan"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

// clientPackagePrefix is where an inference client is built. Naming one from the
// derivation is the violation.
const clientPackagePrefix = "github.com/sopranoworks/shoka/pkg/librarian"

// derivationPackages are the packages this rule covers: the derivation and the two
// vocabularies that moved with it.
var derivationPackages = []string{"search", "document", "recency"}

// seamTypes are the things the derivation is HANDED. A package-level variable of one of
// them is a way to a corpus, a judge or an endpoint that no question opened.
var seamTypes = map[string]bool{
	"Corpus": true, "Judge": true, "Passages": true, "Writer": true, "Embedding": true,
}

// minDerivationFilesScanned guards against a vacuous pass: the three packages held 47
// non-test .go files when this was written, and a scan finding far fewer means the walker
// broke rather than that the derivation shrank.
const minDerivationFilesScanned = 15

// TestTheDerivationNamesNoClient is the first half: nothing under pkg/search, pkg/document
// or pkg/recency imports the package where inference clients are built.
func TestTheDerivationNamesNoClient(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheDerivationNamesNoClient")()
	root := moduleRoot(t)
	fset := token.NewFileSet()
	var violations []string
	scanned := 0
	for _, pkg := range derivationPackages {
		dir := filepath.Join(root, "pkg", pkg)
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if path != dir && skipDirs[d.Name()] {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") {
				return nil
			}
			f, perr := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
			if perr != nil {
				return nil
			}
			scanned++
			for _, imp := range f.Imports {
				p := strings.Trim(imp.Path.Value, `"`)
				if p == clientPackagePrefix || strings.HasPrefix(p, clientPackagePrefix+"/") {
					rel, _ := filepath.Rel(root, path)
					violations = append(violations, filepath.ToSlash(rel)+" imports "+p)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
	}
	if scanned < minDerivationFilesScanned {
		t.Fatalf("scanned only %d .go files under pkg/{%s} — the walker broke",
			scanned, strings.Join(derivationPackages, ","))
	}
	if len(violations) > 0 {
		t.Fatalf("the derivation names an inference client:\n  %s\n\n"+
			"pkg/search declares what it needs (Corpus, Judge, Writer, Embedding) and Shoka "+
			"satisfies it. A client named here would make the derivation depend on the package "+
			"that builds chat, embedding and ranking clients — the dependency runs derivation → "+
			"clients and never the reverse.", strings.Join(violations, "\n  "))
	}
}

// TestNoPackageLevelVariableInTheDerivationHoldsASeam is the second half: the path
// reaches a corpus, a judge or an embedder through the FIELD and through nothing else.
func TestNoPackageLevelVariableInTheDerivationHoldsASeam(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNoPackageLevelVariableInTheDerivationHoldsASeam")()
	root := moduleRoot(t)
	fset := token.NewFileSet()
	var violations []string
	scanned := 0
	for _, pkg := range derivationPackages {
		dir := filepath.Join(root, "pkg", pkg)
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if path != dir && skipDirs[d.Name()] {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			f, perr := parser.ParseFile(fset, path, nil, 0)
			if perr != nil {
				return nil
			}
			scanned++
			rel, _ := filepath.Rel(root, path)
			for _, decl := range f.Decls {
				gd, ok := decl.(*ast.GenDecl)
				if !ok || gd.Tok.String() != "var" {
					continue
				}
				for _, spec := range gd.Specs {
					vs, ok := spec.(*ast.ValueSpec)
					if !ok || vs.Type == nil {
						continue
					}
					if name := typeName(vs.Type); seamTypes[name] {
						for _, n := range vs.Names {
							violations = append(violations,
								filepath.ToSlash(rel)+": var "+n.Name+" "+name)
						}
					}
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
	}
	if scanned < minDerivationFilesScanned {
		t.Fatalf("scanned only %d non-test .go files under pkg/{%s} — the walker broke",
			scanned, strings.Join(derivationPackages, ","))
	}
	if len(violations) > 0 {
		t.Fatalf("a package-level variable in the derivation holds a seam:\n  %s\n\n"+
			"Every stage reaches outward through CTX — the field, which a question opened and "+
			"which the set carries. A package-level one is a second way in: no question opened "+
			"it, no reload replaces it, and something outside Q → C → R can write it.",
			strings.Join(violations, "\n  "))
	}
}

// typeName renders the bare name of a type expression, following a pointer and a package
// qualifier, or "" for anything else.
func typeName(e ast.Expr) string {
	switch t := e.(type) {
	case *ast.Ident:
		return t.Name
	case *ast.StarExpr:
		return typeName(t.X)
	case *ast.SelectorExpr:
		return t.Sel.Name
	}
	return ""
}

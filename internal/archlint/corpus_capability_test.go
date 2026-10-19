package archlint

import (
	"github.com/sopranoworks/shoka/pkg/testspan"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// The wrapper rule (2026-08-22 directive, §4).
//
// # What went wrong three times
//
// librarian.Corpus has optional capabilities: interfaces the librarian type-asserts a
// corpus to, each of which changes what the loop DOES when it is there. A type that wraps
// a corpus — the bench's search observer, the phase timer — has to forward every one of
// them, and nothing in the type system says so. A wrapper that forwards one and forgets
// another compiles, passes, and silently changes the pipeline underneath the thing being
// measured.
//
// It has happened three times, twice over lexical coverage (recorded in
// pkg/librarian/coverage.go and internal/librariansrc/libbench/searchobs.go) and once over
// ReadingCorpus, which turned both temporal live gates red at 0968fe8. Each time the fix
// was a compile-time assertion on the wrappers that existed that day, which does nothing
// about the next one.
//
// # Why it is static
//
// The same reason TestTheRankingsJudgeIsInstalledByProductionCode is: what has to be
// observed is that a TYPE exists with a method on it, which no run can report. A suite
// that exercised today's two wrappers would prove today's two wrappers forward, which is
// what the assertions already prove.
//
// # What is in scope, and what decides it
//
// A capability is in scope when the librarian ASKS for it — it type-asserts a corpus to
// that interface — and something in this repository OFFERS it. Both halves are read from
// the source rather than listed here, so the rule follows the code: declare a new optional
// capability and assert a corpus to it, and every wrapper must forward it from that moment;
// stop implementing one anywhere (which is what happened to BudgetedCorpus when the chunk
// filter went) and no wrapper is asked to forward to nothing.

// librarianPkgDir is where the port and its optional capabilities are declared.
const librarianPkgDir = "pkg/librarian"

// corpusIface is the port itself. It is not optional and it is not in scope: a type that
// does not implement it is not a corpus wrapper at all.
const corpusIface = "Corpus"

// TestEveryCorpusWrapperForwardsEveryCapability is the general form of the three
// assertions it replaces. It finds the wrappers by their shape — a struct holding a
// librarian.Corpus — rather than by a list, so it covers the wrapper that has not been
// written yet.
//
// DEMONSTRATED (2026-08-22 §4). With quietCorpus added to internal/librariansrc/libbench —
// a wrapper holding a librarian.Corpus and forwarding Search, Read and List and nothing
// else, which is what every wrapper looks like on the day it is written:
//
//	--- FAIL: TestEveryCorpusWrapperForwardsEveryCapability (0.27s)
//	    corpus_capability_test.go:115: corpus wrappers: [quietCorpus searchObserver timedCorpus]
//	    corpus_capability_test.go:141: optional capabilities in scope: [LexicalCoverage LexicalCoverageWindow ReadingCorpus]
//	    corpus_capability_test.go:149: internal/librariansrc/libbench/quietcorpus.go: quietCorpus
//	        wraps a librarian.Corpus and does not forward librarian.LexicalCoverage
//	        (missing: CoverageOfLastSearch).
//	        A wrapper that drops an optional capability changes what the loop does, silently:
//	        the type assertion in pkg/librarian fails, the librarian takes the without-it
//	        path, and everything still compiles and passes.
//	        Forward it, or stop wrapping a corpus.
//	    [the same for LexicalCoverageWindow (CoverageOfLastSearchTop) and ReadingCorpus
//	     (SearchReading)]
//
// It names all three because it is not looking for the one that was forgotten this time.
// The wrapper was then removed.
//
// # The per-wrapper assertions stay
//
// `var _ librarian.ReadingCorpus = (*searchObserver)(nil)` and its three siblings are kept
// where they are. They fail at COMPILE time, which is earlier and louder than a test, and
// they say at the wrapper what the wrapper owes. What they could not do is speak for a
// wrapper nobody had written yet, and that is this rule's job rather than theirs.
func TestEveryCorpusWrapperForwardsEveryCapability(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEveryCorpusWrapperForwardsEveryCapability")()
	root := moduleRoot(t)

	ifaces := scanInterfaceDecls(t, filepath.Join(root, librarianPkgDir))
	if _, ok := ifaces[corpusIface]; !ok {
		t.Fatalf("%s declares no %s interface: this rule cannot find the port it is about",
			librarianPkgDir, corpusIface)
	}
	asked := scanAssertedTypes(t, filepath.Join(root, librarianPkgDir))

	// What the librarian asks a corpus for, beyond the port itself.
	capabilities := map[string][]string{}
	for name, methods := range ifaces {
		if name == corpusIface || !asked[name] {
			continue
		}
		capabilities[name] = methods
	}
	if len(capabilities) == 0 {
		t.Fatalf("no optional capability found in %s: the rule would pass vacuously", librarianPkgDir)
	}

	declared, holders := scanCorpusTypes(t, root)

	// A type that HOLDS a corpus is not yet a wrapper: librarian.Request carries one as
	// a parameter and is never handed to the loop in its place. What makes a wrapper is
	// holding one AND being one — implementing the port itself, which is what allows it
	// to be substituted for the corpus it holds, which is what makes a dropped
	// capability invisible.
	var wrappers []goType
	for _, h := range holders {
		if hasAll(h.methods, ifaces[corpusIface]) {
			wrappers = append(wrappers, h)
		}
	}
	if len(wrappers) == 0 {
		t.Fatalf("no type in this repository wraps a librarian.%s: the rule would pass "+
			"vacuously, which cannot be right while internal/librariansrc/libbench exists",
			corpusIface)
	}
	names := make([]string, 0, len(wrappers))
	for _, w := range wrappers {
		names = append(names, w.name)
	}
	t.Logf("corpus wrappers: %v", names)

	// A capability nothing offers is asked of no wrapper. BudgetedCorpus is exactly
	// that today: the librarian still asserts it, and no type in this repository
	// implements SetReadBudget, so there is nothing for a wrapper to forward TO.
	offered := map[string]bool{}
	for name, methods := range capabilities {
		for _, have := range declared {
			if hasAll(have.methods, methods) {
				offered[name] = true
				break
			}
		}
	}

	inScope := make([]string, 0, len(capabilities))
	for name := range capabilities {
		if offered[name] {
			inScope = append(inScope, name)
		}
	}
	sort.Strings(inScope)
	if len(inScope) == 0 {
		t.Fatalf("every optional capability of %s.%s is unimplemented; the rule would pass "+
			"vacuously", librarianPkgDir, corpusIface)
	}
	t.Logf("optional capabilities in scope: %v", inScope)

	for _, w := range wrappers {
		for _, name := range inScope {
			missing := lacking(w.methods, capabilities[name])
			if len(missing) == 0 {
				continue
			}
			t.Errorf("%s: %s wraps a librarian.%s and does not forward librarian.%s "+
				"(missing: %s).\n"+
				"A wrapper that drops an optional capability changes what the loop does, "+
				"silently: the type assertion in pkg/librarian fails, the librarian takes "+
				"the without-it path, and everything still compiles and passes.\n"+
				"Forward it, or stop wrapping a corpus.",
				w.file, w.name, corpusIface, name, strings.Join(missing, ", "))
		}
	}
}

// goType is one named type: where it was declared, and the methods declared on it in the
// same package.
type goType struct {
	name    string
	file    string
	methods map[string]bool
}

// scanInterfaceDecls returns every interface declared in dir's non-test files, as its
// method names.
func scanInterfaceDecls(t *testing.T, dir string) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	fset := token.NewFileSet()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, perr := parser.ParseFile(fset, filepath.Join(dir, e.Name()), nil, 0)
		if perr != nil {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			ts, ok := n.(*ast.TypeSpec)
			if !ok {
				return true
			}
			it, ok := ts.Type.(*ast.InterfaceType)
			if !ok || it.Methods == nil {
				return true
			}
			var methods []string
			for _, m := range it.Methods.List {
				if _, isFunc := m.Type.(*ast.FuncType); !isFunc {
					continue
				}
				for _, nm := range m.Names {
					methods = append(methods, nm.Name)
				}
			}
			if len(methods) > 0 {
				out[ts.Name.Name] = methods
			}
			return true
		})
	}
	return out
}

// scanAssertedTypes returns the names of the local types dir's non-test files type-assert
// to — `c.(ReadingCorpus)` and the `case ReadingCorpus:` of a type switch alike. That is
// what "the librarian asks for it" means in code.
func scanAssertedTypes(t *testing.T, dir string) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	fset := token.NewFileSet()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, perr := parser.ParseFile(fset, filepath.Join(dir, e.Name()), nil, 0)
		if perr != nil {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch v := n.(type) {
			case *ast.TypeAssertExpr:
				if id, ok := v.Type.(*ast.Ident); ok {
					out[id.Name] = true
				}
			case *ast.TypeSwitchStmt:
				for _, stmt := range v.Body.List {
					cc, ok := stmt.(*ast.CaseClause)
					if !ok {
						continue
					}
					for _, expr := range cc.List {
						if id, ok := expr.(*ast.Ident); ok {
							out[id.Name] = true
						}
					}
				}
			}
			return true
		})
	}
	return out
}

// scanCorpusTypes walks the repository and returns every named type with its declared
// methods, and the subset of them that HOLD a corpus: a struct with a field, named or
// embedded, of type librarian.Corpus (or Corpus, inside pkg/librarian itself). Whether a
// holder is a WRAPPER — whether it can stand in for what it holds — is its caller's
// question to ask of the methods returned with it.
//
// Methods are collected from every .go file including tests, because the question a
// capability's scope turns on is whether anything implements it at all. Wrappers are
// collected from non-test files only: a fixture that deliberately implements half a port
// to prove what happens when half is missing is a test doing its job.
func scanCorpusTypes(t *testing.T, root string) (all []goType, holders []goType) {
	t.Helper()
	byKey := map[string]*goType{}
	get := func(pkgDir, name, file string) *goType {
		key := pkgDir + "." + name
		if g, ok := byKey[key]; ok {
			if g.file == "" {
				g.file = file
			}
			return g
		}
		g := &goType{name: name, file: file, methods: map[string]bool{}}
		byKey[key] = g
		return g
	}
	holderKeys := map[string]bool{}

	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		f, perr := parser.ParseFile(fset, path, nil, 0)
		if perr != nil {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		pkgDir := filepath.ToSlash(filepath.Dir(rel))
		isTest := strings.HasSuffix(path, "_test.go")
		inLibrarian := pkgDir == librarianPkgDir

		for _, decl := range f.Decls {
			switch v := decl.(type) {
			case *ast.FuncDecl:
				if v.Recv == nil || len(v.Recv.List) == 0 {
					continue
				}
				if name := receiverName(v.Recv.List[0].Type); name != "" {
					get(pkgDir, name, "").methods[v.Name.Name] = true
				}
			case *ast.GenDecl:
				for _, spec := range v.Specs {
					ts, ok := spec.(*ast.TypeSpec)
					if !ok {
						continue
					}
					st, ok := ts.Type.(*ast.StructType)
					if !ok || st.Fields == nil {
						continue
					}
					g := get(pkgDir, ts.Name.Name, rel)
					if isTest {
						continue
					}
					for _, fld := range st.Fields.List {
						if !namesCorpus(fld.Type, inLibrarian) {
							continue
						}
						holderKeys[pkgDir+"."+ts.Name.Name] = true
						g.file = rel
						break
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}

	keys := make([]string, 0, len(byKey))
	for k := range byKey {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		all = append(all, *byKey[k])
		if holderKeys[k] {
			holders = append(holders, *byKey[k])
		}
	}
	return all, holders
}

// namesCorpus reports whether a field's type is the corpus port: librarian.Corpus
// anywhere, or a bare Corpus inside pkg/librarian. A pointer or a slice of one is not a
// wrapper's field — this is the value a wrapper delegates to.
func namesCorpus(expr ast.Expr, inLibrarian bool) bool {
	switch v := expr.(type) {
	case *ast.SelectorExpr:
		pkg, ok := v.X.(*ast.Ident)
		return ok && pkg.Name == "librarian" && v.Sel.Name == corpusIface
	case *ast.Ident:
		return inLibrarian && v.Name == corpusIface
	}
	return false
}

// receiverName is the base type name of a method receiver, with any pointer star and any
// type parameters stripped.
func receiverName(expr ast.Expr) string {
	switch v := expr.(type) {
	case *ast.StarExpr:
		return receiverName(v.X)
	case *ast.IndexExpr:
		return receiverName(v.X)
	case *ast.IndexListExpr:
		return receiverName(v.X)
	case *ast.Ident:
		return v.Name
	}
	return ""
}

func hasAll(have map[string]bool, want []string) bool { return len(lacking(have, want)) == 0 }

func lacking(have map[string]bool, want []string) []string {
	var missing []string
	for _, m := range want {
		if !have[m] {
			missing = append(missing, m)
		}
	}
	return missing
}

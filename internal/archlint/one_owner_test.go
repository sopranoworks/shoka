package archlint

// Anchor 7: the librarian's configuration has ONE owner, and the shape that let it have
// four is a source property.
//
// The 2026-08-28 inventory found the librarian's configuration installed from four places,
// no two of them installing the same set: the ranking judge was installed once, at wiring
// time, and no reload touched it; the web UI's base-URL change swapped a client and left
// the loop's fingerprint naming the previous endpoint and the classifier's embedder
// pointed at it; and "was a judge configured" was answered by a caller looking at whether a
// constructor had returned nil. The last of those is what made the first two hard to find:
// a flag whose truth is traced through its writers is a flag with no owner.
//
// Both halves are checkable. Who may CALL the constructors, and who may nil-check what
// they returned.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

// judgeOwners are the packages allowed to construct or install the ranking judge.
//
//   - internal/libconfig owns the server's librarian configuration and is the answer this
//     rule exists to protect.
//   - internal/librariansrc/libbench builds a store of its OWN, for a benchmark, from a
//     configuration of its own that never reaches a server. It is a harness, not a second
//     owner, and it is named here rather than left to a reader's judgement.
var judgeOwners = []string{
	"internal/libconfig",
	"internal/librariansrc/libbench",
}

// clientConstructors are the three ways a librarian's derived clients come into existence.
// A caller that holds one is a caller that can decide for itself whether it is configured.
var clientConstructors = map[string]bool{
	"NewHTTPCrossEncoder": true,
	"NewClient":           true,
	"NewEmbedder":         true,
}

// walkProduction visits every non-test .go file in the module, parsed.
func walkProduction(t *testing.T, fn func(rel string, file *ast.File)) int {
	t.Helper()
	root := moduleRoot(t)
	fset := token.NewFileSet()
	seen := 0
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
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, perr := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if perr != nil {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		seen++
		fn(filepath.ToSlash(rel), f)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return seen
}

func inOwner(rel string) bool {
	for _, o := range judgeOwners {
		if strings.HasPrefix(rel, o+"/") {
			return true
		}
	}
	return false
}

// TestTheRankingJudgeIsInstalledByItsOwnerOnly is the first half.
//
// `NewHTTPCrossEncoder` builds a judge and `SetRerankJudge` installs one. Both were called
// from cmd/shoka's startup path, once, which is exactly why an edited rerank_url did not
// survive a reload: a second write path (the reload, the base-URL change) had no reason to
// know it had to repeat a call it could not see.
func TestTheRankingJudgeIsInstalledByItsOwnerOnly(t *testing.T) {
	var offenders []string
	scanned := walkProduction(t, func(rel string, f *ast.File) {
		if inOwner(rel) {
			return
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			name := calleeName(call.Fun)
			if name == "NewHTTPCrossEncoder" || name == "SetRerankJudge" {
				offenders = append(offenders, rel+": "+name)
			}
			return true
		})
	})
	if scanned < 200 {
		t.Fatalf("scanned only %d production files; the walk is not reaching the module", scanned)
	}
	if len(offenders) > 0 {
		t.Errorf("the ranking judge is built or installed outside its owner (%v):\n  %s\n"+
			"A second place that installs it is a second place that a reload has to remember "+
			"to repeat, and the last one was not remembered for six weeks.",
			judgeOwners, strings.Join(offenders, "\n  "))
	}
}

// TestNoCallerNilChecksAConstructorToAskIfItIsConfigured is the second half, and it is the
// shape §1 named: `judge := librarian.NewHTTPCrossEncoder(url, model); … judge != nil`.
//
// The question that comparison is asking is "did the operator configure one", and the
// configuration answers it. Asking the POINTER instead puts the answer wherever the pointer
// happens to be, which is how the fact came to be stated once, at startup, by a caller with
// no way of hearing about a reload.
//
// internal/libconfig is exempt: it is where the decision is made, and it makes it from the
// address rather than from the pointer — the one nil comparison it does make is inside
// HTTPJudge, turning a typed nil into an untyped one so the sink is not handed a non-nil
// interface holding nil.
func TestNoCallerNilChecksAConstructorToAskIfItIsConfigured(t *testing.T) {
	var offenders []string
	walkProduction(t, func(rel string, f *ast.File) {
		if inOwner(rel) {
			return
		}
		ast.Inspect(f, func(n ast.Node) bool {
			fn, ok := n.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				return true
			}
			// Names bound to a constructor's result in this function.
			built := map[string]string{}
			ast.Inspect(fn.Body, func(m ast.Node) bool {
				as, ok := m.(*ast.AssignStmt)
				if !ok {
					return true
				}
				for i, rhs := range as.Rhs {
					call, ok := rhs.(*ast.CallExpr)
					if !ok || !clientConstructors[calleeName(call.Fun)] || i >= len(as.Lhs) {
						continue
					}
					if id, ok := as.Lhs[i].(*ast.Ident); ok && id.Name != "_" {
						built[id.Name] = calleeName(call.Fun)
					}
				}
				return true
			})
			// Comparisons of those names — or of a constructor call itself — to nil.
			ast.Inspect(fn.Body, func(m ast.Node) bool {
				be, ok := m.(*ast.BinaryExpr)
				if !ok || (be.Op != token.EQL && be.Op != token.NEQ) {
					return true
				}
				for _, side := range []struct{ probe, other ast.Expr }{{be.X, be.Y}, {be.Y, be.X}} {
					id, isNil := side.other.(*ast.Ident)
					if !isNil || id.Name != "nil" {
						continue
					}
					switch v := side.probe.(type) {
					case *ast.Ident:
						if ctor, ok := built[v.Name]; ok {
							offenders = append(offenders, rel+": "+v.Name+" (from "+ctor+")")
						}
					case *ast.CallExpr:
						if clientConstructors[calleeName(v.Fun)] {
							offenders = append(offenders, rel+": "+calleeName(v.Fun)+"(...)")
						}
					}
				}
				return true
			})
			return true
		})
	})
	if len(offenders) > 0 {
		t.Errorf("a caller asks a pointer whether the librarian is configured:\n  %s\n"+
			"Ask internal/libconfig.Owner instead — it holds the configuration that decides it, "+
			"and it is still right after a reload.", strings.Join(offenders, "\n  "))
	}
}

// calleeName is the function's own name, whether it is called plainly or through a package
// or a receiver: llm.NewClient, librarian.NewHTTPCrossEncoder and s.SetRerankJudge all
// answer with their last component.
func calleeName(fun ast.Expr) string {
	switch v := fun.(type) {
	case *ast.Ident:
		return v.Name
	case *ast.SelectorExpr:
		return v.Sel.Name
	}
	return ""
}

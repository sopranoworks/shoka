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
	"github.com/sopranoworks/shoka/pkg/testspan"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

// judgeOwners are the packages allowed to construct or install any part of a librarian
// configuration.
//
//   - internal/libconfig owns the server's librarian configuration AND the work of
//     applying it, and is the answer these rules exist to protect.
//   - internal/librariansrc/libbench builds a store of its OWN, for a benchmark, from a
//     configuration of its own that never reaches a server. It is a harness, not a second
//     owner, and it is named here rather than left to a reader's judgement.
//   - cmd/gate-multimodel is the same thing as a command: a measurement harness that
//     builds one client per model it compares and serves nobody.
//   - pkg/librarian DEFINES the loop's own setters, and WithContextWindow calls
//     SetContextWindow one line below it. A type may use its own methods.
//   - internal/librariansrc/backendprobe is the bench's context-window probe: one
//     generation against an already-present model, built with llm.NewClient since
//     2026-09-07 so that it goes through the chat pool like every other request
//     (internal/archlint/pool_only_test.go) rather than posting with a bare http client.
//     It installs nothing and serves nobody; it is a measurement, like the two above.
//   - cmd/librarian-bench is the bench: its preflight asks each model one real request through the
//     product's own health check (llm.CheckHealth, llm.CheckEmbedHealth) instead of listing the
//     backend's models. It installs nothing and serves nobody; it is a measurement, like the
//     others (2026-10-22).
var judgeOwners = []string{
	"cmd/librarian-bench",
	"internal/libconfig",
	"internal/librariansrc/libbench",
	"cmd/gate-multimodel",
	"pkg/librarian",
	"internal/librariansrc/backendprobe",
}

// clientConstructors are the ways a librarian's derived clients come into existence, and —
// since 2026-08-28 — the calls that ask whether the backend one of them names will serve.
// A caller that holds a client is a caller that can decide for itself whether it is
// configured; a caller that can run the check is a caller that decides what a failed check
// means, which is the decision the reload route used to make on its own (apply nothing) and
// which the owner now makes for every write path at once.
//
// They are matched PACKAGE-QUALIFIED (llm.NewClient, llm.NewRanker), which
// is what keeps the SDK's unrelated NewClients — mcp, uiws — out of it, and which also
// exempts each package's own internal use of its own constructor.
var clientConstructors = map[string]string{
	"NewRanker":        "llm",
	"NewClient":        "llm",
	"NewEmbedder":      "llm",
	"CheckHealth":      "llm",
	"CheckEmbedHealth": "llm",
}

// configInstallers are the setters that PUT a piece of a librarian configuration into the
// thing that runs on it. Building was half the reach-around; installing is the other half,
// and a caller that can call one of these is a caller that can install a subset.
var configInstallers = map[string]bool{
	"DeriveWindow":     true,
	"SetFingerprint":   true,
	"SetContextWindow": true,
	"SetRerankJudge":   true,
	"SetEvaluator":     true,
	"SetVectorConfig":  true,
}

// qualifiedConstructor reports the constructor a call names, if it is one of the three and
// is reached through its own package.
func qualifiedConstructor(fun ast.Expr) string {
	sel, ok := fun.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok || clientConstructors[sel.Sel.Name] != pkg.Name {
		return ""
	}
	return pkg.Name + "." + sel.Sel.Name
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

// TestTheRankingJudgeIsInstalledByItsOwnerOnly is the first half, and since 2026-08-28 it
// covers the whole set rather than the judge alone.
//
// `llm.NewRanker` builds a judge and `SetRerankJudge` installs one. Both were called
// from cmd/shoka's startup path, once, which is exactly why an edited rerank_url did not
// survive a reload: a second write path (the reload, the base-URL change) had no reason to
// know it had to repeat a call it could not see.
//
// The judge was one of eight. `llm.NewClient` and `llm.NewEmbedder` build the other two
// derived clients; `DeriveWindow`, `SetFingerprint` and `SetContextWindow` install what
// describes the backend the loop talks to; `SetVectorConfig` installs the classifier's
// index. Every gap the 2026-08-28 inventory found was a caller having called SOME of them,
// so the rule is over the set: outside the owner, none of them is called at all.
func TestTheRankingJudgeIsInstalledByItsOwnerOnly(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheRankingJudgeIsInstalledByItsOwnerOnly")()
	var offenders []string
	scanned := walkProduction(t, func(rel string, f *ast.File) {
		if inOwner(rel) {
			return
		}
		ast.Inspect(f, func(n ast.Node) bool {
			// Every mention, not only every call. `check: llm.CheckHealth` is a
			// function VALUE — the startup capability probe held two of them —
			// and a rule that only looked at call position would have said the
			// health check was the owner's while a struct field carried it out.
			if sel, ok := n.(*ast.SelectorExpr); ok {
				if q := qualifiedConstructor(sel); q != "" {
					offenders = append(offenders, rel+": "+q)
				}
			}
			if call, ok := n.(*ast.CallExpr); ok {
				if name := calleeName(call.Fun); configInstallers[name] {
					offenders = append(offenders, rel+": "+name)
				}
			}
			return true
		})
	})
	if scanned < 200 {
		t.Fatalf("scanned only %d production files; the walk is not reaching the module", scanned)
	}
	if len(offenders) > 0 {
		t.Errorf("a librarian configuration is built or installed outside its owner (%v):\n  %s\n"+
			"A second place that installs part of it is a second place that a reload has to "+
			"remember to repeat, and the last one was not remembered for six weeks.",
			judgeOwners, strings.Join(offenders, "\n  "))
	}
}

// TestNoCallerNilChecksAConstructorToAskIfItIsConfigured is the second half, and it is the
// shape §1 named: `judge := librarian.NewHTTPCrossEncoder(url, model); … judge != nil`
// (the constructor of the day; it is llm.NewRanker since 2026-09-07).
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
	defer testspan.Open(t, testspan.Assert, "TestNoCallerNilChecksAConstructorToAskIfItIsConfigured")()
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
					if !ok || i >= len(as.Lhs) {
						continue
					}
					q := qualifiedConstructor(call.Fun)
					if q == "" {
						continue
					}
					if id, ok := as.Lhs[i].(*ast.Ident); ok && id.Name != "_" {
						built[id.Name] = q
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
						if q := qualifiedConstructor(v.Fun); q != "" {
							offenders = append(offenders, rel+": "+q+"(...)")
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
// or a receiver: llm.NewClient, llm.NewRanker and s.SetRerankJudge all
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

// TestTheUIHasOneLibrarianCollaborator is the 2026-08-28 §5 answer, pinned on the source.
//
// internal/ui.Manager carried FIVE: a status checker, a reload closure, a base-URL closure,
// a classifier-status closure and a step-budget getter/setter, each nil-checked at its own
// handler and each wired separately at cmd/shoka. That is a subsystem that can be
// half-wired — three set and two nil — and a status card assembled from three sources that
// could describe different configurations. Two of the five were wired only when a chat loop
// had been built, which is how a chat-tool-off server lost its reload.
//
// The optional-collaborator shape itself is fine and is the manager's: networkInfoProvider
// is the same nil-checked field for the network subsystem. ONE field for one subsystem is
// that pattern; five is a subsystem the manager reassembles.
//
// Exactly one, so this fails in both directions: a second librarian field, and a rename that
// takes the last one out of view.
func TestTheUIHasOneLibrarianCollaborator(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheUIHasOneLibrarianCollaborator")()
	root := moduleRoot(t)
	path := filepath.Join(root, "internal", "ui", "manager.go")
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}

	var found bool
	var fields []string
	ast.Inspect(f, func(n ast.Node) bool {
		ts, ok := n.(*ast.TypeSpec)
		if !ok || ts.Name.Name != "Manager" {
			return true
		}
		st, ok := ts.Type.(*ast.StructType)
		if !ok {
			return true
		}
		found = true
		for _, fl := range st.Fields.List {
			for _, nm := range fl.Names {
				if aboutTheLibrarian(nm.Name, fl.Type) {
					fields = append(fields, nm.Name)
				}
			}
		}
		return false
	})
	if !found {
		t.Fatal("internal/ui.Manager was not found; this rule is asserting nothing")
	}
	if len(fields) != 1 {
		t.Errorf("internal/ui.Manager has %d librarian collaborators, want exactly 1: %v\n"+
			"The manager asks internal/libconfig.Owner, which holds the configuration and "+
			"answers with the whole card. Several fields is several things to wire, and the "+
			"two that were wired conditionally are how a chat-tool-off server lost its reload.",
			len(fields), fields)
	}
}

// aboutTheLibrarian reports whether a Manager field is part of the librarian surface: by
// name, or by carrying one of libstatus's view types.
func aboutTheLibrarian(name string, typ ast.Expr) bool {
	lower := strings.ToLower(name)
	for _, s := range []string{"librarian", "classifier", "maxsteps"} {
		if strings.Contains(lower, s) {
			return true
		}
	}
	carries := false
	ast.Inspect(typ, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && id.Name == "libstatus" {
			carries = true
		}
		return true
	})
	return carries
}

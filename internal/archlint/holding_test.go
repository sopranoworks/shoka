package archlint

// What exists is held. A background pass, a lock, a writer or an MCP tool added to the tree is
// found here from the tree itself, and the suite is red until it says how it is held, or is held:
//
//   - A pass is a `go` statement anywhere in the product, or a function of internal/storage that
//     goes over projects, namespaces or a tree. Each says `pass:` in a comment on it or above it:
//     `pass: held at STAGE` (a stage a held case stops it at), `pass: held by TEST`, or
//     `pass: none, REASON`. A stage the code announces (s.step) is one a held case names.
//   - A lock is a mutex, a keyedMutex or a lifecycle, as a field or a package variable. Each says
//     `lock-scope:` in its comment: `item`, `project`, or `namespace` or `store` followed by
//     `, held by TEST`, `, held at STAGE` or `, memory`. A lock that claims to cover memory only
//     is read: between taking it and releasing it, its holder calls nothing in `blockingCalls`
//     and neither sends nor receives on a channel.
//   - A writer is an exported method of the store that reaches its record in the write-ahead log.
//     Each is reached by a case of writers() (internal/tools: a write beside its project being
//     changed) or is called in unrecordedWriters() (internal/storage: a record the log refuses),
//     and a tool that reaches one has a case in writers() under its name.
//   - A tool is an mcp.AddTool of cmd/shoka. Every method of the store its handler reaches is
//     called by a call that is asked while something is held. A tool that reaches none says
//     `pass: none, REASON` above its registration.
//
//   - A wait says what it waits for (`waits:`): waits_test.go.
//
// Reach: the call graph is the static one, followed within one package from a handler or a
// method; a call through a func value or an interface of another package is not followed. The
// reading of a memory lock looks at the holder's own statements, not at what its calls call.
// Test harnesses (tools/, pkg/testspan, internal/agenttrial, internal/librariansrc/libbench)
// are no part of the product and are not read.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

const storagePath = "github.com/sopranoworks/shoka/internal/storage"

var notProduct = []string{"tools/", "pkg/testspan/", "internal/agenttrial/", "internal/librariansrc/libbench/"}

// parsed is every product source file, and every test file, of both modules.
type parsed struct {
	fset    *token.FileSet
	product map[string]*ast.File // by path from the repository root
	tests   map[string]*ast.File
}

func parseTree(t *testing.T) parsed {
	t.Helper()
	root := moduleRoot(t)
	p := parsed{fset: token.NewFileSet(), product: map[string]*ast.File{}, tests: map[string]*ast.File{}}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch n := d.Name(); {
			case path != root && strings.HasPrefix(n, "."), n == "node_modules", n == "packages",
				n == "web", n == "test_data", n == "testdata", n == "_to_delete":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		for _, skip := range notProduct {
			if strings.HasPrefix(rel, skip) {
				return nil
			}
		}
		f, err := parser.ParseFile(p.fset, path, nil, parser.ParseComments)
		if err != nil {
			return err
		}
		if strings.HasSuffix(rel, "_test.go") {
			p.tests[rel] = f
		} else {
			p.product[rel] = f
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.product) < 100 || len(p.tests) < 100 {
		t.Fatalf("read only %d product and %d test files: refusing to pass over nothing", len(p.product), len(p.tests))
	}
	return p
}

// heldRefs is what a marker may name: the stages held cases stop at, and the tests.
type heldRefs struct {
	stages map[string]bool
	tests  map[string]bool
}

// refsOf reads the stages the tests stop at and the tests there are. A stage is stopped at where
// a case names it (`stage: "x"`, or in its place in a case written without keys) or a hook
// compares with it; a test that merely announces one does not hold it.
func refsOf(p parsed) heldRefs {
	r := heldRefs{stages: map[string]bool{}, tests: map[string]bool{}}
	stageName := regexp.MustCompile(`^[a-z]+\.[a-z]+$`)
	stop := func(e ast.Expr) {
		if lit, ok := e.(*ast.BasicLit); ok && lit.Kind == token.STRING {
			if s, err := strconv.Unquote(lit.Value); err == nil && stageName.MatchString(s) {
				r.stages[s] = true
			}
		}
	}
	for _, f := range p.tests {
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && strings.HasPrefix(fd.Name.Name, "Test") {
				r.tests[fd.Name.Name] = true
			}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.KeyValueExpr:
				if key, ok := x.Key.(*ast.Ident); ok && key.Name == "stage" {
					stop(x.Value)
				}
			case *ast.CompositeLit:
				for _, el := range x.Elts {
					stop(el)
				}
			case *ast.BinaryExpr:
				if x.Op == token.EQL || x.Op == token.NEQ {
					stop(x.X)
					stop(x.Y)
				}
			case *ast.CaseClause:
				for _, e := range x.List {
					stop(e)
				}
			}
			return true
		})
	}
	return r
}

// markerAt is the text after `key:` in a comment group of the file that ends on the line of pos
// or the one above it.
func markerAt(p parsed, f *ast.File, pos token.Pos, key string) (string, bool) {
	line := p.fset.Position(pos).Line
	for _, g := range f.Comments {
		first, last := p.fset.Position(g.Pos()).Line, p.fset.Position(g.End()).Line
		if last == line-1 || first <= line && line <= last {
			if m, ok := markerIn(g, key); ok {
				return m, true
			}
		}
	}
	return "", false
}

func markerIn(g *ast.CommentGroup, key string) (string, bool) {
	if g == nil {
		return "", false
	}
	for _, c := range g.List {
		if _, after, ok := strings.Cut(c.Text, key+":"); ok {
			return strings.TrimSpace(after), true
		}
	}
	return "", false
}

// heldBy checks "held at X[, Y]" or "held by T[, U]".
func heldBy(refs heldRefs, claim string) error {
	known, rest := refs.stages, ""
	switch {
	case strings.HasPrefix(claim, "held at "):
		rest = strings.TrimPrefix(claim, "held at ")
	case strings.HasPrefix(claim, "held by "):
		known, rest = refs.tests, strings.TrimPrefix(claim, "held by ")
	default:
		return fmt.Errorf("%q is neither `held at STAGE` nor `held by TEST`", claim)
	}
	for _, name := range strings.Split(rest, ",") {
		if name = strings.TrimSpace(name); !known[name] {
			return fmt.Errorf("%q: no test holds or is %q", claim, name)
		}
	}
	return nil
}

func passClaim(refs heldRefs, claim string) error {
	if reason, ok := strings.CutPrefix(claim, "none, "); ok && reason != "" {
		return nil
	}
	return heldBy(refs, claim)
}

// goesOverMany are the calls by which a function of the store goes over projects, namespaces or
// a tree.
var goesOverMany = map[string]bool{
	"ListProjects": true, "ListAllProjects": true, "ListNamespaces": true,
	"filepath.Walk": true, "filepath.WalkDir": true, "Paths": true,
}

func TestEveryPassIsHeld(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEveryPassIsHeld")()
	p := parseTree(t)
	refs := refsOf(p)
	var wrong []string
	passes := 0
	judge := func(f *ast.File, pos token.Pos, what string) {
		passes++
		claim, ok := markerAt(p, f, pos, "pass")
		if !ok {
			wrong = append(wrong, fmt.Sprintf("%s: %s says nothing of how it is held (`pass:`)", p.fset.Position(pos), what))
			return
		}
		if err := passClaim(refs, claim); err != nil {
			wrong = append(wrong, fmt.Sprintf("%s: %v", p.fset.Position(pos), err))
		}
	}
	for path, f := range p.product {
		ast.Inspect(f, func(n ast.Node) bool {
			if g, ok := n.(*ast.GoStmt); ok {
				judge(f, g.Pos(), "a goroutine")
			}
			if call, ok := n.(*ast.CallExpr); ok {
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "step" && len(call.Args) > 0 {
					if lit, ok := call.Args[0].(*ast.BasicLit); ok {
						if s, _ := strconv.Unquote(lit.Value); !refs.stages[s] {
							wrong = append(wrong, fmt.Sprintf("%s: no held case stops at %q", p.fset.Position(call.Pos()), s))
						}
					}
				}
			}
			return true
		})
		if filepath.ToSlash(filepath.Dir(path)) != "internal/storage" {
			continue
		}
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil || goesOverMany[fd.Name.Name] {
				continue
			}
			over := ""
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				if call, ok := n.(*ast.CallExpr); ok {
					if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
						full := exprString(sel)
						if goesOverMany[sel.Sel.Name] || goesOverMany[full] {
							over = full
						}
					}
				}
				return true
			})
			if over == "" {
				continue
			}
			passes++
			claim, ok := markerIn(fd.Doc, "pass")
			if !ok {
				wrong = append(wrong, fmt.Sprintf("%s: %s goes over many (%s) and says nothing of how it is held (`pass:`)", p.fset.Position(fd.Pos()), fd.Name.Name, over))
			} else if err := passClaim(refs, claim); err != nil {
				wrong = append(wrong, fmt.Sprintf("%s: %v", p.fset.Position(fd.Pos()), err))
			}
		}
	}
	if passes < 20 {
		t.Fatalf("found only %d passes", passes)
	}
	report(t, wrong)
}

func exprString(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		return exprString(x.X) + "." + x.Sel.Name
	case *ast.StarExpr:
		return "*" + exprString(x.X)
	case *ast.ArrayType:
		return "[]" + exprString(x.Elt)
	case *ast.MapType:
		return "map[" + exprString(x.Key) + "]" + exprString(x.Value)
	case *ast.IndexExpr:
		return exprString(x.X)
	case *ast.CallExpr:
		return exprString(x.Fun) + "()"
	}
	return "?"
}

func isLockType(e ast.Expr) bool {
	s := exprString(e)
	return strings.Contains(s, "sync.Mutex") || strings.Contains(s, "sync.RWMutex") ||
		s == "keyedMutex" || s == "lifecycle"
}

// blockingCalls are what the holder of a lock that covers memory only does not call: the disk,
// a database, a repository, the network, and waits.
var blockingCalls = regexp.MustCompile(`^(os|io|bolt|git|http|net|exec)\.|^time\.Sleep$|^filepath\.Walk|\.(Update|View|Batch|Wait|Sync|Fsync|Do)$`)

func TestEveryLockSaysItsScope(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEveryLockSaysItsScope")()
	p := parseTree(t)
	refs := refsOf(p)
	var wrong []string
	locks := 0
	memory := map[string]map[string]bool{} // directory → names of memory-only locks
	judge := func(path string, pos token.Pos, name string, groups ...*ast.CommentGroup) {
		locks++
		claim, ok := "", false
		for _, g := range groups {
			if claim, ok = markerIn(g, "lock-scope"); ok {
				break
			}
		}
		at := fmt.Sprintf("%s: lock %s", p.fset.Position(pos), name)
		if !ok {
			wrong = append(wrong, at+" says nothing of its scope (`lock-scope:`)")
			return
		}
		scope, how, _ := strings.Cut(claim, ", ")
		switch scope {
		case "item", "project":
		case "namespace", "store":
			if how == "memory" {
				dir := filepath.ToSlash(filepath.Dir(path))
				if memory[dir] == nil {
					memory[dir] = map[string]bool{}
				}
				memory[dir][name] = true
			} else if err := heldBy(refs, how); err != nil {
				wrong = append(wrong, at+": "+err.Error())
			}
		default:
			wrong = append(wrong, fmt.Sprintf("%s: %q is no scope", at, scope))
		}
	}
	for path, f := range p.product {
		ast.Inspect(f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.StructType:
				for _, field := range x.Fields.List {
					if !isLockType(field.Type) || strings.HasPrefix(exprString(field.Type), "*") {
						continue
					}
					name := exprString(field.Type)
					if len(field.Names) > 0 {
						name = field.Names[0].Name
					}
					judge(path, field.Pos(), name, field.Doc, field.Comment)
				}
			case *ast.GenDecl:
				if x.Tok != token.VAR {
					return true
				}
				for _, spec := range x.Specs {
					v := spec.(*ast.ValueSpec)
					if v.Type != nil && isLockType(v.Type) {
						judge(path, v.Pos(), v.Names[0].Name, v.Doc, v.Comment, x.Doc)
					}
				}
			}
			return true
		})
	}
	if locks < 20 {
		t.Fatalf("found only %d locks", locks)
	}
	// A wait on a condition gives the lock up while it waits.
	conds := map[string]bool{}
	for _, f := range p.product {
		ast.Inspect(f, func(n ast.Node) bool {
			if field, ok := n.(*ast.Field); ok && exprString(field.Type) == "*sync.Cond" {
				for _, name := range field.Names {
					conds[name.Name+".Wait"] = true
				}
			}
			return true
		})
	}
	for path, f := range p.product {
		names := memory[filepath.ToSlash(filepath.Dir(path))]
		if names == nil {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			var body *ast.BlockStmt
			switch x := n.(type) {
			case *ast.BlockStmt:
				body = x
			case *ast.CaseClause:
				body = &ast.BlockStmt{List: x.Body}
			case *ast.CommClause:
				body = &ast.BlockStmt{List: x.Body}
			default:
				return true
			}
			for i, stmt := range body.List {
				name, ok := takes(stmt, names)
				if !ok {
					continue
				}
				for _, held := range body.List[i+1:] {
					if releases(held, name) {
						break
					}
					ast.Inspect(held, func(n ast.Node) bool {
						switch x := n.(type) {
						case *ast.FuncLit, *ast.GoStmt:
							return false // runs on its own, or later
						case *ast.SendStmt:
							if !inSelectWithDefault(held) {
								wrong = append(wrong, fmt.Sprintf("%s: sends on a channel holding %s, which covers memory only", p.fset.Position(x.Pos()), name))
							}
						case *ast.UnaryExpr:
							if x.Op == token.ARROW && !inSelectWithDefault(held) {
								wrong = append(wrong, fmt.Sprintf("%s: receives from a channel holding %s, which covers memory only", p.fset.Position(x.Pos()), name))
							}
						case *ast.CallExpr:
							if s := exprString(x.Fun); blockingCalls.MatchString(s) && !conds[lastTwo(s)] {
								wrong = append(wrong, fmt.Sprintf("%s: calls %s holding %s, which covers memory only", p.fset.Position(x.Pos()), s, name))
							}
						}
						return true
					})
				}
			}
			return true
		})
	}
	report(t, wrong)
}

// lastTwo is the last two parts of a selector.
func lastTwo(s string) string {
	parts := strings.Split(s, ".")
	return strings.Join(parts[max(0, len(parts)-2):], ".")
}

func inSelectWithDefault(s ast.Stmt) bool {
	sel, ok := s.(*ast.SelectStmt)
	if !ok {
		return false
	}
	for _, c := range sel.Body.List {
		if c.(*ast.CommClause).Comm == nil {
			return true
		}
	}
	return false
}

// takes says whether a statement takes one of the named locks, and which.
func takes(s ast.Stmt, names map[string]bool) (string, bool) {
	es, ok := s.(*ast.ExprStmt)
	if !ok {
		return "", false
	}
	call, ok := es.X.(*ast.CallExpr)
	if !ok {
		return "", false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || (sel.Sel.Name != "Lock" && sel.Sel.Name != "RLock") {
		return "", false
	}
	of := exprString(sel.X)
	last := of[strings.LastIndex(of, ".")+1:]
	return last, names[last]
}

func releases(s ast.Stmt, name string) bool {
	es, ok := s.(*ast.ExprStmt)
	if !ok {
		return false
	}
	call, ok := es.X.(*ast.CallExpr)
	if !ok {
		return false
	}
	of := exprString(call.Fun)
	return strings.HasSuffix(of, name+".Unlock") || strings.HasSuffix(of, name+".RUnlock")
}

// typed is a package of the tree, type-checked from its sources against the compiler's export
// data of what it imports.
type typed struct {
	files []*ast.File
	info  *types.Info
	pkg   *types.Package
}

func typeCheck(t *testing.T, fset *token.FileSet, dir string) typed {
	t.Helper()
	cmd := exec.Command("go", "list", "-export", "-deps", "-json=ImportPath,Export,Dir,GoFiles", "./"+dir)
	cmd.Dir = moduleRoot(t)
	var errOut bytes.Buffer
	cmd.Stderr = &errOut
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list %s: %v\n%s", dir, err, errOut.String())
	}
	type listed struct {
		ImportPath, Export, Dir string
		GoFiles                 []string
	}
	exports := map[string]string{}
	var self listed
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var l listed
		if err := dec.Decode(&l); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		exports[l.ImportPath] = l.Export
		self = l // -deps lists the package asked for last
	}
	var files []*ast.File
	for _, name := range self.GoFiles {
		f, err := parser.ParseFile(fset, filepath.Join(self.Dir, name), nil, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	info := &types.Info{Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{},
		Selections: map[*ast.SelectorExpr]*types.Selection{}}
	conf := types.Config{Importer: importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
		return os.Open(exports[path])
	})}
	pkg, err := conf.Check(self.ImportPath, fset, files, info)
	if err != nil {
		t.Fatalf("type-check %s: %v", dir, err)
	}
	return typed{files, info, pkg}
}

func (p typed) funcs() map[types.Object]*ast.FuncDecl {
	out := map[types.Object]*ast.FuncDecl{}
	for _, f := range p.files {
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Body != nil {
				out[p.info.Defs[fd.Name]] = fd
			}
		}
	}
	return out
}

// reached visits a function and every function of its package it refers to, and on.
func (p typed) reached(from types.Object, funcs map[types.Object]*ast.FuncDecl, intoGoroutines bool, visit func(ast.Node)) {
	seen := map[types.Object]bool{}
	var walk func(types.Object)
	walk = func(o types.Object) {
		fd := funcs[o]
		if fd == nil || seen[o] {
			return
		}
		seen[o] = true
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			if _, ok := n.(*ast.GoStmt); ok && !intoGoroutines {
				return false
			}
			visit(n)
			if id, ok := n.(*ast.Ident); ok {
				if used, ok := p.info.Uses[id].(*types.Func); ok && used.Pkg() == p.pkg {
					walk(used)
				}
			}
			return true
		})
	}
	walk(from)
}

// storeMethods are the exported methods of the store, and of them its writers: those that reach
// the record of a change in the write-ahead log.
func storeMethods(t *testing.T, fset *token.FileSet) (all, writers map[string]bool) {
	t.Helper()
	p := typeCheck(t, fset, "internal/storage")
	funcs := p.funcs()
	all, writers = map[string]bool{}, map[string]bool{}
	for o, fd := range funcs {
		if fd.Recv == nil || !fd.Name.IsExported() || exprString(fd.Recv.List[0].Type) != "*FSGitStorage" {
			continue
		}
		all[fd.Name.Name] = true
		// A write a goroutine makes is a pass's, not the call's.
		p.reached(o, funcs, false, func(n ast.Node) {
			if call, ok := n.(*ast.CallExpr); ok {
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "record" && p.info.Selections[sel] != nil {
					writers[fd.Name.Name] = true
				}
			}
		})
	}
	if len(all) < 40 || len(writers) < 5 {
		t.Fatalf("found %d methods and %d writers of the store", len(all), len(writers))
	}
	return all, writers
}

type tool struct {
	name    string
	reaches map[string]bool // methods of the store
	claim   string          // its `pass:` marker, if any
}

// theTools are the tools cmd/shoka registers, and the methods of the store each one's handler
// reaches.
func theTools(t *testing.T, p parsed, methods map[string]bool) []tool {
	t.Helper()
	pkg := typeCheck(t, p.fset, "internal/tools")
	funcs := pkg.funcs()
	byName := map[string]types.Object{}
	for o, fd := range funcs {
		if strings.HasSuffix(fd.Name.Name, "Handler") {
			byName[fd.Name.Name] = o
		}
	}
	main := p.product["cmd/shoka/main.go"]
	if main == nil {
		t.Fatal("cmd/shoka/main.go was not read")
	}
	var out []tool
	for path, f := range p.product {
		if !strings.HasPrefix(path, "cmd/shoka/") {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || exprString(call.Fun) != "mcp.AddTool" || len(call.Args) != 3 {
				return true
			}
			tl := tool{reaches: map[string]bool{}}
			ast.Inspect(call.Args[1], func(n ast.Node) bool {
				if kv, ok := n.(*ast.KeyValueExpr); ok && exprString(kv.Key) == "Name" {
					if lit, ok := kv.Value.(*ast.BasicLit); ok {
						tl.name, _ = strconv.Unquote(lit.Value)
					}
				}
				return true
			})
			if tl.name == "" {
				t.Fatalf("%s: a tool whose name is not written there", p.fset.Position(call.Pos()))
			}
			tl.claim, _ = markerAt(p, f, call.Pos(), "pass")
			handler := ""
			ast.Inspect(call.Args[2], func(n ast.Node) bool {
				if sel, ok := n.(*ast.SelectorExpr); ok && byName[sel.Sel.Name] != nil {
					handler = sel.Sel.Name
				}
				return true
			})
			if handler == "" {
				t.Fatalf("%s: no handler of internal/tools found for %s", p.fset.Position(call.Pos()), tl.name)
			}
			pkg.reached(byName[handler], funcs, true, func(n ast.Node) {
				sel, ok := n.(*ast.SelectorExpr)
				if !ok || !methods[sel.Sel.Name] {
					return
				}
				s := pkg.info.Selections[sel]
				if s == nil || s.Kind() != types.MethodVal {
					return
				}
				recv := s.Recv()
				if ptr, ok := recv.(*types.Pointer); ok {
					recv = ptr.Elem()
				}
				// The store, by its type or by an interface of it declared here or there.
				if named, ok := recv.(*types.Named); ok {
					from := named.Obj().Pkg()
					if from != nil && (from.Path() == storagePath || from == pkg.pkg && types.IsInterface(named)) {
						tl.reaches[sel.Sel.Name] = true
					}
				} else if types.IsInterface(recv) {
					tl.reaches[sel.Sel.Name] = true
				}
			})
			out = append(out, tl)
			return true
		})
	}
	if len(out) < 25 {
		t.Fatalf("found only %d tools", len(out))
	}
	return out
}

// calledIn are the methods called on a store in the nodes of the files that pick picks.
func calledIn(files map[string]*ast.File, dir string, pick func(ast.Node) []ast.Node) map[string]bool {
	out := map[string]bool{}
	for path, f := range files {
		if filepath.ToSlash(filepath.Dir(path)) != dir {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if n == nil {
				return false
			}
			for _, picked := range pick(n) {
				ast.Inspect(picked, func(n ast.Node) bool {
					if call, ok := n.(*ast.CallExpr); ok {
						if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
							if on := exprString(sel.X); on == "s" || on == "f.s" {
								out[sel.Sel.Name] = true
							}
						}
					}
					return true
				})
			}
			return true
		})
	}
	return out
}

// askedWhileHeld picks the `run` of a passCall: what a case asks while it holds something.
func askedWhileHeld(n ast.Node) []ast.Node {
	if kv, ok := n.(*ast.KeyValueExpr); ok && exprString(kv.Key) == "run" {
		return []ast.Node{kv.Value}
	}
	return nil
}

func TestEveryToolIsHeld(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEveryToolIsHeld")()
	p := parseTree(t)
	refs := refsOf(p)
	methods, _ := storeMethods(t, token.NewFileSet())
	held := calledIn(p.tests, "internal/storage", askedWhileHeld)
	var wrong []string
	for _, tl := range theTools(t, p, methods) {
		if len(tl.reaches) == 0 {
			if err := passClaim(refs, tl.claim); err != nil {
				wrong = append(wrong, fmt.Sprintf("%s reaches no method of the store and says nothing of how it is held (`pass:`): %v", tl.name, err))
			}
			continue
		}
		for m := range tl.reaches {
			if !held[m] {
				wrong = append(wrong, fmt.Sprintf("%s: the store's %s is asked by no held case", tl.name, m))
			}
		}
	}
	report(t, wrong)
}

func TestEveryWriterIsHeld(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEveryWriterIsHeld")()
	p := parseTree(t)
	methods, writers := storeMethods(t, token.NewFileSet())
	named := func(fn string) func(ast.Node) []ast.Node {
		return func(n ast.Node) []ast.Node {
			if fd, ok := n.(*ast.FuncDecl); ok && fd.Name.Name == fn {
				return []ast.Node{fd}
			}
			return nil
		}
	}
	refused := calledIn(p.tests, "internal/storage", named("unrecordedWriters"))
	// The cases of writers(): their names, each beginning with a tool's.
	cases := map[string]bool{}
	for path, f := range p.tests {
		if filepath.ToSlash(filepath.Dir(path)) != "internal/tools" {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if fd, ok := n.(*ast.FuncDecl); ok && fd.Name.Name == "writers" {
				ast.Inspect(fd, func(n ast.Node) bool {
					if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
						s, _ := strconv.Unquote(lit.Value)
						name, _, _ := strings.Cut(s, ",")
						cases[name] = true
					}
					return true
				})
			}
			return true
		})
	}
	var wrong []string
	byACase := map[string]bool{}
	for _, tl := range theTools(t, p, methods) {
		for m := range tl.reaches {
			if !writers[m] {
				continue
			}
			if !cases[tl.name] {
				wrong = append(wrong, fmt.Sprintf("%s writes (the store's %s) and writers() has no case under its name", tl.name, m))
				continue
			}
			byACase[m] = true
		}
	}
	for m := range writers {
		if !byACase[m] && !refused[m] {
			wrong = append(wrong, fmt.Sprintf("the store's %s writes and neither writers() reaches it nor unrecordedWriters() calls it", m))
		}
	}
	report(t, wrong)
}

func report(t *testing.T, wrong []string) {
	t.Helper()
	sort.Strings(wrong)
	for i, w := range wrong {
		if i == 0 || wrong[i-1] != w {
			t.Error(w)
		}
	}
}

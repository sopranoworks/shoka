package archlint

// What is waited for is said. A wait of the product is found here from the tree itself:
//
//   - a function that polls: a loop of it sleeps, or waits out a timer;
//   - a `.Wait()`: of a WaitGroup, a condition, a group or a session;
//   - a receive that stands alone, outside any loop and any select: a barrier.
//
// The function that holds one says `waits:` in a comment, in its doc or at the wait:
//
//   - `waits: own, WHAT`: what is waited for is the caller's own: its item, its project or the
//     projects it covers, or what it started itself.
//   - `waits: wide, WHAT; because REASON`: it is more than that: a whole log, queue or pool, or
//     other callers' work.
//
// `own` is refused where the tree shows otherwise: the wait counts the whole write-ahead log
// (`PendingCount`), or calls a function that waits wide. Every call of a function that waits
// wide, and every wait that counts the whole log, says `waits: wide, …; because …` at the call:
// that a store-wide wait is fine for one caller says nothing of the next.
//
// Reach: a function waits wide for its callers when its own doc or wait says so; that is not
// carried further up. A wide function is known by its name, within its package if it is not
// exported and across packages if it is, so it has a name of its own: not `Wait`. A worker's loop that
// receives its work is no wait of this kind and is not found, nor is a wait inside a `select`.

import (
	"fmt"
	"go/ast"
	"go/token"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

type waitSite struct {
	file *ast.File
	pos  token.Pos
	fn   *ast.FuncDecl
	what string
}

// waitsClaim is what follows `waits:` in a comment group, to the end of the group.
func waitsClaim(g *ast.CommentGroup) (string, bool) {
	if g == nil {
		return "", false
	}
	var text []string
	for _, c := range g.List {
		text = append(text, strings.TrimSpace(strings.TrimPrefix(c.Text, "//")))
	}
	_, after, ok := strings.Cut(strings.Join(text, " "), "waits: ")
	return strings.TrimSpace(after), ok
}

func waitsAt(p parsed, f *ast.File, pos token.Pos) (string, bool) {
	line := p.fset.Position(pos).Line
	for _, g := range f.Comments {
		first, last := p.fset.Position(g.Pos()).Line, p.fset.Position(g.End()).Line
		if last == line-1 || first <= line && line <= last {
			if c, ok := waitsClaim(g); ok {
				return c, true
			}
		}
	}
	return "", false
}

func parseClaim(claim string) (wide bool, err error) {
	kind, rest, _ := strings.Cut(claim, ", ")
	switch kind {
	case "own":
		if len(rest) < 8 {
			return false, fmt.Errorf("`waits: own` does not say what is waited for")
		}
		return false, nil
	case "wide":
		what, why, ok := strings.Cut(rest, "; because ")
		if !ok || len(what) < 8 || len(why) < 8 {
			return true, fmt.Errorf("`waits: wide, WHAT; because REASON` wants both, got %q", claim)
		}
		return true, nil
	}
	return false, fmt.Errorf("%q is neither `own, WHAT` nor `wide, WHAT; because REASON`", claim)
}

func isCall(n ast.Node, names ...string) bool {
	call, ok := n.(*ast.CallExpr)
	if !ok {
		return false
	}
	s := exprString(call.Fun)
	for _, name := range names {
		if s == name {
			return true
		}
	}
	return false
}

// polls says whether the loop sleeps or waits out a timer, itself and not in a function it makes.
func polls(body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		if isCall(n, "time.Sleep", "time.After") {
			found = true
		}
		return !found
	})
	return found
}

// waitSites are the waits written in one function.
func waitSites(f *ast.File, fd *ast.FuncDecl) []waitSite {
	var out []waitSite
	add := func(pos token.Pos, what string) { out = append(out, waitSite{f, pos, fd, what}) }
	var walk func(n ast.Node, inLoop bool)
	walk = func(n ast.Node, inLoop bool) {
		ast.Inspect(n, func(m ast.Node) bool {
			if m == n {
				return true
			}
			switch x := m.(type) {
			case *ast.ForStmt:
				if polls(x.Body) {
					add(x.Pos(), "a polling loop")
				}
				walk(x, true)
				return false
			case *ast.RangeStmt:
				walk(x, true)
				return false
			case *ast.SelectStmt:
				for _, c := range x.Body.List {
					for _, s := range c.(*ast.CommClause).Body {
						walk(&ast.BlockStmt{List: []ast.Stmt{s}}, inLoop)
					}
				}
				return false
			case *ast.CallExpr:
				if sel, ok := x.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Wait" && len(x.Args) == 0 {
					add(x.Pos(), exprString(sel)+"()")
				}
			case *ast.ExprStmt:
				if u, ok := x.X.(*ast.UnaryExpr); ok && u.Op == token.ARROW && !inLoop {
					add(x.Pos(), "a receive from "+exprString(u.X))
				}
			}
			return true
		})
	}
	if fd.Body != nil {
		walk(fd.Body, false)
	}
	return out
}

// countsTheLog says whether the node counts what the whole write-ahead log has pending.
func countsTheLog(n ast.Node) bool {
	found := false
	ast.Inspect(n, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "PendingCount" {
				found = true
			}
		}
		return !found
	})
	return found
}

// calledAs is what a call of a function of the file at path is known by.
func calledAs(path, name string) string {
	if ast.IsExported(name) {
		return name
	}
	return filepath.Dir(path) + "." + name
}

func TestEveryWaitSaysWhatItWaitsFor(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEveryWaitSaysWhatItWaitsFor")()
	p := parseTree(t)
	var wrong []string
	at := func(pos token.Pos, format string, args ...any) {
		wrong = append(wrong, fmt.Sprintf("%s: ", p.fset.Position(pos))+fmt.Sprintf(format, args...))
	}
	// First the waits themselves, and which functions wait wide.
	wide := map[string]bool{} // by calledAs of the function
	widen := func(s waitSite) {
		if s.fn.Name.Name == "Wait" {
			at(s.pos, "a function that waits wide needs a name of its own: a call of `Wait` cannot be told from another")
			return
		}
		wide[calledAs(p.fset.Position(s.pos).Filename, s.fn.Name.Name)] = true
	}
	sites := 0
	type claimed struct {
		site  waitSite
		claim string
	}
	var owns []claimed
	for _, f := range p.product {
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok {
				continue
			}
			for _, s := range waitSites(f, fd) {
				sites++
				claim, ok := waitsAt(p, f, s.pos)
				if !ok {
					claim, ok = waitsClaim(fd.Doc)
				}
				if !ok {
					at(s.pos, "%s in %s says nothing of what it waits for (`waits:`)", s.what, fd.Name.Name)
					continue
				}
				isWide, err := parseClaim(claim)
				if err != nil {
					at(s.pos, "%s: %v", fd.Name.Name, err)
					continue
				}
				if isWide {
					widen(s)
				} else {
					owns = append(owns, claimed{s, claim})
				}
			}
		}
	}
	if sites < 20 {
		t.Fatalf("found only %d waits", sites)
	}
	// A function that counts the whole log in a wait of its own waits wide, whatever it says.
	for _, o := range owns {
		if countsTheLog(o.site.fn) {
			at(o.site.pos, "%s says `waits: own` and counts the whole write-ahead log", o.site.fn.Name.Name)
			widen(o.site)
		}
	}
	// Then every call of what waits wide, and every wait handed the whole log.
	for _, f := range p.product {
		path := p.fset.Position(f.Pos()).Filename
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				name := ""
				switch fun := call.Fun.(type) {
				case *ast.Ident:
					name = fun.Name
				case *ast.SelectorExpr:
					name = fun.Sel.Name
				}
				why := ""
				switch {
				case wide[calledAs(path, name)]:
					why = name + ", which waits wide"
				case name == "waitCommitted" && countsTheLog(call):
					why = "waitCommitted on a count of the whole write-ahead log"
				default:
					return true
				}
				claim, ok := waitsAt(p, f, call.Pos())
				if !ok {
					at(call.Pos(), "%s calls %s, and does not say why here (`waits: wide, WHAT; because REASON`)", fd.Name.Name, why)
					return true
				}
				if isWide, err := parseClaim(claim); err != nil {
					at(call.Pos(), "%s: %v", fd.Name.Name, err)
				} else if !isWide {
					at(call.Pos(), "%s says `waits: own` and calls %s", fd.Name.Name, why)
				}
				return true
			})
		}
	}
	report(t, wrong)
}

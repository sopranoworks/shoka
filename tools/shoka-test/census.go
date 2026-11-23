//go:build devtool

package main

// `shoka-test census` — every place the tree waits on time, and every place it launches a
// process, with the enclosing function, WHERE ITS DURATION COMES FROM, and WHETHER ANYBODY
// EVER SAID WHY THE NUMBER IS THAT NUMBER.
//
// WHY IT IS A COMMAND AND NOT A PARAGRAPH IN A REPORT
//
// The question "where does a test run spend time it did not spend testing" was answered by
// hand twice in one week, in a scratchpad, and both answers were gone by the next session. A
// list in a report is a photograph of a tree that changes. This regenerates it.
//
// WHAT THE 2026-09-11 DIRECTIVE ADDED, AND WHY
//
// The first census counted 450 non-diagnostic wait sites, of which 269 were five seconds or
// longer, 111 a minute or longer, 60 whose duration the source did not state — and ZERO
// carrying a derivation. Two of them were reached routinely and cost a named test five
// seconds every time a connection did not go idle. A number nobody can audit is a number
// nobody notices when it fires, so the census now reports two things it could not before.
//
//  1. WHERE THE DURATION COMES FROM. `go/ast` alone reads `5 * time.Second` and gives up on
//     `sleepCtx(ctx, d)` or `WaitForWAL(walDrainCeiling)`. Sixty sites were unreadable for
//     that reason alone. The census now resolves an identifier through the function's own
//     body, the file, and the whole package — so a constant one level away is resolved, and
//     a duration that genuinely arrives as a parameter or a config field is REPORTED AS
//     THAT, which is an auditable answer rather than a `?`.
//
//  2. WHETHER THE SITE IS CLASSIFIED. A site is DERIVED when its number follows from
//     something measurable and the derivation is written beside it; CONFIGURED when an
//     operator chooses it and the default in code is argued. Anything else is UNCLASSIFIED,
//     which is a FAILING STATE and not a default — see
//     TestEveryWaitInTheTreeIsDerivedOrConfigured.
//
// The marker is a word in a comment, because the derivation has to be readable by whoever is
// reading the number, and the only thing guaranteed to be next to the number is a comment.

import (
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Classification of one wait site. REMOVED is not a value here: a site that was removed is
// not in the tree and so is not in the census. It is a classification the WORK has, not one a
// surviving line of source can carry.
const (
	classDerived      = "DERIVED"
	classConfigured   = "CONFIGURED"
	classUnclassified = "UNCLASSIFIED"
)

// derivationMarker is what a comment has to contain to classify the site it sits beside. It
// is uppercase and word-bounded on purpose: `derived from` in ordinary prose is not a claim
// that this number was derived, and a marker that ordinary prose can trip is a marker that
// certifies nothing.
var derivationMarker = regexp.MustCompile(`\b(DERIVED|CONFIGURED)\b`)

// markerLookback is how many lines above a call the census will read for a marker. It is
// DERIVED from the shape of the thing being looked for rather than chosen: a derivation is
// written as the comment block introducing the statement, and gofmt puts that block
// immediately above it with no blank line between. The scan therefore stops at the first
// non-comment, non-blank line and this is only the cap that keeps a runaway file cheap.
const markerLookback = 40

type censusRow struct {
	File     string        `json:"file"`
	Line     int           `json:"line"`
	Func     string        `json:"func"`
	Class    string        `json:"class"` // wait | launch
	Call     string        `json:"call"`
	Duration time.Duration `json:"duration_ns"`
	HasDur   bool          `json:"has_duration"`
	// Source says where the duration came from: "literal", "const NAME", "var NAME",
	// "local NAME", "param NAME", "field EXPR", or "computed" when nothing resolved it.
	Source string `json:"source"`
	// Verdict is DERIVED, CONFIGURED or UNCLASSIFIED, and Because quotes the first line of
	// the comment that said so.
	Verdict string `json:"verdict"`
	Because string `json:"because"`
	Test    bool   `json:"in_test_file"`
	Diag    bool   `json:"in_diag_file"`
}

func runCensus(argv []string, stdout, stderr *os.File) int {
	fs_ := flag.NewFlagSet("census", flag.ContinueOnError)
	fs_.SetOutput(stderr)
	var (
		minDur       time.Duration
		class        string
		jsonOut      bool
		skipDiag     bool
		unclassified bool
		coverage     bool
	)
	fs_.DurationVar(&minDur, "min", 0, "only sites whose duration can be read and is at least this")
	fs_.StringVar(&class, "class", "", "wait | launch (default: both)")
	fs_.BoolVar(&jsonOut, "json", false, "machine-readable")
	fs_.BoolVar(&skipDiag, "no-diag", false, "leave out *_diag_test.go, which no scope runs by default")
	fs_.BoolVar(&unclassified, "unclassified", false, "only the sites nobody has classified")
	fs_.BoolVar(&coverage, "coverage", false, "the counts, which are what §2 of the directive asks for")
	if err := fs_.Parse(argv); err != nil {
		return 2
	}
	root, err := repoRoot()
	if err != nil {
		fmt.Fprintf(stderr, "shoka-test census: %v\n", err)
		return 3
	}
	rows, err := census(root)
	if err != nil {
		fmt.Fprintf(stderr, "shoka-test census: %v\n", err)
		return 3
	}
	var keep []censusRow
	for _, r := range rows {
		if class != "" && r.Class != class {
			continue
		}
		if skipDiag && r.Diag {
			continue
		}
		if minDur > 0 && (!r.HasDur || r.Duration < minDur) {
			continue
		}
		if unclassified && r.Verdict != classUnclassified {
			continue
		}
		keep = append(keep, r)
	}
	sort.Slice(keep, func(i, j int) bool {
		if keep[i].Duration != keep[j].Duration {
			return keep[i].Duration > keep[j].Duration
		}
		if keep[i].File != keep[j].File {
			return keep[i].File < keep[j].File
		}
		return keep[i].Line < keep[j].Line
	})
	if jsonOut {
		fmt.Fprintln(stdout, jsonOrEmpty(keep))
		return 0
	}
	if coverage {
		printCensusCoverage(stdout, keep)
		return 0
	}
	printCensus(stdout, keep)
	return 0
}

func printCensus(w io.Writer, rows []censusRow) {
	var waits, launches int
	for _, r := range rows {
		if r.Class == "launch" {
			launches++
		} else {
			waits++
		}
	}
	fmt.Fprintf(w, "%d sites: %d wait on time, %d launch a process\n\n", len(rows), waits, launches)
	for _, r := range rows {
		d := "?"
		if r.HasDur {
			d = r.Duration.String()
		}
		fmt.Fprintf(w, "%-10s %10s  %-12s  %s:%d  %s\n              from %s%s\n",
			r.Class, d, r.Verdict, r.File, r.Line, r.Func, r.Source, because(r))
	}
}

func because(r censusRow) string {
	if r.Because == "" {
		return ""
	}
	return "  — " + r.Because
}

// printCensusCoverage is §2's deliverable: the classification as a NUMBER, with the
// unclassified named rather than counted, because a count of things nobody looked at is a
// thing nobody looks at.
func printCensusCoverage(w io.Writer, rows []censusRow) {
	var derived, configured, unclassified, launches int
	byPkg := map[string]int{}
	for _, r := range rows {
		// A LAUNCH is not a wait and this classification does not apply to it. What a
		// launch needs is a bound, not a derivation, and every one of them was audited on
		// 2026-09-11 (reports/2026-09-11-the-orchestrator-measures.md §6). Counting them
		// here as unclassified would report a hole that is not one.
		if r.Class == "launch" {
			launches++
			continue
		}
		switch r.Verdict {
		case classDerived:
			derived++
		case classConfigured:
			configured++
		default:
			unclassified++
			byPkg[filepath.Dir(r.File)]++
		}
	}
	fmt.Fprintf(w, "%d wait sites\n", len(rows)-launches)
	fmt.Fprintf(w, "  %5d DERIVED       the number follows from something measurable, said beside it\n", derived)
	fmt.Fprintf(w, "  %5d CONFIGURED    an operator's choice, with a key and an argued default\n", configured)
	fmt.Fprintf(w, "  %5d UNCLASSIFIED  nobody has said where the number came from\n", unclassified)
	if launches > 0 {
		fmt.Fprintf(w, "%5d launch sites, which this classification does not apply to\n", launches)
	}
	if unclassified == 0 {
		return
	}
	fmt.Fprintln(w, "\nunclassified, by directory:")
	dirs := make([]string, 0, len(byPkg))
	for d := range byPkg {
		dirs = append(dirs, d)
	}
	sort.Slice(dirs, func(i, j int) bool {
		if byPkg[dirs[i]] != byPkg[dirs[j]] {
			return byPkg[dirs[i]] > byPkg[dirs[j]]
		}
		return dirs[i] < dirs[j]
	})
	for _, d := range dirs {
		fmt.Fprintf(w, "  %5d  %s\n", byPkg[d], d)
	}
}

// waitCalls are the constructs that BLOCK or set a deadline. A duration held in a struct
// field or passed as a plain argument is not one of these: what is being counted is a place
// the tree decides to wait, not every place a Duration is spelled.
var waitCalls = map[string]bool{
	"time.Sleep": true, "time.After": true, "time.NewTimer": true, "time.NewTicker": true,
	"time.Tick": true, "time.AfterFunc": true,
	"context.WithTimeout": true, "context.WithDeadline": true,
	"net.DialTimeout": true,
}

var launchCalls = map[string]bool{
	"exec.Command": true, "exec.CommandContext": true,
}

// censusDir is one directory's worth of parsed Go, which is the unit resolution needs: a
// constant is declared once per PACKAGE and used from any file in it, so a per-file parse
// cannot resolve `walDrainCeiling` and a per-directory one can.
type censusDir struct {
	fset  *token.FileSet
	files map[string]*ast.File // absolute path -> parsed
	decls map[string]declInfo  // package-level const/var name -> its value and doc
	// global is every OTHER package's exported declarations, keyed "pkgname.Name". A
	// constant that crosses a package boundary — storage.WALDrainCeiling is the one this
	// tree leans on — is still a constant with a derivation on it, and a census that
	// could not follow it would report sixty resolved sites as unresolved.
	global map[string]declInfo
}

type declInfo struct {
	kind string // "const" | "var"
	val  ast.Expr
	doc  string
}

func census(root string) ([]censusRow, error) {
	dirs := map[string][]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", ".claude", "web", "test_data", "build":
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(p, ".go") {
			dirs[filepath.Dir(p)] = append(dirs[filepath.Dir(p)], p)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	var rows []censusRow
	keys := make([]string, 0, len(dirs))
	for k := range dirs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parsed := make(map[string]*censusDir, len(keys))
	global := map[string]declInfo{}
	for _, dir := range keys {
		cd := parseDir(dirs[dir])
		parsed[dir] = cd
		for _, f := range cd.files {
			pkg := f.Name.Name
			for n, d := range cd.decls {
				if n != "" && ast.IsExported(n) {
					global[pkg+"."+n] = d
				}
			}
			break
		}
	}
	for _, dir := range keys {
		cd := parsed[dir]
		cd.global = global
		for _, path := range dirs[dir] {
			f := cd.files[path]
			if f == nil {
				continue
			}
			rel, _ := filepath.Rel(root, path)
			rows = append(rows, censusFile(cd, f, path, rel)...)
		}
	}
	return rows, nil
}

func parseDir(paths []string) *censusDir {
	cd := &censusDir{fset: token.NewFileSet(), files: map[string]*ast.File{}, decls: map[string]declInfo{}}
	for _, p := range paths {
		f, err := parser.ParseFile(cd.fset, p, nil, parser.ParseComments)
		if err != nil {
			continue
		}
		cd.files[p] = f
	}
	for _, f := range cd.files {
		for _, d := range f.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok || (gd.Tok != token.CONST && gd.Tok != token.VAR) {
				continue
			}
			kind := "const"
			if gd.Tok == token.VAR {
				kind = "var"
			}
			for _, spec := range gd.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				doc := textOf(gd.Doc) + textOf(vs.Doc) + textOf(vs.Comment)
				for i, n := range vs.Names {
					var val ast.Expr
					if i < len(vs.Values) {
						val = vs.Values[i]
					}
					cd.decls[n.Name] = declInfo{kind: kind, val: val, doc: doc}
				}
			}
		}
	}
	return cd
}

func textOf(g *ast.CommentGroup) string {
	if g == nil {
		return ""
	}
	return g.Text() + "\n"
}

// censusFile walks one file, and for every wait or launch call records the row, resolving
// the duration and looking for the marker that classifies it.
func censusFile(cd *censusDir, f *ast.File, path, rel string) []censusRow {
	src, _ := os.ReadFile(path)
	lines := strings.Split(string(src), "\n")
	isTest := strings.HasSuffix(rel, "_test.go")
	isDiag := strings.HasSuffix(rel, "_diag_test.go")
	fileDoc := leadingComments(f, cd.fset)

	var rows []censusRow
	// fnStack tracks the enclosing function declaration so a parameter or a local
	// assignment can be resolved in the scope that actually holds it.
	var fname string
	var fn *ast.FuncDecl
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncDecl:
			fn = x
			fname = x.Name.Name
			if x.Recv != nil && len(x.Recv.List) > 0 {
				fname = recvName(x.Recv.List[0].Type) + "." + fname
			}
		case *ast.CallExpr:
			name := selectorName(x.Fun)
			class := ""
			switch {
			case waitCalls[name]:
				class = "wait"
			case launchCalls[name]:
				class = "launch"
			case strings.HasSuffix(name, ".WaitForWAL") || strings.HasSuffix(name, ".awaitSubmissions"):
				class = "wait"
			default:
				return true
			}
			pos := cd.fset.Position(x.Pos())
			row := censusRow{File: rel, Line: pos.Line, Func: fname, Class: class, Call: name,
				Source: "none", Test: isTest, Diag: isDiag}
			// The FIRST argument that reads as a duration wins, and an argument that
			// resolves to nothing better than "computed" does not get to stand in for a
			// later one that says "param d": `context.WithTimeout(ctx, d)` would
			// otherwise be reported as computed, which is the `?` this was built to end.
			for _, a := range x.Args {
				d, src, ok := resolveDuration(cd, fn, a, 0)
				if ok {
					row.Duration, row.HasDur, row.Source = d, true, src
					break
				}
				if src != "" && src != "computed" && (row.Source == "none" || row.Source == "computed") {
					row.Source = src
				} else if src != "" && row.Source == "none" {
					row.Source = src
				}
			}
			row.Verdict, row.Because = classify(cd, fn, x, lines, pos.Line, fileDoc)
			rows = append(rows, row)
		}
		return true
	})
	return rows
}

// classify looks for the marker in the three places a derivation can honestly live, nearest
// first: the lines immediately above the call, the doc comment of the declaration the
// duration resolves to, and the enclosing function's own doc comment. A function whose doc
// comment derives its one number covers every wait inside it, which is what makes a helper
// like sleepCtx classifiable at all.
func classify(cd *censusDir, fn *ast.FuncDecl, call *ast.CallExpr, lines []string, line int, fileDoc string) (string, string) {
	if v, why := markerAbove(lines, line); v != "" {
		return v, why
	}
	for _, a := range call.Args {
		if sel, ok := a.(*ast.SelectorExpr); ok {
			if d, ok := cd.global[exprString(sel)]; ok {
				if v, why := markerIn(d.doc); v != "" {
					return v, why
				}
			}
		}
		for _, id := range identsIn(a) {
			if d, ok := cd.decls[id]; ok {
				if v, why := markerIn(d.doc); v != "" {
					return v, why
				}
			}
		}
	}
	if fn != nil {
		if v, why := markerIn(textOf(fn.Doc)); v != "" {
			return v, why
		}
	}
	// Last, the file's own leading comment. A file whose waits are all one number for one
	// reason should say so once at the top rather than repeat itself at every site, and the
	// reader of any of those sites is one keystroke from it. A file that needs TWO reasons
	// says both there or says them at the sites; nothing here decides that for it.
	if v, why := markerIn(fileDoc); v != "" {
		return v, why
	}
	return classUnclassified, ""
}

// markerAbove reads upward from the call's own line through the comment block that
// introduces it — and through the line itself, for a trailing `// DERIVED: …`. It stops at
// the first line that is neither a comment nor blank, because past that the comment belongs
// to something else.
func markerAbove(lines []string, line int) (string, string) {
	if line-1 < len(lines) {
		if v, why := markerIn(trailingComment(lines[line-1])); v != "" {
			return v, why
		}
	}
	var block []string
	for i := line - 2; i >= 0 && i > line-2-markerLookback; i-- {
		t := strings.TrimSpace(lines[i])
		if t == "" {
			if len(block) > 0 {
				break
			}
			continue
		}
		if !strings.HasPrefix(t, "//") {
			break
		}
		block = append([]string{strings.TrimSpace(strings.TrimPrefix(t, "//"))}, block...)
	}
	return markerIn(strings.Join(block, "\n"))
}

func trailingComment(l string) string {
	if i := strings.Index(l, "//"); i >= 0 {
		return l[i+2:]
	}
	return ""
}

// markerIn returns the classification a comment carries and the sentence that carries it.
func markerIn(text string) (string, string) {
	m := derivationMarker.FindStringIndex(text)
	if m == nil {
		return "", ""
	}
	verdict := text[m[0]:m[1]]
	// Quote from the marker to the end of its line, which is where the claim is made.
	rest := text[m[0]:]
	if i := strings.IndexByte(rest, '\n'); i >= 0 {
		rest = rest[:i]
	}
	return verdict, strings.TrimSpace(rest)
}

func identsIn(e ast.Expr) []string {
	var out []string
	ast.Inspect(e, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok {
			out = append(out, id.Name)
		}
		return true
	})
	return out
}

func recvName(e ast.Expr) string {
	switch t := e.(type) {
	case *ast.StarExpr:
		return recvName(t.X)
	case *ast.Ident:
		return t.Name
	}
	return "?"
}

func selectorName(e ast.Expr) string {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	if id, ok := sel.X.(*ast.Ident); ok {
		return id.Name + "." + sel.Sel.Name
	}
	return "." + sel.Sel.Name
}

// resolveDuration reads the duration an expression states, following an identifier through
// the enclosing function and then the package. The second return says WHERE the number came
// from, and it is returned even when the value could not be resolved — "param d" is an
// auditable answer and `?` is not.
//
// depth bounds the following, because a constant may be written in terms of another and a
// cycle in a var block would otherwise loop. Three levels is what the tree actually uses
// (a site names a constant, which is a multiple of another constant, which is a literal).
func resolveDuration(cd *censusDir, fn *ast.FuncDecl, e ast.Expr, depth int) (time.Duration, string, bool) {
	if depth > 3 {
		return 0, "computed", false
	}
	switch x := e.(type) {
	case *ast.SelectorExpr:
		if u, ok := unitOf(x); ok {
			return u, "literal", true
		}
		if d, ok := cd.global[exprString(x)]; ok && d.val != nil {
			if v, _, ok := resolveDuration(cd, nil, d.val, depth+1); ok {
				return v, d.kind + " " + exprString(x), true
			}
			return 0, d.kind + " " + exprString(x), false
		}
		// A struct field (cfg.Server.ShutdownGrace), or a constant in a package this
		// census does not read. Saying which it is IS the answer; `?` was not.
		return 0, "field " + exprString(x), false
	case *ast.CallExpr:
		// time.Duration(n), Duration(n).Std(), cfg.X.Std() — follow the one argument or
		// the receiver, whichever carries the duration.
		if len(x.Args) == 1 {
			if d, src, ok := resolveDuration(cd, fn, x.Args[0], depth+1); ok {
				return d, src, true
			}
		}
		if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
			return resolveDuration(cd, fn, sel.X, depth+1)
		}
		return 0, "computed", false
	case *ast.BasicLit:
		if x.Kind == token.INT {
			// A bare integer is a Duration only where one is expected; the caller only
			// asks about arguments to wait calls, so a nanosecond count it is.
			if n, err := strconv.ParseInt(strings.ReplaceAll(x.Value, "_", ""), 0, 64); err == nil && n > 1000 {
				return time.Duration(n), "literal", true
			}
		}
		return 0, "", false
	case *ast.BinaryExpr:
		if x.Op != token.MUL {
			return 0, "computed", false
		}
		if n, ok := intOf(x.X); ok {
			if u, src, ok := resolveDuration(cd, fn, x.Y, depth+1); ok {
				return time.Duration(n) * u, src, true
			}
		}
		if n, ok := intOf(x.Y); ok {
			if u, src, ok := resolveDuration(cd, fn, x.X, depth+1); ok {
				return time.Duration(n) * u, src, true
			}
		}
		return 0, "computed", false
	case *ast.Ident:
		if fn != nil {
			if isParam(fn, x.Name) {
				return 0, "param " + x.Name, false
			}
			if v := localValue(fn, x.Name); v != nil {
				if d, _, ok := resolveDuration(cd, fn, v, depth+1); ok {
					return d, "local " + x.Name, true
				}
				return 0, "local " + x.Name, false
			}
		}
		if d, ok := cd.decls[x.Name]; ok && d.val != nil {
			if v, _, ok := resolveDuration(cd, fn, d.val, depth+1); ok {
				return v, d.kind + " " + x.Name, true
			}
			return 0, d.kind + " " + x.Name, false
		}
		return 0, "computed", false
	}
	return 0, "computed", false
}

func isParam(fn *ast.FuncDecl, name string) bool {
	if fn.Type.Params == nil {
		return false
	}
	for _, fl := range fn.Type.Params.List {
		for _, n := range fl.Names {
			if n.Name == name {
				return true
			}
		}
	}
	return false
}

// localValue finds the last value assigned to name by a `:=` or `var` inside fn. The LAST
// one is deliberate: a duration that is reassigned is not a number the reader can trust to be
// the one at the call, and reporting the later assignment is the less flattering answer.
func localValue(fn *ast.FuncDecl, name string) ast.Expr {
	var out ast.Expr
	ast.Inspect(fn, func(n ast.Node) bool {
		switch a := n.(type) {
		case *ast.AssignStmt:
			for i, lhs := range a.Lhs {
				if id, ok := lhs.(*ast.Ident); ok && id.Name == name && i < len(a.Rhs) {
					out = a.Rhs[i]
				}
			}
		case *ast.ValueSpec:
			for i, id := range a.Names {
				if id.Name == name && i < len(a.Values) {
					out = a.Values[i]
				}
			}
		}
		return true
	})
	return out
}

func exprString(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		return exprString(x.X) + "." + x.Sel.Name
	case *ast.CallExpr:
		return exprString(x.Fun) + "()"
	case *ast.IndexExpr:
		return exprString(x.X) + "[…]"
	}
	return "?"
}

func unitOf(s *ast.SelectorExpr) (time.Duration, bool) {
	id, ok := s.X.(*ast.Ident)
	if !ok || id.Name != "time" {
		return 0, false
	}
	switch s.Sel.Name {
	case "Nanosecond":
		return time.Nanosecond, true
	case "Microsecond":
		return time.Microsecond, true
	case "Millisecond":
		return time.Millisecond, true
	case "Second":
		return time.Second, true
	case "Minute":
		return time.Minute, true
	case "Hour":
		return time.Hour, true
	}
	return 0, false
}

func intOf(e ast.Expr) (int64, bool) {
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.INT {
		return 0, false
	}
	n, err := strconv.ParseInt(strings.ReplaceAll(lit.Value, "_", ""), 0, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}

// leadingComments is every comment before the first declaration of a file: the package doc
// and the block that follows the package clause, which is where this tree puts a file's
// reasoning. It deliberately stops at the first declaration, so a derivation written for one
// function cannot be read as covering the whole file.
func leadingComments(f *ast.File, fset *token.FileSet) string {
	limit := token.Pos(1 << 30)
	if len(f.Decls) > 0 {
		limit = f.Decls[0].Pos()
	}
	var b strings.Builder
	for _, g := range f.Comments {
		if g.Pos() >= limit {
			break
		}
		b.WriteString(g.Text())
		b.WriteByte('\n')
	}
	return b.String()
}

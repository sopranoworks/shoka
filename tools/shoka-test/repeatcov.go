//go:build devtool

package main

// WHICH TESTS MAY BE REPEATED IN PLACE, AND WHO SAID SO.
//
// manifest/always-run.md §2 asks for `-race -count=30` over the packages a change touched.
// What that catches is a flake, and a flake has two homes: one INSIDE a process — an ordering
// between goroutines, a map iteration, a structure two goroutines touch — and one that only
// happens ONCE PER PROCESS — TestMain, init(), a lazily built singleton, the state a first
// run leaves on disk. Repeating a block reaches the first and cannot reach the second;
// repeating the process reaches both but pays the package's whole preparation every time,
// which the 2026-09-11 measurement says is 297 ms of process start for units whose asserted
// work is under two milliseconds.
//
// So the orchestrator repeats the core where a test says it may and the process where no test
// said anything. THE ORCHESTRATOR CANNOT DECIDE WHICH: a test that starts a server, builds an
// index or writes to disk leaves state behind, so its second iteration runs against the
// first's leavings and is not the same trial. The test declares, through pkg/testspan, and
// the default is NOT REPEATABLE.
//
// THIS FILE IS THE CHECK THAT NOBODY SKIPPED THE QUESTION. §2 of the repetition directive
// asks for a SET and not an example: every test of every package that holds concurrent code
// is declared or is named as not repeatable with its reason, and zero are left unexamined. So
// the set is derived from the code — a package whose non-test sources hold a goroutine, a
// channel or a mutex — every one of its tests is classified, and a test that falls through
// every rule is reported as UNEXAMINED, which is a failing state and not a default.

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// concurrentCode is what makes a package part of the set: a goroutine, a channel, a mutex or
// an atomic in the code UNDER TEST. It is deliberately generous — a package that merely
// mentions one is in the set and its tests get examined, because the cost of examining a
// package that turns out to be sequential is a line in a table and the cost of missing one is
// a flake nothing can catch.
var concurrentCode = regexp.MustCompile(
	`\bgo func\b|\bgo [A-Za-z_][A-Za-z0-9_.]*\(|\bchan\b|\bsync\.(?:Mutex|RWMutex|WaitGroup|Once|Map|Cond|Pool)\b|\batomic\.[A-Z]|\berrgroup\b`)

// declaresCore is the declaration itself: a test that calls testspan.Repeatable has said its
// core may be run again in the same process. Nothing else counts as saying it.
var declaresCore = regexp.MustCompile(`\btestspan\.Repeatable\(`)

// stateRules are the evidence that a test's block is a DEPOSIT and not a derivation, in the
// order they are looked for; the first match is the reason reported. Every one of them is a
// thing whose second iteration would run against the first's leavings.
var stateRules = []struct {
	re  *regexp.Regexp
	why string
}{
	{regexp.MustCompile(`\b(?:t|tb)\.TempDir\(`), "makes a directory and writes into it"},
	{regexp.MustCompile(`\bos\.(?:MkdirTemp|WriteFile|Create|Remove|RemoveAll|Rename|Mkdir|MkdirAll|Truncate|OpenFile)\(`), "writes to disk"},
	{regexp.MustCompile(`\b(?:t|tb)\.Setenv\(|\bos\.Setenv\(`), "sets a process-global environment variable"},
	{regexp.MustCompile(`\bhttptest\.New`), "starts a server"},
	{regexp.MustCompile(`\bexec\.Command`), "launches a process"},
	{regexp.MustCompile(`\bnet\.Listen\(`), "binds a port"},
	{regexp.MustCompile(`\bgo func\b|\bgo [a-z][A-Za-z0-9_.]*\(`), "starts a goroutine that outlives the block"},
	{regexp.MustCompile(`\b(?:t|tb)\.Cleanup\(`), "registers a cleanup that runs once, after the last iteration"},
	{regexp.MustCompile(`\btestspan\.Open\((?:t|tb), testspan\.(?:Fixture|Launch|Teardown)`), "names its own fixture, launch or teardown"},
	{regexp.MustCompile(`(?m)^\s+defer\b`), "defers work to the end of the function, after the last iteration"},
}

// mechanicalSpan is the line the instrumentation directive put at the top of every test. It
// is stripped before a body is examined: it is a `defer`, and letting it match the defer rule
// would classify all 2,444 tests as not repeatable for a reason that is the apparatus's and
// not the test's.
var mechanicalSpan = regexp.MustCompile(`(?m)^\s*defer testspan\.Open\((?:t|tb), testspan\.Assert[^\n]*\n`)

// callName finds the identifiers a body calls, which is how a rule reaches one level down
// into a package's own helpers: newTestStore(t) is where the t.TempDir usually is.
var callName = regexp.MustCompile(`\b([A-Za-z_][A-Za-z0-9_]*)\(`)

// Classification of one test.
const (
	classDeclared = "declared"   // the test says its core may be repeated in place
	classState    = "state"      // evidence in the code that it may not
	classNoReach  = "no-reach"   // its block reaches no concurrent code, so repeating it catches nothing
	classNamed    = "named"      // no rule fired and a person named it, with a reason, below
	classOpen     = "unexamined" // nobody looked. THIS IS A FAILING STATE.
)

// TestCov is one test's answer.
type TestCov struct {
	Package string
	Test    string
	Class   string
	Reason  string
}

// PkgCov is one concurrent package's answer.
type PkgCov struct {
	ImportPath string
	Dir        string
	Tests      []TestCov
}

// notRepeatable names the tests that no rule classified and that a person then examined, with
// the reason. It is the escape hatch §2 allows — "declared or named as not repeatable with
// its reason" — and it is deliberately a table in the tree rather than a line in a report: a
// test that enters this set silently is what "zero left unexamined" exists to prevent.
//
// The key is the package's directory relative to the repository root, a dot, and the test's
// name.
var notRepeatable = map[string]string{
	"pkg/librarian/llm.TestDecide_OnlyTheDecisionWireAnswersADecision": "NewRanker resizes and re-keys the process-wide " +
		"ranking pool (rankingPool.setConsumers and builtFor) and never retires the ranker it built, so a second iteration " +
		"runs against the first's pool configuration and not against a fresh one",
}

// repeatCoverage classifies every test of every package in the concurrent set.
func repeatCoverage(e *Env) ([]PkgCov, error) {
	var imports []string
	imports = append(imports, e.RootPkgs...)
	imports = append(imports, e.PkgPkgs...)
	sort.Strings(imports)
	var out []PkgCov
	for _, imp := range imports {
		dir := filepath.Join(e.Root, importToDir(imp))
		cov, err := coverPackage(imp, dir, e.Root)
		if err != nil {
			return nil, err
		}
		if cov != nil {
			out = append(out, *cov)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no package in either module holds concurrent code, which cannot be true of this " +
			"repository: the derivation in repeatcov.go is broken and is refusing rather than reporting a clean tree")
	}
	return out, nil
}

// coverPackage returns nil for a package that is not in the set: no concurrent code under
// test, or no test.
func coverPackage(imp, dir, root string) (*PkgCov, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil // a package go list names and the filesystem does not is not this file's to report
	}
	fset := token.NewFileSet()
	bodies := map[string]string{} // every function in the package, test files included
	var tests []struct{ name, body string }
	concurrent := false
	for _, en := range ents {
		n := en.Name()
		if en.IsDir() || !strings.HasSuffix(n, ".go") {
			continue
		}
		src, rerr := os.ReadFile(filepath.Join(dir, n))
		if rerr != nil {
			return nil, rerr
		}
		text := mechanicalSpan.ReplaceAllString(string(src), "")
		isTest := strings.HasSuffix(n, "_test.go")
		if !isTest && concurrentCode.MatchString(text) {
			concurrent = true
		}
		f, perr := parser.ParseFile(fset, n, text, 0)
		if perr != nil {
			// A file this program cannot parse is not a reason to report a package as
			// clean: it is reported as the refusal it is.
			return nil, fmt.Errorf("parsing %s: %w", filepath.Join(dir, n), perr)
		}
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			body := text[fset.Position(fd.Body.Lbrace).Offset:fset.Position(fd.Body.Rbrace).Offset]
			if _, seen := bodies[fd.Name.Name]; !seen {
				bodies[fd.Name.Name] = body
			}
			if isTest && isTestFunc(fd) {
				tests = append(tests, struct{ name, body string }{fd.Name.Name, body})
			}
		}
	}
	if !concurrent || len(tests) == 0 {
		return nil, nil
	}
	rel, _ := filepath.Rel(root, dir)
	cov := &PkgCov{ImportPath: imp, Dir: rel}
	concurrentFns := concurrentFuncs(bodies)
	sort.Slice(tests, func(i, j int) bool { return tests[i].name < tests[j].name })
	for _, tc := range tests {
		class, reason := classifyTest(tc.body, bodies, concurrentFns)
		if class == classOpen {
			if why, ok := notRepeatable[rel+"."+tc.name]; ok {
				class, reason = classNamed, why
			}
		}
		cov.Tests = append(cov.Tests, TestCov{Package: rel, Test: tc.name, Class: class, Reason: reason})
	}
	return cov, nil
}

func isTestFunc(fd *ast.FuncDecl) bool {
	if fd.Recv != nil || !strings.HasPrefix(fd.Name.Name, "Test") || fd.Name.Name == "TestMain" {
		return false
	}
	return len(fd.Type.Params.List) == 1
}

// concurrentFuncs is every function in the package that holds concurrent code itself or
// calls one that does. Three levels: past that the relation is "everything calls everything"
// and says nothing.
func concurrentFuncs(bodies map[string]string) map[string]bool {
	out := map[string]bool{}
	for n, b := range bodies {
		if concurrentCode.MatchString(b) {
			out[n] = true
		}
	}
	for i := 0; i < 3; i++ {
		for n, b := range bodies {
			if out[n] {
				continue
			}
			for _, m := range callName.FindAllStringSubmatch(b, -1) {
				if out[m[1]] {
					out[n] = true
					break
				}
			}
		}
	}
	return out
}

// classifyTest answers for one test, in the order the answers are worth having.
func classifyTest(body string, bodies map[string]string, concurrentFns map[string]bool) (string, string) {
	if declaresCore.MatchString(body) {
		return classDeclared, "the test declares its core with testspan.Repeatable"
	}
	if why := stateEvidence(body, bodies, 0, map[string]bool{}); why != "" {
		return classState, why
	}
	if !reachesConcurrent(body, bodies, concurrentFns, 0, map[string]bool{}) {
		return classNoReach, "its block reaches no concurrent code in the package under test, so repeating it " +
			"in place repeats a derivation and can catch nothing"
	}
	return classOpen, ""
}

func stateEvidence(body string, bodies map[string]string, depth int, seen map[string]bool) string {
	for _, r := range stateRules {
		if r.re.MatchString(body) {
			return r.why
		}
	}
	if depth >= 3 {
		return ""
	}
	var calls []string
	for _, m := range callName.FindAllStringSubmatch(body, -1) {
		calls = append(calls, m[1])
	}
	sort.Strings(calls)
	for _, c := range dedupe(calls) {
		b, ok := bodies[c]
		if !ok || seen[c] {
			continue
		}
		seen[c] = true
		if why := stateEvidence(b, bodies, depth+1, seen); why != "" {
			return why + " (via " + c + ")"
		}
	}
	return ""
}

func reachesConcurrent(body string, bodies map[string]string, concurrentFns map[string]bool, depth int, seen map[string]bool) bool {
	if concurrentCode.MatchString(body) {
		return true
	}
	var calls []string
	for _, m := range callName.FindAllStringSubmatch(body, -1) {
		calls = append(calls, m[1])
	}
	for _, c := range calls {
		if concurrentFns[c] {
			return true
		}
	}
	if depth >= 3 {
		return false
	}
	for _, c := range dedupe(calls) {
		b, ok := bodies[c]
		if !ok || seen[c] {
			continue
		}
		seen[c] = true
		if reachesConcurrent(b, bodies, concurrentFns, depth+1, seen) {
			return true
		}
	}
	return false
}

// declaredCores is the list of tests in one package that declared a repeatable core. It is
// what the planner reads to decide whether a unit repeats its core or its process, and what
// the `repeatable` scope narrows a unit's -run to.
func declaredCores(dir string) ([]string, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	fset := token.NewFileSet()
	var out []string
	for _, en := range ents {
		n := en.Name()
		if en.IsDir() || !strings.HasSuffix(n, "_test.go") {
			continue
		}
		src, rerr := os.ReadFile(filepath.Join(dir, n))
		if rerr != nil {
			return nil, rerr
		}
		if !declaresCore.MatchString(string(src)) {
			continue
		}
		f, perr := parser.ParseFile(fset, n, src, 0)
		if perr != nil {
			return nil, fmt.Errorf("parsing %s: %w", filepath.Join(dir, n), perr)
		}
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil || !isTestFunc(fd) {
				continue
			}
			body := string(src)[fset.Position(fd.Body.Lbrace).Offset:fset.Position(fd.Body.Rbrace).Offset]
			if declaresCore.MatchString(body) {
				out = append(out, fd.Name.Name)
			}
		}
	}
	sort.Strings(out)
	return out, nil
}

// --- the subcommand -----------------------------------------------------------

func runRepeatCoverage(argv []string, stdout, stderr *os.File) int {
	root, err := repoRoot()
	if err != nil {
		fmt.Fprintf(stderr, "shoka-test: %v\n", err)
		return 3
	}
	e, err := newEnv(root)
	if err != nil {
		fmt.Fprintf(stderr, "shoka-test: %v\n", err)
		return 3
	}
	cov, err := repeatCoverage(e)
	if err != nil {
		fmt.Fprintf(stderr, "shoka-test: %v\n", err)
		return 3
	}
	return printRepeatCoverage(cov, stdout)
}

func printRepeatCoverage(cov []PkgCov, w io.Writer) int {
	counts := map[string]int{}
	total := 0
	fmt.Fprintln(w, "the concurrent set — every package in either module whose non-test sources hold a goroutine,")
	fmt.Fprintln(w, "a channel, a mutex or an atomic, and which has a test:")
	fmt.Fprintln(w)
	fmt.Fprintf(w, "  %-44s %6s %9s %6s %9s %7s\n", "package", "tests", "declared", "state", "no-reach", "named")
	for _, p := range cov {
		c := map[string]int{}
		for _, t := range p.Tests {
			c[t.Class]++
			counts[t.Class]++
			total++
		}
		fmt.Fprintf(w, "  %-44s %6d %9d %6d %9d %7d\n", p.Dir, len(p.Tests),
			c[classDeclared], c[classState], c[classNoReach], c[classNamed])
	}
	fmt.Fprintln(w)
	fmt.Fprintf(w, "  %d packages, %d tests: %d declared repeatable in place, %d not repeatable on the evidence,\n",
		len(cov), total, counts[classDeclared], counts[classState])
	fmt.Fprintf(w, "  %d whose block reaches no concurrent code, %d named by hand, %d UNEXAMINED\n",
		counts[classNoReach], counts[classNamed], counts[classOpen])
	if counts[classOpen] == 0 {
		return 0
	}
	fmt.Fprintln(w, "\n  UNEXAMINED — each of these reaches concurrent code, leaves no state this program can see,")
	fmt.Fprintln(w, "  and has said nothing. Declare it with testspan.Repeatable or name it in notRepeatable:")
	for _, p := range cov {
		for _, t := range p.Tests {
			if t.Class == classOpen {
				fmt.Fprintf(w, "    %s.%s\n", t.Package, t.Test)
			}
		}
	}
	return 1
}

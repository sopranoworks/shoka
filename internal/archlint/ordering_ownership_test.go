package archlint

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

// The order is the ranking's (2026-08-22 directive, §5's fifth pin).
//
// Two rules, and both of them are STATIC — they read the source, not a running search —
// because what they are about is a call site existing or not existing, which no run can
// report. The dynamic pins are elsewhere (pkg/search, internal/storage).

// judgeInstaller is the seam a reranking judge is installed through.
const judgeInstaller = "SetRerankJudge"

// TestTheRankingsJudgeIsInstalledByProductionCode is the pin that would have caught the
// dead seam.
//
// Between 2026-08-13 and 2026-08-22 the search path's reranking stage was reached through
// FSGitStorage.SetRerankJudge, and SetRerankJudge had exactly two callers in the entire
// repository — both in one test file. The stage was correct, tested and unreachable: the
// running server installed no judge, so `corpus.Judge()` was nil and C.rerank returned
// its input on every search. Every test of the stage passed throughout.
//
// A test cannot observe that by running: a suite that installs a judge itself proves only
// that the stage works when a judge is installed. What has to be observed is that
// somebody in PRODUCTION code installs one, which is a fact about the source.
func TestTheRankingsJudgeIsInstalledByProductionCode(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheRankingsJudgeIsInstalledByProductionCode")()
	root := moduleRoot(t)
	callers := scanCallsTo(t, root, judgeInstaller)
	var production []string
	for _, c := range callers {
		if strings.HasSuffix(c, "_test.go") {
			continue
		}
		// The definition itself is in the storage package; a definition is not a
		// caller.
		if strings.HasPrefix(c, "internal/storage/fs_git.go") {
			continue
		}
		production = append(production, c)
	}
	if len(production) == 0 {
		t.Fatalf("%s has no caller outside test files: the search path's reranking stage is "+
			"configured nowhere, so corpus.Judge() is nil in the running server and C.rerank "+
			"returns its input on every search.\n"+
			"A stage that is not reached in the shipped configuration is not working, however "+
			"many tests of it pass.\ncallers found: %v", judgeInstaller, callers)
	}
	t.Logf("the ranking's judge is installed by: %v", production)
}

// consumerPackages are the packages that RECEIVE a search answer: the librarian's tool
// layer and the adapter between it and the store. Everything a search decided about the
// order is decided before an answer reaches either of them.
//
// libbench is excluded: it is a measurement harness that builds reports out of results,
// and sorting a report's rows is not touching a search's order.
var consumerPackages = []string{"pkg/librarian", "internal/librariansrc"}

// sortAllowlist is every sort a consumer package is permitted to perform, with the reason
// it is not an ordering of a search answer. Anything else fails: a new sort in one of
// these packages is either sorting something that is not an answer — in which case it
// belongs here with its reason — or it is a consumer re-ordering a ranking, which is what
// this rule exists to stop.
var sortAllowlist = map[string]string{
	"pkg/librarian/tools.go:sort.Strings":             "the tool NAMES in a listing, not results",
	"pkg/librarian/citations.go:sort.Strings":         "the absent/unread PATH LISTS in a citation report",
	"pkg/librarian/corpus.go:sort.Strings":            "the candidate PATHS a written name identifies (Hints.Narrow), so the question's answer has one order whatever the walk or the catalog gave; document paths, not a search answer",
	"pkg/librarian/served.go:sort.Strings":            "the set of paths already served, handed to the QUESTION (search.Q.Reading) so its order is a fact and not a map's iteration accident; it is an input, not an answer",
	"pkg/librarian/temporalorder.go:sort.SliceStable": "an index slice, to compute each hit's temporal RANK LABEL; the hits are not moved",
	// The livegate entry that stood here was added 2026-09-03 (item M) for the model
	// names a residency reading returned, and REMOVED the same day (item AO) when that
	// reading was deleted: the sort went with the function it sorted for, so an allowlist
	// entry for it would be an exemption for code that does not exist.
}

// TestNoConsumerSortsWhatItWasGiven is the fifth pin, and it is an ALLOWLIST rather than a
// guarantee. Said plainly: nothing in the type system stops a consumer sorting
// search.R.Matches or a []librarian.Hit — Matches is an exported slice and Hit is an
// exported struct — so what is enforced here is that no NEW sort appears in the two
// packages that receive an answer without somebody writing down why it is not an
// ordering.
//
// What would make it structural, and what it would cost, is stated in the 2026-08-22
// report's §5: an answer type whose rows are not a slice a caller can address, which
// costs every consumer an iterator and the wire shape a rewrite.
//
// The two real violations this replaces were both in pkg/librarian and neither was a
// `sort` call: TruncatePreservingRecency substituted the last kept hit, and
// recencySlotSwap swapped two of them in place. Both are gone — the first moved into
// search.C.keptAdditions, the second into search.C.reading, which chooses read places and
// permutes nothing — and neither would have been caught by this rule. It catches the shape
// that has not happened yet.
//
// DECLARED SCOPE 2026-09-11 (open.md item AN): this rule scans non-test sources of the
// consumer packages only — scanSortCalls excludes every "_test.go" file. A consumer that
// re-orders a search answer inside a test (a fixture sorting R.Matches before asserting on
// it, say) is invisible to this rule; its green does not cover that shape.
func TestNoConsumerSortsWhatItWasGiven(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNoConsumerSortsWhatItWasGiven")()
	root := moduleRoot(t)
	for _, pkg := range consumerPackages {
		for _, found := range scanSortCalls(t, filepath.Join(root, pkg), root) {
			if _, ok := sortAllowlist[found.key]; ok {
				continue
			}
			t.Errorf("%s calls %s at %s:%d.\n"+
				"A consumer of a search answer does not sort, filter, re-rank or repair it — the "+
				"order was decided in pkg/search and R carries it.\n"+
				"If this sorts something that is NOT a search answer, add it to sortAllowlist "+
				"with the reason.", pkg, found.fn, found.file, found.line)
		}
	}
}

type sortCall struct {
	key  string // "<rel path>:<pkg>.<fn>"
	fn   string
	file string
	line int
}

// sortFuncs are the ordering calls this rule looks for: the standard library's two
// sorting packages, by selector.
var sortFuncs = map[string]bool{
	"sort.Slice": true, "sort.SliceStable": true, "sort.Sort": true, "sort.Stable": true,
	"sort.Strings": true, "sort.Ints": true, "sort.Float64s": true,
	"slices.Sort": true, "slices.SortFunc": true, "slices.SortStableFunc": true,
	"slices.Reverse": true,
}

// scanSortCalls returns every sorting call in the non-test .go files under dir. Test files
// are deliberately excluded (open.md item AN); a sort call reachable only from a "_test.go"
// file is not found by this scan.
func scanSortCalls(t *testing.T, dir, modRoot string) []sortCall {
	t.Helper()
	var out []sortCall
	fset := token.NewFileSet()
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			// libbench builds reports, not answers; testdata is not built.
			if d.Name() == "libbench" || d.Name() == "testdata" {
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
		rel, _ := filepath.Rel(modRoot, path)
		rel = filepath.ToSlash(rel)
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			pkgIdent, ok := sel.X.(*ast.Ident)
			if !ok {
				return true
			}
			name := pkgIdent.Name + "." + sel.Sel.Name
			if !sortFuncs[name] {
				return true
			}
			out = append(out, sortCall{
				key:  rel + ":" + name,
				fn:   name,
				file: rel,
				line: fset.Position(call.Pos()).Line,
			})
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", dir, err)
	}
	return out
}

// scanCallsTo returns the module-relative paths of every .go file under root that names
// fn as a selector — that is, calls somebody's fn method.
func scanCallsTo(t *testing.T, root, fn string) []string {
	t.Helper()
	var out []string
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
		found := false
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == fn {
				found = true
			}
			return true
		})
		if found {
			out = append(out, rel)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	return out
}

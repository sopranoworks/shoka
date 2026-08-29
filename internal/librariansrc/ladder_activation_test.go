package librariansrc_test

// Activation: which rows the test configuration reaches, and whether the ordinary suite
// reaches them at all.
//
// # What was missing
//
// `a9d63410` separated the tuned tests, made them declare their model, and made the model
// come from configuration. It changed nothing about WHERE they run. Whether one of the
// thirteen rows `manifest/always-hold.md` §4 holds runs at all is decided by the `-run`
// pattern a caller supplies, and for this package that pattern is derived by
// `scripts/ci/go-test.sh` in shell, from FILENAMES. Two things follow, and neither is
// visible from inside a run:
//
//   - Nothing in the language guarantees a row is in that pattern. A row moved into a
//     `*_diag_test.go` file, or a new one written there, leaves the ordinary suite silently,
//     and every green after that is a green of twelve.
//   - "Which rows does this configuration activate" had no answer short of running them.
//     A session whose arm names no `rerank_url` could not know, before the run, that one of
//     the thirteen had nothing to ask.
//
// These checks are that answer, and they are all OFFLINE: nothing here dials, resolves the
// deployment's configuration, reads the environment or sets anything. What they read is the
// committed registry, the committed test configuration, the repository's own sources and
// the CI script's own text.
//
// # What they do NOT do
//
// They do not run a row, weaken one, or take over a row's preconditions. Each row still
// walks its own ladder at run time, and the run-time rungs — dial, credential, residency,
// calibration — are not predictable from a file and are not predicted here.

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
)

// testLadderPath is the ladder registry, relative to this package's directory — which is
// where `go test` runs this binary. Not derived from an environment variable, for the same
// reason `testBackendConfigPath` and `testCalibrationPath` are not.
const testLadderPath = "testdata/ladder.yaml"

// ladderRepoRoot is this package's directory relative to the repository root, inverted. A
// registered row may be in another package or in the other module, and the check reads it
// by path — which is reading a file, not importing a package.
const ladderRepoRoot = "../.."

// ciScriptPath is the script whose `-run` pattern decides, today, whether this package's
// ladder rows are reached. The checks below derive the pattern the way the script derives
// it and read the script's own constants rather than restating them, so a change to the
// script that drops a row is red here instead of silent there.
const ciScriptPath = ladderRepoRoot + "/scripts/ci/go-test.sh"

// theThirteen is the count `manifest/always-hold.md` §4 holds. It is asserted rather than
// derived so that a row quietly leaving the registry is a failure and not a smaller number
// nobody compared against anything.
const theThirteen = 13

func loadLadderRegistry(t *testing.T) libbench.LadderFile {
	t.Helper()
	l, err := libbench.LoadLadder(testLadderPath)
	require.NoErrorf(t, err, "the committed ladder registry %s must load", testLadderPath)
	return l
}

// readRepoFile reads a repository-relative path through this package's directory.
func readRepoFile(t *testing.T, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(ladderRepoRoot, rel))
	require.NoErrorf(t, err, "reading %s", rel)
	return string(b)
}

// TestTheLadderRegistryIsWellFormed is the registry's own shape: every row names a module,
// a package, a file, a ladder head, at least one configuration key and what only a
// deployment can answer for it, and the file it names exists.
func TestTheLadderRegistryIsWellFormed(t *testing.T) {
	l := loadLadderRegistry(t)

	require.Emptyf(t, l.Malformed(), "the ladder registry is malformed:\n  %s",
		strings.Join(l.Malformed(), "\n  "))

	// Equal on the COUNT, not Len on the slice: a failing Len prints every row's every
	// field, and a thirteen-row registry of paragraphs buries its own message.
	require.Equalf(t, theThirteen, len(l.Rows),
		"manifest/always-hold.md §4 holds %d rows and the registry must hold the same %d. "+
			"A row added to the ladder without an entry here, or removed from the ladder without "+
			"its entry going with it, is what this number is for", theThirteen, theThirteen)

	for _, r := range l.Rows {
		_, err := os.Stat(filepath.Join(ladderRepoRoot, r.File))
		require.NoErrorf(t, err, "%s: the file %s it declares must exist", r.Site(), r.File)
		require.Truef(t, strings.HasPrefix(r.File, r.Package+"/"),
			"%s: file %s must be inside the package %s it declares", r.Site(), r.File, r.Package)
	}
}

// TestEveryLadderRowIsRegisteredAndEveryRegisteredRowExists is the bidirectional check.
//
// One direction alone is always green in the direction that matters. A registry that only
// RESOLVES its entries goes green when a row is written and nobody registers it; a scan that
// only walks the tree goes green on a stale entry naming a function that was renamed. Both
// are asserted.
func TestEveryLadderRowIsRegisteredAndEveryRegisteredRowExists(t *testing.T) {
	l := loadLadderRegistry(t)

	// Forward: every registered row is declared where it says it is. The predicate is
	// computed rather than handed to Contains, so a failure prints the missing name and not
	// the file it is missing from.
	for _, r := range l.Rows {
		declared := strings.Contains(readRepoFile(t, r.File), "func "+r.Row+"(")
		require.Truef(t, declared, "%s: %s must declare func %s", r.Site(), r.File, r.Row)
	}

	// Reverse: every test function that walks a ladder head is registered. A function
	// behind an operator's own opt-in is NOT a ladder row — it is a diagnostic, entered
	// deliberately — and is excluded by the same rule that keeps a row out of one.
	registered := map[string]bool{}
	for _, fn := range l.Functions() {
		registered[fn] = true
	}
	var unregistered []string
	for _, pkgDir := range ladderPackages(l) {
		for _, fn := range ladderCallersIn(t, pkgDir) {
			if !registered[fn.name] {
				unregistered = append(unregistered, fmt.Sprintf("%s (%s) calls %s",
					fn.name, fn.file, fn.head))
			}
		}
	}
	require.Emptyf(t, unregistered,
		"these test functions reach a live backend through a ladder head and are not in %s, so "+
			"nothing says what the configuration must name for them or what their absence costs:\n  %s",
		testLadderPath, strings.Join(unregistered, "\n  "))
}

// ladderPackages is the distinct package directories the registry names.
func ladderPackages(l libbench.LadderFile) []string {
	seen := map[string]bool{}
	var out []string
	for _, r := range l.Rows {
		if !seen[r.Package] {
			seen[r.Package] = true
			out = append(out, r.Package)
		}
	}
	sort.Strings(out)
	return out
}

// ladderHeads are the functions that resolve the test configuration and walk the
// reachability rungs, plus the in-package wrappers over them. A test that calls one of these
// is a test that intends to reach a backend.
var ladderHeads = []string{
	"testConfiguredBackend(",
	"testEmbedderBackend(",
	"configuredBackend(",
	"gateBenchConfig(",
	"runGateCase(",
	"runTemporalGate(",
}

type ladderCaller struct{ name, file, head string }

// ladderCallersIn parses one package's test files and reports every Test function whose body
// calls a ladder head and which is not behind an operator-declared opt-in.
//
// Parsing rather than grepping, because a name inside a comment is prose and a name inside a
// string is a fixture; only a call in a body is a call. `*_diag_test.go` is excluded by the
// same filename rule `scripts/ci/go-test.sh` uses — a diagnostic is opt-in by construction
// and is not on the ladder.
func ladderCallersIn(t *testing.T, pkgDir string) []ladderCaller {
	t.Helper()
	dir := filepath.Join(ladderRepoRoot, pkgDir)
	entries, err := os.ReadDir(dir)
	require.NoErrorf(t, err, "reading %s", pkgDir)

	var out []ladderCaller
	scanned := 0
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, "_test.go") || strings.HasSuffix(name, "_diag_test.go") {
			continue
		}
		fset := token.NewFileSet()
		f, perr := parser.ParseFile(fset, filepath.Join(dir, name), nil, 0)
		require.NoErrorf(t, perr, "parsing %s/%s", pkgDir, name)
		scanned++
		src := readRepoFile(t, pkgDir+"/"+name)
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Recv != nil || !strings.HasPrefix(fd.Name.Name, "Test") {
				continue
			}
			body := ladderFuncBody(src, fset, fd)
			if strings.Contains(body, "os.Getenv(") {
				// An operator's own opt-in. It is not a ladder row: it runs when a person
				// asked for it and never otherwise, which is the opposite of activation.
				continue
			}
			for _, head := range ladderHeads {
				if strings.Contains(body, head) {
					out = append(out, ladderCaller{name: fd.Name.Name, file: pkgDir + "/" + name, head: head})
					break
				}
			}
		}
	}
	require.NotZerof(t, scanned, "%s must hold test files to scan; a walk that reads nothing "+
		"reports no unregistered rows and looks exactly like a clean tree", pkgDir)
	return out
}

// ladderFuncBody is one function declaration's source text.
func ladderFuncBody(src string, fset *token.FileSet, fd *ast.FuncDecl) string {
	lo := fset.Position(fd.Pos()).Offset
	hi := fset.Position(fd.End()).Offset
	if lo < 0 || hi > len(src) || lo >= hi {
		return ""
	}
	return src[lo:hi]
}

// TestNoLadderRowIsBehindAnEnvironmentOptIn is the property that makes activation possible
// at all: a row runs because the configuration named what it needs, never because somebody
// exported a variable first.
//
// `manifest/never.md` — "Never manufacture an opt-out. An opt-out is declared by a person,
// in the invocation, before the run." The mirror of that rule is this one: a row that is OFF
// until a person declares something is not a row the configuration activates, and its
// absence from a run is then indistinguishable from a run where the backend was reachable
// and the row said nothing.
func TestNoLadderRowIsBehindAnEnvironmentOptIn(t *testing.T) {
	l := loadLadderRegistry(t)
	for _, r := range l.Rows {
		src := readRepoFile(t, r.File)
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, filepath.Join(ladderRepoRoot, r.File), nil, 0)
		require.NoErrorf(t, err, "parsing %s", r.File)
		found := false
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Name.Name != r.Row {
				continue
			}
			found = true
			// The predicate is computed and the BODY is not passed to the assertion: a
			// failing Contains prints its whole haystack, and a gate function is two hundred
			// lines of it.
			reads := strings.Contains(ladderFuncBody(src, fset, fd), "os.Getenv(")
			require.Falsef(t, reads,
				"%s reads the environment in its own body. A ladder row is activated by the test "+
					"configuration naming what it needs; a row gated on a variable runs only when "+
					"somebody remembered to export one, which is the state this whole change is "+
					"about", r.Site())
		}
		require.Truef(t, found, "%s: no func %s in %s", r.Site(), r.Row, r.File)
	}
}

// TestEveryLadderRowEnforcesWhatItDeclaresItNeeds keeps the registry a DESCRIPTION of the
// rows rather than a second implementation standing beside them.
//
// Each declared need must be visible in the row's own enforcement path — its file, or the
// ladder head's file in the same package — under the configuration's spelling or the Go
// field's. A `needs:` entry nothing enforces is a line in a file that would let a row run
// with the key empty and report the emptiness as the subject failing.
func TestEveryLadderRowEnforcesWhatItDeclaresItNeeds(t *testing.T) {
	l := loadLadderRegistry(t)
	// The Go field each configuration key is read through, so the check accepts either
	// spelling. Both are the same fact; which one a file writes is the file's business.
	field := map[string]string{
		"provider":     "Provider",
		"base_url":     "BaseURL",
		"model":        "Model",
		"embed_model":  "EmbedModel",
		"rerank_url":   "RerankURL",
		"rerank_model": "RerankModel",
	}
	for _, r := range l.Rows {
		enforcement := readRepoFile(t, r.File) + "\n" + readRepoFile(t, r.Package+"/testconfig_test.go")
		for _, key := range r.Needs {
			ok := strings.Contains(enforcement, key) || strings.Contains(enforcement, field[key])
			require.Truef(t, ok,
				"%s declares it needs %q and neither %s nor %s/testconfig_test.go mentions it. "+
					"The registry describes the rows; a need nothing enforces would let the row run "+
					"with the key empty and read the emptiness as its subject failing",
				r.Site(), key, r.File, r.Package)
		}
	}
}

// TestTheOrdinarySuiteSelectsEveryLadderRow is the check the whole change exists for.
//
// Whether a row runs is decided by a `-run` pattern, and for `internal/librariansrc` that
// pattern is derived in shell from filenames. This derives it the same way, from the same
// tree, reading the script's own exclusion so the two cannot disagree, and requires every
// registered row of this package to match it.
//
// It asserts about SELECTION and nothing about reachability: a selected row on a machine
// with no backend still fails on the ladder, which is the correct output and is unchanged.
func TestTheOrdinarySuiteSelectsEveryLadderRow(t *testing.T) {
	l := loadLadderRegistry(t)
	script := readRepoFile(t, "scripts/ci/go-test.sh")

	// The script's own constants, read rather than restated.
	require.Containsf(t, script, "_diag_test\\.go$",
		"%s must still classify by the *_diag_test.go filename; if that rule changes, this "+
			"derivation is no longer the script's and must be rewritten to match", ciScriptPath)
	skipRe := regexp.MustCompile(`LIBSRC_SKIP='([^']*)'`)
	m := skipRe.FindStringSubmatch(script)
	require.Lenf(t, m, 2, "%s must name its one excluded test in LIBSRC_SKIP", ciScriptPath)
	scriptSkips := map[string]bool{}
	for _, s := range strings.Split(m[1], "|") {
		scriptSkips[strings.TrimSpace(s)] = true
	}

	selected := ordinarySuiteSelection(t, "internal/librariansrc", scriptSkips)

	var unreached []string
	for _, r := range l.InModule(libbench.LadderModuleRoot) {
		if r.Package != "internal/librariansrc" {
			continue
		}
		if !selected[r.Row] {
			unreached = append(unreached, r.Site())
		}
	}
	require.Emptyf(t, unreached,
		"these ladder rows are NOT selected by the pattern %s derives, so an ordinary run of this "+
			"package does not reach them and its green is a green of fewer than %d:\n  %s",
		ciScriptPath, theThirteen, strings.Join(unreached, "\n  "))

	// The other two packages are reached by a plain package run, and the script must not be
	// excluding them. `tests` is in the root module's `go list`; `pkg/librarian` is in the
	// pkg module's own `./...`.
	require.NotContainsf(t, script, "/tests$",
		"%s must not exclude the tests package: TestLibrarianE2E_MCP is a ladder row and a plain "+
			"package run is what reaches it", ciScriptPath)
	require.Containsf(t, script, "go test -C pkg",
		"%s must still run the pkg module, which is the only thing that reaches the two rows there",
		ciScriptPath)

	inPkg := 0
	for _, r := range l.InModule(libbench.LadderModuleRoot) {
		if r.Package == "internal/librariansrc" {
			inPkg++
		}
	}
	t.Logf("ordinary-suite selection: the pattern %s derives selects %d test functions in "+
		"internal/librariansrc, and every one of the %d ladder rows declared in this package is "+
		"among them", ciScriptPath, len(selected), inPkg)
}

// ordinarySuiteSelection is `scripts/ci/go-test.sh`'s derivation, in Go: every Test function
// declared in a non-diag `_test.go` file of the package, minus the script's named skip.
func ordinarySuiteSelection(t *testing.T, pkgDir string, skips map[string]bool) map[string]bool {
	t.Helper()
	dir := filepath.Join(ladderRepoRoot, pkgDir)
	entries, err := os.ReadDir(dir)
	require.NoErrorf(t, err, "reading %s", pkgDir)

	out := map[string]bool{}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, "_test.go") || strings.HasSuffix(name, "_diag_test.go") {
			continue
		}
		fset := token.NewFileSet()
		f, perr := parser.ParseFile(fset, filepath.Join(dir, name), nil, 0)
		require.NoErrorf(t, perr, "parsing %s/%s", pkgDir, name)
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Recv != nil || !strings.HasPrefix(fd.Name.Name, "Test") {
				continue
			}
			if skips[fd.Name.Name] {
				continue
			}
			out[fd.Name.Name] = true
		}
	}
	require.NotZerof(t, len(out), "%s must select something; an empty selection makes every row "+
		"look reached", pkgDir)
	return out
}

// TestTheActivationIsDecidedByTheConfiguration pins both branches of [libbench.Activates]
// offline: no endpoint, no credential, nothing set in the environment, and no edit to the
// committed configuration. What varies is the argument, which is why the decision is a
// function.
func TestTheActivationIsDecidedByTheConfiguration(t *testing.T) {
	l := loadLadderRegistry(t)

	full := libbench.Config{
		Provider:   "provider-under-test",
		BaseURL:    "http://endpoint.invalid/v1",
		Model:      "chat-model-under-test",
		EmbedModel: "embed-model-under-test",
		RerankURL:  "http://endpoint.invalid/v1/rerank",
	}
	for _, r := range l.Rows {
		a := libbench.Activates(full, r)
		require.Emptyf(t, a.Unknown, "%s declares only keys the configuration can answer", r.Site())
		require.Truef(t, a.Active,
			"%s: an arm naming every key it declares must activate it (missing %v)", r.Site(), a.Missing)

		// And one key at a time removed: the row must go inactive naming exactly that key.
		for _, key := range r.Needs {
			thin := full
			switch key {
			case "provider":
				thin.Provider = ""
			case "base_url":
				thin.BaseURL = ""
			case "model":
				thin.Model = ""
			case "embed_model":
				thin.EmbedModel = ""
			case "rerank_url":
				thin.RerankURL = ""
			case "rerank_model":
				thin.RerankModel = ""
			}
			b := libbench.Activates(thin, r)
			require.Falsef(t, b.Active, "%s: an arm naming no %s must not activate it", r.Site(), key)
			require.Containsf(t, b.Missing, key, "%s: the refusal names %s", r.Site(), key)
			require.Containsf(t, b.Reason("the-configuration"), key,
				"%s: the reason a reader sees names the key that was missing", r.Site())
		}
	}

	// A need no configuration key answers is MALFORMED, and is neither satisfied nor
	// reported as missing. The registry cannot express this — its own well-formedness check
	// forbids it — so it is pinned on a row built here.
	bogus := libbench.LadderRow{Row: "TestNotReal", Needs: []string{"a_key_nothing_holds"}}
	a := libbench.Activates(full, bogus)
	require.False(t, a.Active)
	require.Contains(t, a.Unknown, "a_key_nothing_holds")
	require.Contains(t, a.Reason("the-configuration"), "MALFORMED")
}

// TestTheLadderActivationPlan prints, on every ordinary run of this package, what the
// committed test configuration activates and what it does not.
//
// This is the line that was missing. A session read a green and could not tell whether the
// thirteen rows had run, had failed on the ladder, or had never been selected; the plan says
// which rows this configuration has a subject for, before any of them is asked anything.
//
// It reads the configuration by path and asserts nothing about its VALUES — a deployment
// that configures no cross-encoder is a real deployment, and its plan is correct with a row
// inactive. What it asserts is that every row's activation was DECIDED: a row the plan
// cannot place is a registry the run cannot use.
func TestTheLadderActivationPlan(t *testing.T) {
	l := loadLadderRegistry(t)

	configs, err := libbench.LoadConfigs(testBackendConfigPath)
	require.NoErrorf(t, err, "the committed test configuration %s must load", testBackendConfigPath)
	require.Lenf(t, configs, 1, "%s holds exactly one arm", testBackendConfigPath)

	plan := l.Plan(configs[0])
	require.Lenf(t, plan, len(l.Rows), "the plan places every registered row")
	for _, a := range plan {
		require.Emptyf(t, a.Unknown, "%s: %v", a.Row.Site(), a.Unknown)
	}
	t.Logf("%s", l.PlanReport(configs[0], testBackendConfigPath))
	t.Logf("%s", ladderCalibrationPlan(t, l, configs[0]))
	t.Logf("An ACTIVATED row still walks its own ladder at run time — dial, credential, "+
		"residency, calibration — and a rung it does not have is a failure naming what went "+
		"unchecked, with %s the operator's one declared opt-out. Activation is what the "+
		"configuration decides; reachability is what the endpoint decides.",
		"SHOKA_GATE_ALLOW_SKIP")
}

// ladderCalibrationPlan is the second half of what the configuration decides, and it is the
// half `a9d63410` built and did not use for this.
//
// A row is ACTIVATED when the configuration names the keys it needs. That is not enough to
// say it will run: a row grading an element tuned to a model role also has to be asked of
// the model its patterns are the patterns of, which is `requireCalibrated`'s comparison. The
// same comparison is made here, as the pure function it already is, over the committed
// registry and the committed arm — so the plan says which rows this configuration ACTIVATES
// AND CALIBRATES, rather than leaving the second half to be discovered one row at a time
// during a run.
//
// Which roles a row needs is asked of its CASE, never listed: `libbench.TunedRoles` reads
// the case's own rubric, so a rubric that gains or loses a tuned element changes this plan
// without anybody editing it. A row that declares no case, or a case that declares no tuned
// element, needs no calibration and says so — so "no calibration needed" is legible as
// itself rather than as a check that did not run.
func ladderCalibrationPlan(t *testing.T, l libbench.LadderFile, arm libbench.Config) string {
	t.Helper()
	cal, err := libbench.LoadCalibration(testCalibrationPath)
	require.NoErrorf(t, err, "the committed tuning registry %s must load", testCalibrationPath)

	var b strings.Builder
	fmt.Fprintf(&b, "ladder calibration plan from %s and %s:\n", testBackendConfigPath, testCalibrationPath)
	for _, r := range l.Rows {
		roles, why := ladderRowRoles(cal, r)
		if len(roles) == 0 {
			fmt.Fprintf(&b, "  GENERAL    %s — %s\n", r.Site(), why)
			continue
		}
		for _, role := range roles {
			rc, found := cal.Role(role)
			if !found {
				fmt.Fprintf(&b, "  UNKNOWN    %s — role %s is not declared in the tuning registry\n",
					r.Site(), role)
				continue
			}
			got, readable := libbench.ArmValue(arm, rc.Key)
			if !readable {
				fmt.Fprintf(&b, "  UNKNOWN    %s — role %s names key %q, which the arm has no field for\n",
					r.Site(), role, rc.Key)
				continue
			}
			d := calibrationDecision(rc, got, testBackendConfigPath)
			if d.Runs {
				fmt.Fprintf(&b, "  CALIBRATED %s [%s] — %s (%s)\n", r.Site(), role,
					strings.TrimSpace(d.Note), why)
				continue
			}
			fmt.Fprintf(&b, "  REFUSED    %s [%s] — the arm names a model this row was not calibrated "+
				"against, so it fails on the calibration rung naming what went unchecked (%s)\n",
				r.Site(), role, why)
		}
	}
	return b.String()
}

// ladderRowRoles is which model roles one ladder row's grading depends on, and where that
// was read from.
//
// Two sources, in the order a row itself consults them, and neither is a list of "which
// gates are model-tuned" — that list is exactly the thing that goes stale silently:
//
//   - The tuning registry's ROW entries, keyed on the function's own name. This is how a row
//     that grades no bench case declares a calibration: the two embedder rows and the pkg
//     module's tool-call row have no rubric to derive anything from.
//   - The CASE's own rubric, through `libbench.TunedRoles`. A rubric that gains or loses a
//     tuned element changes what its rows require without anybody editing a second list.
func ladderRowRoles(cal libbench.CalibrationFile, r libbench.LadderRow) ([]libbench.Role, string) {
	seen := map[libbench.Role]bool{}
	var out []libbench.Role
	add := func(role libbench.Role) {
		if role != "" && !seen[role] {
			seen[role] = true
			out = append(out, role)
		}
	}
	fromRegistry := false
	for _, e := range cal.Tuned {
		if e.Kind == libbench.KindRow && e.Func == r.Row {
			add(e.Role)
			fromRegistry = true
		}
	}
	fromCase := false
	if r.Case != "" {
		if c, ok := libbench.Cases[r.Case]; ok {
			for _, role := range libbench.TunedRoles(c) {
				add(role)
				fromCase = true
			}
		}
	}
	switch {
	case fromRegistry && fromCase:
		return out, "declared as a tuned row in " + testCalibrationPath + " and by its case's rubric"
	case fromRegistry:
		return out, "declared as a tuned row in " + testCalibrationPath
	case fromCase:
		return out, "derived from case " + r.Case + "'s own rubric"
	case r.Case == "":
		return nil, "no tuned-row entry in " + testCalibrationPath + " and no bench case to derive one from"
	default:
		return nil, "case " + r.Case + "'s rubric declares no element tuned to any model role"
	}
}

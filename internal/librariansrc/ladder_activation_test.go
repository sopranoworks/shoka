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
// walks its own ladder at run time, and the run-time rungs — dial, credential, tool
// usability, calibration — are not predictable from a file and are not predicted here.
// (That list said "residency" until 2026-09-03: item AO deleted that rung and item AQ put
// the tool-usability one at the end of the ladder in its place.)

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
	"github.com/sopranoworks/shoka/pkg/testspan"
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

// loadCalibrationRegistry reads the committed tuning registry. It is spelled once so the
// plan and the check that reads the plan cannot end up looking at two different files.
func loadCalibrationRegistry(t *testing.T) libbench.CalibrationFile {
	t.Helper()
	cal, err := libbench.LoadCalibration(testCalibrationPath)
	require.NoErrorf(t, err, "the committed tuning registry %s must load", testCalibrationPath)
	return cal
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
	defer testspan.Open(t, testspan.Assert, "TestTheLadderRegistryIsWellFormed")()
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
	defer testspan.Open(t, testspan.Assert, "TestEveryLadderRowIsRegisteredAndEveryRegisteredRowExists")()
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
	defer testspan.Open(t, testspan.Assert, "TestNoLadderRowIsBehindAnEnvironmentOptIn")()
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
	defer testspan.Open(t, testspan.Assert, "TestEveryLadderRowEnforcesWhatItDeclaresItNeeds")()
	l := loadLadderRegistry(t)
	// The Go field each configuration key is read through, so the check accepts either
	// spelling. Both are the same fact; which one a file writes is the file's business.
	field := map[string]string{
		"provider":          "Provider",
		"base_url":          "BaseURL",
		"model":             "Model",
		"embed_model":       "EmbedModel",
		"rerank_url":        "RerankURL",
		"rerank_model":      "RerankModel",
		"rerank_provider":   "RerankProvider",
		"rerank_project":    "RerankProject",
		"cross_encoder_url": "CrossEncoder",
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
	defer testspan.Open(t, testspan.Assert, "TestTheOrdinarySuiteSelectsEveryLadderRow")()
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
	defer testspan.Open(t, testspan.Assert, "TestTheActivationIsDecidedByTheConfiguration")()
	l := loadLadderRegistry(t)

	full := libbench.Config{
		Provider:     "provider-under-test",
		BaseURL:      "http://endpoint.invalid/v1",
		Model:        "chat-model-under-test",
		EmbedModel:   "embed-model-under-test",
		RerankURL:    "http://endpoint.invalid/v1/systemone",
		CrossEncoder: libbench.Ranker{URL: "http://endpoint.invalid/v1/rerank"},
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
			case "cross_encoder_url":
				thin.CrossEncoder.URL = ""
			case "rerank_model":
				thin.RerankModel = ""
			case "rerank_provider":
				thin.RerankProvider = ""
			case "rerank_project":
				thin.RerankProject = ""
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
	defer testspan.Open(t, testspan.Assert, "TestTheLadderActivationPlan")()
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
	t.Logf("An ACTIVATED row still walks its own ladder at run time — dial, credential, tool "+
		"usability (livegate.ToolsUsable), calibration — and a rung it does not have is a "+
		"failure naming what went unchecked, with %s the operator's one declared opt-out. "+
		"Activation is what the configuration decides; reachability is what the endpoint decides.",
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
	cal := loadCalibrationRegistry(t)

	var b strings.Builder
	fmt.Fprintf(&b, "ladder calibration plan from %s and %s:\n", testBackendConfigPath, testCalibrationPath)
	for _, r := range l.Rows {
		vs, why := ladderCalibrationVerdicts(cal, r, arm)
		if len(vs) == 0 {
			fmt.Fprintf(&b, "  %-10s %s — %s\n", planGeneral, r.Site(), why)
			continue
		}
		for _, v := range vs {
			fmt.Fprintf(&b, "  %-10s %s [%s] — %s (%s)\n", v.Label, r.Site(), v.Role, v.Detail, why)
		}
	}
	return b.String()
}

// The verdicts the plan can reach for one (row, role) pair. They are spelled once because
// the plan prints them and `TestThePlanSaysWhatEachRowWillDoOnAMismatch` reads them, and a
// prediction compared against itself through two spellings is not compared at all.
const (
	planGeneral    = "GENERAL"
	planCalibrated = "CALIBRATED"
	planRecorded   = "RECORDED"
	planUnknown    = "UNKNOWN"
)

// # MISMATCHED stood here and is REMOVED — 2026-09-03, open.md item AQ
//
// L added a fourth verdict on 2026-09-03 (`83514f0a`) for the one row that was declared
// `skip_on_mismatch: false` and would therefore RUN against a model it was not calibrated
// against. Its whole subject was `TestAsk_ConfiguredBackendEndToEnd` [llm] — one row, one
// role, the only such declaration among the thirteen.
//
// **That declaration is gone, and with it the state the verdict described.** The fact it
// declared — that the configured backend calls a tool at all — was never a per-model
// calibration; it is an access fact, and it is `livegate.ToolsUsable`, a rung the ladder
// heads walk after the dial. No row can now be calibrated-but-not-refusing, so a verdict for
// that state has nothing to name.
//
// **What is NOT withdrawn.** L's finding stands: the plan printed REFUSED for a row that
// could not refuse, and a plan that predicts what cannot happen is wrong. What is corrected
// is the fix — L taught the plan to describe the exception, and the exception should not have
// existed. See `reports/2026-09-03-aq-it-is-a-rung.md`.

// ladderRowVerdict is what the plan says one row will do about one model role.
type ladderRowVerdict struct {
	Role   libbench.Role
	Label  string
	Detail string
}

// ladderCalibrationVerdicts is the plan's calibration half as a value rather than as text.
//
// # Why it no longer reads `skip_on_mismatch` — AQ, 2026-09-03
//
// It read it for one day. L found that the plan printed REFUSED for a row that cannot refuse
// — `TestAsk_ConfiguredBackendEndToEnd`, declared `skip_on_mismatch: false`, in a module where
// `requireCalibrated` is not declared at all — and taught the plan to print a fourth verdict
// for it.
//
// **The declaration went the next day (item AQ), so there is nothing left to read.** The one
// `false` among the thirteen ladder rows declared a fact that is not a calibration: that the
// configured backend calls a tool at all. It is a rung now (`livegate.ToolsUsable`), walked by
// the ladder heads, and both registry entries for it are deleted. Every row entry that
// remains either refuses on a mismatch or is hermetic and reads no configuration to refuse
// over, so the verdict a row gets is decided by the two routes below and by nothing else.
//
// The two routes, asked apart rather than defaulted together: a `kind: row` entry is a
// declaration ABOUT THE ROW; a role the row needs because its CASE grades a tuned element
// carries no such declaration, and the row applies `requireCalibratedForCase` for every role
// the rubric names. The absence of a registry entry is therefore GENERAL — the row is not
// tuned — and a role that IS claimed and not matched is REFUSED.
func ladderCalibrationVerdicts(cal libbench.CalibrationFile, r libbench.LadderRow, arm libbench.Config) ([]ladderRowVerdict, string) {
	roles, why := ladderRowRoles(cal, r)
	if len(roles) == 0 {
		return nil, why
	}
	out := make([]ladderRowVerdict, 0, len(roles))
	for _, role := range roles {
		rc, found := cal.Role(role)
		if !found {
			out = append(out, ladderRowVerdict{Role: role, Label: planUnknown,
				Detail: "the role is not declared in the tuning registry"})
			continue
		}
		got, readable := libbench.ArmValue(arm, rc.Key)
		if !readable {
			out = append(out, ladderRowVerdict{Role: role, Label: planUnknown,
				Detail: fmt.Sprintf("the role names key %q, which the arm has no field for", rc.Key)})
			continue
		}
		d := rc.Decide(got, testBackendConfigPath, testCalibrationPath)
		if d.Runs {
			out = append(out, ladderRowVerdict{Role: role, Label: planCalibrated,
				Detail: strings.TrimSpace(d.Note)})
			continue
		}
		out = append(out, ladderRowVerdict{Role: role, Label: planRecorded, Detail: "" +
			"the arm names a model this row was not calibrated against, so the row RUNS and its " +
			"tuned claims are logged as " + libbench.OutcomeTag + " lines and decide nothing"})
	}
	return out, why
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

// calibrationRungHelper is the name a row calls to refuse a model it was not calibrated
// against. It is spelled once, here, for the reason `libbench/calibration_test.go` spells it
// once: the checks below are text searches, and a search for a name nobody uses passes
// vacuously.
const calibrationRungHelper = "requireCalibrated"

// mismatchSuffix turns a configured model name into one nothing in the registry has in
// scope. It is appended to whatever the committed arm names rather than being a name of its
// own, so this file still holds no model name — `manifest/never.md`'s *The model*.
const mismatchSuffix = "-but-not-really"

// mismatchedArm is the committed arm with every model-naming key made un-calibrated.
//
// The arm is a VALUE the caller varies, and the committed file is not edited: a test that
// edits the configuration in order to observe the configuration being read manufactures the
// condition it claims to be checking, which is the defect this whole registry exists one
// level above. An empty key stays empty — a deployment that configures no cross-encoder is a
// real deployment, and inventing a value for it would change what the plan is asked about.
func mismatchedArm(arm libbench.Config) libbench.Config {
	bump := func(s string) string {
		if strings.TrimSpace(s) == "" {
			return s
		}
		return s + mismatchSuffix
	}
	arm.Model = bump(arm.Model)
	arm.EmbedModel = bump(arm.EmbedModel)
	arm.RerankModel = bump(arm.RerankModel)
	return arm
}

// calibrationRungDefinedIn reports whether the calibration rung's helper is DEFINED in a
// package's own directory.
//
// This is the fact that decides L, and it is decided by reading the tree rather than by
// reading a declaration about the tree. `requireCalibrated` is an unexported helper of an
// external test package: a row can only reach it if it is declared beside the row, in the
// same package. Where it is not, the row cannot refuse a model mismatch whatever any file
// says about it — which is the state the `pkg` module has been in since its two rows were
// registered, and the state the plan did not read.
func calibrationRungDefinedIn(t *testing.T, pkgDir string) bool {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(ladderRepoRoot, pkgDir))
	require.NoErrorf(t, err, "reading package directory %s", pkgDir)
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		if strings.Contains(readRepoFile(t, pkgDir+"/"+e.Name()), "func "+calibrationRungHelper) {
			return true
		}
	}
	return false
}

// TestThePlanSaysWhatEachRowWillDoOnAMismatch is L's pin: the plan's line for a row is what
// that row does when run, on an arm naming a model nothing was calibrated against, in both
// directions.
//
// # Why the comparison is against the SOURCE
//
// The plan reads the registry. Checking it against the registry would compare a statement
// with itself. What a row DOES is decided by whether it applies the rung, and the rung is a
// helper declared in one package — so the second route is `calibrationRungDefinedIn`, which
// reads the tree. For the two `pkg` rows that route is decisive and touches no registry at
// all: the helper is declared nowhere in that package, so neither row can refuse, and a plan
// line predicting a refusal there is wrong however the entry is written.
//
// For the root module's case-graded rows the two routes share the case registry — the plan
// derives the roles from the rubric and the row applies the rung for the roles the rubric
// declares — and the check is correspondingly weaker: it establishes that the rung is
// reachable where a refusal is predicted, not that the rubric was read twice the same way.
// `TestEveryRegisteredRowExistsAndSkipsWhenItSaysItDoes` holds the other half, binding each
// registry ROW entry to its own source.
//
// Offline: it loads three committed files and reads sources by path. Nothing dials, nothing
// reads the environment, nothing is set.
func TestThePlanSaysWhatEachRowWillDoOnAMismatch(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestThePlanSaysWhatEachRowWillDoOnAMismatch")()
	l := loadLadderRegistry(t)
	cal := loadCalibrationRegistry(t)

	configs, err := libbench.LoadConfigs(testBackendConfigPath)
	require.NoErrorf(t, err, "the committed test configuration %s must load", testBackendConfigPath)
	require.Lenf(t, configs, 1, "%s holds exactly one arm", testBackendConfigPath)
	matched := configs[0]
	mismatched := mismatchedArm(matched)

	// Direction one — the arm the repository commits. Every tuned row is calibrated against
	// the model it names, so the plan predicts no refusal and no mis-calibrated run. This is
	// the direction that is true today by coincidence of the configuration, which is why it
	// is asserted rather than assumed: it is what `59bb737a` made true and what made L
	// invisible.
	for _, r := range l.Rows {
		vs, why := ladderCalibrationVerdicts(cal, r, matched)
		for _, v := range vs {
			require.Equalf(t, planCalibrated, v.Label,
				"%s [%s] on the committed arm (%s): %s", r.Site(), v.Role, why, v.Detail)
		}
	}

	// Direction two — an arm naming a model nothing has in scope. The verdicts are logged
	// as well as asserted: this is the plan a reader would get on a re-configured
	// deployment, and it is the half nobody could see before, because the committed arm
	// happens to name the calibrated model for every row.
	seen := map[string]int{}
	var b strings.Builder
	b.WriteString("the plan on an arm naming a model nothing has in scope:\n")
	for _, r := range l.Rows {
		vs, why := ladderCalibrationVerdicts(cal, r, mismatched)
		if len(vs) == 0 {
			fmt.Fprintf(&b, "  %-10s %s\n", planGeneral, r.Site())
		}
		for _, v := range vs {
			fmt.Fprintf(&b, "  %-10s %s [%s]\n", v.Label, r.Site(), v.Role)
		}
		if len(vs) == 0 {
			seen[planGeneral]++
			// What a GENERAL prediction can be checked against, and what it cannot. It
			// cannot be checked against the row's source: one file declares several rows
			// (`librarian_gate_test.go` holds two, and one of them IS calibrated through
			// the shared `runGateCase`), so the helper appearing in a file says nothing
			// about a particular row in it — and a case-graded row calls
			// `requireCalibratedForCase` whether or not its case declares a tuned
			// element, because reading the rubric is that helper's job. What IS checkable
			// is that no registry entry claims the row: an entry the plan's role
			// derivation failed to pick up would make this line a silent "no calibration
			// needed" over a declared one.
			for _, role := range libbench.Roles() {
				_, declared := cal.RowEntry(r.Row, role)
				require.Falsef(t, declared,
					"%s: the plan calls it %s (%s), and %s declares it tuned to role %s",
					r.Site(), planGeneral, why, testCalibrationPath, role)
			}
			continue
		}
		for _, v := range vs {
			seen[v.Label]++
			switch v.Label {
			case planRecorded:
				require.Truef(t, calibrationRungDefinedIn(t, r.Package),
					"%s [%s]: the plan predicts %s, and %s declares no %s for the row to apply — "+
						"the prediction cannot happen",
					r.Site(), v.Role, planRecorded, r.Package, calibrationRungHelper)
			case planCalibrated:
				// The only way to be calibrated against a model nothing has in scope is a
				// role whose identity the configuration cannot state at all, and that
				// verdict has to say so rather than reading as a comparison that was made.
				require.Containsf(t, v.Detail, "NOT VERIFIABLE",
					"%s [%s]: the arm names no calibrated model and the plan says %s",
					r.Site(), v.Role, planCalibrated)
			default:
				t.Fatalf("%s [%s]: %s — %s", r.Site(), v.Role, v.Label, v.Detail)
			}
		}
	}

	t.Logf("%s", b.String())

	// The distinction is what this test is for, so a run that saw only one side of it has
	// not exercised it. Both must occur over the thirteen.
	require.NotZerof(t, seen[planRecorded], "no row was predicted to record its tuned claims; the check is vacuous")

	// # TWO VERDICTS, and the pin that kept it at two is REMOVED — 2026-09-03, item AT
	//
	// On an arm naming a model nothing has in scope the plan says REFUSED (the row is tuned
	// and will not run) or GENERAL (it is not tuned). A THIRD state — tuned, mismatched, and
	// running anyway — is what `MISMATCHED` was added for on 2026-09-03 (`83514f0a`) and what
	// item AQ removed the same day.
	//
	// A pin stood here asserting that **no ladder row's registry entry declares
	// `skip_on_mismatch: false`**, so that writing one again would go red at the declaration
	// before a verdict was built to describe it. **That field no longer exists** (item AT):
	// it decided nothing at run time, and this pin was observing a DECLARATION about a body
	// when the body is what decides. The mistake it was insuring against is now caught where
	// it happens, by `TestEveryRegisteredRowExistsAndRefusesIfItIsALadderRow` in
	// `libbench`, which asks this same ladder which registered rows reach a backend and
	// requires each of their bodies to call the rung. It is red at the same moment — writing
	// the entry — and it does not depend on a boolean being written correctly.
	//
	// **What is NOT claimed by the removal**: that the state is unreachable. It is reachable.
	// The rungs above decide ACCESS — configuration, model, base_url, credential, dial,
	// `livegate.ToolsUsable` — and none of them compares the configured model against the
	// calibrated one. A ladder row on a backend that is up and calls tools, configured with a
	// model nothing has in scope, clears every rung and runs. What stops it running
	// mis-calibrated is `requireCalibrated` in its body, and that is now what is pinned.

	// A fourth verdict (MISMATCHED) and a vacuity guard for it stood here until 2026-09-03
	// (open.md item AQ). Its only subject was the one row declared skip_on_mismatch: false,
	// and that declaration is gone — the fact it declared is a rung now. See the note at the
	// verdict constants.
	t.Logf("on an arm naming no calibrated model, the plan predicts: %d %s, %d %s, %d %s",
		seen[planRecorded], planRecorded,
		seen[planCalibrated], planCalibrated, seen[planGeneral], planGeneral)

	// And the module L is about, pinned without the registry: the helper is declared nowhere
	// in it, so no row of it can refuse, and no line of the plan may say it will.
	pkgRows := 0
	for _, r := range l.Rows {
		if r.Module != libbench.LadderModulePkg {
			continue
		}
		pkgRows++
		require.Falsef(t, calibrationRungDefinedIn(t, r.Package),
			"%s declares no %s, and one appearing there changes what every plan line for this "+
				"module means", r.Package, calibrationRungHelper)
		vs, why := ladderCalibrationVerdicts(cal, r, mismatched)
		for _, v := range vs {
			require.NotEqualf(t, planRecorded, v.Label,
				"%s [%s] (%s): the plan predicts a refusal in a module that has no rung to refuse with",
				r.Site(), v.Role, why)
		}
	}
	require.NotZerof(t, pkgRows, "no %s-module row was examined; a scan that finds nothing is not a check",
		libbench.LadderModulePkg)
}

// mcpRoundTripRow is the row item C is about: the MCP round-trip, whose leak assertion reads
// one form of `pkg/librarian/chatleak`'s catalogue and which the plan called GENERAL until
// 2026-09-04. It is spelled here so a rename fails the check below rather than emptying it.
const mcpRoundTripRow = "TestLibrarianE2E_MCP"

// TestTheMCPRoundTripIsTunedAndThePlanSaysSo is item C's pin, and it NAMES the row.
//
// # Why a named pin, when the plan is already checked
//
// `TestThePlanSaysWhatEachRowWillDoOnAMismatch` walks all thirteen and asserts the shape of
// each verdict, but its GENERAL branch asserts only that no registry entry claims a row it
// calls general — which is exactly what is true again the moment the entry is deleted. So the
// generic check is CONSISTENT with the defect: take the two entries out and the plan says
// GENERAL, the GENERAL branch agrees, and everything is green. What must be pinned is the
// classification itself, of this row, and that can only be written down by name.
//
// Deleting either entry is red here. Deleting both is red here. Registering the row against a
// model nothing has in scope is red in the committed-arm direction below.
//
// Offline: two committed registries and the committed arm. Nothing dials, nothing is set.
func TestTheMCPRoundTripIsTunedAndThePlanSaysSo(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheMCPRoundTripIsTunedAndThePlanSaysSo")()
	l := loadLadderRegistry(t)
	cal := loadCalibrationRegistry(t)

	var row libbench.LadderRow
	found := false
	for _, r := range l.Rows {
		if r.Row == mcpRoundTripRow {
			row, found = r, true
		}
	}
	require.Truef(t, found, "%s names no row %s; the pin is reading the wrong registry or the row "+
		"was renamed", testLadderPath, mcpRoundTripRow)

	// The classification, at its source: the registry claims this row for the LLM role. Its
	// leak assertion is a catalogue of measured chat templates, so a model outside the
	// catalogue passes it without it having asked anything — which is why it is not general.
	entry, declared := cal.RowEntry(mcpRoundTripRow, libbench.RoleLLM)
	require.Truef(t, declared,
		"%s is a ladder row whose leak assertion reads pkg/librarian/chatleak — a catalogue of the "+
			"chat templates that have been MEASURED — and %s declares it tuned to no model. A model "+
			"whose scaffolding is in no entry of that catalogue passes the assertion vacuously, so "+
			"an unregistered row here is the plan calling a silent check a general one",
		row.Site(), testCalibrationPath)
	require.Equalf(t, "control-token-leak", entry.Property,
		"%s: the property this row is tuned to is the one whose text already says the PROPERTY "+
			"carries over to another model and the PATTERNS do not", row.Site())

	// Every model in scope for the role, so that adding one and leaving this row behind is red
	// here as well as in the skew check — which reports a count and does not say which row.
	rc, ok := cal.Role(libbench.RoleLLM)
	require.True(t, ok, "the LLM role is declared")
	for _, m := range rc.Models {
		_, has := entryFor(cal, mcpRoundTripRow, m.Model)
		require.Truef(t, has,
			"%s carries no entry for the model %s has in scope named %q: a catalogue is per template, "+
				"so a model in scope with no entry for this row is a row asserting about a spelling "+
				"nobody measured against it", row.Site(), testCalibrationPath, m.Model)
	}

	// And what the plan says, in both directions — the classification is only worth writing if
	// it changes what the row does.
	configs, err := libbench.LoadConfigs(testBackendConfigPath)
	require.NoErrorf(t, err, "the committed test configuration %s must load", testBackendConfigPath)
	require.Lenf(t, configs, 1, "%s holds exactly one arm", testBackendConfigPath)

	on, why := ladderCalibrationVerdicts(cal, row, configs[0])
	require.Lenf(t, on, 1, "%s: one role, the LLM's (%s)", row.Site(), why)
	require.Equalf(t, planCalibrated, on[0].Label,
		"%s on the committed arm: %s", row.Site(), on[0].Detail)

	// RECORDED here is the CLAIM's, not the row's — 2026-09-04, the split; since 2026-10-22 the
	// claim is recorded rather than refused, and the split keeps the transport's verdict apart. The plan's verdict is
	// a statement about the row's registry entry, and this row applies its rung inside a subtest
	// around the tuned claim, so on a mismatched arm the transport runs to completion and the
	// leak claim is what refuses. The plan has no vocabulary for that distinction and is not
	// given one: item AQ removed a fourth verdict, and a verdict is not what decides this — the
	// body is. What reads the body is TestTheTransportRunsUncalibratedAndTheLeakClaimDoesNot in
	// the `tests` package, and it is where the distinction is pinned.
	off, _ := ladderCalibrationVerdicts(cal, row, mismatchedArm(configs[0]))
	require.Lenf(t, off, 1, "%s: one role on the mismatched arm too", row.Site())
	require.Equalf(t, planRecorded, off[0].Label,
		"%s on an arm naming a model nothing has in scope: the plan must say its tuned claim is "+
			"RECORDED, because its patterns are not that model's and its red would say only that", row.Site())
	t.Logf("%s: %s on the committed arm, %s on an arm naming a model nothing has in scope",
		row.Site(), planCalibrated, planRecorded)
}

// entryFor is the registry's row entry for one function and one model, whichever role it names.
func entryFor(cal libbench.CalibrationFile, fn, model string) (libbench.TunedEntry, bool) {
	for _, e := range cal.Tuned {
		if e.Kind == libbench.KindRow && e.Func == fn && e.Model == model {
			return e, true
		}
	}
	return libbench.TunedEntry{}, false
}

// toolRungCall is the rung a chat ladder head must walk before it hands a backend to a row
// whose subject is downstream of a tool call. Spelled once, because the check below is a text
// search and a search for a name nobody uses passes vacuously.
const toolRungCall = "livegate.ToolsUsable"

// chatLadderHead is the head those rows declare in ladder.yaml, and embedderLadderHead is the
// one the two embedder rows declare. They are compared against the file rather than listed as
// a second registry: `TestEveryLadderRowIsRegisteredAndEveryRegisteredRowExists` already holds
// the rows, and what is asserted below is a property of the HEADS those rows name.
const (
	chatLadderHead     = "testConfiguredBackend"
	embedderLadderHead = "testEmbedderBackend"
)

// TestEveryChatLadderHeadWalksTheToolRung is the other half of item AQ: the rung exists, and
// every row downstream of a tool call is behind it.
//
// # Why this is a source check
//
// A run cannot observe it. A session on a host whose backend calls tools sees the rung clear
// and sees nothing at all if a head stops calling it — the rows run exactly as before and pass
// or fail on their own subjects. What has to be observed is that somebody CALLS it, which is a
// fact about the source, the same shape as
// `internal/archlint/ordering_ownership_test.go`'s dead-seam rule.
//
// # It is the same shape as a pin removed the day before, and the difference is the claim
//
// `TestEveryLadderHeadProducesResidencyEvidence` stood a few lines below and was deleted on
// 2026-09-03 (item AO). Its shape was not why: it was deleted because the claim it supported —
// that a run produces evidence it evicted nothing — was withdrawn, the harm behind it not
// being harm. **This one's claim is live**: a backend that will not call a tool cannot serve
// `ask_the_librarian`, and a row asked to grade one is grading nothing. If that is ever
// answered the way residency was, this goes with it.
//
// # Which rows are behind it, and which are deliberately not
//
// Every row whose head is `testConfiguredBackend` — the ten in this package's chat set, the
// `tests` row and both `pkg` rows — walks it. The two rows whose head is `testEmbedderBackend`
// do NOT: they contact the embedding endpoint and never a chat model, so a chat backend that
// will not call a tool costs them nothing, and failing them for it would be the widening this
// ladder exists to prevent. That exclusion is asserted here too, or it is only a comment.
//
// Offline: it reads three committed sources by path. Nothing dials, nothing is set.
func TestEveryChatLadderHeadWalksTheToolRung(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEveryChatLadderHeadWalksTheToolRung")()
	l := loadLadderRegistry(t)

	// The head each row names, taken from the registry rather than from a list here.
	heads := map[string]map[string]bool{} // package -> head -> present
	for _, r := range l.Rows {
		if heads[r.Package] == nil {
			heads[r.Package] = map[string]bool{}
		}
		heads[r.Package][r.Head] = true
	}

	chatPackages := 0
	for pkg, hs := range heads {
		file := pkg + "/testconfig_test.go"
		if hs[chatLadderHead] {
			chatPackages++
			calls, ok := headCallsRung(t, file, chatLadderHead)
			require.Truef(t, ok, "%s declares no %s, and its rows name it as their head",
				pkg, chatLadderHead)
			require.Truef(t, calls,
				"%s's %s does not call %s.\n"+
					"Every row whose head this is asks a question the backend answers by calling "+
					"tools, and a backend that will not call one is UNUSABLE for the librarian in "+
					"the same way a backend that will not connect is. Without this rung such a row "+
					"reports its own subject failing, when what failed was access.",
				pkg, chatLadderHead, toolRungCall)
		}
		if hs[embedderLadderHead] {
			calls, ok := headCallsRung(t, file, embedderLadderHead)
			require.Truef(t, ok, "%s declares no %s", pkg, embedderLadderHead)
			require.Falsef(t, calls,
				"%s's %s calls %s. Its rows contact the embedding endpoint and never a chat "+
					"model, so a chat backend that will not call a tool is not their concern, and "+
					"failing them for it widens their preconditions past their subject.",
				pkg, embedderLadderHead, toolRungCall)
		}
	}
	require.NotZerof(t, chatPackages, "no package declaring %s was examined; a scan that finds "+
		"nothing is not a check", chatLadderHead)
	t.Logf("%d package(s) declare %s, and every one of them walks %s",
		chatPackages, chatLadderHead, toolRungCall)
}

// headCallsRung reports whether the named ladder head CALLS [toolRungCall], and whether the
// head was found at all.
//
// It reads calls out of the syntax tree rather than searching the text, and the difference is
// not fastidiousness: the first version of this check was a `strings.Contains` over the head's
// body, and the break that was supposed to demonstrate it — replacing the call with `if false`
// — PASSED, because the sentence explaining the rung sits inside the same body and carries the
// name. A pin a comment can satisfy observes nothing. `manifest/never.md`: break the wiring,
// not the function.
func headCallsRung(t *testing.T, file, fn string) (calls, found bool) {
	t.Helper()
	src := readRepoFile(t, file)
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, file, src, 0)
	require.NoErrorf(t, err, "parse %s", file)
	pkgName, sel, ok := strings.Cut(toolRungCall, ".")
	require.Truef(t, ok, "%q is not a package-qualified call", toolRungCall)
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Name.Name != fn || fd.Body == nil {
			continue
		}
		found = true
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			se, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || se.Sel.Name != sel {
				return true
			}
			if id, ok := se.X.(*ast.Ident); ok && id.Name == pkgName {
				calls = true
			}
			return true
		})
	}
	return calls, found
}

// # TestEveryLadderHeadProducesResidencyEvidence stood here — REMOVED 2026-09-03 (open.md
// item AO), one day after it was written.
//
// **What it asserted.** That every ladder head — `internal/librariansrc`, `tests` and
// `pkg/librarian`, the three packages whose `testconfig_test.go` resolves the test
// configuration — called `livegate.ResidencyUnchanged`. It was the WIRING half of item M:
// a head that stopped recording what the endpoint held before it asked anything would lose
// that recording silently, and an absent recording reads in a log exactly like an
// unchanged one.
//
// **Why the claim is withdrawn rather than the test relocated.** Its subject is gone.
// `livegate.ResidencyUnchanged`, `livecfg.Resident` and `livecfg.ResidentNames` are deleted,
// because the harm they were evidence about is not harm: an endpoint that evicts what it
// holds in order to serve the model it is configured for is doing what it was configured to
// do, and its own logs are where that is visible; one that refuses the request instead
// states its reason, and the rung that got the refusal fails carrying those words. A pin
// that a head records something no longer worth recording would be a pin on a habit.
//
// **What is NOT withdrawn with it.** That a head must resolve the test configuration and
// walk the reachability rungs is unchanged, and `TestEveryLadderRowEnforcesWhatItDeclaresIt
// Needs` still holds each head against what its rows declare they need. What no longer has
// a pin — because it no longer has a subject — is anything about what an endpoint is
// holding.

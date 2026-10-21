package libbench

// The check over the tuning registry: that what a site declares and what the registry
// declares are the same thing, in both directions, and that no model in scope is better
// covered than another.
//
// # Why the check is here and not beside each tuned test
//
// Because the questions it asks are about the WHOLE set. "Is this element registered" can
// be asked one element at a time; "does every property of this role have a test for every
// model in scope" cannot be asked anywhere except where all of them are visible. That is
// the shape `principles/gate-test-acceptance.md` §8 was reaching for, and it is why the
// registry is one file rather than a declaration scattered over the tests.
//
// # Everything here is hermetic
//
// No endpoint, no model, no credential, no network. It reads two files inside the
// repository and the case registry that is already in this process, and it scans source
// files by path. `internal/` restricts importing, not the filesystem, and a relative path
// from this package's directory is the whole resolution — there is no environment variable
// and no search path, so it cannot be pointed at the deployment's file.

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// calibrationPath and armPath are the two files: what the tuned tests were calibrated
// against, and what the gates ask.
const (
	calibrationPath = "../testdata/calibration.yaml"
	armPath         = "../testdata/embedder.yaml"
	repoRoot        = "../../.."
	// ladderPath is the third: which rows reach a backend. It is read here as of
	// 2026-09-03 (item AT), because that is what decides whether a registered row must
	// refuse a model it was not calibrated against.
	ladderPath = "../testdata/ladder.yaml"
)

func loadCalibrationForTest(t *testing.T) CalibrationFile {
	t.Helper()
	cal, err := LoadCalibration(calibrationPath)
	require.NoError(t, err, "the tuning registry must load; it is committed, so a parse failure is a defect in the repository")
	return cal
}

// TestTheRegistryIsWellFormed is the first rung: every check below is only as good as the
// file being the thing its author believed they wrote.
func TestTheRegistryIsWellFormed(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheRegistryIsWellFormed")()
	cal := loadCalibrationForTest(t)
	if faults := cal.Malformed(); len(faults) > 0 {
		t.Fatalf("the tuning registry %s is malformed:\n  %s", calibrationPath, strings.Join(faults, "\n  "))
	}
	t.Logf("registry coverage table:\n%s", cal.Report())
}

// TestEveryTunedElementIsRegisteredAndEveryRegisteredElementIsTuned closes the drift in
// both directions.
//
// One direction alone is not enough and the asymmetry is the reason the check is written
// this way. A registry that only checks "every entry resolves" goes green when an element
// silently loses its declaration — which is the exact edit that turns a tuned test back
// into an unmarked one, the defect the whole split exists to undo. A check that only walks
// the rubrics goes green when an entry is left behind naming a case that no longer holds
// the element, and a stale entry is what makes a count wrong.
func TestEveryTunedElementIsRegisteredAndEveryRegisteredElementIsTuned(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEveryTunedElementIsRegisteredAndEveryRegisteredElementIsTuned")()
	cal := loadCalibrationForTest(t)

	// Sites → registry.
	seen := map[string]bool{}
	for _, name := range CaseNames() {
		c := Cases[name]
		rk, ok := c.(Rubricked)
		if !ok {
			continue
		}
		for _, e := range rk.Rubric().Elements {
			if !e.Tuned.Declared() {
				continue
			}
			seen[name+"/"+e.Name] = true
			entry, found := cal.ElementCalibration(name, e.Name)
			require.Truef(t, found,
				"%s/%s declares itself tuned to %s and the registry %s has no entry for it: "+
					"an unregistered tuned element is not counted by the coverage check, which is "+
					"the whole point of declaring it",
				name, e.Name, e.Tuned, calibrationPath)
			require.Equalf(t, entry.Role, e.Tuned.Role, "%s/%s: role at the site and in the registry", name, e.Name)
			require.Equalf(t, entry.Property, e.Tuned.Property, "%s/%s: property at the site and in the registry", name, e.Name)
		}
	}

	// The census, logged rather than asserted: it is what a report quotes and what makes
	// "ninety-odd general checks and a handful of tuned ones" a number instead of an
	// impression. It is not an assertion because the right count is whatever the rubrics
	// declare; what IS asserted is that the two declarations agree.
	general, tuned := 0, 0
	for _, name := range CaseNames() {
		rk, ok := Cases[name].(Rubricked)
		if !ok {
			continue
		}
		rub := rk.Rubric()
		g, u := 0, 0
		for _, e := range rub.Elements {
			if e.Tuned.Declared() {
				u++
			} else {
				g++
			}
		}
		// Object elements read the Result — the provenance object, the citations, the tool
		// calls, the trace — and none of them reads prose, so none can carry a spelling.
		g += len(rub.Object)
		general, tuned = general+g, tuned+u
		t.Logf("case %-20s %2d general, %2d tuned", name, g, u)
	}
	t.Logf("TOTAL over the case registry: %d general, %d tuned", general, tuned)

	// Registry → sites.
	for _, entry := range cal.Tuned {
		if entry.Kind != KindElement {
			continue
		}
		require.Truef(t, seen[entry.Case+"/"+entry.Element],
			"the registry %s declares %s tuned to %s/%s, and no element of that name in that case "+
				"carries the declaration: either the site lost it (the tuning is now unmarked) or the "+
				"entry is stale (the count is now wrong)",
			calibrationPath, entry.Site(), entry.Role, entry.Property)
	}
}

// TestEveryRegisteredRowExistsAndRefusesIfItIsALadderRow resolves the row entries against
// the source, across both modules.
//
// It reads files by path rather than importing anything: two of these rows are in the
// `pkg` module, which the root module's own tests cannot import, and one of them is in an
// external test package this one cannot see either. A path is what both have in common.
//
// The refusal half is the one that matters. That a row refuses a model it was not calibrated
// against is a claim about behaviour, and a claim about behaviour that nothing checks is a
// comment.
//
// # What decides which half applies — item AT, 2026-09-03
//
// **The ladder, and no longer a flag in the entry.** Until this date the entry carried
// `skip_on_mismatch`, and this check read it: `true` demanded the call, `false` forbade it.
// That made a mis-written flag redirect the check rather than fail it, and it needed a second
// check elsewhere (`TestThePlanSaysWhatEachRowWillDoOnAMismatch`) to forbid a ladder row from
// declaring `false` — the guarantee stated as a conjunction of two checks over a declaration,
// when the declaration is not what decides.
//
// What decides is whether the row REACHES A BACKEND, and `ladder.yaml` is where that is
// written. So the key is the ladder:
//
//   - **a registered row that is a ladder row must call the helper.** It can be run against a
//     backend configured with a model nothing has in scope — the reachability rungs decide
//     access and never calibration, so being up, reachable and willing to call a tool is not
//     being the model the entry was tuned against — and a tuned row that runs there measures
//     neither the model nor the path.
//   - **a registered row that is not a ladder row must not.** It reads no configuration, so it
//     has nothing to compare; a call appearing in one is that row acquiring a dependency on a
//     backend it exists not to need.
//
// This is red at the same moment the old pair was: writing an entry for a ladder row whose
// body does not refuse fails here, before anything is built to describe the exception.
func TestEveryRegisteredRowExistsAndRefusesIfItIsALadderRow(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEveryRegisteredRowExistsAndRefusesIfItIsALadderRow")()
	cal := loadCalibrationForTest(t)
	lad, err := LoadLadder(ladderPath)
	require.NoErrorf(t, err, "the committed ladder registry %s must load; without it this check "+
		"cannot tell which registered rows reach a backend", ladderPath)

	// A registry entry names a file and a function, and so does a ladder row. The PAIR is the
	// key: a function of the same name in another file is a different row, and must not be
	// mistaken for one that reaches a backend.
	onLadder := make(map[string]LadderRow, len(lad.Rows))
	for _, r := range lad.Rows {
		onLadder[r.File+"::"+r.Row] = r
	}

	rows, reaching := 0, 0
	for _, entry := range cal.Tuned {
		if entry.Kind != KindRow {
			continue
		}
		rows++
		path := filepath.Join(repoRoot, entry.File)
		src, err := os.ReadFile(path)
		require.NoErrorf(t, err, "the registry names %s, which cannot be read", entry.File)

		calls, ok := funcAppliesTheRung(t, entry.File, string(src), entry.Func)
		require.Truef(t, ok, "the registry names %s in %s and no such test function is there",
			entry.Func, entry.File)
		if calls {
			// The rung's result is the stance, and the stance is how a tuned claim is made
			// (stance.go). A call whose result is dropped applies a rung that decides nothing:
			// the tuned claim beside it would fail the gate on a model it was not tuned to.
			require.Falsef(t, funcDiscardsTheStance(t, entry.File, string(src), entry.Func),
				"%s calls the calibration rung and drops what it returns; the tuned claim it guards "+
					"is made through the stance (libbench.Stance.Claim), or it fails the gate on a "+
					"model it was not calibrated against", entry.Site())
		}
		row, reachesABackend := onLadder[entry.File+"::"+entry.Func]
		if reachesABackend {
			reaching++
			require.Truef(t, calls,
				"%s is a LADDER row (%s in %s, head %s), so it reaches a backend, and the registry "+
					"declares it tuned to one model. Its body never calls %s, so nothing stops it "+
					"running against a model it was not calibrated against — the reachability rungs "+
					"decide access, not calibration. Either the body applies the rung, or the entry "+
					"comes out because the property it names is not this model's.",
				entry.Site(), row.Site(), ladderPath, row.Head, calibrationHelper)
		} else {
			require.Falsef(t, calls,
				"%s is registered and is NOT a ladder row in %s, so it reads no configuration and has "+
					"no configured model to compare against — and its body calls %s. Either it has "+
					"acquired a dependency on a backend it exists not to need, or it belongs on the "+
					"ladder and is not registered there.",
				entry.Site(), ladderPath, calibrationHelper)
		}
	}
	require.NotZero(t, rows, "no row entries were examined; a scan that finds nothing is not a check")
	require.NotZerof(t, reaching, "no registered row is a ladder row, so the half of this check that "+
		"demands a refusal passed over an empty set; that half is the guarantee, and it must have a "+
		"subject in %s", ladderPath)
	t.Logf("%d registered row(s) resolved against the source; %d of them reach a backend", rows, reaching)
}

// calibrationHelpers is what a row calls to refuse a model it was not calibrated against —
// the rung itself and the form that applies it for every role a case's rubric declares. Both
// count: a row that reaches the rung through the case wrapper has applied it.
//
// They are spelled once, here, because a check for a name nobody uses passes vacuously.
var calibrationHelpers = []string{"requireCalibrated", "requireCalibratedForCase"}

// calibrationHelper is the first of them, for a failure message that has to name one thing to
// write.
const calibrationHelper = "requireCalibrated"

// funcAppliesTheRung reports whether a named top-level function CALLS one of the rung helpers,
// and whether the function is there at all.
//
// # It reads calls out of the syntax tree, and does not search the text — AQ, 2026-09-03
//
// The same check on the ladder heads was a `strings.Contains` over the function body until
// 2026-09-03, and the break that replaced its call with `if false` PASSED: the comment
// explaining the rung sits inside the same body and carries the name. `manifest/never.md` took
// the lesson — *a pin a comment can satisfy observes nothing* — and this is the other place it
// applies, now that this check is the whole of the guarantee rather than half of it (item AT).
//
// The match is on the callee's identifier. Both helpers are unexported functions of the
// package under test, so the call is a bare `*ast.Ident` and never a selector.
func funcAppliesTheRung(t *testing.T, name, src, fn string) (calls, found bool) {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, 0)
	require.NoErrorf(t, err, "parse %s", name)
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Name.Name != fn || fd.Body == nil {
			continue
		}
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			ce, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			id, ok := ce.Fun.(*ast.Ident)
			if !ok {
				return true
			}
			for _, h := range calibrationHelpers {
				if id.Name == h {
					calls = true
					return false
				}
			}
			return true
		})
		return calls, true
	}
	return false, false
}

// funcDiscardsTheStance reports whether a named top-level function calls a rung helper as a
// bare statement — its result unused. A closure inside the function counts; it is the same
// body.
func funcDiscardsTheStance(t *testing.T, name, src, fn string) bool {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, 0)
	require.NoErrorf(t, err, "parse %s", name)
	discards := false
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Name.Name != fn || fd.Body == nil {
			continue
		}
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			es, ok := n.(*ast.ExprStmt)
			if !ok {
				return true
			}
			ce, ok := es.X.(*ast.CallExpr)
			if !ok {
				return true
			}
			if id, ok := ce.Fun.(*ast.Ident); ok {
				for _, h := range calibrationHelpers {
					if id.Name == h {
						discards = true
					}
				}
			}
			return true
		})
	}
	return discards
}

// TestNoModelInScopeIsBetterCoveredThanAnother is the skew check itself, over the file as
// it stands.
func TestNoModelInScopeIsBetterCoveredThanAnother(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNoModelInScopeIsBetterCoveredThanAnother")()
	cal := loadCalibrationForTest(t)
	if skew := cal.Skew(); len(skew) > 0 {
		t.Fatalf("the models in scope are unequally covered:\n  %s", strings.Join(skew, "\n  "))
	}
	for _, r := range Roles() {
		rc, _ := cal.Role(r)
		t.Logf("role %s: %d propert(ies), %d model(s) in scope", r, len(rc.Properties), len(rc.Models))
	}
}

// TestASecondModelWithoutItsTestsIsRed is what the check reports when a model is added and
// its tuned tests are not — §5's question, answered without editing the committed file.
//
// It is hermetic and in memory: the registry on disk is loaded, a second model is appended
// to each role that has properties, and the same Skew is asked. Nothing is written.
func TestASecondModelWithoutItsTestsIsRed(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestASecondModelWithoutItsTestsIsRed")()
	cal := loadCalibrationForTest(t)
	require.Empty(t, cal.Skew(), "precondition: the file as committed is not skewed")

	var expected []string
	for i := range cal.Roles {
		if len(cal.Roles[i].Properties) == 0 {
			continue
		}
		cal.Roles[i].Models = append(cal.Roles[i].Models, CalibratedModel{Model: "a-second-model", Verifiable: true})
		for _, p := range cal.Roles[i].Properties {
			expected = append(expected, string(cal.Roles[i].Role)+"/"+p.Name)
		}
	}
	require.NotEmpty(t, expected, "precondition: at least one role has properties to be uncovered")

	skew := cal.Skew()
	require.Len(t, skew, len(expected),
		"one line per property the added model covers with nothing:\n  %s", strings.Join(skew, "\n  "))
	for _, want := range expected {
		parts := strings.SplitN(want, "/", 2)
		found := false
		for _, line := range skew {
			if strings.Contains(line, "role "+parts[0]+":") && strings.Contains(line, "\""+parts[1]+"\"") {
				found = true
			}
		}
		require.Truef(t, found, "no line names %s; the check must say which property is uncovered, not merely that something is", want)
	}
	t.Logf("with a second model added and no tests written, the check reports:\n  %s", strings.Join(skew, "\n  "))
}

// TestTheCalibrationMatchesWhatIsConfigured is the rung a tuned test's skip rests on: for
// a role whose identity is verifiable, the model the registry names must be the model the
// test configuration names under that role's key.
//
// A mismatch is not a failure of this check — it is the CONDITION the tuned rows skip on,
// and it is legitimate (an operator configures a different model). What this asserts is
// that the comparison is well-defined: the key exists, it is one of the keys the arm
// actually holds, and the two files can be compared at all.
func TestTheCalibrationMatchesWhatIsConfigured(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheCalibrationMatchesWhatIsConfigured")()
	cal := loadCalibrationForTest(t)
	configs, err := LoadConfigs(armPath)
	require.NoError(t, err, "the test configuration must load")
	require.Len(t, configs, 1, "one arm, so a file that grows a second cannot have its first silently chosen")
	arm := configs[0]

	for _, rc := range cal.Roles {
		got, ok := ArmValue(arm, rc.Key)
		require.Truef(t, ok, "role %s names configuration key %q, which %s has no field for", rc.Role, rc.Key, armPath)
		for _, m := range rc.Models {
			if !m.Verifiable {
				t.Logf("role %s: identity not verifiable from configuration — %s", rc.Role, strings.TrimSpace(m.UnverifiableBecause))
				continue
			}
			if got == m.Model {
				t.Logf("role %s: %s names the model this role's tuned tests were calibrated against; they run", rc.Role, armPath)
			} else {
				t.Logf("role %s: %s names a model this role's tuned tests were NOT calibrated against; they will refuse to run", rc.Role, armPath)
			}
		}
	}
}

// TestTheDeclarationChangesNoElementsVerdict pins the one promise the split makes about
// the tests it marks: marking changes nothing about what they ask.
//
// `manifest/always-hold.md`'s standing requirement is that a split does not weaken an
// assertion. TunedTo is a decorator over a constructed element, so the way to show it is
// to build each tuned element twice — once bare, once decorated — and compare the verdicts
// over texts that exercise both sides of the predicate.
func TestTheDeclarationChangesNoElementsVerdict(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheDeclarationChangesNoElementsVerdict")()
	texts := []string{
		"",
		"   ",
		"The build tool's setup was documented on July 3, 2026.",
		"answer<|end|>",
		"answer <|channel|>commentary to=functions.search {\"q\":\"x\"}",
		"[analysis of the tradeoffs] is ordinary prose",
		"What would you like to know?",
		"I'm ready to help.",
		"【functions.search】",
		// The second model in scope, 2026-09-01: its template's delimiter and its way of
		// filling. Both sides of both predicates are exercised by the list above; these
		// keep the decorator check honest about the spellings that were added with it.
		"The answer.<think>reasoning</think>",
		"No corpus of files has been provided in your prompt.",
	}
	cases := []struct {
		name  string
		bare  RubricElement
		tuned RubricElement
	}{
		{"stripped_clean", FormElement("stripped_clean", noLeak),
			TunedTo(FormElement("stripped_clean", noLeak), RoleLLM, "control-token-leak")},
		{"no_control_leak", FormElement("no_control_leak", noControlLeak),
			TunedTo(FormElement("no_control_leak", noControlLeak), RoleLLM, "control-token-leak")},
		{"not_filler",
			FormLacks("not_filler", "what would you like to know", "i'm ready to help", "i am ready to help"),
			TunedTo(FormLacks("not_filler", "what would you like to know", "i'm ready to help", "i am ready to help"),
				RoleLLM, "filler-spelling")},
	}
	for _, c := range cases {
		require.Equal(t, c.bare.Name, c.tuned.Name, "%s: name", c.name)
		require.Equal(t, c.bare.Subject, c.tuned.Subject, "%s: subject", c.name)
		require.Equal(t, c.bare.Absent, c.tuned.Absent, "%s: negation", c.name)
		require.Equal(t, c.bare.Raw, c.tuned.Raw, "%s: raw", c.name)
		for _, s := range texts {
			require.Equalf(t, c.bare.Verdict(lowerNorm(s)), c.tuned.Verdict(lowerNorm(s)),
				"%s: the declaration changed the verdict on %q", c.name, s)
		}
	}
}

// ladderMarkers are the names a file mentions when it is part of the live ladder: the
// package that decides whether a live gate may run, and the three readers that walk its
// rungs over the repository's own test configuration.
//
// A file that mentions one of them is a file where a model name would be a model something
// ASKS. A file that mentions none of them cannot reach an endpoint through the ladder.
var ladderMarkers = []string{
	"livegate",
	"testConfiguredBackend(",
	"testEmbedderBackend(",
	"configuredBackend(",
}

// TestNoLadderFileNamesAModel is `manifest/never.md`'s rule where it bites — "A test names
// no model. The test configuration does." — and it is the half of §3 that says a general
// test does not name a model either.
//
// # It takes the names out of the registry
//
// The one place a model name belongs is the configuration, and the registry holds the
// calibration's copy of it. So the needles come from there: a name added to the registry is
// a name this check starts looking for, with nothing to keep in step by hand.
//
// # A VALUE on a LADDER FILE, and both halves of that were learned by getting it wrong
//
// A first attempt grepped the whole tree and found thirty-eight files. Every one was PROSE:
// comments recording what was measured against which model (`llm/client.go` on a Modelfile's
// temperature, `crossencoder.go` on two models' auto-read behaviour, `libbench/config.go` on
// what a var used to hold), and CORPUS TEXT (`cases.go`'s planted document says "the updated
// nomic-embed-text-v1.5 embedding model" — a fixture ABOUT an embedding model). Deleting any
// of those would delete the record of why a constant exists. So the check parses instead of
// grepping: only a string LITERAL counts, comments are not literals and are out by
// construction, and the literal must be the name EXACTLY rather than contain it.
//
// A second attempt kept every Go file in scope and found fourteen literals in six files.
// Every one of those is a HERMETIC FIXTURE: a stub /api/tags payload in `backendprobe`, a
// `Fingerprint` table row in `window_test.go`, an `LLMConfig` pointed at an unreachable
// address on purpose in `temperature_test.go`, a `VectorIndexConfig` whose chunk bound is
// what the test is about. None of them asks anything; the name is the SUBJECT of the test,
// not a backend it reaches.
//
// What the rule is actually for is the defect it was written after: "A gate asked
// Qwen3:1.7b for four months because a name was written into a test in 2026-06; it evicted
// the deployment's resident model on every run and its red could not be read." That is a
// LADDER file — one that can reach an endpoint — and that is the scope here. The fourteen
// hermetic literals are named in this comment and left, because narrowing a rule to what it
// is for is not the same as excusing what it does not cover.
func TestNoLadderFileNamesAModel(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNoLadderFileNamesAModel")()
	cal := loadCalibrationForTest(t)
	names := map[string]bool{}
	for _, rc := range cal.Roles {
		for _, m := range rc.Models {
			if strings.TrimSpace(m.Model) != "" {
				names[m.Model] = true
			}
		}
	}
	require.NotEmpty(t, names, "no model names to look for; a scan with an empty needle is not a check")

	var offenders []string
	ladderFiles := 0
	err := filepath.WalkDir(repoRoot, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			// Dot directories are skipped whole: `.git`, and `.claude/worktrees`, which
			// holds other sessions' checkouts of this same repository. Scanning those
			// would report another session's tree as this one's.
			if path != repoRoot && strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			switch d.Name() {
			case "node_modules", "vendor", "web", "build", "packages":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		src, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		onLadder := false
		for _, m := range ladderMarkers {
			if strings.Contains(string(src), m) {
				onLadder = true
			}
		}
		if !onLadder {
			return nil
		}
		fset := token.NewFileSet()
		f, perr := parser.ParseFile(fset, path, src, 0)
		if perr != nil {
			return nil // not this check's business; the build says so louder
		}
		ladderFiles++
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			v, uerr := strconv.Unquote(lit.Value)
			if uerr != nil {
				return true
			}
			if names[strings.TrimSpace(v)] {
				offenders = append(offenders, fmt.Sprintf("%s:%d has the literal %q",
					path, fset.Position(lit.Pos()).Line, v))
			}
			return true
		})
		return nil
	})
	require.NoError(t, err)
	require.NotZero(t, ladderFiles, "no ladder file was parsed; a walk that finds nothing is not a check")
	require.Emptyf(t, offenders,
		"a file on the live ladder names a model as a value. A test names no model; the test "+
			"configuration does (manifest/never.md), because a name written into a live test is a "+
			"model that test will ASK — and go on asking after the deployment has changed:\n  %s",
		strings.Join(offenders, "\n  "))
	t.Logf("%d ladder file(s) parsed for %d model name(s); none carries one as a value", ladderFiles, len(names))
}

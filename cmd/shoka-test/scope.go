package main

// The scopes. Running the whole suite to check one change is what has been happening, and
// it is why a figure costs an hour and why nobody reads the record. Every scope here is
// NAMED and is asked for; no scope means "everything"; and the one that is asked for is
// stated before it runs, so a caller who expected more sees that they got less.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Env is what a scope reads to decide its units: the repository, and the two modules'
// package lists. Nothing here reads anything outside the repository.
type Env struct {
	Root      string
	RootPkgs  []string // import paths, root module
	PkgPkgs   []string // import paths, pkg module
	LadderRow []ladderRow
	Notes     []string
	// Race is -race, carried here because every unit builder goes through goTestUnit and
	// none of them should have to remember it.
	Race bool
}

type ladderRow struct {
	Row     string
	Module  string
	Package string
}

// Scope is one named set. Build returns the units, in the order they will run.
type Scope struct {
	Name  string
	Doc   string
	Long  string
	Ack   string
	Build func(e *Env, o options) ([]Unit, error)
}

var scopes = []Scope{
	{
		Name: "changed",
		Doc:  "the packages this working tree changes touch, and the packages that import them",
		Long: "Derived: `git status --porcelain` and `git diff --name-only HEAD` give the paths;\n" +
			"each path is mapped to the Go package whose directory contains it, and the set is\n" +
			"closed over importers from both modules' `go list`. A changed file that is in no Go\n" +
			"package — a fixture, a data file, a document — contributes the package of the nearest\n" +
			"ancestor directory that is one, and contributes NOTHING when there is none; the plan\n" +
			"names every such path so the omission is visible rather than silent.\n" +
			"The ladder rows are deselected here, as in `hermetic`.",
		Build: buildChanged,
	},
	{
		Name: "hermetic",
		Doc:  "every package a session can run with no backend, no credential and nothing fetched",
		Long: "The same package set as `always-run`, with the thirteen ladder rows deselected by\n" +
			"name from internal/librariansrc/testdata/ladder.yaml. This is the scope whose green is\n" +
			"a green of the hermetic set, and it says so.",
		Build: buildHermetic,
	},
	{
		Name: "always-run",
		Doc:  "what manifest/always-run.md §2 requires: the same three runs scripts/ci/go-test.sh makes",
		Long: "REACHES A BACKEND: this set holds all thirteen ladder rows, one in the root list, two\n" +
			"in the pkg module, ten in the narrowed internal/librariansrc run. On a host with no\n" +
			"backend its red set IS the thirteen, which is the correct output.",
		Ack:   "i-understand-this-reaches-a-backend",
		Build: buildAlwaysRun,
	},
	{
		Name:  "live",
		Doc:   "the thirteen ladder rows and nothing else",
		Long:  "Selected by name from the registry. Never reachable by accident.",
		Ack:   "i-understand-this-reaches-a-backend",
		Build: buildLive,
	},
	{
		Name:  "browser",
		Doc:   "internal/e2e — the Playwright suite in Docker",
		Long:  "Docker, never on the host. Never reachable by accident.",
		Ack:   "i-understand-this-runs-docker",
		Build: buildBrowser,
	},
	{
		Name: "gates",
		Doc:  "what manifest/always-run.md §1 requires: build, vet and format, as units",
		Long: "Units that are COMMANDS and not packages. §1 was the part of the always-run set\n" +
			"that every session ran by hand beside the orchestrated part — which is the very\n" +
			"mechanism the orchestrator exists to replace. `go build` and `go vet` on both\n" +
			"modules and `gofmt -l` over the changed files each get their own process group,\n" +
			"their own deadline and their own record. Nothing here runs a test, nothing here\n" +
			"reaches an endpoint, and a command unit records no spans — so its whole wall clock\n" +
			"is unaccounted, which is said rather than hidden.",
		Build: buildGates,
	},
	{
		Name: "haystack",
		Doc:  "manifest/always-run.md §4b: the four opt-in diagnostics over the DOWNLOADED haystack",
		Long: "THESE FETCH. Their corpora are downloaded datasets, which is why CI's -run pattern\n" +
			"excludes them (the classification is the filename: *_diag_test.go) and why they are\n" +
			"behind an acknowledgement of their own rather than behind the backend one — what\n" +
			"they reach is a dataset host and not the model endpoint. Where the dataset cache is\n" +
			"not under TMPDIR they fetch it; where it is, they read it.",
		Ack:   "i-understand-this-fetches",
		Build: buildHaystack,
	},
	{
		Name: "diag",
		Doc:  "one or more diagnostics of internal/librariansrc, named with -diag, as one unit",
		Long: "REACHES A BACKEND, and fetches wherever the diagnostic does. A diagnostic is entered by\n" +
			"name and no other scope names one: `hermetic` refuses them, `live` runs the ladder rows,\n" +
			"and `haystack` is the manifest's four. Until this scope existed a measurement was\n" +
			"`go test -run` typed by hand, which is the bare invocation this program stands against.\n" +
			"-diag takes the Test function names, comma separated. A name is refused unless it\n" +
			"begins `TestDiag`, is declared in a *_diag_test.go file of internal/librariansrc, and\n" +
			"is in hermeticrefusal_test.go's pin (the list of tests that must begin at a ladder\n" +
			"head), so a name this scope accepts is a test the hermetic scope cannot reach by\n" +
			"construction. The run is one unit whose -run pattern is anchored on exactly the names\n" +
			"given. The diagnostic's own settings are the SHOKA_* variables it documents; they pass\n" +
			"through the environment unchanged. A measurement outlasts the default deadlines, so\n" +
			"-unit-deadline and -total-deadline are the caller's to state.",
		Ack:   "i-understand-this-reaches-a-backend",
		Build: buildDiag,
	},
	{
		Name: "ci-script",
		Doc:  "manifest/always-run.md §5: scripts/ci/go-test.sh itself, as one unit",
		Long: "REACHES A BACKEND, for the reason the script's own comment gives: its root list holds\n" +
			"`tests`, its pkg run holds two ladder rows and its narrowed librariansrc run holds ten.\n" +
			"It is a unit rather than a scope of packages because the point of running it is that\n" +
			"the SCRIPT ran — `SCRIPT_RC` is what §5 asks to be quoted, and a set this orchestrator\n" +
			"rebuilt from the script's text would answer a different question. Nothing here edits\n" +
			"the script; the derivations elsewhere still read it.",
		Ack:   "i-understand-this-reaches-a-backend",
		Build: buildCIScript,
	},
	{
		Name: "repeatable",
		Doc:  "every test that DECLARED a repeatable core, and nothing else",
		Long: "The set is derived from the tests themselves: a test that calls testspan.Repeatable has\n" +
			"said its core may be run again in the same process, and this scope narrows each package's\n" +
			"-run to exactly those names. It exists so that `-scope repeatable -count 30 -race` — the\n" +
			"run manifest/always-run.md §2 describes — costs the declared cores and not the packages\n" +
			"around them. `shoka-test repeat-coverage` says what was examined and what was not.",
		Build: buildRepeatable,
	},
	{
		Name: "bench",
		Doc:  "cmd/librarian-bench over a matrix of arms, as one unit",
		Long: "REACHES EVERY BACKEND THE MATRIX NAMES, and spends real inference for as long as the\n" +
			"matrix takes. It is never part of a set another scope derives: `hermetic` and `changed`\n" +
			"do not hold it, `always-run` does not, and `live` is the thirteen ladder rows. It is\n" +
			"asked for by name, behind an acknowledgement of its own, and refuses to start without\n" +
			"the matrix (-bench-configs), the cases (-bench-cases) and the trials (-bench-trials) it\n" +
			"is to run: a bench with defaults is a bench whose cost the caller did not state. The\n" +
			"bench binary's own acknowledgement is passed by this scope because this scope's is the\n" +
			"caller's. A bench outlasts the default deadlines, so -unit-deadline and -total-deadline\n" +
			"are the caller's to state. The arms' credentials are the environment's, as ever.",
		Ack:   "i-understand-this-runs-the-bench",
		Build: buildBench,
	},
	{
		Name: "agent",
		Doc:  "cmd/agent-trial: a client agent, with and without ask_the_librarian, over a real server",
		Long: "REACHES THE CLIENT MODEL'S API AND THE LOCAL BACKEND the configuration arm names, for as\n" +
			"long as the tasks take. It starts a real shoka server over a throwaway data directory\n" +
			"and drives a real agent loop against it, every task in three arms. It is never part of a\n" +
			"set another scope derives, is asked for by name behind an acknowledgement of its own,\n" +
			"and refuses to start without the arm file (-agent-configs), the client model\n" +
			"(-agent-model), the server binary (-agent-bin), a new work directory (-agent-work), an\n" +
			"output directory (-agent-out) and the sets (-agent-sets): a run whose size nobody stated\n" +
			"is not run. The command prints the number of tasks and runs before it sends anything.\n" +
			"The client's credential is the environment's.",
		Ack:   "i-understand-this-runs-the-agent-trial",
		Build: buildAgent,
	},
	{
		Name:  "libbench",
		Doc:   "internal/librariansrc/libbench, the benchmark package's own tests",
		Long:  "Its own scope because it is the package every timing argument on this branch quotes.",
		Build: buildLibbench,
	},
}

func scopeByName(n string) (Scope, bool) {
	for _, s := range scopes {
		if s.Name == n {
			return s, true
		}
	}
	return Scope{}, false
}

// --- the package sets -------------------------------------------------------

// ciExcluded are the two packages scripts/ci/go-test.sh holds out of the root list, for the
// reasons that script gives. They are read from the script's own text rather than restated,
// so the two cannot drift apart.
func ciExcluded(root string) ([]string, error) {
	b, err := os.ReadFile(filepath.Join(root, "scripts", "ci", "go-test.sh"))
	if err != nil {
		return nil, fmt.Errorf("reading the CI script, which is where the exclusions live: %w", err)
	}
	re := regexp.MustCompile(`grep -v((?: -e '[^']+')+)`)
	m := re.FindSubmatch(b)
	if m == nil {
		return nil, fmt.Errorf("scripts/ci/go-test.sh no longer spells its root-list exclusions as `grep -v -e …`; " +
			"this derivation is no longer the script's and must be rewritten to match it")
	}
	var out []string
	for _, e := range regexp.MustCompile(`-e '([^']+)'`).FindAllStringSubmatch(string(m[1]), -1) {
		out = append(out, strings.TrimSuffix(strings.TrimPrefix(e[1], "/"), "$"))
	}
	return out, nil
}

func rootListMinusExcluded(e *Env) ([]string, error) {
	ex, err := ciExcluded(e.Root)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, p := range e.RootPkgs {
		drop := false
		for _, x := range ex {
			if strings.HasSuffix(p, "/"+x) {
				drop = true
			}
		}
		if !drop {
			out = append(out, p)
		}
	}
	return out, nil
}

// libsrcPattern derives internal/librariansrc's -run pattern exactly as the CI script does:
// every Test function declared in a non-diag _test.go file of the package, minus the one
// name the script excludes. The classification is the FILENAME, as it is there.
func libsrcPattern(root string) (string, error) {
	b, err := os.ReadFile(filepath.Join(root, "scripts", "ci", "go-test.sh"))
	if err != nil {
		return "", err
	}
	m := regexp.MustCompile(`LIBSRC_SKIP='([^']*)'`).FindSubmatch(b)
	if m == nil {
		return "", fmt.Errorf("scripts/ci/go-test.sh must name its excluded test in LIBSRC_SKIP")
	}
	skip := map[string]bool{}
	for _, s := range strings.Split(string(m[1]), "|") {
		skip[strings.TrimSpace(s)] = true
	}
	dir := filepath.Join(root, "internal", "librariansrc")
	ents, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	fn := regexp.MustCompile(`(?m)^func (Test[A-Za-z0-9_]*)`)
	var names []string
	for _, en := range ents {
		n := en.Name()
		if en.IsDir() || !strings.HasSuffix(n, "_test.go") || strings.HasSuffix(n, "_diag_test.go") {
			continue
		}
		src, rerr := os.ReadFile(filepath.Join(dir, n))
		if rerr != nil {
			return "", rerr
		}
		for _, mm := range fn.FindAllStringSubmatch(string(src), -1) {
			if !skip[mm[1]] {
				names = append(names, mm[1])
			}
		}
	}
	sort.Strings(names)
	if len(names) == 0 {
		return "", fmt.Errorf("internal/librariansrc's derivation selected no test: a scope that runs nothing is a refusal")
	}
	return "^(" + strings.Join(names, "|") + ")$", nil
}

func ladderNames(e *Env) []string {
	seen := map[string]bool{}
	var out []string
	for _, r := range e.LadderRow {
		if !seen[r.Row] {
			seen[r.Row] = true
			out = append(out, r.Row)
		}
	}
	sort.Strings(out)
	return out
}

// skipLadderFor is the -skip argument that takes the ladder rows OUT of an ordinary run of
// ONE package. It is how `hermetic` differs from `always-run`, it is derived from the
// registry so a row added tomorrow is deselected tomorrow, and it is per package so that a
// package holding no row carries no pattern — a plan a reader cannot read is a plan nobody
// checks before the run.
func skipLadderFor(e *Env, importPath string) string {
	const root = "github.com/sopranoworks/shoka/"
	var n []string
	for _, r := range e.LadderRow {
		if root+r.Package == importPath {
			n = append(n, r.Row)
		}
	}
	n = dedupe(n)
	if len(n) == 0 {
		return ""
	}
	sort.Strings(n)
	return "^(" + strings.Join(n, "|") + ")$"
}

func buildHermetic(e *Env, o options) ([]Unit, error) {
	return hermeticOrFull(e, o, true)
}

func buildAlwaysRun(e *Env, o options) ([]Unit, error) {
	return hermeticOrFull(e, o, false)
}

func hermeticOrFull(e *Env, o options, deselectLadder bool) ([]Unit, error) {
	rootPkgs, err := rootListMinusExcluded(e)
	if err != nil {
		return nil, err
	}
	pattern, err := libsrcPattern(e.Root)
	if err != nil {
		return nil, err
	}
	skipFor := func(p string) string {
		if !deselectLadder {
			return ""
		}
		return skipLadderFor(e, p)
	}
	var units []Unit
	for _, p := range rootPkgs {
		units = append(units, goTestUnit(e, "root", p, nil, skipFor(p)))
	}
	for _, p := range e.PkgPkgs {
		units = append(units, goTestUnit(e, "pkg", p, nil, skipFor(p)))
	}
	// internal/librariansrc is never a bare package run: its live gates hit the endpoint and
	// four of its diagnostics FETCH. The -run pattern is the CI script's own derivation, and
	// it selects the ten ladder rows deliberately; -skip takes them out again, which is the
	// whole of the difference between `hermetic` and `always-run`.
	const libsrc = "github.com/sopranoworks/shoka/internal/librariansrc"
	units = append(units, goTestUnit(e, "root", libsrc, []string{"-run", pattern}, skipFor(libsrc)))
	return units, nil
}

func buildLive(e *Env, o options) ([]Unit, error) {
	byPkg := map[string][]string{}
	mod := map[string]string{}
	for _, r := range e.LadderRow {
		imp := "github.com/sopranoworks/shoka/" + r.Package
		if r.Module == "pkg" {
			imp = "github.com/sopranoworks/shoka/" + r.Package
		}
		byPkg[imp] = append(byPkg[imp], r.Row)
		mod[imp] = r.Module
	}
	var keys []string
	for k := range byPkg {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var units []Unit
	for _, k := range keys {
		rows := byPkg[k]
		sort.Strings(rows)
		units = append(units, goTestUnit(e, mod[k], k, []string{"-run", "^(" + strings.Join(dedupe(rows), "|") + ")$"}, ""))
	}
	return units, nil
}

func buildBrowser(e *Env, o options) ([]Unit, error) {
	return []Unit{goTestUnit(e, "root", "github.com/sopranoworks/shoka/internal/e2e", nil, "")}, nil
}

func buildLibbench(e *Env, o options) ([]Unit, error) {
	return []Unit{goTestUnit(e, "root", "github.com/sopranoworks/shoka/internal/librariansrc/libbench", nil, "")}, nil
}

// --- gates: manifest/always-run.md §1 ----------------------------------------

// buildGates is §1 of the always-run set, as units.
//
// The three commands are the manifest's own text, written the way it writes them — including
// `-C pkg`, so a reader comparing the plan with the manifest is comparing the same strings.
//
// gofmt is the one that needs a wrapper, and the reason is gofmt's: `gofmt -l` EXITS ZERO
// when it lists files. The manifest's requirement is "no output", so the unit has to turn
// output into a non-zero status or it would report a pass over a dirty tree. The shell is
// written out in the plan; nothing is hidden in it.
//
// gofmt itself is taken from `go env GOROOT`, not from PATH: this repository is built with a
// toolchain that is not /usr/bin's, and /usr/bin/gofmt disagrees with it about files that are
// already in the tree.
func buildGates(e *Env, o options) ([]Unit, error) {
	units := []Unit{
		cmdUnit("gates:go build ./...", e.Root, []string{"go", "build", "./..."}),
		cmdUnit("gates:go build -C pkg ./...", e.Root, []string{"go", "build", "-C", "pkg", "./..."}),
		cmdUnit("gates:go vet ./...", e.Root, []string{"go", "vet", "./..."}),
		cmdUnit("gates:go vet -C pkg ./...", e.Root, []string{"go", "vet", "-C", "pkg", "./..."}),
	}

	gofmt, err := gofmtPath()
	if err != nil {
		return nil, err
	}
	changed, err := changedGoFiles(e.Root)
	if err != nil {
		return nil, err
	}
	if len(changed) == 0 {
		// A gofmt with no file arguments READS STDIN and waits there. A unit that would
		// hang on an empty argument list is not added; the omission is named.
		e.Notes = append(e.Notes, "gofmt -l is not a unit in this run: the working tree changes no .go file, "+
			"and `gofmt -l` with no file arguments reads stdin rather than reporting nothing")
	} else {
		script := gofmt + " -l " + strings.Join(changed, " ") +
			" > /tmp/.shoka-gofmt-l.$$ 2>&1; if [ -s /tmp/.shoka-gofmt-l.$$ ]; then cat /tmp/.shoka-gofmt-l.$$; rm -f /tmp/.shoka-gofmt-l.$$; exit 1; fi; rm -f /tmp/.shoka-gofmt-l.$$"
		units = append(units, cmdUnit(
			fmt.Sprintf("gates:gofmt -l (%d changed .go files)", len(changed)),
			e.Root, []string{"sh", "-c", script}))
	}
	return units, nil
}

// gofmtPath is the toolchain's own gofmt. See buildGates.
func gofmtPath() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitProbeDeadline)
	defer cancel()
	out, err := exec.CommandContext(ctx, "go", "env", "GOROOT").Output()
	if err != nil {
		return "", fmt.Errorf("the format gate is the TOOLCHAIN's gofmt and `go env GOROOT` refused: %w", err)
	}
	p := filepath.Join(strings.TrimSpace(string(out)), "bin", "gofmt")
	if _, err := os.Stat(p); err != nil {
		return "", fmt.Errorf("%s is not there, so this run cannot state which gofmt it would have used: %w", p, err)
	}
	return p, nil
}

// changedGoFiles is the argument list for the format gate: the .go files this working tree
// changes AND still has. A deleted file is dropped — gofmt cannot read it and its absence is
// not a formatting fault.
func changedGoFiles(root string) ([]string, error) {
	paths, err := changedPaths(root)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, p := range paths {
		if !strings.HasSuffix(p, ".go") {
			continue
		}
		if _, err := os.Stat(filepath.Join(root, p)); err != nil {
			continue
		}
		out = append(out, p)
	}
	sort.Strings(out)
	return out, nil
}

// --- the CI script: manifest/always-run.md §5 ---------------------------------

func buildCIScript(e *Env, o options) ([]Unit, error) {
	rel := filepath.Join("scripts", "ci", "go-test.sh")
	if _, err := os.Stat(filepath.Join(e.Root, rel)); err != nil {
		return nil, fmt.Errorf("manifest/always-run.md §5 is about %s and it is not there: %w", rel, err)
	}
	return []Unit{cmdUnit("ci-script:"+rel, e.Root, []string{"./" + rel})}, nil
}

// --- bench: cmd/librarian-bench as one unit -----------------------------------

func buildBench(e *Env, o options) ([]Unit, error) {
	var missing []string
	if strings.TrimSpace(o.benchConfigs) == "" {
		missing = append(missing, "-bench-configs")
	}
	if strings.TrimSpace(o.benchCases) == "" {
		missing = append(missing, "-bench-cases")
	}
	if o.benchTrials <= 0 {
		missing = append(missing, "-bench-trials")
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("the bench scope runs a matrix the caller states, and %s %s not given. "+
			"A bench with defaults is a bench whose cost nobody stated", strings.Join(missing, ", "),
			map[bool]string{true: "is", false: "are"}[len(missing) == 1])
	}
	argv := []string{"go", "run", "./cmd/librarian-bench",
		"--i-understand-this-hits-a-live-backend",
		"--configs", o.benchConfigs,
		"--cases", o.benchCases,
		"--trials", strconv.Itoa(o.benchTrials),
		// A measurement run through the orchestrator records no failure into the tree: the
		// bench's default writes the regression file under internal/librariansrc/libbench and
		// refuses to start without a date. A figure's run leaves the working tree as it found it.
		"--regressions=",
	}
	if o.benchOut != "" {
		argv = append(argv, "--out", o.benchOut)
	}
	return []Unit{cmdUnit("bench:cmd/librarian-bench", e.Root, argv)}, nil
}

// --- agent: cmd/agent-trial as one unit ---------------------------------------

func buildAgent(e *Env, o options) ([]Unit, error) {
	var missing []string
	for name, v := range map[string]string{"-agent-configs": o.agentConfigs, "-agent-model": o.agentModel, "-agent-bin": o.agentBin,
		"-agent-work": o.agentWork, "-agent-out": o.agentOut, "-agent-sets": o.agentSets} {
		if strings.TrimSpace(v) == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return nil, fmt.Errorf("the agent scope runs a trial the caller sizes, and %s %s not given. "+
			"A trial whose size nobody stated is not run", strings.Join(missing, ", "),
			map[bool]string{true: "is", false: "are"}[len(missing) == 1])
	}
	argv := []string{"go", "run", "./cmd/agent-trial",
		"-i-understand-this-runs-the-agent-trial",
		"-configs", o.agentConfigs,
		"-client-model", o.agentModel,
		"-shoka-bin", o.agentBin,
		"-work", o.agentWork,
		"-out", o.agentOut,
		"-sets", o.agentSets,
	}
	if o.agentConfigName != "" {
		argv = append(argv, "-config-name", o.agentConfigName)
	}
	if o.agentTasks != "" {
		argv = append(argv, "-tasks", o.agentTasks)
	}
	if o.agentTrials > 0 {
		argv = append(argv, "-trials", strconv.Itoa(o.agentTrials))
	}
	if o.agentReuse {
		argv = append(argv, "-reuse-work")
	}
	return []Unit{cmdUnit("agent:cmd/agent-trial", e.Root, argv)}, nil
}

// --- haystack: manifest/always-run.md §4b -------------------------------------

// haystackDiags are §4b's four, by name. They are NOT derived from the tree: the manifest
// names exactly these four and says what each one is for, so the registry here is the
// manifest's list and a test added to a *_diag_test.go file tomorrow is not silently pulled
// into a fetching scope.
var haystackDiags = []string{
	"TestDiagElementAmbiguityOverTheDownloadedHaystack",
	"TestDiagTheMovedGatesOverTheDownloadedHaystack",
	"TestDiagSubjectReachOverTheDownloadedHaystack",
	"TestDiagSubjectReachOnBothRoutesOverTheDownloadedHaystack",
}

func buildHaystack(e *Env, o options) ([]Unit, error) {
	const libsrc = "github.com/sopranoworks/shoka/internal/librariansrc"
	declared, err := declaredTests(filepath.Join(e.Root, "internal", "librariansrc"))
	if err != nil {
		return nil, err
	}
	var missing []string
	for _, n := range haystackDiags {
		if !declared[n] {
			missing = append(missing, n)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("manifest/always-run.md §4b names %v, and internal/librariansrc no longer declares %v. "+
			"A scope that would run less than it says is a refusal", haystackDiags, missing)
	}
	names := append([]string(nil), haystackDiags...)
	sort.Strings(names)
	return []Unit{goTestUnit(e, "root", libsrc, []string{"-run", "^(" + strings.Join(names, "|") + ")$"}, "")}, nil
}

// --- diag: a named diagnostic of internal/librariansrc ------------------------

// diagDeclaredIn reports, for each Test function declared in a *_diag_test.go file of dir,
// which file declares it.
func diagDeclaredIn(dir string) (map[string]string, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	fn := regexp.MustCompile(`(?m)^func (Test[A-Za-z0-9_]*)`)
	out := map[string]string{}
	for _, en := range ents {
		if en.IsDir() || !strings.HasSuffix(en.Name(), "_diag_test.go") {
			continue
		}
		b, rerr := os.ReadFile(filepath.Join(dir, en.Name()))
		if rerr != nil {
			return nil, rerr
		}
		for _, m := range fn.FindAllStringSubmatch(string(b), -1) {
			out[m[1]] = en.Name()
		}
	}
	return out, nil
}

func buildDiag(e *Env, o options) ([]Unit, error) {
	const libsrc = "github.com/sopranoworks/shoka/internal/librariansrc"
	var names []string
	for _, n := range strings.Split(o.diag, ",") {
		if n = strings.TrimSpace(n); n != "" {
			names = append(names, n)
		}
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("the diag scope runs the diagnostics it is NAMED, and -diag names none. " +
			"Give the Test function names, comma separated")
	}
	dir := filepath.Join(e.Root, "internal", "librariansrc")
	declared, err := diagDeclaredIn(dir)
	if err != nil {
		return nil, err
	}
	pin, err := os.ReadFile(filepath.Join(dir, "hermeticrefusal_test.go"))
	if err != nil {
		return nil, err
	}
	var bad []string
	for _, n := range names {
		switch {
		case !strings.HasPrefix(n, "TestDiag"):
			bad = append(bad, n+" (does not begin TestDiag)")
		case declared[n] == "":
			bad = append(bad, n+" (not declared in a *_diag_test.go file of internal/librariansrc)")
		case !strings.Contains(string(pin), `"`+n+`"`):
			bad = append(bad, n+" (not in hermeticrefusal_test.go's pin, so nothing shows the hermetic scope cannot reach it)")
		}
	}
	if len(bad) > 0 {
		return nil, fmt.Errorf("the diag scope refuses: %s", strings.Join(bad, "; "))
	}
	names = dedupe(names)
	sort.Strings(names)
	return []Unit{goTestUnit(e, "root", libsrc, []string{"-run", "^(" + strings.Join(names, "|") + ")$"}, "")}, nil
}

// declaredTests is every Test function name the package's _test.go files declare, diagnostics
// included. It exists so a scope can refuse rather than run a pattern that selects nothing.
func declaredTests(dir string) (map[string]bool, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	fn := regexp.MustCompile(`(?m)^func (Test[A-Za-z0-9_]*)`)
	out := map[string]bool{}
	for _, en := range ents {
		if en.IsDir() || !strings.HasSuffix(en.Name(), "_test.go") {
			continue
		}
		b, rerr := os.ReadFile(filepath.Join(dir, en.Name()))
		if rerr != nil {
			return nil, rerr
		}
		for _, m := range fn.FindAllStringSubmatch(string(b), -1) {
			out[m[1]] = true
		}
	}
	return out, nil
}

func dedupe(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// --- changed -----------------------------------------------------------------

func buildChanged(e *Env, o options) ([]Unit, error) {
	paths, err := changedPaths(e.Root)
	if err != nil {
		return nil, err
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("the working tree has no changes, so the `changed` scope resolves to no package. " +
			"That is a refusal and not a pass: name a scope (`shoka-test scopes`)")
	}
	dirs, unmapped := pathsToPackageDirs(e, paths)
	mods, why := modulesSelectedBy(paths)
	if len(mods) > 0 {
		if err := seedWholeModules(e, dirs, mods); err != nil {
			return nil, err
		}
		e.Notes = append(e.Notes, why)
		// A path that is a module file is accounted for by the module it names, so it is
		// not also reported as a path in no Go package.
		unmapped = dropModuleFiles(unmapped)
	}
	for _, u := range unmapped {
		e.Notes = append(e.Notes, "changed path in no Go package, contributing nothing: "+u)
	}
	if len(dirs) == 0 {
		return nil, fmt.Errorf("every changed path is outside a Go package (%d of them), so this scope resolves to "+
			"no unit. That is a refusal and not a pass", len(paths))
	}
	closed, err := closeOverImporters(e, dirs)
	if err != nil {
		return nil, err
	}
	var units []Unit
	for _, p := range closed {
		skip := skipLadderFor(e, p)
		mod := "root"
		if strings.HasPrefix(p, "github.com/sopranoworks/shoka/pkg") {
			mod = "pkg"
		}
		extra := []string(nil)
		if p == "github.com/sopranoworks/shoka/internal/librariansrc" {
			// Never a bare package run: its live gates hit the endpoint and four of its
			// diagnostics fetch. The CI script's own derivation is the pattern.
			pat, perr := libsrcPattern(e.Root)
			if perr != nil {
				return nil, perr
			}
			extra = []string{"-run", pat}
		}
		if p == "github.com/sopranoworks/shoka/internal/e2e" {
			e.Notes = append(e.Notes, "internal/e2e is in the changed set and is NOT run here: it is the browser suite, "+
				"which is a scope of its own and is asked for by name")
			continue
		}
		units = append(units, goTestUnit(e, mod, p, extra, skip))
	}
	if len(units) == 0 {
		return nil, fmt.Errorf("the changed set resolved to no runnable unit. That is a refusal and not a pass")
	}
	return units, nil
}

// --- module files ------------------------------------------------------------
//
// A change to go.mod, go.sum, go.work or go.work.sum used to resolve to no unit at all: the
// file is in no Go package, so it fell into the "contributing nothing" list and the plan said
// so. That was honest and it was WRONG — a dependency change touches every package that
// compiles against the dependency, which is the one kind of change for which "the packages
// this working tree touches" is the whole module.
//
// WHICH MODULE, AND WHAT THE TWO-MODULE BOUNDARY DOES TO IT.
//
// The file names its own module: go.mod and go.sum at the root are the root module's,
// pkg/go.mod and pkg/go.sum are the pkg module's. But the selection does not stop there,
// because these two modules are not built independently here — go.work joins them, and in
// workspace mode the build list is computed over the UNION of the workspace's modules. That
// is measurable rather than asserted: from the repository root, `go list -m all` returns 307
// modules under the workspace and 302 with GOWORK=off, and the five that appear are the other
// workspace modules and their requirements. A version raised in one module's go.mod
// therefore participates in the selection the other module compiles against.
//
// So a module file selects its own module's whole scope AND the other's, and the reason is
// named in the plan rather than left for a reader to assume. go.work and go.work.sum select
// both for the more direct reason that they are the file that joins them.
//
// This is deliberately the OVER-selecting direction. A go.sum that gains a hash cannot move a
// selection, and this rule runs everything for it anyway; the alternative is a rule that
// sometimes runs nothing for a dependency bump, which is the state this replaces.
var moduleFiles = map[string]string{
	"go.mod":      "root",
	"go.sum":      "root",
	"pkg/go.mod":  "pkg",
	"pkg/go.sum":  "pkg",
	"go.work":     "workspace",
	"go.work.sum": "workspace",
}

func modulesSelectedBy(paths []string) (map[string]bool, string) {
	var named []string
	for _, p := range paths {
		if m, ok := moduleFiles[filepath.ToSlash(p)]; ok {
			named = append(named, p+" ("+m+")")
		}
	}
	if len(named) == 0 {
		return nil, ""
	}
	sort.Strings(named)
	return map[string]bool{"root": true, "pkg": true},
		"module files changed, so BOTH modules' whole scopes are selected: " + strings.Join(dedupe(named), ", ") +
			". go.work puts the two modules in one build list — `go list -m all` from the root returns 307 modules " +
			"under the workspace and 302 with GOWORK=off — so a requirement moved in either go.mod participates in " +
			"what the other compiles against, and selecting only the file's own module would under-run"
}

func dropModuleFiles(in []string) []string {
	var out []string
	for _, p := range in {
		if _, ok := moduleFiles[filepath.ToSlash(p)]; !ok {
			out = append(out, p)
		}
	}
	return out
}

// seedWholeModules adds every package of each selected module to the seed set, using the same
// root list the CI script holds out its two packages from — a module-wide selection must not
// quietly reach further than `always-run` does.
func seedWholeModules(e *Env, dirs map[string]bool, mods map[string]bool) error {
	if mods["root"] {
		rootPkgs, err := rootListMinusExcluded(e)
		if err != nil {
			return err
		}
		for _, p := range rootPkgs {
			dirs[p] = true
		}
		dirs["github.com/sopranoworks/shoka/internal/librariansrc"] = true
	}
	if mods["pkg"] {
		for _, p := range e.PkgPkgs {
			dirs[p] = true
		}
	}
	return nil
}

func changedPaths(root string) ([]string, error) {
	seen := map[string]bool{}
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s != "" {
			seen[s] = true
		}
	}
	st, err := gitOut(root, "status", "--porcelain")
	if err != nil {
		return nil, fmt.Errorf("this scope is derived from git and git refused: %w", err)
	}
	for _, l := range strings.Split(st, "\n") {
		if len(l) < 4 {
			continue
		}
		p := strings.TrimSpace(l[2:])
		if i := strings.Index(p, " -> "); i >= 0 {
			add(p[:i])
			p = p[i+4:]
		}
		add(strings.Trim(p, `"`))
	}
	df, err := gitOut(root, "diff", "--name-only", "HEAD")
	if err == nil {
		for _, l := range strings.Split(df, "\n") {
			add(l)
		}
	}
	var out []string
	for p := range seen {
		out = append(out, p)
	}
	sort.Strings(out)
	return out, nil
}

func gitOut(root string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitProbeDeadline)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", root}, args...)...)
	b, err := cmd.Output()
	return string(b), err
}

// pathsToPackageDirs maps each changed path to the import path of the Go package whose
// directory holds it, walking up for a path that is not itself in one — a fixture under
// testdata/ belongs to the package above it. A path with no Go package above it inside the
// repository contributes nothing, and is returned so the plan can name it.
func pathsToPackageDirs(e *Env, paths []string) (map[string]bool, []string) {
	byDir := map[string]string{}
	for _, p := range append(append([]string{}, e.RootPkgs...), e.PkgPkgs...) {
		byDir[importToDir(p)] = p
	}
	out := map[string]bool{}
	var unmapped []string
	for _, p := range paths {
		d := filepath.Dir(p)
		found := ""
		for {
			if imp, ok := byDir[d]; ok {
				found = imp
				break
			}
			nd := filepath.Dir(d)
			if nd == d || d == "." || d == "/" {
				break
			}
			d = nd
		}
		if found == "" {
			unmapped = append(unmapped, p)
			continue
		}
		out[found] = true
	}
	return out, unmapped
}

func importToDir(imp string) string {
	const root = "github.com/sopranoworks/shoka"
	if imp == root {
		return "."
	}
	return strings.TrimPrefix(imp, root+"/")
}

// closeOverImporters adds every package, in either module, that imports one of the seeds —
// including through a test import, because a package whose TEST imports the changed one is
// exactly the package that would notice.
func closeOverImporters(e *Env, seeds map[string]bool) ([]string, error) {
	type node struct{ deps []string }
	graph := map[string]node{}
	load := func(dir string) error {
		ctx, cancel := context.WithTimeout(context.Background(), listDeadline)
		defer cancel()
		cmd := exec.CommandContext(ctx, "go", "list", "-e",
			"-f", `{{.ImportPath}}{{"\t"}}{{join .Deps " "}}{{"\t"}}{{join .TestImports " "}}{{"\t"}}{{join .XTestImports " "}}`,
			"./...")
		cmd.Dir = dir
		b, err := cmd.Output()
		if err != nil {
			return fmt.Errorf("go list in %s: %w", dir, err)
		}
		for _, l := range strings.Split(string(b), "\n") {
			f := strings.Split(l, "\t")
			if len(f) < 4 {
				continue
			}
			var deps []string
			for _, g := range f[1:] {
				deps = append(deps, strings.Fields(g)...)
			}
			graph[f[0]] = node{deps: deps}
		}
		return nil
	}
	if err := load(e.Root); err != nil {
		return nil, err
	}
	if err := load(filepath.Join(e.Root, "pkg")); err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for s := range seeds {
		out[s] = true
	}
	for imp, n := range graph {
		for _, d := range n.deps {
			if seeds[d] {
				out[imp] = true
				break
			}
		}
	}
	var keys []string
	for k := range out {
		if _, ok := graph[k]; ok {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return keys, nil
}

// --- the registry ------------------------------------------------------------

func loadLadder(root string) ([]ladderRow, error) {
	b, err := os.ReadFile(filepath.Join(root, "internal", "librariansrc", "testdata", "ladder.yaml"))
	if err != nil {
		return nil, err
	}
	var rows []ladderRow
	var cur ladderRow
	flush := func() {
		if cur.Row != "" {
			rows = append(rows, cur)
		}
		cur = ladderRow{}
	}
	for _, l := range strings.Split(string(b), "\n") {
		t := strings.TrimSpace(l)
		switch {
		case strings.HasPrefix(t, "- row:"):
			flush()
			cur.Row = strings.TrimSpace(strings.TrimPrefix(t, "- row:"))
		case strings.HasPrefix(t, "module:"):
			cur.Module = strings.TrimSpace(strings.TrimPrefix(t, "module:"))
		case strings.HasPrefix(t, "package:"):
			cur.Package = strings.TrimSpace(strings.TrimPrefix(t, "package:"))
		}
	}
	flush()
	if len(rows) == 0 {
		return nil, fmt.Errorf("internal/librariansrc/testdata/ladder.yaml named no row")
	}
	return rows, nil
}

func newEnv(root string) (*Env, error) {
	e := &Env{Root: root}
	list := func(dir string) ([]string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), listDeadline)
		defer cancel()
		cmd := exec.CommandContext(ctx, "go", "list", "./...")
		cmd.Dir = dir
		b, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("go list in %s: %w", dir, err)
		}
		var out []string
		for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			if l != "" {
				out = append(out, l)
			}
		}
		return out, nil
	}
	var err error
	if e.RootPkgs, err = list(root); err != nil {
		return nil, err
	}
	if e.PkgPkgs, err = list(filepath.Join(root, "pkg")); err != nil {
		return nil, err
	}
	if e.LadderRow, err = loadLadder(root); err != nil {
		return nil, err
	}
	return e, nil
}

// jsonOrEmpty is used by the record writer; kept here so scope.go owns no output format.
func jsonOrEmpty(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}

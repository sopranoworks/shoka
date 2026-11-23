//go:build devtool

package main

// A UNIT is one package's test run. The unit is a package and not a module or a suite for
// one reason: a deadline has to be per unit, and a unit that exceeds one is killed, recorded
// as failed-by-deadline, AND FOLLOWED BY THE NEXT ONE. A suite must not become a single hang,
// and a whole-module invocation is a single hang waiting to happen — which is how a run on
// this branch came to take an hour to end.

import (
	"path/filepath"
	"strings"
	"time"
)

type Unit struct {
	Name   string   // stable id: "<module>:<import path>", or "<scope>:<command>"
	Module string   // root | pkg | ""
	Dir    string   // where the command runs
	Argv   []string // the command, written out
	// Package is the import path this unit tests, and it is EMPTY for a unit whose argv is
	// a command rather than a package's test run. It is what tells the compile step which
	// units it can pre-build; a command unit has nothing to pre-build and is not asked to.
	Package string
	// Hermetic marks a unit run by a scope that reaches no backend. The supervisor starts it
	// with livegate.ScopeEnv set, so every function that walks the reachability rungs refuses
	// (livegate.RefuseInHermeticScope) — the guarantee is the process's environment, not a
	// file's name.
	Hermetic bool
	Deadline time.Duration // filled in by the planner
	// DeadlineFrom says where the deadline came from, and is printed in the plan. A number
	// nobody can trace is the thing this program exists to stop producing.
	DeadlineFrom string

	// Repeat is how many times this unit's CLAIM is run, and RepeatKind is which of the two
	// repetitions it gets. They are separate fields because they are separate facts: a unit
	// repeated as a PROCESS runs its argv Repeat times, each with -count=1, and catches what
	// only happens once per process — TestMain, init(), a lazily built singleton, the state
	// a first run leaves on disk. A unit repeated as a CORE runs its argv ONCE and asks the
	// tests to repeat the blocks they declared, which catches what varies inside a process
	// and pays the package's preparation once instead of Repeat times.
	//
	// Which one a package gets is not this program's choice: see repeatcov.go. A package
	// whose tests declared nothing gets the process, because the default is that nothing was
	// promised.
	Repeat     int
	RepeatKind string // "core" | "process" | "" (not repeated)
	// CoreTests are the tests in this package that declared a repeatable core, for the plan.
	CoreTests []string
}

// Iterations is how many times this unit's argv is run. A core-repeated unit runs ONCE and
// repeats inside; a process-repeated unit runs Repeat times.
func (u Unit) Iterations() int {
	if u.RepeatKind == "process" && u.Repeat > 1 {
		return u.Repeat
	}
	return 1
}

// goTestUnit builds one package's run. `-json` is not an option: it is how the orchestrator
// reads per-test outcomes and the span lines out of a stream it can consume while the unit
// is still alive, so a killed unit still has whatever it had already said. `-v` is implied
// by -json.
//
// `-count=1` IS set, and the reason is a measurement this orchestrator made of itself.
//
// Without it, `go test` answers from its cache whenever a package's inputs are unchanged, and
// it answers in sixty milliseconds. The hermetic scope's first run on 2026-09-11 reported
// `pkg/mcpserve  wall 211ms`; the package's tests take 15.5 s. Measured directly that day:
//
//	go test -C pkg ./mcpserve/              ok … 15.530s   (15.89 s wall)
//	go test -C pkg ./mcpserve/              ok … (cached)  (0.06 s wall)
//	go test -C pkg -count=1 ./mcpserve/     ok … 15.545s   (15.75 s wall)
//
// A unit whose wall clock is a cache lookup has not run, and an orchestrator that reports it
// as a pass beside packages that did run is measuring the wrong thing — which is the entire
// complaint this program was written to answer. So the cache is off.
//
// This is NOT the repetition manifest/always-run.md §2 rules out: that rule is about -count=N
// for N above one, run to see whether something is stable. -count=1 runs each test exactly
// once. It costs the cache and buys the figure meaning what it says.
// devtoolTag is the build tag on every file of a development or measurement command in the root
// module. The tag keeps those commands out of every default build and install (see
// internal/archlint/products_test.go), so this program, which runs them and tests them, passes
// it wherever it lists, compiles or tests the root module. The pkg module has no tagged file.
const devtoolTag = "devtool"

func goTestUnit(e *Env, module, importPath string, extra []string, skip string) Unit {
	dir := e.Root
	if module == "pkg" {
		dir = filepath.Join(e.Root, "pkg")
	}
	argv := []string{"go", "test", "-json", "-count=1"}
	if module != "pkg" {
		argv = append(argv, "-tags", devtoolTag)
	}
	if e.Race {
		argv = append(argv, "-race")
	}
	argv = append(argv, extra...)
	if skip != "" {
		argv = append(argv, "-skip", skip)
	}
	argv = append(argv, importPath)
	return Unit{
		Name:    module + ":" + importPath,
		Module:  module,
		Dir:     dir,
		Argv:    argv,
		Package: importPath,
	}
}

// cmdUnit is a unit whose argv is a COMMAND rather than a package's test run.
//
// It needs no new mechanism, and that is the point: a unit has always been an argv, a
// directory and a deadline, and everything the supervisor guarantees — its own process
// group, the bound on what it may hold, the kill at the deadline, the run going on to the
// next unit — is a property of the argv and not of `go test`. So `go build`, `go vet` and
// `gofmt -l` become units by being named, and manifest/always-run.md §1 stops being the part
// of the set that is run by hand beside the part that is orchestrated.
//
// What a command unit does NOT get is spans: nothing but a Go test can call pkg/testspan, so
// a command unit contributes its whole wall clock to `unaccounted`. That is the honest
// reading and it is reported as such rather than being quietly excluded from the figures.
func cmdUnit(name, dir string, argv []string) Unit {
	return Unit{Name: name, Dir: dir, Argv: argv}
}

// Short is the unit's name with the module prefix that every package shares removed, for a
// plan a person reads.
func (u Unit) Short() string {
	return strings.TrimPrefix(strings.TrimPrefix(u.Name, "root:github.com/sopranoworks/shoka/"), "pkg:github.com/sopranoworks/shoka/")
}

// IsCommand reports whether this unit runs a command rather than a package's tests.
func (u Unit) IsCommand() bool { return u.Package == "" }

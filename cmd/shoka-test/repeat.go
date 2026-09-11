package main

// REPETITION: the two kinds, how a caller asks for each, and how they combine in one run.
//
// manifest/always-run.md §2 asks for `-race -count=30` over the packages a change touched.
// The previous directive put `-count=1` on every unit for a measured reason — go test was
// answering from its cache and a 15.5 s package was being reported as a 211 ms unit — and
// took the only repetition the tree had with it. A unit that fails once could no longer be
// told from a unit that fails always, which is the whole purpose the repetition served.
//
// This puts it back, and not as thirty whole processes for every package. The same
// measurement says what a run is made of: 48 of the 75 hermetic units cost under 0.6 s each,
// 297 ms of that is process start, and in 23 of them the asserted work is under 2 ms. Thirty
// repetitions of a package repeats its PREPARATION thirty times — the server starts, the
// corpora, TestMain — to repeat a few milliseconds of claim.
//
// So:
//
//	-count N  on a package whose tests DECLARED a repeatable core
//	          -> one process, -count=1 as always, SHOKA_SPAN_REPEAT=N, and each declared
//	             core runs N times inside it. Catches what varies INSIDE a process.
//	-count N  on a package that declared nothing
//	          -> the unit's argv run N times, each with -count=1, each in its own process
//	             group under its own deadline. Catches what only happens ONCE PER PROCESS:
//	             TestMain, init(), a lazily built singleton, the state a first run leaves on
//	             disk, the order packages initialise in.
//
// NEITHER SUBSTITUTES FOR THE OTHER, and the record says which one each unit got, because
// "repeated thirty times" means two different things and a reader must not have to guess.

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
)

// assignRepetition decides, per unit, which repetition it gets. It runs BEFORE deadlines are
// assigned, because what a unit's deadline means depends on the answer (see deadlineFor).
func assignRepetition(e *Env, units []Unit, o options) ([]Unit, error) {
	if o.count <= 1 {
		return units, nil
	}
	cores, process := 0, 0
	var coreNames []string
	for i := range units {
		units[i].Repeat = o.count
		if units[i].IsCommand() {
			// A command unit has no test and therefore no declaration. Repeating it is
			// repeating the command, which is the only thing there is to repeat.
			units[i].RepeatKind = "process"
			process++
			continue
		}
		dir := filepath.Join(e.Root, importToDir(units[i].Package))
		declared, err := declaredCores(dir)
		if err != nil {
			return nil, fmt.Errorf("reading what %s declared: %w", units[i].Package, err)
		}
		if len(declared) == 0 {
			units[i].RepeatKind = "process"
			process++
			continue
		}
		units[i].RepeatKind = "core"
		units[i].CoreTests = declared
		cores++
		coreNames = append(coreNames, units[i].Short())
	}
	sort.Strings(coreNames)
	e.Notes = append(e.Notes, fmt.Sprintf("-count %d: %d units repeat a DECLARED CORE in one process "+
		"(%s) and %d repeat the whole PROCESS. Every process still carries -count=1; the cache defence is "+
		"not weakened by repetition, and never was the same thing as it",
		o.count, cores, strings.Join(coreNames, ", "), process))
	if cores == 0 {
		e.Notes = append(e.Notes, "no package in this scope declared a repeatable core, so every unit here is "+
			"repeated as a process. That is the default and it is not a defect: a test that has said nothing "+
			"has promised nothing")
	}
	return units, nil
}

// buildRepeatable is the scope of what declared. It exists so the run §2 asks for — the
// declared set at always-run.md's own thirty, under -race — is one command and not a list of
// -run patterns typed by hand, and so that running it costs the declared cores and not the
// packages around them.
func buildRepeatable(e *Env, o options) ([]Unit, error) {
	var units []Unit
	for _, set := range []struct {
		module string
		pkgs   []string
	}{{"root", e.RootPkgs}, {"pkg", e.PkgPkgs}} {
		for _, p := range set.pkgs {
			if p == "github.com/sopranoworks/shoka/internal/e2e" {
				// The browser suite is behind -i-understand-this-runs-docker and a scope
				// that is not it must never open a second path to it — §5 of the
				// instrumentation directive, still in force. It declares nothing today;
				// this is here so that declaring something tomorrow does not quietly put
				// Docker inside a scope that asks for no acknowledgement.
				continue
			}
			declared, err := declaredCores(filepath.Join(e.Root, importToDir(p)))
			if err != nil || len(declared) == 0 {
				continue
			}
			units = append(units, goTestUnit(e, set.module, p,
				[]string{"-run", "^(" + strings.Join(declared, "|") + ")$"}, skipLadderFor(e, p)))
		}
	}
	if len(units) == 0 {
		return nil, fmt.Errorf("no test in either module declares a repeatable core with testspan.Repeatable, so " +
			"this scope resolves to no unit. That is a refusal and not a pass: `shoka-test repeat-coverage` says " +
			"which tests were examined and what each was classified as")
	}
	return units, nil
}

// narrowToFailed is §4: repetition is aimed, not sprayed.
//
// Repeating a whole scope to find one flake is what has been happening and is why a run took
// an hour. The record of the run that failed already names the unit and the test, so that is
// what is read — no heuristic, no guess about which tests look flaky, and nothing added to
// the orchestrator that decides on a test's behalf.
func narrowToFailed(units []Unit, rec *Record) ([]Unit, []string, error) {
	failedTests := map[string][]string{}
	notPass := map[string]bool{}
	for _, u := range rec.Units {
		if u.Outcome == "pass" {
			continue
		}
		notPass[u.Name] = true
		for _, t := range u.Tests {
			if t.Action == "fail" {
				// A subtest's failure is its parent's: `go test -run` selects by the
				// top-level name, and selecting the parent runs the subtest.
				name := t.Name
				if i := strings.Index(name, "/"); i >= 0 {
					name = name[:i]
				}
				failedTests[u.Name] = append(failedTests[u.Name], name)
			}
		}
	}
	if len(notPass) == 0 {
		return nil, nil, fmt.Errorf("every unit in that record passed, so there is nothing to repeat. " +
			"A run that would run nothing is a refusal, not a pass")
	}
	var kept []Unit
	var notes []string
	for _, u := range units {
		if !notPass[u.Name] {
			continue
		}
		names := dedupe(failedTests[u.Name])
		sort.Strings(names)
		if len(names) > 0 && !u.IsCommand() {
			u.Argv = withRun(u.Argv, "^("+strings.Join(names, "|")+")$")
			notes = append(notes, fmt.Sprintf("-repeat-failed: %s narrowed to the %d test(s) that failed there: %s",
				u.Short(), len(names), strings.Join(names, ", ")))
		} else {
			notes = append(notes, fmt.Sprintf("-repeat-failed: %s did not pass there (%s) and named no failing test, "+
				"so the whole unit is repeated", u.Short(), outcomeOf(rec, u.Name)))
		}
		kept = append(kept, u)
	}
	if len(kept) == 0 {
		return nil, nil, fmt.Errorf("that record names %d unit(s) that did not pass and none of them is in this "+
			"scope. A run that would run nothing is a refusal, not a pass", len(notPass))
	}
	return kept, notes, nil
}

func outcomeOf(rec *Record, name string) string {
	for _, u := range rec.Units {
		if u.Name == name {
			return u.Outcome
		}
	}
	return "?"
}

// withRun sets the argv's -run pattern, replacing whatever was there. A unit that already
// carried one — internal/librariansrc, whose pattern is the CI script's derivation — is
// being narrowed to a subset of what that pattern selected, so replacing it selects less and
// never more.
func withRun(argv []string, pattern string) []string {
	for i, a := range argv {
		if a == "-run" && i+1 < len(argv) {
			out := append([]string(nil), argv...)
			out[i+1] = pattern
			return out
		}
	}
	out := append([]string(nil), argv[:len(argv)-1]...)
	return append(out, "-run", pattern, argv[len(argv)-1])
}

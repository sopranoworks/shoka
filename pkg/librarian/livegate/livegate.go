// Package livegate decides whether a live gate may run, and says what happens
// when it may not.
//
// # The rule
//
// A test that could not run is not a test that passed. A suite's green is an
// accumulation of what was CONFIRMED, and a skip confirms nothing; counted beside
// passes, it turns a gap into an assurance and the gap is then found late — the
// environment is repaired weeks afterwards, a red appears, and the change that
// caused it is a long way back.
//
// So: a gate that cannot run FAILS, naming precisely what was missing and where
// that value comes from. The one exception is an opt-out an OPERATOR declared, in
// the invocation, before the run — AllowSkipEnv. A skip taken under it still says
// what went unchecked, so a reader of the log sees the shape of the gap rather
// than an unexplained absence.
//
// # Nothing here manufactures its own excuse
//
// Absence of configuration is not consent. Absence of a credential is not
// consent. A model not being resident is not consent. Each is a precondition the
// run needed and did not have. This package therefore never SETS an environment
// variable, and in particular never sets AllowSkipEnv: code that can arrange the
// condition that then permits it to skip has an excuse rather than a gate. The
// variable is read in exactly one place, [Declared], and written nowhere in the
// tree.
//
// # Why the decision is a pure function
//
// [Decide] takes `declared` as an argument rather than reading the environment,
// so that both of its branches can be pinned by an offline test WITHOUT that test
// exporting AllowSkipEnv. A test that sets the opt-out in order to observe the
// opt-out is the same defect one level up: it manufactures the declaration it
// claims to be checking.
package livegate

import (
	"context"
	"fmt"
	"net"
	"os"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/sopranoworks/shoka/pkg/librarian/livecfg"
)

// AllowSkipEnv is THE declaration — the only one. An operator exports it in the
// invocation on a host that genuinely cannot run a live gate (no local LLM at
// all). Every unmet precondition routes through it; there is not a second knob
// for a second kind of missing thing, because the reader of a log needs one
// answer to "was this gate allowed to be absent", not a taxonomy.
const AllowSkipEnv = "SHOKA_GATE_ALLOW_SKIP"

// Declared reports whether the operator declared the opt-out. This is the ONLY
// read of AllowSkipEnv in the tree, and there is no write of it anywhere.
func Declared() bool { return os.Getenv(AllowSkipEnv) == "1" }

// Outcome is what a gate does about a precondition it needed and did not have.
type Outcome struct {
	// Fatal is true when the gate must FAIL: no opt-out was declared.
	Fatal bool
	// Message is what the gate reports, either way. It always names what was
	// missing and what consequently went unchecked.
	Message string
}

// Decide is the whole rule, as a pure function of the declaration and the two
// facts a caller supplies:
//
//	missing   — what the run needed and did not have, and where that value comes
//	            from (a config key and its file, an environment variable, an
//	            endpoint).
//	unchecked — what this gate would have confirmed had it run. A skip that does
//	            not say this leaves a reader unable to size the gap.
func Decide(declared bool, missing, unchecked string) Outcome {
	if declared {
		return Outcome{Fatal: false, Message: fmt.Sprintf(
			"SKIPPED under %s=1 (operator-declared opt-out)\n"+
				"  missing:     %s\n"+
				"  NOT CHECKED: %s",
			AllowSkipEnv, missing, unchecked)}
	}
	return Outcome{Fatal: true, Message: fmt.Sprintf(
		"GATE COULD NOT RUN, and a gate that could not run is not a gate that passed.\n"+
			"  missing:     %s\n"+
			"  NOT CHECKED: %s\n"+
			"Nothing here has a default: provider, endpoint and model come from the config file %s\n"+
			"names, and the credential from the provider's own environment variable. Supply what is\n"+
			"missing and the gate runs.\n"+
			"If this host genuinely cannot run it, an OPERATOR declares the opt-out in the invocation\n"+
			"(%s=1) and the run skips saying what it did not check. Code never sets that variable for\n"+
			"itself: an excuse a program can arrange for itself is not an opt-out.",
		missing, unchecked, livecfg.PathEnv, AllowSkipEnv)}
}

// Reporter is the part of *testing.T this package needs. It is an interface, not
// testing.TB, so that [Decide]'s two branches and the messages they produce can be
// exercised by an offline test — testing.TB cannot be implemented outside the
// testing package, and a test that reached the skip branch by exporting
// AllowSkipEnv would be manufacturing the declaration it is checking.
type Reporter interface {
	Helper()
	Fatalf(format string, args ...any)
	Skipf(format string, args ...any)
}

// Unmet reports a precondition the gate needed and did not have: a failure,
// unless the operator declared the opt-out.
func Unmet(t Reporter, missing, unchecked string) {
	t.Helper()
	out := Decide(Declared(), missing, unchecked)
	if out.Fatal {
		t.Fatalf("%s", out.Message)
		return
	}
	t.Skipf("%s", out.Message)
}

// Backend resolves the librarian backend THE DEPLOYMENT IS CONFIGURED WITH and
// applies, in order, every precondition a live generation needs. The first one
// that does not hold goes to [Unmet] — so on a configured host the gate runs, and
// on an unconfigured one it fails saying which rung it fell off, rather than
// reporting a green nobody earned.
//
// unchecked names what the CALLING gate confirms when it runs; it travels into
// the message so the log says what the absence costs.
//
// Residency is read BEFORE any generation and is never satisfied by one: a gate
// that loads a model has evicted whatever the deployment was serving, which is a
// cost this suite must not impose on a running system. An endpoint that states no
// residency at all (anything but ollama) leaves that precondition INAPPLICABLE
// rather than unmet — there is nothing there to be true or false — and the ladder
// continues.
func Backend(t Reporter, unchecked string) livecfg.Backend {
	t.Helper()

	backend, err := livecfg.Resolve()
	if err != nil {
		Unmet(t, fmt.Sprintf("no configured librarian backend (%v)", err), unchecked)
		return livecfg.Backend{}
	}
	if strings.TrimSpace(backend.BaseURL) == "" {
		// Not billing somebody's account is a real concern, and it is a DIFFERENT
		// concern from counting an unrun gate as green. Both are served here: no
		// request is issued to the provider's hosted endpoint, and the run does not
		// report success either.
		Unmet(t, fmt.Sprintf(
			"%s names no librarian base_url, so provider %q would be called at ITS OWN hosted endpoint; "+
				"this gate calls local endpoints only, and issued no request",
			backend.Source, backend.Provider), unchecked)
		return livecfg.Backend{}
	}
	if present, names := backend.KeyPresent(); !present {
		Unmet(t, fmt.Sprintf(
			"no credential in the environment for provider %q (the SDK reads %s; Shoka never handles a key, "+
				"so the environment IS the key's configuration — for a gate exactly as for the server)",
			backend.Provider, strings.Join(names, " or ")), unchecked)
		return livecfg.Backend{}
	}

	if !Reachable(t, backend, unchecked) {
		return livecfg.Backend{}
	}
	return backend
}

// Reachable is the last two rungs — the endpoint answers a dial, and the model the caller
// intends to ask is already RESIDENT there — over a backend the caller supplies rather than
// over the one PathEnv names.
//
// # Why it is exported, and why it is the same rungs
//
// [Backend] resolves from PathEnv and then walks the whole ladder, which is right for a
// gate whose subject IS the deployment's configuration. It is wrong for a gate that reads
// the REPOSITORY's own test configuration, which `manifest/never.md` requires and which
// eleven of the thirteen ladder rows now do: those have a backend already and need the
// rungs, not the resolution.
//
// Before 2026-08-28 the only way to get the rungs was to copy them, and
// `internal/librariansrc/testconfig_test.go` did — deliberately, saying so, because
// "dropping or reordering one here would make a gate's failure mean something different
// from the same gate's failure a week ago". A second copy was about to be written in the
// `pkg` module for the last two rows. This is the declaration those copies were standing in
// for: same rungs, same order, same wording, one implementation, and [Backend] itself now
// calls it so the two cannot drift.
//
// It reports whether the ladder was cleared. On an unmet rung [Unmet] has already failed or
// skipped the test, and the false is for the caller that must not go on to build a client.
//
// The rungs NOT here are the ones a caller can only answer for itself: whether there is a
// model to ask, whether there is an endpoint rather than a hosted default, and what a
// missing credential means at the address this particular backend names. See
// `testconfig_test.go` in both modules for the last of those.
func Reachable(t Reporter, backend livecfg.Backend, unchecked string) bool {
	t.Helper()

	host := livecfg.HostPort(backend.BaseURL)
	conn, derr := net.DialTimeout("tcp", host, 1*time.Second)
	if derr != nil {
		Unmet(t, fmt.Sprintf(
			"the configured backend is unreachable at %s (from %s): %v — ask_the_librarian cannot work without it",
			host, backend.Source, derr), unchecked)
		return false
	}
	_ = conn.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	loaded, known, perr := livecfg.Resident(ctx, backend.BaseURL, backend.Model)
	if perr != nil {
		Unmet(t, fmt.Sprintf(
			"residency at %s could not be read: %v — so whether a run would LOAD the deployment's model is "+
				"unknown, and a gate must not find that out by loading one",
			livecfg.Origin(backend.BaseURL), perr), unchecked)
		return false
	}
	if known && !loaded {
		held, _ := livecfg.ResidentNames(ctx, backend.BaseURL)
		Unmet(t, fmt.Sprintf(
			"the configured model %q is not resident at %s (it holds %v); a gate must not be the thing that "+
				"loads a model — a run of it must not evict what the deployment is serving",
			backend.Model, livecfg.Origin(backend.BaseURL), held), unchecked)
		return false
	}
	return true
}

// ResidencyReporter is the part of *testing.T [ResidencyUnchanged] needs.
//
// It is a separate interface from [Reporter] rather than a widening of it, because the two
// do different things to a run: [Reporter] ends one (Fatalf/Skipf) and this one records
// against it (Logf/Errorf) and registers work for its exit (Cleanup). Keeping them apart is
// also what lets the evidence step be exercised offline by a fake reporter, which is the
// same reason [Decide] takes `declared` as an argument.
type ResidencyReporter interface {
	Helper()
	Logf(format string, args ...any)
	Errorf(format string, args ...any)
	Cleanup(func())
}

// ResidencyUnchanged reads what an endpoint holds BEFORE a gate asks it anything, and again
// on the way out, and FAILS when the two differ.
//
// The ladders already refuse to run when the model a gate needs is not resident, so this is
// not the safety mechanism — it is the EVIDENCE. A gate whose stated premise is "a run of it
// must not evict what the deployment is serving" should be able to show that it did not, and
// before 2026-08-27 no gate could: the claim rested on an argument, which is not a
// measurement.
//
// The after-reading is a CLEANUP and not a line at the end of a test, because the run that
// most needs it is the run that FAILED. A gate that dies at its probe has still issued
// whatever it issued, and "did this evict what the deployment was serving" is a question
// about the attempt, not about the verdict. Registered immediately after the before-reading,
// it runs on every exit path including t.Fatalf.
//
// # Why it lives here — M, 2026-09-03
//
// It was written three times, verbatim, in `internal/librariansrc/testconfig_test.go`,
// `tests/testconfig_test.go` and `pkg/librarian/testconfig_test.go`, each saying it was a
// restatement because an external test package cannot be imported. That is true of those
// packages and was never true of this one, which is where the rungs themselves were moved
// for exactly this reason. Three copies of a check whose meaning has just changed is three
// chances for one of them to keep the old meaning.
//
// # What it does when residency is not stated, and why that is not a pass
//
// An endpoint that answers no residency reading leaves NOTHING to compare, and until
// 2026-09-03 that arrived here as an empty list on both sides and passed: the check compared
// two unanswered questions and could not fail. It now says so. The gate is not failed for it
// — an endpoint that states no residency is a real endpoint, and the guard above is already
// written to treat that precondition as inapplicable rather than unmet — but the run reports
// that it produced no residency evidence, so an absent measurement is not read as an
// unchanged one.
//
// No route is added to make this answer. Residency is a vendor extension; the API these
// gates speak cannot express the question, and inventing a second product's route is the
// shape this branch has removed three times.
func ResidencyUnchanged(t ResidencyReporter, baseURL string) {
	t.Helper()

	origin := livecfg.Origin(baseURL)
	before, known := livecfg.ResidentNames(context.Background(), baseURL)
	if !known {
		t.Logf("RESIDENCY NOT ESTABLISHED (%s): this endpoint answers no residency reading, so "+
			"nothing was read before this gate and nothing will be read after it. This run therefore "+
			"shows NOTHING about whether it evicted what the deployment is serving — the claim is not "+
			"disproved, it is unmade. The precondition above is unaffected: an endpoint that states no "+
			"residency leaves it inapplicable rather than unmet.", origin)
		return
	}
	sort.Strings(before)
	t.Logf("RESIDENT BEFORE (%s): %v", origin, before)

	t.Cleanup(func() {
		after, stillKnown := livecfg.ResidentNames(context.Background(), baseURL)
		if !stillKnown {
			t.Errorf("residency at %s was readable before this gate ran (%v) and is not readable "+
				"after it. Whatever changed — the endpoint, the route, or the process behind it — "+
				"changed while this gate was running, and the question this evidence exists to "+
				"answer cannot now be answered for this run.", origin, before)
			return
		}
		sort.Strings(after)
		t.Logf("RESIDENT AFTER  (%s): %v", origin, after)
		if !reflect.DeepEqual(before, after) {
			t.Errorf("the set of models resident at %s is not what it was before this gate ran "+
				"(before %v, after %v). Either this gate loaded one — which it must never do, "+
				"because a load evicts what the deployment is serving — or something else on the "+
				"machine changed it while the gate was running. Both readings are reportable and "+
				"neither is ignorable, so this fails rather than choosing between them.",
				origin, before, after)
		}
	})
}

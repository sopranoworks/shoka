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
// consent. Each is a precondition the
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
	"strings"
	"time"

	"github.com/sopranoworks/shoka/pkg/librarian/livecfg"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
)

// AllowSkipEnv is THE declaration — the only one. An operator exports it in the
// invocation on a host that genuinely cannot run a live gate (no local LLM at
// all). Every unmet precondition routes through it; there is not a second knob
// for a second kind of missing thing, because the reader of a log needs one
// answer to "was this gate allowed to be absent", not a taxonomy.
const AllowSkipEnv = "SHOKA_GATE_ALLOW_SKIP"

// ScopeEnv names the scope a test run belongs to, and HermeticScope is the value that says it
// reaches no backend. The orchestrator (cmd/shoka-test) sets it for every unit of the
// `hermetic` and `changed` scopes; nothing in the tree sets it otherwise.
//
// It exists because the hermetic scope's guarantee used to rest on a FILENAME. From 2026-09-12
// to 17423d39 three tests that call a ladder head sat in `*_live_test.go` files, which the
// scope's selection does not exclude (only `*_diag_test.go` is), and the scope reached the
// configured backend thirty times each in its last run. A filename is not a construction: the
// next file named the same way would have done it again. So the heads refuse instead — see
// [RefuseInHermeticScope] — and a test that reaches a backend cannot run in the scope whatever
// it is called or where it sits.
const (
	ScopeEnv      = "SHOKA_TEST_SCOPE"
	HermeticScope = "hermetic"
)

// InHermeticScope reports whether this process was started by a scope that reaches no
// backend.
func InHermeticScope() bool { return os.Getenv(ScopeEnv) == HermeticScope }

// RefuseInHermeticScope is the first line of every function that walks the reachability
// rungs (a "ladder head"): in the hermetic scope it FAILS the test, before the configuration
// is read and before any address is dialled. It is a failure and never a skip, and it does not
// consult [AllowSkipEnv]: a skip would hide that a live test was selected into a scope whose
// whole claim is that none is, and the opt-out is for a host that cannot run a gate, not for a
// scope that must not. It reports whether it refused, so a [Reporter] whose Fatalf does not
// stop the caller still gets no further.
func RefuseInHermeticScope(t Reporter, what string) bool {
	t.Helper()
	if InHermeticScope() {
		t.Fatalf("%s reaches a backend and was selected into the hermetic scope (%s=%s). "+
			"Nothing was read and nothing was dialled. A test that reaches a backend is a ladder row "+
			"and runs by name in `-scope live`, never in this scope.", what, ScopeEnv, HermeticScope)
		return true
	}
	return false
}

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
// It walked a residency rung until 2026-09-03 (open.md item AO) and no longer does;
// see the note in [Reachable] for what was removed and why the claim behind it is
// withdrawn.
//
// It deliberately does NOT walk [ToolsUsable]. This function resolves from PathEnv — the
// file the SERVER is started with — and `manifest/never.md` forbids a test to read it, so
// this path has no caller and a test in `pkg/librarian` asserts that it acquires none. A
// rung added here would be a rung nothing runs. The three ladder heads that DO resolve the
// repository's own configuration call [ToolsUsable] after [Reachable], which is where the
// rows downstream of a tool call actually walk it.
func Backend(t Reporter, unchecked string) livecfg.Backend {
	t.Helper()
	if RefuseInHermeticScope(t, "livegate.Backend") {
		return livecfg.Backend{}
	}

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

// Reachable is the last rung — the endpoint answers a dial — over a backend the caller
// supplies rather than over the one PathEnv names.
//
// It was "the last TWO rungs" until 2026-09-03: the second was a residency reading, and it
// is gone. What that means for a green from this function is written in the body, where a
// reader meets it.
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

	// No BaseURL is the vendor's own hosted endpoint (the heads admit it only for an arm that
	// states it, beside an embedder of its own): there is no address of the operator's to
	// connect to, and the next rung, ToolsUsable, is the first request.
	if strings.TrimSpace(backend.BaseURL) == "" {
		return true
	}
	host := livecfg.HostPort(backend.BaseURL)
	// DERIVED. This is a TCP connect to an address the operator's own config names, and the
	// gate's whole claim is "the backend is reachable" — so the bound is on the connect, not
	// on the backend's work. A loopback connect completes in microseconds and a connect
	// across a LAN in under a millisecond; the slowest HTTP round trip ever measured
	// against a live Shoka server on this machine, which includes the connect, is 35.363ms
	// (2026-09-11, 51 trips). One second is 28 times that whole round trip, so it can only
	// be reached by an address that is not answering — which is the finding the gate is
	// there to report. Raising it would only make an unreachable backend take longer to say
	// so.
	conn, derr := net.DialTimeout("tcp", host, 1*time.Second)
	if derr != nil {
		Unmet(t, fmt.Sprintf(
			"the configured backend is unreachable at %s (from %s): %v — ask_the_librarian cannot work without it",
			host, backend.Source, derr), unchecked)
		return false
	}
	_ = conn.Close()

	// WHAT THIS CHECKS, AND WHAT IT NO LONGER DOES — AO, 2026-09-03.
	//
	// One rung: something is listening at the address the configuration names. That
	// is all a green from Reachable means now, and it is said here so the next
	// reader does not carry the old meaning forward.
	//
	// It used to have a second: a residency reading (GET {origin}/api/ps), refusing
	// the run when the endpoint stated residency and was not holding the configured
	// model. The premise was that a gate causing a load evicts what the deployment
	// is serving. **That premise was put to the operator and does not hold**: an
	// endpoint that evicts in order to serve the model it is configured for is doing
	// what it was configured to do, and the side hosting the model is what logs it;
	// an endpoint that rejects the request instead states its reason, and the rung
	// that got the rejection fails carrying the endpoint's own words. So the rung
	// prevented nothing that needed preventing, and it asked one vendor's private
	// route to do it.
	//
	// What still holds without it, and always did: a run asks for the model the
	// configuration names and no other (`manifest/never.md`, *The model*). Nothing
	// here decides which model is asked, and no default exists to fall back to.
	return true
}

// ToolsUsable is the rung that asks whether the configured backend will call a tool.
//
// # Why this is a rung and not a calibration
//
// It was one, until 2026-09-03. `calibration.yaml` carried `tool-call-shape` as a PROPERTY
// of the `llm` role, tuned per model, and `TestAsk_ConfiguredBackendEndToEnd` carried a
// registry entry declaring that it would not refuse a model it was not calibrated against.
// Everything awkward about that arrangement followed from the classification: the coverage
// check required the property covered per model so the entry could not be deleted; the entry
// could not refuse without silencing the check on exactly the un-calibrated deployment where
// it is most likely to fire, so it declared `skip_on_mismatch: false`; it was then the only
// `false` among the thirteen ladder rows; and the activation plan grew a third verdict to
// describe that one exception.
//
// **It is not a calibration. It is an access test.** A backend whose tools cannot be used —
// so `ask_the_librarian` cannot work — and a backend that cannot be connected to at all are
// the same kind of fact about a deployment: it is unusable. Both belong in the same place,
// which is here, checked before anything downstream of a tool call is asked to run. Whether
// a GIVEN model does it is what this finds out; that it must is a property of the product,
// and no model's patterns enter into it.
//
// # What it asks
//
// One round trip, with one tool defined and a question whose answer is not in the question:
// the value behind a key the model has never seen. A backend that means to serve the
// librarian asks for the tool. A backend that answers from itself, or that will not answer
// at all, cannot drive the loop.
//
// The probe carries no fixture, no corpus and no rubric — nothing it sends is graded
// anywhere — and it names no model: the model comes from the backend the caller resolved,
// which came from the test configuration.
//
// # This one IS a generation, and the ladder's other rungs are not
//
// Every rung before it reads or dials. This one asks. That is a real change in kind and it is
// stated rather than buried: the question "will this backend call a tool" cannot be answered
// without asking it, and the operator's answer is that an access test is what you do first.
// It is one short completion per caller, not a loop — deliberately not memoised, for the
// reason the dial above is not: a rung answers for the run that is starting, not for one that
// started earlier.
//
// It reports whether the rung was cleared. On a failure [Unmet] has already failed or skipped
// the test, and the false is for the caller that must not go on.
func ToolsUsable(t Reporter, backend livecfg.Backend, unchecked string) bool {
	t.Helper()

	client, err := llm.NewClient(llm.LLMConfig{
		Provider:       backend.Provider,
		BaseURL:        backend.BaseURL,
		Model:          backend.Model,
		RequestTimeout: backend.RequestTimeout,
	})
	if err != nil {
		Unmet(t, fmt.Sprintf(
			"no client can be built for the backend %s names (provider %q): %v — the librarian "+
				"cannot be driven against it",
			backend.Source, backend.Provider, err), unchecked)
		return false
	}

	// CONFIGURED: `librarian.request_timeout`, carried here in backend.RequestTimeout and
	// resolved by pkg/librarian/livecfg to DefaultRequestTimeout (90s) when the operator
	// states none. The derivation of that default lives on the constant. The gate uses the
	// SERVER'S number on purpose: a probe held to a tighter bound than the server would use
	// reports a backend unusable that the server would have been content with.
	ctx := context.Background()
	if backend.RequestTimeout > 0 {
		var cancel context.CancelFunc
		// CONFIGURED, as the block comment above says: the number is the operator's
		// `librarian.request_timeout`, never one chosen here.
		ctx, cancel = context.WithTimeout(ctx, backend.RequestTimeout)
		defer cancel()
	}
	reply, cerr := client.CreateMessage(ctx, CreateToolProbe())
	if cerr != nil {
		Unmet(t, fmt.Sprintf(
			"the backend %q (from %s) did not answer a single-tool request: %v — it is UNUSABLE for "+
				"the librarian, which cannot ask a question without one",
			backend.Model, backend.Source, cerr), unchecked)
		return false
	}

	calls := 0
	for _, b := range reply.Content {
		if b.Type == llm.BlockToolUse {
			calls++
		}
	}
	if calls == 0 {
		Unmet(t, fmt.Sprintf(
			"the backend %q (from %s) answered a question it cannot answer without the one tool it "+
				"was given, and asked for no tool — it is UNUSABLE for the librarian, whose every "+
				"answer is built out of tool results. This says nothing about the model's patterns "+
				"and is not a calibration: a backend that will not call a tool is unusable in the "+
				"same way a backend that will not connect is",
			backend.Model, backend.Source), unchecked)
		return false
	}
	return true
}

// toolProbeName is the tool the rung offers. It is a name no corpus tool has, so a backend
// that asks for it asked for THIS, rather than repeating something it saw in a prompt
// elsewhere.
const toolProbeName = "lookup_probe_value"

// CreateToolProbe is the request [ToolsUsable] sends, exported so that a test can pin what
// the rung asks without re-writing it — a probe described twice is a probe that drifts.
//
// The question is deliberately unanswerable from itself: the key is meaningless and the value
// behind it is nowhere in the prompt, so a model that produces a value produced it from
// nothing. There is no fixture here and no grading; the only thing read from the reply is
// whether a tool was asked for.
func CreateToolProbe() llm.CreateMessageParams {
	return llm.CreateMessageParams{
		System: "You answer only from tool results. When a tool can supply what is asked for, call it.",
		Messages: []llm.Message{{
			Role: llm.RoleUser,
			Content: []llm.Block{{
				Type: llm.BlockText,
				Text: "What value is stored under the key \"shoka-livegate-probe\"? " +
					"It is not in this conversation and you have no way to know it. " +
					"Use the tool to look it up.",
			}},
		}},
		Tools: []llm.ToolDef{{
			Name:        toolProbeName,
			Description: "Return the value stored under a key. This is the only way to learn a stored value.",
			Properties: map[string]any{
				"key": map[string]any{
					"type":        "string",
					"description": "the key to look up",
				},
			},
			Required: []string{"key"},
		}},
	}
}

// # The residency evidence that stood here — REMOVED 2026-09-03 (open.md item AO)
//
// `ResidencyUnchanged` and its `ResidencyReporter` are deleted, and so are
// `livecfg.Resident` and `livecfg.ResidentNames` that fed them.
//
// **What they asserted.** That the set of models an endpoint was holding before a gate
// ran was the set it was holding after — the EVIDENCE that a run did not evict what the
// deployment is serving, on a rung whose message said a gate must never be the thing that
// loads a model.
//
// **Why the claim is withdrawn.** Two reasons, and the second is the one that decides it.
// First, on the backend this branch runs against it never asserted anything: the reading
// went to a route that endpoint does not serve, so before and after were both empty and
// the check could not fail. `83514f0a` fixed that half — an unanswered reading stopped
// being indistinguishable from an empty one. Second, and fatally: **the harm it was
// evidence about is not harm.** An endpoint that evicts what it holds in order to serve
// the model it is configured for is behaving as configured, and its own logs are where
// that is visible; an endpoint that refuses instead says why, in the response, and the
// failing rung carries those words. A reading Shoka takes in advance adds nothing to
// either outcome.
//
// **What is NOT being claimed by its absence.** Not that a gate cannot cause a load — it
// can, and no request either surface offers can decline one (see
// `reports/progress/2026-09-03-ao-what-a-run-can-cause.md`). What is claimed is only what
// was ever true: a run asks for the models the configuration names and no others.

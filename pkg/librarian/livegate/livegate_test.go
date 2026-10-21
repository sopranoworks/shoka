package livegate_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"context"
	"github.com/sopranoworks/shoka/pkg/librarian/livecfg"
	"github.com/sopranoworks/shoka/pkg/librarian/livegate"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"time"
)

// TestAMissingPreconditionIsAFailure pins the rule itself: with no operator
// declaration, a precondition the run needed and did not have is FATAL. This is
// the assertion that would have been red before this change, when every one of
// those rungs was a t.Skip.
//
// It calls Decide(false, …) rather than running a gate with the environment
// cleared, deliberately: the branch under test is the one where NOTHING was
// declared, and that is exactly the state of a plain process. There is nothing to
// arrange.
func TestAMissingPreconditionIsAFailure(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAMissingPreconditionIsAFailure")()
	out := livegate.Decide(false, "no credential for provider \"openai\" (the SDK reads OPENAI_API_KEY)", "the tool-call loop against the deployment's own model")
	if !out.Fatal {
		t.Fatalf("Decide(declared=false) must be FATAL; a gate that could not run is not a gate that passed\ngot: %s", out.Message)
	}
	t.Logf("the message a run WITHOUT a declaration emits:\n%s", out.Message)
	for _, want := range []string{
		"GATE COULD NOT RUN",
		"OPENAI_API_KEY",
		"NOT CHECKED",
		"the tool-call loop against the deployment's own model",
		livegate.AllowSkipEnv,
	} {
		if !strings.Contains(out.Message, want) {
			t.Errorf("failure message does not contain %q; a red must name what was missing, what went\nunchecked, and how an operator declares an opt-out.\nmessage:\n%s", want, out.Message)
		}
	}
}

// TestADeclaredOptOutSkipsAndSaysWhatItDidNotCheck pins the other branch. Note
// what this test does NOT do: it does not export SHOKA_GATE_ALLOW_SKIP. Decide
// takes the declaration as an argument precisely so that this test can observe
// the opt-out branch without manufacturing the declaration — which is the same
// defect the whole change is about, one level up.
func TestADeclaredOptOutSkipsAndSaysWhatItDidNotCheck(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestADeclaredOptOutSkipsAndSaysWhatItDidNotCheck")()
	out := livegate.Decide(true, "the configured model \"gpt-oss:20b\" is not resident", "the tool-call loop against the deployment's own model")
	if out.Fatal {
		t.Fatalf("Decide(declared=true) must not be fatal: the operator declared the opt-out\ngot: %s", out.Message)
	}
	t.Logf("the message a run WITH the operator's declaration emits:\n%s", out.Message)
	if !strings.Contains(out.Message, "NOT CHECKED: the tool-call loop against the deployment's own model") {
		t.Errorf("a skip under a declared opt-out must still say what it did not check.\nmessage:\n%s", out.Message)
	}
	if !strings.Contains(out.Message, livegate.AllowSkipEnv+"=1") {
		t.Errorf("the skip must name the declaration it was taken under.\nmessage:\n%s", out.Message)
	}
}

// TestTheOptOutIsReadAndNeverWritten greps the whole worktree. The declaration is
// only a declaration if a PERSON makes it; a process that can export the variable
// for itself has an excuse, not an opt-out. This fails if any source file
// anywhere in either module sets, exports or clears it — including this package.
//
// It is a grep rather than a claim because an inability is only accepted when it
// is shown: the sentence "we never write it" is worth exactly as much as the check
// that would fail if it were false.
//
// It searches for the CONSTANT'S NAME as well as its value: `os.Setenv(AllowSkipEnv,
// "1")` never contains the string "SHOKA_GATE_ALLOW_SKIP", and a grep that missed
// that would be a check with no failing case. It also passes --untracked, because a
// not-yet-committed file is exactly where such a line would first appear.
// hostGitDeadline bounds a host `git` invocation. DERIVED: the heaviest of them in this
// repository — `git grep` over every tracked and untracked .go/.sh/.yaml/.yml/.json file —
// measured 0.07 s three times running on this machine on 2026-09-11, and a scratch
// add-and-commit measured under 0.01 s. Four times 0.07 s is 0.28 s, which is far below the
// thirty-second floor cmd/shoka-test's own deadlineFor puts under every derived deadline,
// and that floor is what this takes: below it a loaded machine becomes a failure rather than
// a delay. It bounds a git that has WEDGED — on a lock, on a credential prompt — and nothing
// else.
const hostGitDeadline = 30 * time.Second

func TestTheOptOutIsReadAndNeverWritten(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheOptOutIsReadAndNeverWritten")()
	root := repoRoot(t)
	ctx, cancel := context.WithTimeout(context.Background(), hostGitDeadline)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "-C", root, "grep", "-n", "--untracked", "--exclude-standard",
		"-e", livegate.AllowSkipEnv, "-e", "AllowSkipEnv",
		"--", "*.go", "*.sh", "*.yaml", "*.yml", "*.json", "Makefile").CombinedOutput()
	if err != nil && len(out) == 0 {
		t.Fatalf("git grep found no hits at all (%v); this check must at least see the constant's own "+
			"declaration, so a silent zero means the grep itself is broken", err)
	}
	sawDeclaration := false
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}
		if strings.Contains(line, `AllowSkipEnv = "`+livegate.AllowSkipEnv+`"`) {
			sawDeclaration = true
			continue
		}
		// A write is a CALL, and a call is code. Prose — a doc comment describing the
		// declaration, a failure message quoting `SHOKA_GATE_ALLOW_SKIP=1` — is
		// documentation of the opt-out, not a making of it. A Go statement never
		// begins with `//`, so dropping comment lines cannot hide a write: a line
		// that starts with code is still examined whatever trails it.
		if isComment(line) {
			continue
		}
		if strings.Contains(line, "Setenv") || strings.Contains(line, "Unsetenv") ||
			strings.Contains(line, "export "+livegate.AllowSkipEnv) {
			t.Errorf("%s is WRITTEN here:\n  %s\nThe opt-out is a declaration an operator makes in the "+
				"invocation; code that can set it for itself can excuse itself from running.",
				livegate.AllowSkipEnv, line)
		}
	}
	if !sawDeclaration {
		t.Errorf("the grep never saw the constant's own declaration, so it is not searching what it "+
			"claims to search; output:\n%s", out)
	}
}

// isComment reports whether a `git grep -n` hit's CODE part is a comment. The hit
// is "path:lineno:the whole line", so the code begins after the second colon.
func isComment(hit string) bool {
	parts := strings.SplitN(hit, ":", 3)
	if len(parts) < 3 {
		return false
	}
	code := strings.TrimSpace(parts[2])
	return strings.HasPrefix(code, "//") || strings.HasPrefix(code, "#") || strings.HasPrefix(code, "*")
}

func repoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for dir := wd; ; dir = filepath.Dir(dir) {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		if filepath.Dir(dir) == dir {
			t.Fatalf("no .git above %s", wd)
		}
	}
}

// A backend with no BaseURL is the vendor's own hosted endpoint: Reachable has no address of
// the operator's to connect to and says so by returning true without a report, leaving the
// first request to ToolsUsable.
func TestReachable_AHostedVendorEndpointIsNotDialled(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestReachable_AHostedVendorEndpointIsNotDialled")()
	if !livegate.Reachable(&failOnReport{t: t}, livecfg.Backend{Provider: "anthropic", Model: "m"}, "nothing") {
		t.Fatalf("an empty BaseURL must pass the connect rung: there is nothing to connect to")
	}
}

// failOnReport is a Reporter that fails the test on any Unmet report.
type failOnReport struct{ t *testing.T }

func (f *failOnReport) Helper() {}
func (f *failOnReport) Fatalf(format string, args ...any) {
	f.t.Helper()
	f.t.Fatalf(format, args...)
}
func (f *failOnReport) Skipf(format string, args ...any) {
	f.t.Helper()
	f.t.Fatalf(format, args...)
}

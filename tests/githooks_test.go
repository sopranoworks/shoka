package tests

// WHERE THE WAITS IN THIS FILE COME FROM.
//
// DERIVED — every command here is a local git, sh or bash process on a temporary repository
// that does a few file operations. gitDeadline is a hang bound on one of them: the slowest HTTP
// round trip ever measured on this machine is 35.363ms (2026-09-11), a local git command is
// well under it, and thirty seconds is a bound a slow process cannot reach and a stuck one does.

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

const gitDeadline = 30 * time.Second

func repoRootDir(t *testing.T) string {
	t.Helper()
	abs, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	return abs
}

func realGit(t *testing.T) string {
	t.Helper()
	// The real git, not the wrapper this directive puts on the coder's PATH: the tests say what the
	// hook and the wrapper do, each on its own.
	for _, p := range []string{"/usr/bin/git", "/bin/git", "/usr/local/bin/git"} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	p, err := exec.LookPath("git")
	if err != nil {
		t.Skip("NOT RUN: git is not installed")
	}
	return p
}

func sh(t *testing.T, dir string, env []string, name string, args ...string) (stdout, stderr string, rc int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), gitDeadline)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	var so, se bytes.Buffer
	cmd.Stdout, cmd.Stderr = &so, &se
	err := cmd.Run()
	if ee, ok := err.(*exec.ExitError); ok {
		return so.String(), se.String(), ee.ExitCode()
	} else if err != nil {
		t.Fatalf("%s %v: %v", name, args, err)
	}
	return so.String(), se.String(), 0
}

// globalHooks is the hooks directory the operator's ~/.gitconfig activates for every repository
// (core.hooksPath), where the one commit-msg judge lives. The tests do not carry a judge: they run
// that one, and say NOT RUN where the machine has none.
func globalHooks(t *testing.T) string {
	t.Helper()
	git := realGit(t)
	out, _, rc := sh(t, t.TempDir(), nil, git, "config", "--global", "--get", "core.hooksPath")
	dir := strings.TrimSpace(out)
	if rc != 0 || dir == "" {
		t.Skip("NOT RUN: no global core.hooksPath on this machine, so there is no commit-msg hook to run")
	}
	if strings.HasPrefix(dir, "~/") {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, dir[2:])
	}
	if _, err := os.Stat(filepath.Join(dir, "commit-msg")); err != nil {
		t.Skipf("NOT RUN: %s/commit-msg is absent", dir)
	}
	return dir
}

// hookRepo is a temporary repository whose hooks directory is the given one.
func hookRepo(t *testing.T, hooks string) (dir, git string) {
	t.Helper()
	git = realGit(t)
	dir = t.TempDir()
	for _, a := range [][]string{
		{"init", "-q", "."},
		{"config", "user.name", "Test Operator"},
		{"config", "user.email", "op@example.test"},
		{"config", "core.hooksPath", hooks},
		{"config", "commit.gpgsign", "false"},
	} {
		if _, e, rc := sh(t, dir, nil, git, a...); rc != 0 {
			t.Fatalf("git %v: %s", a, e)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, e, rc := sh(t, dir, nil, git, "add", "a.txt"); rc != 0 {
		t.Fatalf("git add: %s", e)
	}
	return dir, git
}

func commitWith(t *testing.T, dir, git, message string) (stderr string, rc int) {
	t.Helper()
	_, e, rc := sh(t, dir, nil, git, "commit", "-q", "--allow-empty", "-m", message)
	return e, rc
}

// The existing global commit-msg hook, run by git itself in a temporary repository: each form that
// was on main is refused with the offending line printed, and a message that names the provider
// as the subject of the change, or says a model generated test data, is accepted.
func TestGlobalCommitMsgHookRefusesAttributionAndOnlyThat(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGlobalCommitMsgHookRefusesAttributionAndOnlyThat")()
	dir, git := hookRepo(t, globalHooks(t))

	// The four lines the 32 commits of 2026-09-12 ended with, and the product line.
	refused := []struct{ name, msg, line string }{
		{"Co-Authored-By trailer", "feat: x\n\nCo-Authored-By: Claude Sonnet 5 <noreply@anthropic.com>", "Co-Authored-By: Claude"},
		{"Claude-Session trailer", "feat: x\n\nClaude-Session: https://claude.ai/code/session_01CoSYJv6W3C1ritoAjydAZY", "Claude-Session"},
		{"a claude.ai/code link", "feat: x\n\nsee https://claude.ai/code/session_01abc", "claude.ai/code"},
		{"Generated with", "feat: x\n\nGenerated with Claude Code", "Generated with Claude Code"},
		{"robot emoji", "feat: x \U0001F916", "\U0001F916"},
	}
	for _, c := range refused {
		stderr, rc := commitWith(t, dir, git, c.msg)
		if rc == 0 {
			t.Errorf("%s: the commit went through", c.name)
			continue
		}
		if !strings.Contains(stderr, "commit rejected") || !strings.Contains(stderr, c.line) {
			t.Errorf("%s: refused, but the offending line %q is not printed:\n%s", c.name, c.line, stderr)
		}
	}

	accepted := []struct{ name, msg string }{
		{"a clean message", "feat(x): add the thing\n\nIt does the thing."},
		{"the provider named in prose", "fix(llm): handle the Anthropic provider's 429 and the claude client's retry"},
		{"a model named as a configuration value", "docs: the default model is claude-sonnet in the example config"},
		{"questions generated by the configured model (a real subject on main)", "test(libbench): the saved questions - 366 questions generated by the configured chat model at temperature 0"},
		{"Japanese text and an arrow", "docs: 日本語の説明 → 例"},
	}
	for _, c := range accepted {
		if stderr, rc := commitWith(t, dir, git, c.msg); rc != 0 {
			t.Errorf("%s was refused: %s", c.name, stderr)
		}
	}
}

// The wrapper refuses the ways round the hook and changes nothing else.
func TestGitWrapperRefusesTheWaysRoundTheHook(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGitWrapperRefusesTheWaysRoundTheHook")()
	wrapper := filepath.Join(repoRootDir(t), "scripts", "githooks", "git-wrapper")
	dir, git := hookRepo(t, t.TempDir())
	env := []string{"GIT_REAL=" + git}

	for _, args := range [][]string{
		{"commit", "--no-verify", "-m", "x"},
		{"commit", "-n", "-m", "x"},
		{"commit", "-anm", "x"},
		{"commit", "-m", "x", "--no-verify"},
		{"-c", "core.hooksPath=/dev/null", "commit", "-m", "x"},
		{"-ccore.hooksPath=/dev/null", "commit", "-m", "x"},
		{"-c", "CORE.HOOKSPATH=/dev/null", "commit", "-m", "x"},
		{"--config-env=core.hooksPath=SOMEVAR", "commit", "-m", "x"},
		{"merge", "--no-verify", "main"},
	} {
		_, stderr, rc := sh(t, dir, env, "sh", append([]string{wrapper}, args...)...)
		if rc == 0 || !strings.Contains(stderr, "git: refused") {
			t.Errorf("git %v: rc %d, stderr %q; it must be refused", args, rc, stderr)
		}
	}
	// Everything else goes to the real git, unchanged. A message that starts with "-" and holds an
	// "n" is text, not the -n flag.
	for _, args := range [][]string{
		{"status", "--short"},
		{"commit", "-q", "-m", "- one thing and another"},
		{"log", "-1", "--format=%s"},
		{"-c", "user.name=X", "config", "user.name"},
	} {
		if _, stderr, rc := sh(t, dir, env, "sh", append([]string{wrapper}, args...)...); rc != 0 {
			t.Errorf("git %v through the wrapper: rc %d: %s", args, rc, stderr)
		}
	}
}

// The Claude Code PreToolUse hook: the bypasses and the attribution are blocked (exit 2, reason on
// stderr), and the judge is the global commit-msg hook git itself runs. It needs the operator's hook library
// (~/.claude/hooks/lib), which a clean machine does not have.
func TestHarnessHookBlocksWhatTheCommitMsgHookRefuses(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestHarnessHookBlocksWhatTheCommitMsgHookRefuses")()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("NOT RUN: no home directory")
	}
	lib := filepath.Join(home, ".claude", "hooks", "lib", "cmdparse.awk")
	if _, err := os.Stat(lib); err != nil {
		t.Skipf("NOT RUN: %s is absent; the hook is built on it", lib)
	}
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("NOT RUN: jq is not installed")
	}
	hook := filepath.Join(repoRootDir(t), "scripts", "githooks", "claude-no-attribution.sh")
	dir, _ := hookRepo(t, globalHooks(t))

	run := func(cwd, command string) (stderr string, rc int) {
		in, _ := json.Marshal(map[string]any{"tool_name": "Bash", "cwd": cwd, "tool_input": map[string]any{"command": command}})
		ctx, cancel := context.WithTimeout(context.Background(), gitDeadline)
		defer cancel()
		cmd := exec.CommandContext(ctx, "bash", hook)
		cmd.Stdin = bytes.NewReader(in)
		var se bytes.Buffer
		cmd.Stderr = &se
		err := cmd.Run()
		if ee, ok := err.(*exec.ExitError); ok {
			return se.String(), ee.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		return se.String(), 0
	}

	blocked := []struct{ name, cmd, why string }{
		{"a Co-Authored-By trailer in -m", "git commit -m 'x\n\nCo-Authored-By: Claude <noreply@anthropic.com>'", "Co-Authored-By"},
		{"a Claude-Session trailer in a heredoc", "git commit -F - <<'EOF'\nx\n\nClaude-Session: https://claude.ai/code/s\nEOF", "Claude-Session"},
		{"a trailer in a $(cat <<heredoc)", "git commit -m \"$(cat <<'EOF'\nx\n\nGenerated with Claude Code\nEOF\n)\"", "Generated with"},
		{"the robot emoji in a tag message", "git tag -a v1 -m 'release \U0001F916'", "\U0001F916"},
		{"a Generated with line in commit-tree", "git commit-tree -m 'x\n\nGenerated with Claude Code' HEAD^{tree}", "Generated with"},
		{"--no-verify", "git commit --no-verify -m x", "--no-verify"},
		{"-n", "git commit -n -m x", "-n"},
		{"-c core.hooksPath=", "git -c core.hooksPath=/dev/null commit -m x", "core.hooksPath"},
		{"a GIT_CONFIG variable", "GIT_CONFIG_COUNT=1 git commit -m x", "GIT_"},
		{"a write to core.hooksPath", "git config core.hooksPath /tmp/x", "core.hooksPath"},
		{"an unreadable substitution", "git commit -m \"$(cat msg.txt)\"", "substitution"},
	}
	for _, c := range blocked {
		stderr, rc := run(dir, c.cmd)
		if rc != 2 || !strings.Contains(stderr, c.why) {
			t.Errorf("%s: rc %d, stderr %q; it must be blocked (exit 2) with a reason naming %q", c.name, rc, stderr, c.why)
		}
	}
	for _, c := range []struct{ name, cmd string }{
		{"a clean commit", "git commit -m 'feat(x): add the thing'"},
		{"a clean heredoc commit", "git commit -m \"$(cat <<'EOF'\nfeat: add the thing\n\nbody\nEOF\n)\""},
		{"the provider named in prose", "git commit -m 'fix(llm): handle the Anthropic provider 429'"},
		{"a command that is not a commit", "git status && echo 'git commit --no-verify'"},
		{"reading core.hooksPath", "git config --get core.hooksPath"},
	} {
		if stderr, rc := run(dir, c.cmd); rc != 0 {
			t.Errorf("%s was blocked: %s", c.name, stderr)
		}
	}

	// A repository with no commit-msg script is blocked, and told why.
	empty := t.TempDir()
	bare, _ := hookRepo(t, empty)
	if stderr, rc := run(bare, "git commit -m 'feat: x'"); rc != 2 || !strings.Contains(stderr, "commit-msg hook") {
		t.Errorf("a repository with no commit-msg: rc %d, stderr %q; it must be blocked and say the hook is missing", rc, stderr)
	}
}

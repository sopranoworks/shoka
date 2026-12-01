package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

// Every command prints plain text, decided here from the tool's result
// (directives/2026-12-01-cli-prints-text-not-json.md): a list is one item per line, a record is
// `label value` lines, a section with nothing in it prints nothing, an error goes to stderr. These
// tests assert the text of each command; the usage text's own examples are run by
// usage_examples_test.go.

// capture runs a command and returns what it wrote to stdout and stderr.
func capture(t *testing.T, args ...string) (out, errOut string, err error) {
	t.Helper()
	var so, se bytes.Buffer
	stdout, stderr = &so, &se
	defer func() { stdout, stderr = os.Stdout, os.Stderr }()
	err = run(args)
	return so.String(), se.String(), err
}

func textResult(s string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}
}

func TestProjectsIsOneNamespaceSlashProjectPerLine(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestProjectsIsOneNamespaceSlashProjectPerLine")()
	got, err := projectLines(textResult(`{"projects":["Codebook/maintenance","z280/references"]}`))
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	lines(&b, got)
	if want := "Codebook/maintenance\nz280/references\n"; b.String() != want {
		t.Fatalf("projects printed %q, want %q", b.String(), want)
	}
	// Nothing in the list: nothing printed.
	none, err := projectLines(textResult(`{"projects":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	b.Reset()
	lines(&b, none)
	if b.Len() != 0 {
		t.Fatalf("an empty project list printed %q; it must print nothing", b.String())
	}
	if _, err := projectLines(textResult(`not json`)); err == nil {
		t.Fatal("a result that is not a project list must be an error, not printed through")
	}
}

func TestByteCountUsesThousandsSeparators(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestByteCountUsesThousandsSeparators")()
	for n, want := range map[int64]string{0: "0 bytes", 1: "1 byte", 512: "512 bytes", 1204: "1,204 bytes", 1234567: "1,234,567 bytes"} {
		if got := byteCount(n); got != want {
			t.Errorf("byteCount(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestHelpPrintsTheUsageOfACommand(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestHelpPrintsTheUsageOfACommand")()
	for _, c := range commandOrder {
		out, _, err := capture(t, append([]string{"help"}, strings.Fields(c)...)...)
		if err != nil || !strings.HasPrefix(out, "shoka-cli "+c+" — ") || !strings.Contains(out, "Examples:") {
			t.Errorf("help %s: err=%v, output starts %q", c, err, firstLine(out))
		}
	}
	// -h on a command prints the same text, on stdout, and is not an error.
	out, errOut, err := capture(t, "file", "add", "-h")
	if err != nil || errOut != "" || !strings.HasPrefix(out, "shoka-cli file add — ") {
		t.Fatalf("file add -h: err=%v stderr=%q stdout starts %q", err, errOut, firstLine(out))
	}
	// The overview names every command and the rule for the target namespace and project once.
	out, _, err = capture(t, "help")
	if err != nil || !strings.Contains(out, "HOW THE TARGET NAMESPACE AND PROJECT ARE DECIDED") {
		t.Fatalf("help: %v", err)
	}
	for _, c := range commandOrder {
		if !strings.Contains(out, "shoka-cli "+c) {
			t.Errorf("help does not list %q", c)
		}
	}
}

func firstLine(s string) string { return strings.SplitN(s, "\n", 2)[0] }

func TestWorkspaceSetPrintsARecord(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWorkspaceSetPrintsARecord")()
	t.Chdir(t.TempDir())
	out, _, err := capture(t, "workspace", "set", "--namespace", "ns", "--project", "p", "--environment", "prod")
	want := "wrote .claude/shoka-workspace.json\nnamespace ns\nproject p\nenvironment prod\n"
	if err != nil || out != want {
		t.Fatalf("got %q (err %v), want %q", out, err, want)
	}
	out, _, err = capture(t, "workspace", "set", "--force", "--namespace", "ns2", "--project", "p2")
	want = "updated .claude/shoka-workspace.json\nnamespace ns2\nproject p2\nwas namespace ns\nwas project p\nwas environment prod\n"
	if err != nil || out != want {
		t.Fatalf("got %q (err %v), want %q", out, err, want)
	}
}

// The skill commands: a line per change, labels where the verb would otherwise be ambiguous, and
// nothing at all when there is nothing to say.
func TestSkillCommandsPrintOneLinePerChangeAndNothingWhenThereIsNone(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSkillCommandsPrintOneLinePerChangeAndNothingWhenThereIsNone")()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not available")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "cache"))
	remote := t.TempDir()
	addSignedSkill(t, remote, "alpha", "# alpha\nv1\n")
	addSignedSkill(t, remote, "beta", "# beta\nv1\n")
	gitInitCommit(t, remote, "v1")
	t.Chdir(t.TempDir())

	step := func(want string, args ...string) {
		t.Helper()
		out, errOut, err := capture(t, args...)
		if err != nil || out != want {
			t.Fatalf("shoka-cli %s: err=%v\nstdout %q\nwant   %q\nstderr %q", strings.Join(args, " "), err, out, want, errOut)
		}
	}
	step("added alpha\nadded beta\n", "skill", "update", "--repo", remote)
	step("skills up to date (2 cached)\n", "skill", "update", "--repo", remote)
	step("alpha not installed\nbeta not installed\n", "skill", "list", "--repo", remote)
	step("installed alpha -> .claude/skills/alpha\ninstalled beta -> .claude/skills/beta\n", "skill", "install", "--repo", remote)
	step("alpha installed\nbeta installed\n", "skill", "list", "--repo", remote)
	step("", "skill", "outdated", "--repo", remote)
	step("", "skill", "upgrade", "--repo", remote)
	step("", "skill", "prune", "--repo", remote)

	addSignedSkill(t, remote, "alpha", "# alpha\nv2\n")
	if err := os.RemoveAll(filepath.Join(remote, "skills", "beta")); err != nil {
		t.Fatal(err)
	}
	gitInitCommit(t, remote, "v2")
	step("updated alpha\nremoved beta\n", "skill", "update", "--repo", remote)
	step("alpha\n", "skill", "outdated", "--repo", remote)
	step("upgraded alpha -> .claude/skills/alpha\n", "skill", "upgrade", "--repo", remote)
	step("pruned beta\n", "skill", "prune", "--repo", remote)

	// An empty cache: stdout stays empty, the hint is on stderr.
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "other-cache"))
	out, errOut, err := capture(t, "skill", "list", "--repo", remote)
	if err != nil || out != "" || !strings.Contains(errOut, "skill update") {
		t.Fatalf("skill list over an empty cache: err=%v stdout %q stderr %q", err, out, errOut)
	}
}

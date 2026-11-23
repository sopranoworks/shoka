package archlint

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// WHAT SHOKA SHIPS IS DECLARED ONCE, IN nfpm.yaml, AND EVERYTHING ELSE IS HELD TO IT.
//
// The .deb's binaries are the entries of nfpm.yaml that come from dist/ (the products). fuigo,
// which installs from source, has no configuration for which commands it builds: with no
// package named it builds every cmd/* directory that has a main.go (fuigo.go,
// detectCmdPackages). So the products are exactly the commands that live in cmd/, and a
// development or measurement command lives somewhere fuigo does not look (tools/). This test
// is what keeps that true:
//
//   - the release workflow builds exactly the products, each into dist/<name> from ./cmd/<name>;
//   - cmd/ holds exactly the products (no development command has been added to it);
//   - fuigo's OWN plan for this tree, asked of fuigo, is exactly the products. That is the
//     check that cannot drift from fuigo, because fuigo answers it; the other two are the
//     derivations that need no fuigo and so run everywhere.
//
// A development or measurement command is not installable at all, and that is a second line of
// defence beside "it does not live in cmd/": `go install ./...` and
// `go install github.com/sopranoworks/shoka/...` install every main package of the module that
// a default build sees, wherever it lives. So every file of such a command carries the build tag
// devtoolTag, which no default build, install, vet or test sets; it is run with
// `go run -tags devtool ./tools/<name>`. The tag is named for what is behind it, and it is
// compiled by the always-run build and vet (manifest/always-run.md §1), which pass it, so the
// commands cannot stop compiling unseen. TestTheDefaultBuildSeesOnlyTheProductsAsMainPackages
// holds the first half: the main packages a default build sees are the products, nothing else.
//
// The list of products is not written in this file. It is read from nfpm.yaml.

func productsFromNfpm(t *testing.T, root string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, "nfpm.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Contents []struct {
			Src string `yaml:"src"`
		} `yaml:"contents"`
	}
	if err := yaml.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, c := range m.Contents {
		if name, ok := strings.CutPrefix(c.Src, "dist/"); ok {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	if len(out) == 0 {
		t.Fatal("nfpm.yaml names no binary from dist/: the product set cannot be read")
	}
	return out
}

func sameSet(t *testing.T, what string, got, want []string) {
	t.Helper()
	sort.Strings(got)
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("%s is %v; the products (nfpm.yaml's dist/ entries) are %v", what, got, want)
	}
}

// cmdMains lists the cmd/ directories that have a main.go: what fuigo treats as a command.
func cmdMains(t *testing.T, root string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(root, "cmd"))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if _, err := os.Stat(filepath.Join(root, "cmd", e.Name(), "main.go")); err == nil {
			out = append(out, e.Name())
		}
	}
	return out
}

func TestOnlyTheProductsAreCommandsInCmd(t *testing.T) {
	root := moduleRoot(t)
	sameSet(t, "the set of commands under cmd/ (what fuigo builds, and `go install ./cmd/...`)", cmdMains(t, root), productsFromNfpm(t, root))
}

func TestTheReleaseWorkflowBuildsExactlyTheProducts(t *testing.T) {
	root := moduleRoot(t)
	b, err := os.ReadFile(filepath.Join(root, ".github", "workflows", "release.yml"))
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`-o dist/(\S+) \./cmd/(\S+)`)
	var built []string
	for _, m := range re.FindAllStringSubmatch(string(b), -1) {
		if m[1] != m[2] {
			t.Errorf("release.yml builds ./cmd/%s into dist/%s: the .deb's file is named by its source", m[2], m[1])
		}
		built = append(built, m[1])
	}
	sameSet(t, "the set of binaries release.yml builds into dist/", built, productsFromNfpm(t, root))
}

// fuigo's plan is read from fuigo: a copy of this tree's cmd/ layout (a stub main.go where
// there is a main.go, nothing else) is handed to `fuigo --dry-run`, which prints each
// `go build ./cmd/<name>` it is about to run before it runs it. Stubs because the dry run
// compiles what it plans, and the real commands need the frontend and the module's
// dependencies; fuigo decides what to build from the directory names and main.go files and
// from nothing inside them.
func TestFuigoPlansToBuildExactlyTheProducts(t *testing.T) {
	root := moduleRoot(t)
	fuigo, err := exec.LookPath("fuigo")
	if err != nil {
		t.Skip("NOT RUN: fuigo is not on PATH; the two derived checks beside this one still ran")
	}
	stub := t.TempDir()
	if err := os.WriteFile(filepath.Join(stub, "go.mod"), []byte("module stub\n\ngo 1.26\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, name := range cmdMains(t, root) {
		d := filepath.Join(stub, "cmd", name)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "main.go"), []byte("package main\n\nfunc main() {}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Bounded by the test: t.Context() ends with the test, and go test's own -timeout ends the test.
	cmd := exec.CommandContext(t.Context(), fuigo, "--dry-run", "--yes", ".")
	cmd.Dir = stub
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		t.Fatalf("fuigo --dry-run failed: %v\n%s", err, out.String())
	}
	var planned []string
	for _, m := range regexp.MustCompile(`running: go build \./cmd/(\S+)`).FindAllStringSubmatch(out.String(), -1) {
		planned = append(planned, m[1])
	}
	sameSet(t, "fuigo's plan (its dry run)", planned, productsFromNfpm(t, root))
}

const devtoolTag = "devtool"

// mainPackages lists, as module-relative directories, the main packages that `go list ./...`
// sees in dir with the given build tags: the packages `go install ./...` would install.
func mainPackages(t *testing.T, root, dir string, tags string) []string {
	t.Helper()
	args := []string{"list", "-f", `{{if eq .Name "main"}}{{.Dir}}{{end}}`}
	if tags != "" {
		args = append(args, "-tags", tags)
	}
	args = append(args, "./...")
	// Bounded by the test: t.Context() ends with the test, and go test's own -timeout ends the test.
	cmd := exec.CommandContext(t.Context(), "go", args...)
	cmd.Dir = filepath.Join(root, dir)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	b, err := cmd.Output()
	if err != nil {
		t.Fatalf("go %v in %s: %v\n%s", args, cmd.Dir, err, stderr.String())
	}
	var out []string
	for _, l := range strings.Fields(string(b)) {
		rel, err := filepath.Rel(root, l)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, filepath.ToSlash(rel))
	}
	sort.Strings(out)
	return out
}

// With no tags, the main packages in either module are exactly cmd/<product> for each product:
// `go install ./...` installs the products and nothing else. A main package outside cmd/ that
// lacks the tag (a development command, a fixture, a generator someone forgot to tag) is a
// failure here.
func TestTheDefaultBuildSeesOnlyTheProductsAsMainPackages(t *testing.T) {
	root := moduleRoot(t)
	var want []string
	for _, p := range productsFromNfpm(t, root) {
		want = append(want, "cmd/"+p)
	}
	sort.Strings(want)
	var got []string
	for _, dir := range []string{".", "pkg"} {
		got = append(got, mainPackages(t, root, dir, "")...)
	}
	sort.Strings(got)
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("a default build sees the main packages %v; the products (nfpm.yaml's dist/ entries) are %v. "+
			"A development or measurement command carries `//go:build %s` on every file and is run with `go run -tags %s`",
			got, want, devtoolTag, devtoolTag)
	}
}

// The tag is real: with it, the commands that are not products appear, and none of them is in
// cmd/. A tag that no file carries (a typo in one of them, a rename of the tag) would make the
// first test pass over a tree in which nothing is compiled by the always-run's tagged build.
func TestTheDevtoolTagBringsInTheDevelopmentCommands(t *testing.T) {
	root := moduleRoot(t)
	def := map[string]bool{}
	for _, p := range mainPackages(t, root, ".", "") {
		def[p] = true
	}
	var extra []string
	for _, p := range mainPackages(t, root, ".", devtoolTag) {
		if !def[p] {
			extra = append(extra, p)
		}
	}
	if len(extra) == 0 {
		t.Fatalf("`-tags %s` adds no main package: no development command carries the tag", devtoolTag)
	}
	for _, p := range extra {
		if strings.HasPrefix(p, "cmd/") {
			t.Errorf("%s is a main package in cmd/ that only the %s build sees: cmd/ holds the products", p, devtoolTag)
		}
	}
}

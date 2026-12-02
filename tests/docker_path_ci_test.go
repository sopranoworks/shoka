package tests

// The operator's-path test (docker_path_test.go) pulls nothing, so a runner that does not have its two
// base images cannot run it. These hold the arrangement that makes CI have them: the precondition rule
// (a failure under CI, a skip on a developer's machine) and the workflow's pull step (it reads the
// images and their digests from the test's own table, so nothing is written twice). They read files and
// call a function with fakes; no docker command is run and nothing is pulled.

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

type fakeDockerReporter struct{ fatal, skip []string }

func (f *fakeDockerReporter) Helper() {}
func (f *fakeDockerReporter) Fatalf(s string, a ...any) {
	f.fatal = append(f.fatal, fmt.Sprintf(s, a...))
}
func (f *fakeDockerReporter) Skipf(s string, a ...any) { f.skip = append(f.skip, fmt.Sprintf(s, a...)) }

func TestDockerPathPreconditionsFailUnderCIAndSkipOnAMachine(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDockerPathPreconditionsFailUnderCIAndSkipOnAMachine")()
	present := func() error { return nil }
	absentDocker := func() error { return errors.New("executable file not found in $PATH") }
	imagesBut := func(missing string) func(string) error {
		return func(n string) error {
			if n == missing {
				return errors.New("No such image")
			}
			return nil
		}
	}
	names := []string{"alpine:3", "nginx:alpine"}

	t.Run("CI, an image missing: a failure that names it", func(t *testing.T) {
		r := &fakeDockerReporter{}
		if dockerPreconditions(r, true, present, imagesBut("nginx:alpine"), names) {
			t.Fatal("the run was allowed to start without a base image")
		}
		if len(r.fatal) != 1 || len(r.skip) != 0 || !strings.Contains(r.fatal[0], "nginx:alpine") || !strings.Contains(r.fatal[0], "CI=true") {
			t.Fatalf("want one failure naming nginx:alpine and CI=true, got fatal=%q skip=%q", r.fatal, r.skip)
		}
	})
	t.Run("CI, docker missing: a failure that says so", func(t *testing.T) {
		r := &fakeDockerReporter{}
		if dockerPreconditions(r, true, absentDocker, imagesBut(""), names) {
			t.Fatal("the run was allowed to start without docker")
		}
		if len(r.fatal) != 1 || len(r.skip) != 0 || !strings.Contains(r.fatal[0], "docker is not available") {
			t.Fatalf("want one failure about docker, got fatal=%q skip=%q", r.fatal, r.skip)
		}
	})
	t.Run("a developer's machine, an image missing: a skip that says NOT RUN and the session pulls nothing", func(t *testing.T) {
		r := &fakeDockerReporter{}
		if dockerPreconditions(r, false, present, imagesBut("alpine:3"), names) {
			t.Fatal("the run was allowed to start without a base image")
		}
		if len(r.skip) != 1 || len(r.fatal) != 0 || !strings.HasPrefix(r.skip[0], "NOT RUN:") || !strings.Contains(r.skip[0], "alpine:3") {
			t.Fatalf("want one NOT RUN skip naming alpine:3, got fatal=%q skip=%q", r.fatal, r.skip)
		}
	})
	t.Run("everything present: it starts and reports nothing", func(t *testing.T) {
		r := &fakeDockerReporter{}
		if !dockerPreconditions(r, true, present, imagesBut(""), names) || len(r.fatal)+len(r.skip) != 0 {
			t.Fatalf("want a start and no report, got fatal=%q skip=%q", r.fatal, r.skip)
		}
	})
}

// ci.yml pulls exactly the images the test builds FROM, by the digests the test pins, before the tests,
// and writes none of them itself.
func TestCIPullsTheDockerPathBaseImages(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCIPullsTheDockerPathBaseImages")()
	wfB, err := os.ReadFile("../.github/workflows/ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	srcB, err := os.ReadFile("docker_path_test.go")
	if err != nil {
		t.Fatal(err)
	}
	wf, src := string(wfB), string(srcB)

	// The table is well-formed: every digest is a sha256, every name has a tag.
	if len(dockerBaseImages) != 2 {
		t.Fatalf("dockerBaseImages names %d images; the Dockerfiles use two", len(dockerBaseImages))
	}
	digest := regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	for _, b := range dockerBaseImages {
		if !digest.MatchString(b.Digest) || !strings.Contains(b.Name, ":") {
			t.Errorf("dockerBaseImages entry %+v is not a tagged name and a sha256 digest", b)
		}
	}

	// The workflow's pull step reads the table out of the test file with this very expression; applied
	// to the file it must find exactly the table's rows, in order.
	const extract = `\{"[^"]+", "sha256:[0-9a-f]{64}"\}`
	if !strings.Contains(wf, "grep -oE '"+extract+"' tests/docker_path_test.go") {
		t.Fatalf("ci.yml does not read the images from tests/docker_path_test.go with %s", extract)
	}
	found := regexp.MustCompile(extract).FindAllString(src, -1)
	if len(found) != len(dockerBaseImages) {
		t.Fatalf("the workflow's expression finds %d rows in the test file, the table has %d: %q", len(found), len(dockerBaseImages), found)
	}
	for i, b := range dockerBaseImages {
		if want := fmt.Sprintf(`{%q, %q}`, b.Name, b.Digest); found[i] != want {
			t.Errorf("row %d read as %s, the table says %s", i, found[i], want)
		}
	}
	for _, line := range []string{`docker pull "$repo@$digest"`, `docker tag "$repo@$digest" "$name"`} {
		if !strings.Contains(wf, line) {
			t.Errorf("the pull step has no %q: the images are pulled by digest and tagged with the names the test looks for", line)
		}
	}

	// Nothing is written twice: no image name or digest in the workflow, no FROM line in the test but the
	// two built from the table.
	for _, b := range dockerBaseImages {
		if strings.Contains(wf, b.Name) || strings.Contains(wf, b.Digest) {
			t.Errorf("ci.yml writes %s or its digest itself; it must read them from the test's table", b.Name)
		}
	}
	if froms := regexp.MustCompile(`FROM [a-z0-9./_-]+:[A-Za-z0-9._-]+`).FindAllString(src, -1); len(froms) != 0 {
		t.Errorf("docker_path_test.go writes an image name after FROM (%q); the Dockerfiles are made from dockerBaseImages", froms)
	}

	// The pull comes before the Go tests.
	pull := strings.Index(wf, "Pull the Docker path test's base images")
	run := strings.Index(wf, "- name: go test")
	if pull < 0 || run < 0 || pull > run {
		t.Errorf("the pull step (at %d) must come before the go test step (at %d)", pull, run)
	}
}

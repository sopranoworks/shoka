package tests

// The two served-bundle specs (web/tests/e2e/served-bundle.spec.ts) check that the frontend the browser
// suite is served is this tree's. They skip when the id of the tree is not given, which on a runner made
// them a check that reads as a pass. These hold the arrangement that gives it: ci.yml's e2e job builds
// the frontend the documented way and exports the id before the Playwright step, e2e-docker.sh passes the
// id and CI into the container, and the spec fails under CI=true when the id is missing. They read files;
// nothing is started.

import (
	"os"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

func TestCIGivesTheServedBundleSpecsTheIdOfTheTree(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCIGivesTheServedBundleSpecsTheIdOfTheTree")()
	read := func(p string) string {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	wf := read("../.github/workflows/ci.yml")
	script := read("../web/scripts/e2e-docker.sh")
	spec := read("../web/tests/e2e/served-bundle.spec.ts")

	i := strings.Index(wf, "\n  e2e:")
	if i < 0 {
		t.Fatal("ci.yml has no e2e job")
	}
	job := wf[i:]

	build := strings.Index(job, "go run ./build/frontend\n")
	export := strings.Index(job, `echo "SHOKA_FRONTEND_BUILD_ID=$(go run ./build/frontend -id)" >> "$GITHUB_ENV"`)
	play := strings.Index(job, "./scripts/e2e-docker.sh")
	if build < 0 || export < 0 || play < 0 {
		t.Fatalf("the e2e job must build the frontend (go run ./build/frontend: %d), export the id of the tree from go run ./build/frontend -id into GITHUB_ENV (%d), and run e2e-docker.sh (%d)", build, export, play)
	}
	if !(build < play && export < play) {
		t.Errorf("the build (%d) and the export (%d) must come before the Playwright step (%d)", build, export, play)
	}
	if strings.Contains(job, "build:nocheck") {
		t.Error("the e2e job builds the frontend with Vite (build:nocheck): that bundle carries no shoka-frontend-build, so the specs would fail; the documented build is go run ./build/frontend")
	}

	for _, want := range []string{"-e SHOKA_FRONTEND_BUILD_ID", "-e CI"} {
		if !strings.Contains(script, want+" \\") {
			t.Errorf("e2e-docker.sh does not pass %q into the container", want)
		}
	}
	if !strings.Contains(spec, "process.env.CI === 'true'") || !strings.Contains(spec, "CI=true and SHOKA_FRONTEND_BUILD_ID is not set") {
		t.Error("served-bundle.spec.ts does not fail naming SHOKA_FRONTEND_BUILD_ID under CI=true")
	}
	if !strings.Contains(spec, "test.skip(!want && !inCI,") {
		t.Error("served-bundle.spec.ts must skip only outside CI")
	}
}

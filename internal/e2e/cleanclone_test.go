package e2e

// THE DOCUMENTED BUILD, FROM A CLEAN COPY OF THE TREE, SERVES THE TREE'S FRONTEND
// (directives/2026-12-01-scope-fix-not-in-the-build.md).
//
// On 2026-12-01 an operator rebuilt from main and the Web UI still showed a dialog the commit
// had deleted. build/frontend resolved @shoka/web-core, a vendored `file:` tarball, from the
// working tree's node_modules (npmgo v0.4.1 skipped `file:` lock entries; v0.5.0 indexes them, integrity-checked), which held what the last
// `npm install` had left. Every build and every e2e of the coder's own had a refreshed
// node_modules, so each was green. This test builds the way the README says (fuigo, which runs
// build/frontend and then installs the commands) from a copy that has NO node_modules, NO
// packages/, NO build output, NO cache shared with the working tree, serves the binary it
// produced and compares what is served with the tree.
//
// What it copies is the tree's tracked files as they are now in the working directory (so an
// uncommitted edit of a tracked file is under test; a file that is not tracked is not).
//
// ISOLATION. The build container needs the package registries (the Go proxy for fuigo and the
// modules, npm for the lock's packages) and therefore cannot be on an --internal network; it has
// no published port and sees only a read-only copy of the tracked files. The server runs in a
// second container on a network made for the run with --internal, no host port. Every object is
// labelled with the run's id, removed by exact name after, and the label-filtered listings of
// `docker ps -a`, `network ls` and `volume ls` are logged after cleanup.
//
// WHERE THE WAITS COME FROM.
//
// DERIVED — cleanCloneBuildDeadline bounds a cold build in a container with nothing cached: the
// Go modules of the server and of build/frontend (a few hundred MB from the proxy), the lock's
// ~700 npm tarballs, esbuild, and a `go install` of every command. Measured 2026-12-01 on this
// machine: the whole test, build and serve, took 71 s; ten minutes is a hang bound for a slow
// network, not a budget.
//
// DERIVED — cleanCloneServeDeadline bounds starting the built server and crawling the served
// bundle over the container's loopback: the server starts in under a second and each fetch is
// a loopback round trip (the slowest measured on this machine is 35.363ms, 2026-09-11,
// tests/cli_connect_test.go); two minutes is a hang bound.

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

const (
	cleanCloneBuildDeadline = 10 * time.Minute
	cleanCloneServeDeadline = 2 * time.Minute
	cleanCloneLabelKey      = "shoka-test-run"
	// the fuigo the README documents, pinned: `@latest` would make this test's result depend on
	// what was released since.
	cleanCloneFuigo = "v0.5.0"
)

const cleanCloneBuildScript = `set -eu
export GOFLAGS=-buildvcs=false
cp -r /src /work
cd /work
go install github.com/sopranoworks/fuigo/cmd/fuigo@` + cleanCloneFuigo + `
/go/bin/fuigo --yes . > /out/build.log 2>&1 || { tail -40 /out/build.log; exit 1; }
cp /go/bin/shoka /out/shoka
grep -c 'web-core' /out/build.log | sed 's/^/web-core lines in the build log: /'
grep 'web-core' /out/build.log | head -3
`

// the server, started and crawled: index.html, then every chunk the entry imports, however deep.
const cleanCloneServeScript = `set -u
/out/shoka --config /cfg/shoka.yaml > /tmp/server.log 2>&1 &
for i in $(seq 1 100); do curl -sf http://127.0.0.1:8080/ -o /tmp/index.html && break; sleep 0.3; done
[ -s /tmp/index.html ] || { echo "SERVER NOT UP"; cat /tmp/server.log; exit 1; }
echo "BUILDID=$(sed -n 's/.*name="shoka-frontend-build" content="\([0-9a-f]*\)".*/\1/p' /tmp/index.html)"
mkdir -p /tmp/crawl; : > /tmp/seen
queue=$(grep -o '/assets/[A-Za-z0-9_.-]*\.js' /tmp/index.html | sort -u)
while [ -n "$queue" ]; do
  next=""
  for f in $queue; do
    grep -qx "$f" /tmp/seen && continue
    echo "$f" >> /tmp/seen
    curl -sf "http://127.0.0.1:8080$f" -o "/tmp/crawl/$(basename $f)" || { echo "FETCH FAILED $f"; continue; }
    next="$next $(grep -o '"\./[A-Za-z0-9_.-]*\.js"' "/tmp/crawl/$(basename $f)" | tr -d '"' | sed 's#^\./#/assets/#')"
  done
  queue=$(echo $next | tr ' ' '\n' | sort -u)
done
echo "FILES=$(wc -l < /tmp/seen)"
echo "SCOPE_ANALYZE=$(grep -l 'SCOPE_ANALYZE' /tmp/crawl/* 2>/dev/null | wc -l)"
echo "OLD_DIALOG_TEXT=$(grep -l "' not found in '" /tmp/crawl/* 2>/dev/null | wc -l)"
`

func TestCleanCopyOfTheTreeServesTheTreesFrontend(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCleanCopyOfTheTreeServesTheTreesFrontend")()
	if testing.Short() {
		t.Skip("NOT RUN: -short")
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("NOT RUN: docker is not installed")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("NOT RUN: git is not installed")
	}
	root := repoRoot(t)
	const image = "golang:1.26"
	inspectCtx, inspectCancel := context.WithTimeout(context.Background(), dockerHelperDeadline)
	inspected, ierr := exec.CommandContext(inspectCtx, "docker", "image", "inspect", image).CombinedOutput()
	inspectCancel()
	if ierr != nil {
		t.Skipf("NOT RUN: the image %s is not on this machine (the run pulls nothing): %s", image, bytes.TrimSpace(inspected))
	}

	idb := make([]byte, 6)
	_, _ = rand.Read(idb)
	id := hex.EncodeToString(idb)
	label := cleanCloneLabelKey + "=" + id
	netName, vol := "shoka-cc-"+id+"-net", "shoka-cc-"+id+"-out"
	docker := func(deadline time.Duration, args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), deadline)
		defer cancel()
		var out bytes.Buffer
		cmd := exec.CommandContext(ctx, "docker", args...)
		cmd.Stdout, cmd.Stderr = &out, &out
		err := cmd.Run()
		return out.String(), err
	}
	t.Cleanup(func() {
		_, _ = docker(dockerHelperDeadline, "network", "rm", netName)
		_, _ = docker(dockerHelperDeadline, "volume", "rm", "-f", vol)
		for _, args := range [][]string{
			{"ps", "-a", "--filter", "label=" + label},
			{"network", "ls", "--filter", "label=" + label},
			{"volume", "ls", "--filter", "label=" + label},
		} {
			out, _ := docker(dockerHelperDeadline, args...)
			t.Logf("after the run, docker %s:\n%s", strings.Join(args, " "), out)
		}
	})

	// the tracked files, as they are in the working directory now
	ctxDir := t.TempDir()
	srcDir := filepath.Join(ctxDir, "src")
	lsCtx, lsCancel := context.WithTimeout(context.Background(), dockerHelperDeadline)
	defer lsCancel()
	ls := exec.CommandContext(lsCtx, "git", "ls-files", "-z")
	ls.Dir = root
	names, err := ls.Output()
	if err != nil {
		t.Fatalf("git ls-files: %v", err)
	}
	for _, name := range strings.Split(strings.TrimRight(string(names), "\x00"), "\x00") {
		src := filepath.Join(root, name)
		fi, err := os.Lstat(src)
		if err != nil || fi.IsDir() {
			continue // a tracked file deleted in the working tree is not part of it
		}
		dst := filepath.Join(srcDir, name)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatal(err)
		}
		if fi.Mode()&fs.ModeSymlink != 0 {
			target, _ := os.Readlink(src)
			if err := os.Symlink(target, dst); err != nil {
				t.Fatal(err)
			}
			continue
		}
		b, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, b, fi.Mode().Perm()); err != nil {
			t.Fatal(err)
		}
	}
	for _, forbidden := range []string{"node_modules", "packages", "build/frontend/frontend", "server/dist"} {
		if _, err := os.Stat(filepath.Join(srcDir, forbidden)); err == nil {
			t.Fatalf("the clean copy holds %s; the build must start without it", forbidden)
		}
	}
	cfg := "server:\n  http:\n    listen: \"0.0.0.0:8080\"\n  mcp:\n    plain:\n      listen: \"127.0.0.1:8081\"\n  auth:\n    enabled: false\n    tokens: []\n    allowed_origins: []\n  log:\n    level: warn\n    format: text\nstorage:\n  base_dir: /tmp/data\n  drift_scan:\n    on_startup: false\n  lost_found:\n    enabled: false\n  index:\n    enabled: false\n"
	cfgDir := filepath.Join(ctxDir, "cfg")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "shoka.yaml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}

	if out, err := docker(dockerHelperDeadline, "volume", "create", "--label", label, vol); err != nil {
		t.Fatalf("volume create: %v\n%s", err, out)
	}
	out, err := docker(cleanCloneBuildDeadline, "run", "--rm", "--pull=never", "--label", label,
		"-v", srcDir+":/src:ro", "-v", vol+":/out", image, "sh", "-c", cleanCloneBuildScript)
	t.Logf("the build in a clean container:\n%s", out)
	if err != nil {
		t.Fatalf("the documented build from a clean copy failed: %v", err)
	}

	if out, err := docker(dockerHelperDeadline, "network", "create", "--internal", "--label", label, netName); err != nil {
		t.Fatalf("network create: %v\n%s", err, out)
	}
	served, err := docker(cleanCloneServeDeadline, "run", "--rm", "--pull=never", "--label", label, "--network", netName,
		"-v", vol+":/out:ro", "-v", cfgDir+":/cfg:ro", image, "sh", "-c", cleanCloneServeScript)
	t.Logf("the built server, fetched from inside the network:\n%s", served)
	if err != nil {
		t.Fatalf("serving the built binary: %v", err)
	}
	got := map[string]string{}
	for _, line := range strings.Split(served, "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			got[k] = v
		}
	}

	// the id of the tree, by the same command the build ran, on the tree itself
	idCtx, idCancel := context.WithTimeout(context.Background(), cleanCloneBuildDeadline)
	defer idCancel()
	idCmd := exec.CommandContext(idCtx, "go", "run", ".", "-id")
	idCmd.Dir = filepath.Join(root, "build", "frontend")
	want, err := idCmd.Output()
	if err != nil {
		t.Fatalf("go run ./build/frontend -id: %v", err)
	}
	if g, w := got["BUILDID"], strings.TrimSpace(string(want)); g == "" || g != w {
		t.Errorf("the served index.html carries build id %q; the tree's is %q — the page served is not the tree's frontend", g, w)
	}
	if got["SCOPE_ANALYZE"] == "" || got["SCOPE_ANALYZE"] == "0" {
		t.Errorf("the served bundle has no SCOPE_ANALYZE: it is not a web-core UI that asks the server about scopes (web-core 0a3322a or later) (%s files crawled)", got["FILES"])
	}
	if got["OLD_DIALOG_TEXT"] != "0" {
		t.Errorf("the served bundle still carries the text of validateScopeExistence (%s files): it is a web-core UI from before 0a3322a", got["OLD_DIALOG_TEXT"])
	}
}

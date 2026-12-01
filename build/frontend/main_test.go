package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sopranoworks/npmgo"
)

// A package that came out of a node_modules directory on disk is a package the lock did not
// provide: the build is refused and says which.
func TestABundleThatTookAPackageFromDiskIsRefused(t *testing.T) {
	disk := `{"inputs":{"web/src/main.tsx":{},"node_modules/@shoka/web-core/src/index.ts":{}},"outputs":{}}`
	err := noPackageFromDisk(disk)
	if err == nil || !strings.Contains(err.Error(), "node_modules/@shoka/web-core/src/index.ts") {
		t.Fatalf("a bundle with an input from node_modules/ was not refused by name: %v", err)
	}
	lock := `{"inputs":{"web/src/main.tsx":{},"npmgo:@shoka/web-core/src/index.ts":{}},"outputs":{}}`
	if err := noPackageFromDisk(lock); err != nil {
		t.Fatalf("a bundle whose packages all come from the index was refused: %v", err)
	}
}

// The local tarball the lock names goes into the index under its import name; one that is not
// the tarball the lock names (another version dropped in its place) is refused.
func TestALocalTarballIsTheOneTheLockNames(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.MkdirAll("web/vendor", 0o755); err != nil {
		t.Fatal(err)
	}
	tgz := filepath.Join("web", "vendor", "x-1.0.0.tgz")
	if err := os.WriteFile(tgz, []byte("the tarball"), 0o644); err != nil {
		t.Fatal(err)
	}
	// sha512 of "the tarball", base64 (printf 'the tarball' | openssl dgst -sha512 -binary | base64 -w0)
	const good = "sha512-S9UTv6F0Vq5HABsaBGx3haOlAV/zGSv6YjY0YYrX5TpoBFjdfdhz1SaWLed0huoIc4M83jb+XrILq+mFhSPldw=="
	write := func(integrity string) {
		lock := `{"packages":{"node_modules/@scope/x":{"version":"1.0.0","resolved":"file:web/vendor/x-1.0.0.tgz","integrity":"` + integrity + `"}}}`
		if err := os.WriteFile("package-lock.json", []byte(lock), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	idx := &npmgo.PackageIndex{Packages: map[string]npmgo.CachedPackage{}}
	write("sha512-AAAA")
	if err := addLocalTarballs(idx, "package-lock.json"); err == nil || !strings.Contains(err.Error(), "is not the tarball the lock names") {
		t.Fatalf("a tarball that does not match the lock's integrity was accepted: %v", err)
	}
	write(good)
	if err := addLocalTarballs(idx, "package-lock.json"); err != nil {
		t.Fatalf("a tarball that matches the lock was refused: %v", err)
	}
	if got := idx.Packages["@scope/x"]; got.Version != "1.0.0" || !strings.HasSuffix(got.TarballPath, "x-1.0.0.tgz") {
		t.Fatalf("the index holds %+v for @scope/x", got)
	}
}

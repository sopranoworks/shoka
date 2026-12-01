package main

import (
	"strings"
	"testing"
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

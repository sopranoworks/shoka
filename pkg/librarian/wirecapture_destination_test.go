package librarian

// Where the wire capture goes, pinned (2026-08-28).
//
// # What this is for
//
// `TestAsk_ConfiguredBackendWireCapture` exists to make a malformed exchange readable off
// the wire, and its truncated half goes to the test log while its FULL half goes to a file.
// Until this commit that file was written to a temporary directory, which
// `manifest/never.md` forbids reading — so on the one run this row has ever had, the body
// of the request that came back 500 was captured and then unreadable (`d9c3c88` §7.1).
//
// The regression is silent and cheap to make: one call to a temporary directory in a line
// nobody looks at, and the capture is out of reach again with every test still green. So it
// is asserted rather than described, and asserted OFFLINE — this pin needs no endpoint, no
// configuration and no model, and it goes red in a session that cannot run the row at all.
//
// # It lives in its own file
//
// Because half of it is a grep of `librarian_wirecapture_test.go`'s source for the call it
// must not contain, and a grep whose pattern sits in the file being grepped finds itself.
// The comment-stripping is `testconfig_test.go`'s, for its reason: the prose of that file
// legitimately says what it used to do, and only code is looked at.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestTheWireCaptureIsWrittenInsideTheRepository is the pin.
//
// `filepath.Abs` and `os.TempDir` are resolutions, not reads: neither opens anything, so
// this asserts where the capture WOULD go without going near the live environment or the
// filesystem outside the tree.
func TestTheWireCaptureIsWrittenInsideTheRepository(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheWireCaptureIsWrittenInsideTheRepository")()
	dest, err := filepath.Abs(captureDestination())
	require.NoError(t, err)

	// The repository root, by the same relative resolution testconfig_test.go uses to reach
	// the test configuration: `go test` runs the binary in this package's directory.
	root, err := filepath.Abs("../..")
	require.NoError(t, err)

	assert.True(t, strings.HasPrefix(dest, root+string(filepath.Separator)),
		"the capture must be written INSIDE the repository, where the rule that governs this "+
			"work permits reading it: %s is not under %s", dest, root)

	tmp, err := filepath.Abs(os.TempDir())
	require.NoError(t, err)
	assert.False(t, strings.HasPrefix(dest, tmp+string(filepath.Separator)),
		"the capture must not go to a temporary directory: %s is under %s, which is outside "+
			"the repository and therefore unreadable to the reader the capture is for", dest, tmp)

	// It must also not be published: `pkg` is a module a consumer fetches, and a directory
	// of captured traffic under it would be shipped with the library.
	pkgDir, err := filepath.Abs("..")
	require.NoError(t, err)
	assert.False(t, strings.HasPrefix(dest, pkgDir+string(filepath.Separator)),
		"the capture must not be written inside the published module: %s is under %s", dest, pkgDir)
}

// TestTheWireCaptureRowDoesNotReachForATemporaryDirectory is the other half, and it is a
// grep for the same reason `TestNeitherRowReadsTheDeploymentsConfigFile` is one: what must
// not come back is a CALL. `captureDestination` could stop being what dumpExchanges writes,
// or a second write could be added beside it, and the pin above would still pass; this is
// what notices.
//
// Two scopes, because the file has a legitimate temporary directory in it and a blanket ban
// would be a false red. `t.TempDir()` is the row's own CORPUS root — a fixture that should
// be removed when the test ends — so the ban on it covers only dumpExchanges, which is the
// function that writes the record a reader needs afterwards. `os.TempDir()` is banned
// file-wide: nothing in this row has any business naming the system temporary directory,
// and computing the destination in a helper is exactly how the write would drift back out
// of the tree.
//
// Comments are stripped before matching, as testconfig_test.go does, because the prose here
// legitimately says what this file used to do.
func TestTheWireCaptureRowDoesNotReachForATemporaryDirectory(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheWireCaptureRowDoesNotReachForATemporaryDirectory")()
	const file = "librarian_wirecapture_test.go"
	data, err := os.ReadFile(file)
	require.NoError(t, err)

	lines := strings.Split(string(data), "\n")
	inDump, foundDump := false, false
	for n, line := range lines {
		code := line
		if i := strings.Index(code, "//"); i >= 0 {
			code = code[:i]
		}
		if strings.HasPrefix(code, "func dumpExchanges(") {
			inDump, foundDump = true, true
		} else if inDump && strings.HasPrefix(code, "}") {
			inDump = false
		}

		if strings.Contains(code, "os.TempDir(") {
			t.Errorf("%s:%d names the system temporary directory, which is outside the "+
				"repository and therefore unreadable to the reader the capture is for: %s",
				file, n+1, strings.TrimSpace(line))
		}
		if inDump && strings.Contains(code, "t.TempDir(") {
			t.Errorf("%s:%d writes the capture into a directory that is removed when the test "+
				"ends; the run that most needs the record is the run that failed: %s",
				file, n+1, strings.TrimSpace(line))
		}
	}

	// A pin that scans a function BY NAME reports nothing at all once the name changes, and
	// an empty scan is indistinguishable from a clean one. Both halves are asserted: that
	// the function was found, and that its body was closed.
	assert.True(t, foundDump, "dumpExchanges was not found in %s: this pin scans that function "+
		"by name, and a rename must fail here rather than silently scan nothing", file)
	assert.False(t, inDump, "dumpExchanges's closing brace was not found, so the scan ran to the "+
		"end of the file rather than over the function")
}

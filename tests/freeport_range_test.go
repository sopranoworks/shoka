package tests

import (
	"net"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

// TestFreePort_NeverIssuesANumberTheKernelHandsOutOnItsOwn pins the fix f83e304 made to freePort.
//
// freePort learns a number by binding and closing, so the number is not held while the server
// under test starts. It used to ask the kernel for ":0", the same pool every httptest server in
// the package draws from, so a concurrent ":0" listen could be handed the number freePort had
// just returned. The fix draws from below the kernel's automatic range, where no ":0" listen can
// land. This pins that: the range freePort draws from lies wholly below ip_local_port_range, and
// a ":0" listen lands at or above that range's start. Nothing is repeated; the range is a fact
// of the machine and the function.
func TestFreePort_NeverIssuesANumberTheKernelHandsOutOnItsOwn(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestFreePort_NeverIssuesANumberTheKernelHandsOutOnItsOwn")()
	b, err := os.ReadFile("/proc/sys/net/ipv4/ip_local_port_range")
	if err != nil {
		t.Fatalf("ip_local_port_range unreadable: %v", err)
	}
	f := strings.Fields(string(b))
	if len(f) != 2 {
		t.Fatalf("unreadable ip_local_port_range %q", b)
	}
	ephemeralLo, err := strconv.Atoi(f[0])
	if err != nil {
		t.Fatal(err)
	}

	lo, hi := reservablePortRange()
	if hi >= ephemeralLo {
		t.Fatalf("freePort draws from %d-%d, which reaches the kernel's automatic range starting at %d: a \":0\" listen can be handed a number freePort returned", lo, hi, ephemeralLo)
	}

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if got := l.Addr().(*net.TCPAddr).Port; got < ephemeralLo || (got >= lo && got <= hi) {
		t.Fatalf("a \":0\" listen was given %d; freePort's range is %d-%d and the kernel's starts at %d", got, lo, hi, ephemeralLo)
	}
}

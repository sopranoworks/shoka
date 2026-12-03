package tests

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

// TestStartProc_ReportsThePortsTheServerItselfBound pins what every live test now stands on: the
// ports a test uses are read from the server that bound them, not chosen by the test and handed to
// a process that binds them later (the freePort shape, in which anything could take the number in
// between). The config says ":0" for every listener; the numbers startProc hands back must be
// sockets the launched process itself holds in LISTEN state, read from the kernel, and distinct.
func TestStartProc_ReportsThePortsTheServerItselfBound(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestStartProc_ReportsThePortsTheServerItselfBound")()
	httpPort, mcpPort := anyPort, anyPort
	cfg := writeLiveConfig(t, t.TempDir(), httpPort, mcpPort, "info", false, "")
	p := startProc(t, cfg, filepath.Join(t.TempDir(), "server.log"),
		liveBind{"Web", &httpPort}, liveBind{"MCP-plain", &mcpPort})
	defer p.stop()

	if httpPort <= 0 || mcpPort <= 0 || httpPort == mcpPort {
		t.Fatalf("the reported ports are not two distinct bound ports: web %d, mcp %d", httpPort, mcpPort)
	}
	held := listeningPorts(p.cmd.Process.Pid)
	for name, port := range map[string]int{"Web": httpPort, "MCP-plain": mcpPort} {
		if !slices.Contains(held, port) {
			t.Fatalf("%s was reported on %d, which the server process (pid %d) does not hold; it holds %v", name, port, p.cmd.Process.Pid, held)
		}
	}
}

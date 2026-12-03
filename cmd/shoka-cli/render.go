package main

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// What the CLI prints is PLAIN TEXT, decided here from a tool's result: a list is one item
// per line with nothing around it, a record is `label value` lines, a section with nothing
// in it is not printed, and an error goes to stderr. JSON costs an agent tokens for
// brackets, quotes and keys and gives a person nothing
// (directives/2026-12-01-cli-prints-text-not-json.md). The MCP tools' results are text too;
// this client prints what it needs of them.
//
// stdout and stderr are variables so a test (and the usage-example test) can capture what a
// command printed without a subprocess.
var (
	stdout io.Writer = os.Stdout
	stderr io.Writer = os.Stderr
)

// projectLines is list_projects' result as one `namespace/project` per line. The tool's text is
// already that (one per line, nothing when there are none); blank lines are dropped.
func projectLines(res *mcp.CallToolResult) ([]string, error) {
	var out []string
	for _, l := range strings.Split(renderContent(res), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out, nil
}

// byteCount is "1 byte", "512 bytes", "1,204 bytes".
func byteCount(n int64) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	if n == 1 {
		return s + " byte"
	}
	return s + " bytes"
}

func lines(w io.Writer, items []string) {
	if len(items) == 0 {
		return
	}
	fmt.Fprintln(w, strings.Join(items, "\n"))
}

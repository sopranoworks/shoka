package main

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestToolsListDump writes the real tools/list (librarian configured, super-user) to the file
// named by SHOKA_DUMP_TOOLS_LIST, as the JSON a client receives. It is the measuring seam of
// scripts/dev/mcp-results-trial: counting tools/list at two commits needs the list itself, not a
// guess at it. Without the variable it does nothing.
func TestToolsListDump(t *testing.T) {
	path := os.Getenv("SHOKA_DUMP_TOOLS_LIST")
	if path == "" {
		t.Skip("SHOKA_DUMP_TOOLS_LIST not set")
	}
	cs := surfaceSession(t, librarianConfigured(), "")
	res, err := cs.ListTools(context.Background(), nil)
	require.NoError(t, err)
	b, err := json.Marshal(map[string]any{"tools": res.Tools})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, b, 0o644))
}

// TestToolsListRules holds tools/list to the rules of docs/contracts/mcp-v1.md ("tools/list"):
// a parameter description never restates the schema (optional/required is the schema's
// `required` list), no text is history, and the whole list stays within a byte budget so a growth
// is a decision, not an accident.
func TestToolsListRules(t *testing.T) {
	cs := surfaceSession(t, librarianConfigured(), "")
	res, err := cs.ListTools(context.Background(), nil)
	require.NoError(t, err)
	total := 0
	for _, tl := range res.Tools {
		b, err := json.Marshal(tl)
		require.NoError(t, err)
		total += len(b)
		require.NotEmpty(t, tl.Description, tl.Name)
		sc, ok := tl.InputSchema.(map[string]any)
		require.True(t, ok, tl.Name)
		props, _ := sc["properties"].(map[string]any)
		for name, p := range props {
			d, _ := p.(map[string]any)["description"].(string)
			for _, bad := range []string{"optional,", "required,", "today's behavior", "since rc"} {
				require.NotContains(t, d, bad, "%s.%s: the schema says whether a parameter is required; no history", tl.Name, name)
			}
		}
		for _, bad := range []string{"today's behavior", "since rc"} {
			require.NotContains(t, tl.Description, bad, tl.Name)
		}
	}
	require.LessOrEqual(t, total, 21000, "tools/list grew; shorten a description or raise the budget in this test with the reason")
}

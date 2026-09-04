package tests

// --- band: docs/contracts/mcp-v1.md#clause-search-band --------------------------
//
// The caller's coarse choice of how far from the question a document may sit, asserted
// through a real MCP session (2026-09-04, open.md H): absent is normal, loose admits what
// strong does not, and a fourth value is an error on the wire.

import (
	"context"
	"sort"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sopranoworks/shoka/pkg/vector"
	"github.com/stretchr/testify/require"
)

// markedEmbedder answers a text by the MARKER it carries — a vector per marker word, and
// a default for a text carrying none — so a document's cosine to the query is the
// fixture's to state rather than a hash's to produce. The query carries the first
// marker's vector.
type markedEmbedder struct {
	marks map[string][]float64
	other []float64
}

func (m markedEmbedder) Embed(_ context.Context, text string) (*vector.EvaluationVector, error) {
	for mark, v := range m.marks {
		if strings.Contains(text, mark) {
			return vector.New(v)
		}
	}
	return vector.New(m.other)
}

// TestMCP_SearchFiles_BandOnTheWire: four documents at four cosines to the query — 1.0,
// 0.6, 0.3 and 0.0 — none containing the query as a substring and none sharing a term
// with it, so every row is the meaning half's and the band is the only thing deciding it.
func TestMCP_SearchFiles_BandOnTheWire(t *testing.T) {
	const query = "beacon"
	emb := markedEmbedder{
		marks: map[string][]float64{
			query:      {1, 0, 0, 0, 0, 0, 0, 0},
			"ONMARK":   {1, 0, 0, 0, 0, 0, 0, 0},
			"NEARMARK": {0.6, 0.8, 0, 0, 0, 0, 0, 0},
			"FARMARK":  {0.3, 0.9539392, 0, 0, 0, 0, 0, 0},
		},
		other: []float64{0, 0, 0, 1, 0, 0, 0, 0},
	}
	x := newSearchSession(t, emb)
	x.write(t, "on.md", "ONMARK the very topic, restated in its own words\n")
	x.write(t, "near.md", "NEARMARK a neighbouring matter, related but not the same\n")
	x.write(t, "far.md", "FARMARK a distant subject with a passing connection\n")
	x.write(t, "off.md", "nothing whatsoever about anything nearby\n")
	x.settle(t)
	short, err := x.s.WaitVectorReady(t.Context(), "ns", "proj")
	require.NoError(t, err)
	require.Zero(t, short, "FIXTURE: every document must be indexed")

	at := func(args map[string]any) []string {
		out := x.call(t, args)
		require.NotEqual(t, true, out["degraded"], "the fixture must exercise the meaning half: %v", out["notice"])
		got := paths(t, out)
		sort.Strings(got)
		return got
	}
	base := map[string]any{"project_name": "proj", "namespace": "ns", "query": query, "mode": "hybrid", "search_in": "content", "limit": 10}
	with := func(band string) map[string]any {
		m := map[string]any{}
		for k, v := range base {
			m[k] = v
		}
		if band != "" {
			m["band"] = band
		}
		return m
	}

	absent := at(with(""))
	normal := at(with("normal"))
	strong := at(with("strong"))
	loose := at(with("loose"))
	t.Logf("absent=%v normal=%v strong=%v loose=%v", absent, normal, strong, loose)

	require.Equal(t, normal, absent, "a request that names no band is a request at normal")
	require.Subset(t, normal, strong, "a document strong admits, normal admits")
	require.Subset(t, loose, normal, "a document normal admits, loose admits")
	require.Greater(t, len(normal), len(strong), "normal returns a candidate strong does not")
	require.Greater(t, len(loose), len(normal), "loose returns a candidate normal does not")
	require.Equal(t, []string{"far.md", "near.md", "off.md", "on.md"}, loose,
		"loose is every document the index holds; the seats bound it")

	// A fourth value is an error result on the wire, never silently the default.
	res, err := x.sess.CallTool(context.Background(), &mcp.CallToolParams{Name: "search_files", Arguments: with("stronk")})
	require.NoError(t, err, "the MCP call itself")
	require.True(t, res.IsError, "band %q must be an error result, not a search at normal: %+v", "stronk", res.Content)
	text, ok := res.Content[0].(*mcp.TextContent)
	require.True(t, ok)
	require.Contains(t, text.Text, "band", "the error names the parameter: %s", text.Text)
}

package tests

// Helpers for reading the text forms the MCP tools return (docs/contracts/mcp-v1.md, "Result
// forms"). Every tool returns text only: no outputSchema, no structuredContent. A test that wants a
// field reads it out of the text with one of these, or compares the text itself.

import (
	"strconv"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// textOf is the text of a tool result: its text blocks joined.
func textOf(res *mcp.CallToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}

// mustText is textOf for a result that must be a success, with the nothing-structured rule checked.
func mustText(t testing.TB, res *mcp.CallToolResult, err error) string {
	t.Helper()
	if err != nil {
		t.Fatalf("tool call: %v", err)
	}
	if res.IsError {
		t.Fatalf("tool returned an error: %s", textOf(res))
	}
	if res.StructuredContent != nil {
		t.Fatalf("a tool returned structuredContent: %v", res.StructuredContent)
	}
	return textOf(res)
}

// textLines is the lines of a text result, none for an empty one.
func textLines(text string) []string {
	if text == "" {
		return nil
	}
	return strings.Split(strings.TrimRight(text, "\n"), "\n")
}

// body splits a read_file result into its etag and the file text after the blank line.
func readFileParts(t testing.TB, text string) (etag, content string) {
	t.Helper()
	head, rest, ok := strings.Cut(text, "\n\n")
	if !ok || !strings.HasPrefix(head, "etag ") {
		t.Fatalf("not a read_file result (want `etag HASH`, a blank line, the text): %q", text)
	}
	return strings.TrimPrefix(head, "etag "), rest
}

// labelled returns the value of the first line `label VALUE` of a record-shaped result.
func labelled(text, label string) (string, bool) {
	for _, l := range strings.Split(text, "\n") {
		if strings.HasPrefix(l, label+" ") {
			return strings.TrimPrefix(l, label+" "), true
		}
	}
	return "", false
}

// searchRow is one row of a search_files result.
type searchRow struct {
	Path    string
	Line    int // -1 when the row names no line
	Rest    string
	Snippet string // the indented lines under the row, indentation removed, joined with \n
}

// searchRows splits a search_files result into its rows and its trailer lines (spread, degraded,
// notice, truncated, unindexed, no matches).
func searchRows(text string) (rows []searchRow, trailers []string) {
	for _, l := range textLines(text) {
		switch {
		case strings.HasPrefix(l, "  "):
			if len(rows) > 0 {
				r := &rows[len(rows)-1]
				if r.Snippet != "" {
					r.Snippet += "\n"
				}
				r.Snippet += l[2:]
			}
		case l == "no matches", l == "degraded", l == "truncated", strings.HasPrefix(l, "spread "), strings.HasPrefix(l, "notice "), strings.HasPrefix(l, "unindexed "):
			trailers = append(trailers, l)
		default:
			head, rest, _ := strings.Cut(l, " ")
			row := searchRow{Path: head, Line: -1, Rest: rest}
			if i := strings.LastIndex(head, ":"); i > 0 {
				if n, err := strconv.Atoi(head[i+1:]); err == nil {
					row.Path, row.Line = head[:i], n
				}
			}
			rows = append(rows, row)
		}
	}
	return rows, trailers
}

// historyRow is one commit of a get_history result.
type historyRow struct{ Hash, Date, Op, Author, Subject string }

func historyRows(t testing.TB, text string) []historyRow {
	t.Helper()
	var out []historyRow
	for _, l := range textLines(text) {
		head, subject, ok := strings.Cut(l, " | ")
		f := strings.SplitN(head, " ", 4)
		if !ok || len(f) != 4 {
			t.Fatalf("not a get_history row (HASH12 DATE OP AUTHOR | SUBJECT): %q", l)
		}
		out = append(out, historyRow{Hash: f[0], Date: f[1], Op: f[2], Author: strings.Trim(f[3], `"`), Subject: subject})
	}
	return out
}

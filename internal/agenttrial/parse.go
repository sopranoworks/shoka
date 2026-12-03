package agenttrial

// Reading a tool result for the documents it named. Each of the product's tools returns text in the
// form docs/contracts/mcp-v1.md fixes ("Result forms"): ask_the_librarian
// `[[ref:N]] PATH (STATUS)` with the passage on indented lines, search_files `PATH[:LINE] MATCH sim S ...`
// with its snippet on indented lines, list_files `NAME  MODIFIED`, list_files_since `KIND HASH PATH`.
// Nothing here interprets prose: a line is a row by its position and its shape.

import (
	"regexp"
	"strconv"
	"strings"
)

var (
	askHeader = regexp.MustCompile(`^\[\[ref:\d+\]\] (.+) \((\w+)\)$`)
	// searchRow: PATH[:LINE] then, each only when present and in this order, MATCH, sim S, bm25 B,
	// chunk N, window N, resembles S PATH.
	searchRow = regexp.MustCompile(`^(.*?)(?::(\d+))?(?: (exact|semantic|lexical|both))?(?: sim ([0-9.]+))?(?: bm25 ([0-9.]+))?(?: chunk \d+)?(?: window \d+)?(?: resembles [0-9.]+ .+)?$`)
)

// searchTrailers are the answer-level lines search_files prints after its rows.
func searchTrailer(l string) bool {
	switch {
	case l == "no matches", l == "degraded", l == "truncated":
		return true
	}
	for _, p := range []string{"spread ", "notice ", "unindexed "} {
		if strings.HasPrefix(l, p) {
			return true
		}
	}
	return false
}

// ParseResult reads one tool result's text. A result that is an error message names nothing.
func ParseResult(tool, text string) ([]DocRef, *AskResult) {
	ls := strings.Split(text, "\n")
	switch tool {
	case ToolAsk:
		a := &AskResult{}
		var docs []DocRef
		for i := 0; i < len(ls); i++ {
			l := ls[i]
			switch {
			case strings.HasPrefix(l, "  "):
				a.PassageChars += len(l) - 2
			case l == "searched and found nothing":
				a.NotFound = true
			case strings.HasPrefix(l, "unindexed "):
				a.Unindexed, _ = strconv.Atoi(strings.TrimPrefix(l, "unindexed "))
			default:
				if m := askHeader.FindStringSubmatch(l); m != nil {
					a.Passages++
					d := DocRef{Path: m[1], Place: a.Passages, Kind: "reference", Status: m[2]}
					a.References = append(a.References, d)
					docs = append(docs, d)
				}
			}
		}
		if a.Passages > 0 {
			a.NotFound = false
		}
		return docs, a
	case ToolSearch:
		var docs []DocRef
		for _, l := range ls {
			if l == "" || strings.HasPrefix(l, "  ") || searchTrailer(l) {
				continue
			}
			m := searchRow.FindStringSubmatch(l)
			if m == nil || m[1] == "" {
				continue
			}
			d := DocRef{Path: m[1], Place: len(docs) + 1, Kind: "match", Status: m[3]}
			if m[4] != "" {
				if f, err := strconv.ParseFloat(m[4], 64); err == nil {
					d.Resembles = &f
				}
			}
			docs = append(docs, d)
		}
		return docs, nil
	case ToolList:
		var docs []DocRef
		for _, l := range ls {
			if l == "" || strings.HasPrefix(l, "  ") {
				continue // a summary line under its file
			}
			name := l
			if i := strings.LastIndex(l, "  "); i > 0 {
				name = l[:i]
			}
			docs = append(docs, DocRef{Path: name, Place: len(docs) + 1, Kind: "file"})
		}
		return docs, nil
	case ToolListSince:
		var docs []DocRef
		for _, l := range ls {
			f := strings.SplitN(l, " ", 3)
			if len(f) == 3 {
				docs = append(docs, DocRef{Path: f[2], Place: len(docs) + 1, Kind: "file"})
			}
		}
		return docs, nil
	}
	return nil, nil
}

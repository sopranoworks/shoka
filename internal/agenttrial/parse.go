package agenttrial

// Reading a tool result for the documents it named. Each of the product's tools returns JSON; the
// documents are in fields whose names the contract fixes (docs/contracts/mcp-v1.md): ask_the_librarian
// `sources[].path` and `references[].{path,status}`, search_files `matches[].{path,match,similarity}`,
// list_files `files[]`. Nothing here interprets prose.

import (
	"encoding/json"
)

// ParseResult reads one tool result's text. A result that is not JSON (an error message) names nothing.
func ParseResult(tool, text string) ([]DocRef, *AskResult) {
	switch tool {
	case ToolAsk:
		var o struct {
			Answer     string                  `json:"answer"`
			Sources    []struct{ Path string } `json:"sources"`
			References []struct {
				Path   string `json:"path"`
				Status string `json:"status"`
			} `json:"references"`
			Passages []struct {
				Marker string `json:"marker"`
				Path   string `json:"path"`
				Status string `json:"status"`
				Text   string `json:"text"`
			} `json:"passages"`
			Uncited   bool   `json:"uncited"`
			NotFound  bool   `json:"searched_and_not_found"`
			Unindexed int    `json:"unindexed"`
			Kind      string `json:"kind"`
		}
		if err := json.Unmarshal([]byte(text), &o); err != nil {
			return nil, &AskResult{}
		}
		a := &AskResult{Uncited: o.Uncited, NotFound: o.NotFound, Unindexed: o.Unindexed, Kind: o.Kind, AnswerLen: len(o.Answer)}
		// A passage is a reference with its text: the same {path, status} a composed answer's
		// reference list carries, so what a result reached is judged the same way for both.
		var passageRefs []DocRef
		for i, p := range o.Passages {
			a.Passages++
			a.PassageChars += len(p.Text)
			if p.Path != "" {
				passageRefs = append(passageRefs, DocRef{Path: p.Path, Place: i + 1, Kind: "reference", Status: p.Status})
			}
		}
		var docs []DocRef
		for i, s := range o.Sources {
			d := DocRef{Path: s.Path, Place: i + 1, Kind: "source"}
			a.Sources = append(a.Sources, d)
			docs = append(docs, d)
		}
		for i, r := range o.References {
			if r.Path == "" {
				continue
			}
			d := DocRef{Path: r.Path, Place: i + 1, Kind: "reference", Status: r.Status}
			a.References = append(a.References, d)
			docs = append(docs, d)
		}
		for _, d := range passageRefs {
			a.References = append(a.References, d)
			docs = append(docs, d)
		}
		return docs, a
	case ToolSearch:
		var o struct {
			Matches []struct {
				Path       string   `json:"path"`
				Match      string   `json:"match"`
				Similarity *float64 `json:"similarity"`
			} `json:"matches"`
		}
		if err := json.Unmarshal([]byte(text), &o); err != nil {
			return nil, nil
		}
		var docs []DocRef
		for i, m := range o.Matches {
			docs = append(docs, DocRef{Path: m.Path, Place: i + 1, Kind: "match", Status: m.Match, Resembles: m.Similarity})
		}
		return docs, nil
	case ToolList:
		var o struct {
			Files []string `json:"files"`
		}
		if err := json.Unmarshal([]byte(text), &o); err != nil {
			return nil, nil
		}
		var docs []DocRef
		for i, f := range o.Files {
			docs = append(docs, DocRef{Path: f, Place: i + 1, Kind: "file"})
		}
		return docs, nil
	case ToolListSince:
		var o struct {
			Changes []struct {
				Path string `json:"path"`
			} `json:"changes"`
		}
		if err := json.Unmarshal([]byte(text), &o); err != nil {
			return nil, nil
		}
		var docs []DocRef
		for i, c := range o.Changes {
			docs = append(docs, DocRef{Path: c.Path, Place: i + 1, Kind: "file"})
		}
		return docs, nil
	}
	return nil, nil
}

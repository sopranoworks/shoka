package httplog

import (
	"encoding/json"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"strings"
	"testing"
)

func TestRedactedRequest_WriteFileContentRedacted(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRedactedRequest_WriteFileContentRedacted")()
	const content = "SECRET-FILE-BODY-do-not-log-123"
	body := []byte(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"write_file","arguments":{"namespace":"ns","project_name":"proj","path":"a.md","content":"` + content + `","expected_version":"abc123"}}}`)

	method, id, params, ok := redactedRequest(body)
	if !ok {
		t.Fatal("expected ok=true for a well-formed request")
	}
	if method != "tools/call" {
		t.Errorf("method = %q, want tools/call", method)
	}
	if id != "7" {
		t.Errorf("id = %q, want 7", id)
	}
	if strings.Contains(params, content) {
		t.Fatalf("raw content leaked into params: %s", params)
	}
	if want := redactedPlaceholder(len(content)); !strings.Contains(params, want) {
		t.Errorf("params missing placeholder %q: %s", want, params)
	}
	for _, s := range []string{`"project_name":"proj"`, `"path":"a.md"`, `"expected_version":"abc123"`, `"namespace":"ns"`} {
		if !strings.Contains(params, s) {
			t.Errorf("params missing verbatim %s: %s", s, params)
		}
	}
}

func TestRedactedRequest_ReadFileVerbatim(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRedactedRequest_ReadFileVerbatim")()
	body := []byte(`{"jsonrpc":"2.0","id":"q1","method":"tools/call","params":{"name":"read_file","arguments":{"project_name":"proj","path":"a.md"}}}`)
	method, id, params, ok := redactedRequest(body)
	if !ok || method != "tools/call" {
		t.Fatalf("ok=%v method=%q", ok, method)
	}
	if id != `"q1"` {
		t.Errorf("id = %q, want \"q1\" (string id kept as JSON)", id)
	}
	if strings.Contains(params, "<redacted") {
		t.Errorf("read_file params must not be redacted: %s", params)
	}
	if !strings.Contains(params, `"path":"a.md"`) {
		t.Errorf("params missing path: %s", params)
	}
}

func TestRedactedRequest_InitializeHasNoToolRedaction(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRedactedRequest_InitializeHasNoToolRedaction")()
	body := []byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{}}}`)
	method, _, params, ok := redactedRequest(body)
	if !ok || method != "initialize" {
		t.Fatalf("ok=%v method=%q", ok, method)
	}
	if !strings.Contains(params, "protocolVersion") {
		t.Errorf("initialize params should be verbatim: %s", params)
	}
}

func TestRedactedRequest_Malformed(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRedactedRequest_Malformed")()
	if _, _, _, ok := redactedRequest([]byte(`{not json`)); ok {
		t.Error("expected ok=false for malformed JSON")
	}
	if _, _, _, ok := redactedRequest([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`)); ok {
		t.Error("expected ok=false for a response (no method)")
	}
}

// result builds a tools/call response whose one text block is text.
func result(id int, isError bool, text string) []byte {
	r := map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}}
	if isError {
		r["isError"] = true
	}
	data, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "result": r})
	return data
}

// Every tool that returns text of a document is redacted by the form of the tool, and the lines
// that say what the result is stay. The bodies below are the ones a leak would show.
func TestRedactedResponse_TheBodyOfEveryReadingToolNeverReachesTheLog(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRedactedResponse_TheBodyOfEveryReadingToolNeverReachesTheLog")()
	const secret = "SECRET-DOCUMENT-TEXT-91x"
	cases := []struct {
		tool, text string
		keep       []string // lines that must survive
	}{
		{"read_file", "etag abc123\n\n# Title\n" + secret + "\nmore\n", []string{"etag abc123"}},
		{"read_file", secret, nil}, // no blank line: nothing can be kept, all of it goes
		{"read_file_at_version", "# Old\n" + secret + "\n", nil},
		{"read_summary", "etag e1\nsize 40\nmodified 2026-12-01T00:00:00Z\nheading Title\nstatus: active\nexcerpt " + secret + "\n  second line " + secret, []string{"etag e1", "size 40", "heading Title", "status: active"}},
		{"search_files", "docs/a.md:3 exact sim 0.81\n  line one " + secret + "\n  line two\ndocs/b.md\nspread 0.20", []string{"docs/a.md:3 exact sim 0.81", "docs/b.md", "spread 0.20"}},
		{"ask_the_librarian", "[[ref:1]] docs/a.md (read)\n  passage " + secret + "\n[[ref:2]] docs/b.md (listed)\n  " + secret + " again\nunindexed 2", []string{"[[ref:1]] docs/a.md (read)", "[[ref:2]] docs/b.md (listed)", "unindexed 2"}},
		{"get_diff", "modified a.md\n@@ -1,2 +1,3 @@\n # " + secret + "\n-old " + secret + "\n+new " + secret, []string{"modified a.md", "@@ -1,2 +1,3 @@"}},
		{"a_tool_added_later", "anything " + secret, nil}, // fail closed: a tool not named is redacted whole
	}
	for _, c := range cases {
		_, redacted, ok := redactedResponse(result(5, false, c.text), map[string]string{"5": c.tool})
		if !ok {
			t.Fatalf("%s: not ok", c.tool)
		}
		if strings.Contains(redacted, secret) {
			t.Errorf("%s: document text leaked: %s", c.tool, redacted)
		}
		if !strings.Contains(redacted, "<redacted") {
			t.Errorf("%s: nothing was redacted: %s", c.tool, redacted)
		}
		for _, k := range c.keep {
			if !strings.Contains(redacted, strings.ReplaceAll(k, "\n", `\n`)) {
				t.Errorf("%s: %q must stay verbatim: %s", c.tool, k, redacted)
			}
		}
	}
}

// A response whose request the logger did not see (an unparseable body, a batch) names no tool, so
// its text is redacted whole.
func TestRedactedResponse_AnUnknownRequestRedactsTheWholeText(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRedactedResponse_AnUnknownRequestRedactsTheWholeText")()
	const secret = "SECRET-NOBODY-KNOWS-WHO-ASKED"
	_, redacted, ok := redactedResponse(result(8, false, "etag e\n\n"+secret), nil)
	if !ok || strings.Contains(redacted, secret) {
		t.Fatalf("leaked or not ok (%v): %s", ok, redacted)
	}
}

// A result still in JSON (an older build) is not in a form the redaction knows: whole.
func TestRedactedResponse_AJSONBodyIsRedactedWhole(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRedactedResponse_AJSONBodyIsRedactedWhole")()
	const secret = "SECRET-IN-JSON"
	for _, tool := range []string{"read_file", "read_summary", "search_files", "ask_the_librarian", "get_diff", "read_file_at_version"} {
		_, redacted, _ := redactedResponse(result(1, false, `{"content":"`+secret+`","excerpt":"`+secret+`"}`), map[string]string{"1": tool})
		if strings.Contains(redacted, secret) {
			t.Errorf("%s: leaked: %s", tool, redacted)
		}
	}
}

// Tools that return names, hashes and times keep them in the log, which is what the log is for.
func TestRedactedResponse_MetadataToolsStayVerbatim(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRedactedResponse_MetadataToolsStayVerbatim")()
	text := "8bcd163b2736 2026-12-03T08:57:54+09:00 delete agent | Delete plans/q1.md"
	_, redacted, _ := redactedResponse(result(2, false, text), map[string]string{"2": "get_history"})
	if !strings.Contains(redacted, text) || strings.Contains(redacted, "<redacted") {
		t.Errorf("get_history must stay verbatim: %s", redacted)
	}
	_, redacted, _ = redactedResponse(result(3, false, "written a.md\netag 12ab"), map[string]string{"3": "write_file"})
	if strings.Contains(redacted, "<redacted") {
		t.Errorf("write_file must stay verbatim: %s", redacted)
	}
}

// Nothing sends structuredContent now; a result that carries it never reaches the log as it is.
func TestRedactedResponse_StructuredContentIsRedactedWhole(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRedactedResponse_StructuredContentIsRedactedWhole")()
	const secret = "SECRET-STRUCTURED-BODY"
	data, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 6, "result": map[string]any{
		"content":           []any{map[string]any{"type": "text", "text": "written a.md"}},
		"structuredContent": map[string]any{"content": secret},
	}})
	_, redacted, _ := redactedResponse(data, map[string]string{"6": "write_file"})
	if strings.Contains(redacted, secret) {
		t.Fatalf("structuredContent leaked: %s", redacted)
	}
}

// A result that is not a tools/call result (tools/list, initialize) has no content blocks and passes.
func TestRedactedResponse_NonToolResultsPass(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRedactedResponse_NonToolResultsPass")()
	data := []byte(`{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"read_file"}]}}`)
	_, redacted, _ := redactedResponse(data, nil)
	if !strings.Contains(redacted, `"name":"read_file"`) || strings.Contains(redacted, "<redacted") {
		t.Errorf("tools/list must pass: %s", redacted)
	}
}

func TestToolCallName(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestToolCallName")()
	id, tool, ok := toolCallName([]byte(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"read_file","arguments":{}}}`))
	if !ok || id != "7" || tool != "read_file" {
		t.Errorf("got %q %q %v", id, tool, ok)
	}
	if _, _, ok := toolCallName([]byte(`{"jsonrpc":"2.0","id":7,"method":"tools/list"}`)); ok {
		t.Error("tools/list is not a tool call")
	}
}

func TestRedactedResponse_ErrorEnvelopeVerbatim(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRedactedResponse_ErrorEnvelopeVerbatim")()
	data := []byte(`{"jsonrpc":"2.0","id":3,"error":{"code":-32603,"message":"method \"tools/call\" is invalid during session initialization"}}`)
	id, redacted, ok := redactedResponse(data, nil)
	if !ok {
		t.Fatal("error envelope should parse")
	}
	if id != "3" {
		t.Errorf("id=%q", id)
	}
	if !strings.Contains(redacted, "invalid during session initialization") {
		t.Errorf("error message must be verbatim: %s", redacted)
	}
}

func TestRedactedResponse_ErrorResultTextVerbatim(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRedactedResponse_ErrorResultTextVerbatim")()
	resp := map[string]any{
		"jsonrpc": "2.0", "id": 8,
		"result": map[string]any{
			"isError": true,
			"content": []any{map[string]any{"type": "text", "text": "version conflict: file is now at deadbeef"}},
		},
	}
	data, _ := json.Marshal(resp)
	_, redacted, ok := redactedResponse(data, nil)
	if !ok {
		t.Fatal("expected ok=true")
	}
	if !strings.Contains(redacted, "version conflict: file is now at deadbeef") {
		t.Errorf("error-result text must be verbatim: %s", redacted)
	}
}

func TestRedactedRequest_WriteFileWithoutContentArg(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRedactedRequest_WriteFileWithoutContentArg")()
	// A write_file call missing the content argument must not panic and must pass
	// the remaining args through verbatim.
	body := []byte(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"write_file","arguments":{"project_name":"proj","path":"a.md"}}}`)
	_, _, params, ok := redactedRequest(body)
	if !ok {
		t.Fatal("expected ok=true")
	}
	if strings.Contains(params, "<redacted") {
		t.Errorf("no content arg means no redaction: %s", params)
	}
	if !strings.Contains(params, `"path":"a.md"`) {
		t.Errorf("args must be verbatim: %s", params)
	}
}

// redactResult must NEVER echo raw bytes when the result is valid JSON but not an
// object (the no-leak invariant outranks completeness). A bare JSON string that
// looked like a file body must be replaced with the content-safe marker.
func TestRedactResult_NonObjectResultNotEchoedRaw(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRedactResult_NonObjectResultNotEchoedRaw")()
	const fakeBody = "PRETEND-FILE-BODY-as-a-bare-json-string-5z"
	raw, _ := json.Marshal(fakeBody) // a valid JSON string, not an object
	out := redactResult(raw, "")
	if strings.Contains(string(out), fakeBody) {
		t.Fatalf("non-object result must not be echoed raw: %s", out)
	}
	if !strings.Contains(string(out), "unredactable result") {
		t.Errorf("expected content-safe marker, got: %s", out)
	}
}

// jsonrpc.go adds DEBUG protocol-level observation helpers to httplog: parsing
// JSON-RPC request/response envelopes off the wire and applying the directive's
// §4 redaction rules before anything is logged. These helpers are pure and never
// touch the bytes that flow to the client or the handler — callers always log a
// redacted COPY. The secret-non-logging invariant outranks completeness: on any
// parse failure we emit a content-safe placeholder rather than raw bytes.
package httplog

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// redactedPlaceholder is the §4 replacement for a withheld string: the value is
// dropped, but its byte length is preserved as a diagnostic signal.
func redactedPlaceholder(byteLen int) string {
	return fmt.Sprintf("<redacted %d bytes>", byteLen)
}

// rpcRequest / rpcResponse are the minimal JSON-RPC shapes we log. Params/Result/
// Error stay raw so only the parts we redact are re-marshalled.
type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc,omitempty"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc,omitempty"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   json.RawMessage `json:"error,omitempty"`
}

// redactedRequest parses a JSON-RPC request body and returns its method, id (as
// compact JSON; empty for notifications), and params re-serialized as JSON with
// §4 redaction applied. ok is false if the body is not a JSON-RPC request we can
// parse (the caller then logs a content-safe "unparseable" line).
func redactedRequest(body []byte) (method, id, params string, ok bool) {
	var req rpcRequest
	if err := json.Unmarshal(body, &req); err != nil {
		return "", "", "", false
	}
	if req.Method == "" {
		return "", "", "", false
	}
	return req.Method, compactID(req.ID), redactParams(req.Params), true
}

// redactedResponse parses a JSON-RPC response (the data payload of an SSE
// "message" event) and returns its id and the whole envelope re-serialized with
// §4 read-content redaction applied. calls maps a request id (compact JSON) to the
// tool its tools/call named, so the redaction knows which text form it is reading;
// an id it does not hold is treated as a tool it does not know. ok is false if data
// is not a parseable JSON-RPC response (result or error present).
func redactedResponse(data []byte, calls map[string]string) (id, redacted string, ok bool) {
	var resp rpcResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		return "", "", false
	}
	if len(resp.Result) == 0 && len(resp.Error) == 0 {
		return "", "", false
	}
	id = compactID(resp.ID)
	resp.Result = redactResult(resp.Result, calls[id])
	out, err := marshalNoEscape(resp)
	if err != nil {
		return "", "", false
	}
	return id, string(out), true
}

// toolCallName returns the tool a tools/call request body names, and the request's id, so the
// response that answers it can be redacted by the form that tool returns.
func toolCallName(body []byte) (id, tool string, ok bool) {
	var req struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			Name string `json:"name"`
		} `json:"params"`
	}
	if err := json.Unmarshal(body, &req); err != nil || req.Method != "tools/call" {
		return "", "", false
	}
	return compactID(req.ID), req.Params.Name, true
}

// redactParams redacts the write_file content argument (§4). Only tools/call
// params for write_file carry a content argument, so this is exactly targeted;
// every other field stays verbatim.
func redactParams(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	m, err := decodeObject(raw)
	if err != nil {
		return fmt.Sprintf("<unparseable params %d bytes>", len(raw))
	}
	if name, _ := m["name"].(string); name == "write_file" {
		if args, ok := m["arguments"].(map[string]any); ok {
			if c, ok := args["content"].(string); ok {
				args["content"] = redactedPlaceholder(len(c))
			}
		}
	}
	out, err := marshalNoEscape(m)
	if err != nil {
		return fmt.Sprintf("<unmarshalable params %d bytes>", len(raw))
	}
	return string(out)
}

// redactResult redacts document text from a tools/call result. Every tool returns text only
// (docs/contracts/mcp-v1.md, "Result forms"), so the text of each content block is redacted by
// the form of the tool that made it (redactToolText); a tool this package does not know is
// redacted whole. An error result carries no document text and stays verbatim. Nothing sends
// structuredContent any more; if a result carries it, it is replaced whole. A result that is not a
// tools/call result (it has no content blocks) is left as it is. Anything unparseable is replaced
// with a content-safe marker - never returned raw - because the no-leak invariant (§4) outranks
// completeness.
func redactResult(raw json.RawMessage, tool string) json.RawMessage {
	if len(raw) == 0 {
		return raw
	}
	m, err := decodeObject(raw)
	if err != nil {
		// Result is valid JSON (the envelope parsed) but not an object; never
		// echo it raw - defensively assume it could carry a body.
		return unredactableMarker(len(raw))
	}
	if sc, ok := m["structuredContent"]; ok {
		b, _ := marshalNoEscape(sc)
		m["structuredContent"] = redactedPlaceholder(len(b))
	}
	isErr, _ := m["isError"].(bool)
	if items, ok := m["content"].([]any); ok && !isErr {
		for _, it := range items {
			cm, ok := it.(map[string]any)
			if !ok {
				continue
			}
			if txt, ok := cm["text"].(string); ok {
				cm["text"] = redactToolText(tool, txt)
			}
		}
	}
	out, err := marshalNoEscape(m)
	if err != nil {
		return unredactableMarker(len(raw))
	}
	return out
}

// metadataTools are the tools whose text holds names, hashes, times and counts and no text of a
// document. A tool not named here (or here and below) is redacted whole.
var metadataTools = map[string]bool{
	"list_projects": true, "get_server_info": true, "namespace_health": true, "create_project": true,
	"write_file": true, "delete_file": true, "append_to_file": true, "patch_file": true, "move_file": true,
	"copy_file": true, "list_files": true, "get_history": true, "list_files_since": true, "list_deleted": true,
	"revive_file": true, "restore_file_at_version": true, "recover_project": true, "delete_project": true,
	"create_namespace": true, "delete_namespace": true, "namespace_recover": true, "move_project": true,
	"rename_project": true, "rename_namespace": true, "subscribe": true, "unsubscribe": true,
}

// redactToolText replaces the document text in one tool's result text, keeping the lines that
// say what the result is (an etag, a path, a hunk header) so the log still shows what happened.
//
//	read_file             "etag H", blank line, BODY            -> the body is replaced
//	read_file_at_version  BODY                                  -> all of it
//	read_summary          labelled lines, then "excerpt TEXT"   -> the excerpt
//	search_files, ask_the_librarian
//	                      rows, snippet/passage lines indented  -> each run of indented lines
//	get_diff              header, "@@" lines, +/-/space lines   -> each run of diff lines
func redactToolText(tool, text string) string {
	// A reading tool's text never begins with a JSON object; one that does is not in the form this
	// redaction knows (a build that still sent JSON), so it is redacted whole.
	if strings.HasPrefix(strings.TrimLeft(text, " \n"), "{") && !metadataTools[tool] {
		return redactedPlaceholder(len(text))
	}
	switch {
	case tool == "read_file":
		if i := strings.Index(text, "\n\n"); i >= 0 {
			return text[:i+2] + redactedPlaceholder(len(text)-i-2)
		}
		return redactedPlaceholder(len(text))
	case tool == "read_summary":
		if strings.HasPrefix(text, "excerpt ") {
			return "excerpt " + redactedPlaceholder(len(text)-len("excerpt "))
		}
		if i := strings.Index(text, "\nexcerpt "); i >= 0 {
			return text[:i+len("\nexcerpt ")] + redactedPlaceholder(len(text)-i-len("\nexcerpt "))
		}
		return text
	case tool == "search_files" || tool == "ask_the_librarian":
		return redactRuns(text, func(l string) bool { return strings.HasPrefix(l, "  ") })
	case tool == "get_diff":
		return redactRuns(text, func(l string) bool {
			return l != "" && (l[0] == ' ' || l[0] == '+' || l[0] == '-')
		})
	case metadataTools[tool]:
		return text
	default: // read_file_at_version, and any tool this package does not know
		return redactedPlaceholder(len(text))
	}
}

// redactRuns replaces each run of consecutive lines for which body is true with one placeholder
// line (indented as the run was, so the shape of the result survives).
func redactRuns(text string, body func(string) bool) string {
	var out []string
	run := 0
	var lead string
	flush := func() {
		if run > 0 {
			out = append(out, lead+redactedPlaceholder(run))
			run = 0
		}
	}
	for _, l := range strings.Split(text, "\n") {
		if body(l) {
			if run == 0 {
				lead = ""
				if strings.HasPrefix(l, "  ") {
					lead = "  "
				}
			}
			run += len(l) + 1
			continue
		}
		flush()
		out = append(out, l)
	}
	flush()
	return strings.Join(out, "\n")
}

// unredactableMarker is the content-safe JSON value substituted when a result
// cannot be parsed or re-marshalled for redaction. It echoes only the byte
// length, never the raw bytes (which could contain file content).
func unredactableMarker(byteLen int) json.RawMessage {
	// marshalNoEscape of a string never fails, so the error is unreachable here.
	out, _ := marshalNoEscape(fmt.Sprintf("<unredactable result %d bytes>", byteLen))
	return json.RawMessage(out)
}

// decodeObject unmarshals a JSON object into a map, preserving numbers exactly so
// re-marshalling does not corrupt ids/sizes/etc.
func decodeObject(raw json.RawMessage) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return nil, err
	}
	return m, nil
}

// compactID renders a JSON-RPC id (number, string, or null) as compact JSON; ""
// if the field is absent.
func compactID(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		return ""
	}
	return buf.String()
}

// marshalNoEscape marshals compactly without HTML-escaping <, >, & so logged
// JSON stays readable. (We are logging a redacted view, not preserving wire bytes.)
func marshalNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

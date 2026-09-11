package librarian

// TestAsk_ConfiguredBackendWireCapture's our-code half, off the ladder (the 2026-08-26
// directives "the ten that are left" §2 and "ask_the_librarian answers, end to end,
// here" §3).
//
// # The split, in the live gate's own words
//
// checkMessageFormat says it: "A request body is bytes THIS PROCESS produced: if it is
// malformed, that is Shoka's bug… A response body is the backend's, and a live gate has
// no standing to fail because some model server phrased its answer unexpectedly. So
// requests are asserted and responses are logged." The asserted half is ours by that
// sentence, and it does not need a model — it needs a loop that runs and an endpoint that
// answers.
//
// # What was already covered, and what was not
//
// wireformat_check_test.go exercises checkMessageFormat offline. Every body it feeds it
// is HAND-AUTHORED, which makes it a test of the CHECKER. Nothing asserted that the bytes
// SHOKA'S OWN LOOP puts on the wire pass that checker — and that is the claim the live
// gate makes and the one the 400 "invalid message content type: <nil>" incident was
// about. A checker that is correct about fixtures says nothing about a serializer.
//
// So this drives the real loop, through the real capturing client, through the real
// OpenAI SDK serializer, and runs the real checker over the bytes that came out.
//
// # The endpoint
//
// httptest, in-process, on the loopback interface: it answers the SDK and asserts
// nothing about what a model would say. Its two replies are the two shapes the loop has
// to serialize a transcript around — an assistant turn that only calls a tool, and the
// tool result that answers it — because those are exactly the shapes that broke.
//
// It is not a model and it is not a model's stand-in. It chooses nothing: the tool call
// it returns is fixed, and its final reply is fixed. What is under test is the bytes
// Shoka sent, not the bytes it received.
//
// What stays on the ladder is what only a deployment can answer: that the CONFIGURED
// backend ACCEPTS these shapes — a 200 rather than a 400. A local handler that reads
// whatever it is sent cannot stand in for a server that rejects.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// standInEndpoint is an OpenAI-compatible chat-completions handler that replies with one
// tool call and then with text. It records the raw request bodies too, so a failure can
// be read without the capturing client being trusted.
type standInEndpoint struct {
	mu       sync.Mutex
	requests [][]byte
}

func (e *standInEndpoint) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body := make([]byte, r.ContentLength)
	if r.ContentLength > 0 {
		_, _ = r.Body.Read(body)
	}
	e.mu.Lock()
	e.requests = append(e.requests, body)
	n := len(e.requests)
	e.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	if n == 1 {
		// An assistant turn that ONLY calls a tool: null content beside tool_calls,
		// which is the legal shape and the one the loop must round-trip without
		// producing a bare {"role":"assistant"} on the next request.
		_, _ = w.Write([]byte(`{"id":"c1","object":"chat.completion","created":0,"model":"stand-in-no-model",
			"choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[
			{"id":"call-1","type":"function","function":{"name":"read","arguments":"{\"path\":\"doc.md\"}"}}]},
			"finish_reason":"tool_calls"}]}`))
		return
	}
	_, _ = w.Write([]byte(`{"id":"c2","object":"chat.completion","created":0,"model":"stand-in-no-model",
		"choices":[{"index":0,"message":{"role":"assistant","content":"Answering from doc.md, which this loop read."},
		"finish_reason":"stop"}]}`))
}

// TestGate_TheBytesThisLoopSendsAreWellFormed runs the loop against a loopback endpoint
// and asserts the shape of every request it produced.
func TestGate_TheBytesThisLoopSendsAreWellFormed(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGate_TheBytesThisLoopSendsAreWellFormed")()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "doc.md"),
		"# Doc\nfuigo installation was added to README.md on July 3, 2026.\n")

	ep := &standInEndpoint{}
	srv := httptest.NewServer(ep)
	defer srv.Close()

	client := llm.NewCapturingClient(llm.LLMConfig{
		Provider: llm.ProviderOpenAI,
		BaseURL:  srv.URL + "/v1",
		Model:    "stand-in-no-model",
	})
	lib := New(client, 6)

	res, err := lib.Ask(context.Background(), Request{
		Question: "When was the build tool added to the documentation?",
		Root:     root,
	})
	if err != nil {
		t.Fatalf("Ask against the loopback stand-in endpoint: %v", err)
	}
	t.Logf("answer: %q", truncate(res.Answer, 200))
	for i, c := range res.Calls {
		t.Logf("  call[%d]: tool=%s path=%s refused=%v", i, c.Tool, c.Path, c.Refused)
	}

	// The fixture, before anything is asserted about it: this run has to have produced
	// the shapes the checker is for. A capture of one request with no tool_calls in it
	// would pass every assertion below and confirm nothing.
	if len(client.Exchanges) < 2 {
		t.Fatalf("FIXTURE: %d exchange(s) captured; the tool-calling round-trip did not happen",
			len(client.Exchanges))
	}
	var sawToolCalls, sawToolResult bool
	for i, ex := range client.Exchanges {
		var body struct {
			Messages []struct {
				Role       string          `json:"role"`
				ToolCalls  json.RawMessage `json:"tool_calls"`
				ToolCallID string          `json:"tool_call_id"`
			} `json:"messages"`
		}
		if err := json.Unmarshal(ex.RequestBody, &body); err != nil {
			continue
		}
		var roles []string
		for _, m := range body.Messages {
			roles = append(roles, m.Role)
			if m.Role == "assistant" && len(m.ToolCalls) > 0 {
				sawToolCalls = true
			}
			if m.Role == "tool" && m.ToolCallID != "" {
				sawToolResult = true
			}
		}
		t.Logf("exchange %d: %s → %d, roles: %s", i, ex.Method, ex.StatusCode, strings.Join(roles, " → "))
	}
	if !sawToolCalls || !sawToolResult {
		t.Fatalf("FIXTURE: the captured requests carry tool_calls=%v tool_result=%v; the shapes this "+
			"checker exists for are not present", sawToolCalls, sawToolResult)
	}

	// The check itself, over bytes this process produced rather than bytes a test wrote.
	checkMessageFormat(t, client.Exchanges)
}

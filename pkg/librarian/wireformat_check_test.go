package librarian

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// checkMessageFormat, exercised offline.
//
// The checker's whole subject is the shape of what Shoka sends, and until
// 2026-08-21 it asserted nothing: every finding was a t.Logf, so a live gate could
// observe the exact malformation the function was written after and still pass.
// Making it assert is only half the repair. The other half is that its behaviour
// must be confirmable without a model server — a checker whose correctness depends
// on a live gate is a checker nothing schedulable can verify, which is the same
// defect one level up.
//
// So the capture is synthesized here. That is legitimate in a way a synthesized
// TRANSPORT failure would not be: a captured exchange is a byte slice, and a byte
// slice written by a test is exactly as real as one read off a socket. What is
// being tested is a JSON reader.

// recordingReporter is a wireReporter that keeps what it was told instead of
// failing. It is what lets a test assert that the checker FAILS.
type recordingReporter struct {
	errors []string
	logs   []string
}

func (r *recordingReporter) Helper() {}
func (r *recordingReporter) Errorf(format string, args ...any) {
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}
func (r *recordingReporter) Logf(format string, args ...any) {
	r.logs = append(r.logs, fmt.Sprintf(format, args...))
}

// exchange wraps a request body as the CapturingClient would have recorded it.
func exchange(requestBody string) llm.CapturedExchange {
	return llm.CapturedExchange{
		Method:      "POST",
		URL:         "http://stand-in/v1/chat/completions",
		RequestBody: []byte(requestBody),
		StatusCode:  200,
	}
}

// wellFormed is one complete tool-calling conversation in the shape
// llm/openai.go's toOpenAIMessages produces: a system turn, the question, an
// assistant turn that calls a tool (content present and empty, never null), and the
// result of that call.
const wellFormed = `{
  "model": "stand-in",
  "messages": [
    {"role":"system","content":"You are a librarian answering questions about a corpus of files."},
    {"role":"user","content":"what is the answer?"},
    {"role":"assistant","content":"","tool_calls":[
      {"id":"call_0_0","type":"function","function":{"name":"read","arguments":"{\"path\":\"doc.md\"}"}}
    ]},
    {"role":"tool","tool_call_id":"call_0_0","content":"the answer is 42"},
    {"role":"assistant","content":"The answer is 42, from doc.md."}
  ]
}`

func TestCheckMessageFormat_PassesAWellFormedRequest(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCheckMessageFormat_PassesAWellFormedRequest")()
	r := &recordingReporter{}
	checkMessageFormat(r, []llm.CapturedExchange{exchange(wellFormed)})

	assert.Empty(t, r.errors,
		"a request in the shape toOpenAIMessages produces must not be reported as malformed; "+
			"a checker that fires on the good case is a checker that gets switched off")
	assert.NotEmpty(t, r.logs, "the role sequence is still narrated")
}

// TestCheckMessageFormat_FailsOnANullAssistantContent is THE case. It is the
// malformation the function was written after — a block-less assistant turn
// serialized to `"content": null`, which OpenAI-compatible endpoints reject with a
// 400 that names no message, so the whole conversation dies and the cause is
// invisible in the log.
//
// The checker printed it and passed. It fails now.
func TestCheckMessageFormat_FailsOnANullAssistantContent(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCheckMessageFormat_FailsOnANullAssistantContent")()
	// The FINAL assistant turn — the one that answers — nulled. It carries no
	// tool_calls, so nothing is left in the message at all: this is the bare
	// {"role":"assistant"} shape that killed the conversation.
	nulled := strings.Replace(wellFormed,
		`{"role":"assistant","content":"The answer is 42, from doc.md."}`,
		`{"role":"assistant","content":null}`, 1)
	require.Contains(t, nulled, `"content":null`, "the fixture must actually carry the defect")

	r := &recordingReporter{}
	checkMessageFormat(r, []llm.CapturedExchange{exchange(nulled)})

	require.Len(t, r.errors, 1, "exactly one finding, naming exactly one message: %v", r.errors)
	assert.Contains(t, r.errors[0], "msg[4]")
	assert.Contains(t, r.errors[0], "neither content nor tool_calls")
	assert.Contains(t, r.errors[0], "invalid message content type",
		"the message must carry the 400 the operator will actually see, not a bare complaint")
}

// TestCheckMessageFormat_ANullContentBesideToolCallsIsLegal is the correction the
// live gate forced.
//
// An assistant turn that only called a tool serializes with content null and
// tool_calls present — llm/openai.go's toOpenAIMessages fills an empty string ONLY
// when there are no tool calls — and that is the ordinary, legal shape every
// tool-calling step of every conversation this product has ever had. A checker that
// reported it would fire on a healthy live gate, which is how a checker gets
// switched off.
//
// The rule the product actually holds is llm/empty_message_test.go's
// (`TestToOpenAIMessages_EmptyAssistantTurnHasContent`): content OR tool_calls.
func TestCheckMessageFormat_ANullContentBesideToolCallsIsLegal(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCheckMessageFormat_ANullContentBesideToolCallsIsLegal")()
	nulled := strings.Replace(wellFormed,
		`{"role":"assistant","content":"","tool_calls":[`,
		`{"role":"assistant","content":null,"tool_calls":[`, 1)
	require.Contains(t, nulled, `"content":null,"tool_calls"`)

	r := &recordingReporter{}
	checkMessageFormat(r, []llm.CapturedExchange{exchange(nulled)})
	assert.Empty(t, r.errors, "%v", r.errors)
}

func TestCheckMessageFormat_FailsOnAResultBeforeItsCall(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCheckMessageFormat_FailsOnAResultBeforeItsCall")()
	// The tool result answers an id no assistant turn has issued.
	orphan := strings.Replace(wellFormed, `"tool_call_id":"call_0_0"`, `"tool_call_id":"call_9_9"`, 1)

	r := &recordingReporter{}
	checkMessageFormat(r, []llm.CapturedExchange{exchange(orphan)})

	require.Len(t, r.errors, 1, "%v", r.errors)
	assert.Contains(t, r.errors[0], "out of causal order")
}

func TestCheckMessageFormat_FailsOnAMalformedRequestBody(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCheckMessageFormat_FailsOnAMalformedRequestBody")()
	for name, body := range map[string]string{
		"not JSON at all":    `{"model": "stand-in", "messages":`,
		"no messages key":    `{"model": "stand-in"}`,
		"empty message list": `{"model": "stand-in", "messages": []}`,
		"a tool result with no id": `{"model":"x","messages":[` +
			`{"role":"assistant","content":"","tool_calls":[{"id":"c1","type":"function","function":{"name":"read","arguments":"{}"}}]},` +
			`{"role":"tool","content":"x"}]}`,
		"a user turn with a null content":                       `{"model":"x","messages":[{"role":"user","content":null}]}`,
		"an assistant turn with neither content nor tool_calls": `{"model":"x","messages":[{"role":"assistant"}]}`,
		"a tool call with no function name": `{"model":"x","messages":[` +
			`{"role":"assistant","content":"","tool_calls":[{"id":"c1","type":"function","function":{"arguments":"{}"}}]}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			r := &recordingReporter{}
			checkMessageFormat(r, []llm.CapturedExchange{exchange(body)})
			assert.NotEmpty(t, r.errors, "these bytes are Shoka's own; malformed must not pass silently")
		})
	}
}

// TestCheckMessageFormat_IgnoresTheBackendsOwnShape: the response half stays
// narration. A live gate has no standing to fail because some model server phrased
// its reply unexpectedly — the loop handles what it can, and the rest is a
// diagnostic for a human. Only the bytes Shoka PRODUCED are assertions.
func TestCheckMessageFormat_IgnoresTheBackendsOwnShape(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCheckMessageFormat_IgnoresTheBackendsOwnShape")()
	ex := exchange(wellFormed)
	ex.ResponseBody = []byte(`{"choices":[{"finish_reason":"length","message":{"role":"assistant","content":null}}]}`)

	r := &recordingReporter{}
	checkMessageFormat(r, []llm.CapturedExchange{ex})

	assert.Empty(t, r.errors,
		"a null content in the BACKEND's reply is the backend's business; fromOpenAIMessage "+
			"already handles a block-less turn, and failing a gate on it would fail on the "+
			"endpoint rather than on Shoka")
	assert.NotEmpty(t, r.logs)
}

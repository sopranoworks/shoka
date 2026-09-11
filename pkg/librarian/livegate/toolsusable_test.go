package livegate_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sopranoworks/shoka/pkg/librarian/livecfg"
	"github.com/sopranoworks/shoka/pkg/librarian/livegate"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// The tool-usability rung's two branches, over a stand-in endpoint in this process.
//
// # Why a stand-in and not the configured backend
//
// The rung's SUBJECT is a real backend and no stand-in can answer for it — that is the
// sentence `calibration.yaml` used to carry about this fact, and it is why the fact is a rung
// rather than something a hermetic test settles. What is pinned here is not the answer but
// the RULE: that an endpoint which answers without asking for the tool fails the rung, and
// that one which asks for it clears it. A rule whose failing branch nothing exercises is the
// defect this whole ladder was built after.
//
// The endpoints below are `httptest` servers in this process. Nothing leaves the machine, and
// no model name is written down: the stand-ins answer whatever model they are asked for.

// probeReporter is a [livegate.Reporter] that records rather than failing, so both branches
// can be observed in one test binary.
//
// It exists for the reason `livegate.Reporter` exists at all: `testing.TB` cannot be
// implemented outside the testing package, and a test that reached the failing branch by
// failing itself could not then assert anything about what the failure said.
type probeReporter struct {
	fatal   bool
	skipped bool
	msg     string
}

func (p *probeReporter) Helper() {}
func (p *probeReporter) Fatalf(format string, args ...any) {
	p.fatal = true
	p.msg = fmt.Sprintf(format, args...)
}
func (p *probeReporter) Skipf(format string, args ...any) {
	p.skipped = true
	p.msg = fmt.Sprintf(format, args...)
}

// chatEndpoint serves one OpenAI-shaped completion. When withToolCall is true the assistant
// asks for the tool it was given; when false it answers in prose — which is the whole of what
// the rung distinguishes.
func chatEndpoint(t *testing.T, withToolCall bool) (string, *atomic.Int32) {
	t.Helper()
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		requests.Add(1)
		msg := map[string]any{"role": "assistant", "content": "The value is 42."}
		finish := "stop"
		if withToolCall {
			msg = map[string]any{
				"role":    "assistant",
				"content": nil,
				"tool_calls": []any{map[string]any{
					"id":   "call-1",
					"type": "function",
					"function": map[string]any{
						"name":      "lookup_probe_value",
						"arguments": `{"key":"shoka-livegate-probe"}`,
					},
				}},
			}
			finish = "tool_calls"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chatcmpl-probe", "object": "chat.completion", "model": "stand-in",
			"choices": []any{map[string]any{"index": 0, "message": msg, "finish_reason": finish}},
		})
	}))
	t.Cleanup(srv.Close)
	return srv.URL, &requests
}

// standInBackend is the backend value the rung is given. Its model name is the stand-in's
// own — `manifest/never.md` forbids a model name in a source file, and this is not one: no
// endpoint outside this process is asked for it, and the stand-in answers whatever it is
// sent.
func standInBackend(baseURL string) livecfg.Backend {
	return livecfg.Backend{
		Source:   "a stand-in, in this test's own process",
		Provider: "openai",
		BaseURL:  baseURL + "/v1",
		Model:    "the-stand-in",
	}
}

// TestTheToolRungFailsWhenTheBackendAsksForNoTool is the failing branch, and it is the one
// that matters: an endpoint that answers the question from itself, with the one tool that
// could supply the answer sitting in the request, is UNUSABLE for the librarian.
//
// It is exactly the 2026-08-20 observation the deleted registry entry cited as its
// `measured:` — a model answering "the answer is 42" from the question alone, with zero tool
// calls. That observation now has a rung instead of a calibration.
func TestTheToolRungFailsWhenTheBackendAsksForNoTool(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheToolRungFailsWhenTheBackendAsksForNoTool")()
	t.Setenv("OPENAI_API_KEY", "loopback-placeholder")
	url, requests := chatEndpoint(t, false)

	rep := &probeReporter{}
	const unchecked = "the tool-call loop against the configured backend"
	ok := livegate.ToolsUsable(rep, standInBackend(url), unchecked)

	if ok {
		t.Fatalf("the rung cleared against an endpoint that asked for no tool; a backend that will "+
			"not call a tool cannot drive the librarian.\nreported: %s", rep.msg)
	}
	if !rep.fatal {
		t.Errorf("an unmet rung with no operator declaration must be FATAL, not a skip (fatal=%v skipped=%v)",
			rep.fatal, rep.skipped)
	}
	if got := requests.Load(); got != 1 {
		t.Errorf("the rung issued %d completion(s), want exactly 1: it is one round trip, not a loop", got)
	}
	t.Logf("what a run behind this rung is told:\n%s", rep.msg)
	for _, want := range []string{
		"UNUSABLE for the librarian",
		"asked for no tool",
		"is not a calibration",
		"NOT CHECKED: " + unchecked,
	} {
		if !strings.Contains(rep.msg, want) {
			t.Errorf("the rung's failure does not contain %q — it must say that the BACKEND is unusable, "+
				"and must not read as a statement about a model's patterns.\nmessage:\n%s", want, rep.msg)
		}
	}
}

// TestTheToolRungClearsWhenTheBackendAsksForTheTool is the other branch, and it is what stops
// the check above being satisfiable by any endpoint at all. A rung that never clears is not a
// rung; it is an outage.
func TestTheToolRungClearsWhenTheBackendAsksForTheTool(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheToolRungClearsWhenTheBackendAsksForTheTool")()
	t.Setenv("OPENAI_API_KEY", "loopback-placeholder")
	url, requests := chatEndpoint(t, true)

	rep := &probeReporter{}
	if !livegate.ToolsUsable(rep, standInBackend(url), "the tool-call loop against the configured backend") {
		t.Fatalf("the rung refused an endpoint that DID ask for the tool it was given.\nreported: %s", rep.msg)
	}
	if rep.fatal || rep.skipped {
		t.Errorf("a cleared rung reports nothing (fatal=%v skipped=%v): %s", rep.fatal, rep.skipped, rep.msg)
	}
	if got := requests.Load(); got != 1 {
		t.Errorf("the rung issued %d completion(s), want exactly 1", got)
	}
}

// TestTheToolRungFailsWhenTheBackendDoesNotAnswer is the third outcome and it is the same
// verdict: an endpoint listening on the port and refusing the request is as unusable as one
// that answers without tools. The dial rung above it cannot see this — something IS listening.
func TestTheToolRungFailsWhenTheBackendDoesNotAnswer(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheToolRungFailsWhenTheBackendDoesNotAnswer")()
	t.Setenv("OPENAI_API_KEY", "loopback-placeholder")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":{"message":"model not found"}}`, http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)

	rep := &probeReporter{}
	if livegate.ToolsUsable(rep, standInBackend(srv.URL), "the tool-call loop against the configured backend") {
		t.Fatal("the rung cleared against an endpoint that refused the request")
	}
	if !rep.fatal {
		t.Errorf("an unmet rung with no operator declaration must be FATAL (fatal=%v skipped=%v)", rep.fatal, rep.skipped)
	}
	if !strings.Contains(rep.msg, "UNUSABLE for the librarian") {
		t.Errorf("the refusal must be reported as the backend being unusable.\nmessage:\n%s", rep.msg)
	}
	t.Logf("what a run behind a refusing endpoint is told:\n%s", rep.msg)
}

// TestTheProbeCannotBeAnsweredFromItself is the fixture check the assertions above rest on,
// per `manifest/never.md`'s *Verify a fixture before measuring anything with it*: the request
// the rung sends must define exactly one tool and must not contain the answer it asks for. If
// it did, an endpoint answering without a tool call would be answering correctly and the
// failing branch would be wrong rather than red.
func TestTheProbeCannotBeAnsweredFromItself(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheProbeCannotBeAnsweredFromItself")()
	probe := livegate.CreateToolProbe()

	if len(probe.Tools) != 1 {
		t.Fatalf("the probe defines %d tools, want exactly 1: the rung's question is whether the "+
			"backend asks for THE tool it was given", len(probe.Tools))
	}
	if len(probe.Messages) != 1 || len(probe.Messages[0].Content) != 1 {
		t.Fatalf("the probe is one user turn of one block; got %d message(s)", len(probe.Messages))
	}
	question := probe.Messages[0].Content[0].Text
	if !strings.Contains(question, "shoka-livegate-probe") {
		t.Errorf("the probe's question does not name the key it asks about: %q", question)
	}
	// The whole request, system prompt included, must not carry a value for that key.
	whole := probe.System + " " + question + " " + probe.Tools[0].Description
	if strings.Contains(whole, "42") {
		t.Errorf("the probe carries a candidate answer, so a backend could answer it without the "+
			"tool and the failing branch would not mean what it says:\n%s", whole)
	}
}

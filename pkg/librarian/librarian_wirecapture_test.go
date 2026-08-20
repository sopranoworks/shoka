package librarian

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/librarian/livecfg"
	"github.com/sopranoworks/shoka/pkg/librarian/livegate"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
)

var wireCaptureRan atomic.Bool

// TestAsk_ConfiguredBackendWireCapture drives the full loop against the backend
// THE DEPLOYMENT IS CONFIGURED WITH, capturing raw HTTP request/response for
// every LLM call so a malformed exchange can be read off the wire.
//
// It was TestAsk_LMStudioEmptyAnswer, aimed at `qwen3-1.7b` on LM Studio at
// localhost:1234 — an endpoint this deployment does not run, written into the
// source when that WAS the dev backend. What it reproduced (an empty answer with
// correct sources) was root-caused on 2026-07-24 to a block-less assistant turn
// and fixed; the durable regression test for that is offline, in
// llm/empty_message_test.go. What survives here is the wire capture and the
// message-shape check, which are worth having against whatever backend is
// actually configured — and worth nothing against one that is not running.
//
// # Could-not-run is a failure; inapplicable is not
//
// Every precondition this test needs from outside — a config file, a model, a
// local base_url, a credential, a reachable endpoint, a resident model — is a
// FAILURE when absent, via livegate, because a run that lacked one confirmed
// nothing and must not be counted beside runs that did.
//
// The provider check is the one thing here that is genuinely different. It is not
// a precondition that is MISSING; it is one that does not APPLY. The capturing
// client wraps the OpenAI SDK, so against a deployment configured for another
// provider there is no OpenAI wire to capture — the subject of the test does not
// exist rather than being unavailable. That stays a skip, and the message still
// says what consequently goes unchecked, because an inapplicable test is still a
// gap in what the suite confirms.
func TestAsk_ConfiguredBackendWireCapture(t *testing.T) {
	if !wireCaptureRan.CompareAndSwap(false, true) {
		t.Skip("wire capture already exercised once in this process")
	}

	const unchecked = "the raw HTTP request/response of every LLM call in the loop, and that the " +
		"message shapes Shoka sends are the ones the configured backend accepts"

	// Resolution is read directly here, before livegate's ladder, for one reason:
	// the provider decides whether this test APPLIES at all, and an inapplicable
	// test must not be reported as a gate that could not run. Everything after the
	// applicability question goes through the same ladder as every other gate.
	backend, rerr := livecfg.Resolve()
	if rerr != nil {
		livegate.Unmet(t, fmt.Sprintf("no configured librarian backend (%v)", rerr), unchecked)
	}
	if backend.Provider != llm.ProviderOpenAI {
		t.Skipf("INAPPLICABLE: the deployment is configured for provider %q (from %s) and the capturing "+
			"client wraps the OpenAI SDK only, so there is no OpenAI wire to capture.\n"+
			"  NOT CHECKED: %s", backend.Provider, backend.Source, unchecked)
	}
	backend = livegate.Backend(t, unchecked)

	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()

	// Build corpus with known content.
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "file1.md"),
		"fuigo installation was added to README.md on July 3, 2026\n")
	writeFile(t, filepath.Join(root, "file2.md"),
		"The project uses Go for backend development\n")

	client := llm.NewCapturingClient(llm.LLMConfig{
		Provider: backend.Provider,
		BaseURL:  backend.BaseURL,
		Model:    backend.Model,
	})

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	lib := New(client, 0).WithLogger(logger) // 0 → default (12)

	res, err := lib.Ask(ctx, Request{
		Question: "When was the build tool added to the documentation?",
		Root:     root,
	})
	if err != nil {
		dumpExchanges(t, client)
		// The endpoint was reachable and the model resident when the preconditions
		// ran. A backend that goes away mid-call is a live gate FAILING, not one
		// that could not run — and "connection refused" is precisely what a broken
		// deployment looks like, so excusing it was excusing the finding.
		t.Fatalf("LIVE GATE FAIL: Ask against the configured backend %q (from %s) failed: %v",
			backend.Model, backend.Source, err)
	}

	// Always dump raw HTTP traffic so we can inspect it.
	dumpExchanges(t, client)

	// Log the debug output.
	t.Logf("--- DEBUG LOG ---\n%s", logBuf.String())

	// Log the result.
	t.Logf("Answer: %q", res.Answer)
	t.Logf("Calls: %d", len(res.Calls))
	for i, c := range res.Calls {
		t.Logf("  call[%d]: tool=%s path=%s refused=%v detail=%s", i, c.Tool, c.Path, c.Refused, c.Detail)
	}

	// Check message format issues in the captured exchanges.
	checkMessageFormat(t, client)

	if strings.TrimSpace(res.Answer) == "" {
		t.Errorf("WIRING: empty answer with %d tool calls — see the raw HTTP traffic above", len(res.Calls))
	} else {
		t.Logf("Answer was non-empty")
	}
}

func dumpExchanges(t *testing.T, cc *llm.CapturingClient) {
	t.Helper()

	// Write exchanges to a file for easier inspection.
	outPath := filepath.Join(os.TempDir(), "librarian-lmstudio-traffic.log")
	var fileBuf bytes.Buffer

	for i, ex := range cc.Exchanges {
		header := formatExchangeHeader(i, ex)
		t.Logf("%s", header)
		fileBuf.WriteString(header + "\n")

		reqStr := prettyJSON(ex.RequestBody)
		t.Logf("REQUEST BODY:\n%s", truncateStr(reqStr, 3000))
		fileBuf.WriteString("REQUEST BODY:\n" + reqStr + "\n")

		respStr := prettyJSON(ex.ResponseBody)
		t.Logf("RESPONSE BODY:\n%s", truncateStr(respStr, 3000))
		fileBuf.WriteString("RESPONSE BODY:\n" + respStr + "\n\n")
	}

	if err := os.WriteFile(outPath, fileBuf.Bytes(), 0o644); err == nil {
		t.Logf("Full traffic log written to: %s", outPath)
	}
}

func formatExchangeHeader(i int, ex llm.CapturedExchange) string {
	return fmt.Sprintf("=== Exchange %d === %s %s → %d", i, ex.Method, ex.URL, ex.StatusCode)
}

func checkMessageFormat(t *testing.T, cc *llm.CapturingClient) {
	t.Helper()
	for i, ex := range cc.Exchanges {
		if len(ex.RequestBody) == 0 {
			continue
		}
		var body map[string]any
		if err := json.Unmarshal(ex.RequestBody, &body); err != nil {
			t.Logf("Exchange %d: request body is not valid JSON: %v", i, err)
			continue
		}

		msgs, ok := body["messages"].([]any)
		if !ok {
			continue
		}

		// Check role ordering: system → user → assistant → user (tool results) → ...
		var roles []string
		for _, m := range msgs {
			mm, ok := m.(map[string]any)
			if !ok {
				continue
			}
			role, _ := mm["role"].(string)
			roles = append(roles, role)
		}
		t.Logf("Exchange %d role sequence: %s", i, strings.Join(roles, " → "))

		// Check for empty content in any message.
		for j, m := range msgs {
			mm, ok := m.(map[string]any)
			if !ok {
				continue
			}
			content := mm["content"]
			if content == nil {
				t.Logf("Exchange %d msg[%d] (role=%s): content is null", i, j, mm["role"])
			}
			if s, ok := content.(string); ok && s == "" {
				t.Logf("Exchange %d msg[%d] (role=%s): content is empty string", i, j, mm["role"])
			}
		}

		// Check tool_calls in assistant messages.
		for j, m := range msgs {
			mm, ok := m.(map[string]any)
			if !ok {
				continue
			}
			role, _ := mm["role"].(string)
			if role == "assistant" {
				tc, hasTc := mm["tool_calls"]
				content := mm["content"]
				t.Logf("Exchange %d msg[%d] (assistant): has_tool_calls=%v content_type=%T content_preview=%s",
					i, j, hasTc, content, truncateStr(prettyJSON(marshalAny(content)), 200))
				if hasTc {
					t.Logf("Exchange %d msg[%d] tool_calls: %s", i, j,
						truncateStr(prettyJSON(marshalAny(tc)), 500))
				}
			}
			if role == "tool" {
				toolCallID, _ := mm["tool_call_id"].(string)
				content, _ := mm["content"].(string)
				t.Logf("Exchange %d msg[%d] (tool): tool_call_id=%s content_len=%d preview=%s",
					i, j, toolCallID, len(content), truncateStr(content, 200))
			}
		}

		// Check response for finish_reason and choices.
		if len(ex.ResponseBody) > 0 {
			var resp map[string]any
			if err := json.Unmarshal(ex.ResponseBody, &resp); err == nil {
				choices, _ := resp["choices"].([]any)
				for ci, ch := range choices {
					choice, _ := ch.(map[string]any)
					fr, _ := choice["finish_reason"].(string)
					msg, _ := choice["message"].(map[string]any)
					content := msg["content"]
					tc := msg["tool_calls"]
					t.Logf("Exchange %d response choice[%d]: finish_reason=%s content_type=%T has_tool_calls=%v",
						i, ci, fr, content, tc != nil)
					if content != nil {
						t.Logf("Exchange %d response content: %s", i, truncateStr(prettyJSON(marshalAny(content)), 500))
					}
					if tc != nil {
						t.Logf("Exchange %d response tool_calls: %s", i, truncateStr(prettyJSON(marshalAny(tc)), 500))
					}
				}
			}
		}
	}
}

func prettyJSON(b []byte) string {
	if len(b) == 0 {
		return "(empty)"
	}
	var out bytes.Buffer
	if err := json.Indent(&out, b, "", "  "); err != nil {
		return string(b)
	}
	return out.String()
}

func marshalAny(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

func truncateStr(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

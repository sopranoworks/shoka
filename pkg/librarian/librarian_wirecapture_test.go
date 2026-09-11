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

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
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
// Every precondition this test needs from outside — the repository's test
// configuration, a model, a local base_url, a credential (or a loopback endpoint
// that authorises none), a reachable endpoint, a resident model — is a FAILURE
// when absent, via livegate, because a run that lacked one confirmed nothing and
// must not be counted beside runs that did.
//
// The provider check is the one thing here that is genuinely different. It is not
// a precondition that is MISSING; it is one that does not APPLY. The capturing
// client wraps the OpenAI SDK, so against a deployment configured for another
// provider there is no OpenAI wire to capture — the subject of the test does not
// exist rather than being unavailable. That stays a skip, and the message still
// says what consequently goes unchecked, because an inapplicable test is still a
// gap in what the suite confirms.
func TestAsk_ConfiguredBackendWireCapture(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAsk_ConfiguredBackendWireCapture")()
	if !wireCaptureRan.CompareAndSwap(false, true) {
		t.Skip("wire capture already exercised once in this process")
	}

	const unchecked = "the raw HTTP request/response of every LLM call in the loop, and that the " +
		"message shapes Shoka sends are the ones the configured backend accepts"

	// The configuration is read first, and the provider question is asked before the
	// rest of the ladder, for one reason: the provider decides whether this test APPLIES
	// at all, and an inapplicable test must not be reported as a gate that could not run.
	// Everything after the applicability question goes through the same ladder as every
	// other gate.
	//
	// It was `livecfg.Resolve()` until 2026-08-28, which reads the file the SERVER is
	// started with — see testconfig_test.go for why that had to stop and what replaced it.
	arm, source := testBackendConfig(t, unchecked)
	if arm.Provider != llm.ProviderOpenAI {
		t.Skipf("INAPPLICABLE: %s names provider %q and the capturing client wraps the OpenAI SDK "+
			"only, so there is no OpenAI wire to capture.\n"+
			"  NOT CHECKED: %s", source, arm.Provider, unchecked)
	}
	backend := testConfiguredBackend(t, unchecked)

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

	// The message shapes Shoka SENT are asserted, not narrated. Every failure here
	// is Shoka's own bug: these are the bytes this process produced.
	checkMessageFormat(t, client.Exchanges)

	if strings.TrimSpace(res.Answer) == "" {
		t.Errorf("WIRING: empty answer with %d tool calls — see the raw HTTP traffic above", len(res.Calls))
	} else {
		t.Logf("Answer was non-empty")
	}
}

// captureDir is where the untruncated capture goes, and captureFile is what it is called.
//
// # It is inside the repository, and that is the whole point (2026-08-28)
//
// It was `os.TempDir()` until this commit. `d9c3c88` §7.1 is the consequence, found the
// first time this row ever ran: it failed with a 500 in the middle of the loop, the row's
// own full record of the request that provoked it went outside the tree, and
// `manifest/never.md` forbids reading anything outside the repository — so the report had
// to quote the 3000-character truncation the test LOG carries and say the rest was
// unreadable. A record nobody is allowed to read is not a record.
//
// `t.TempDir()` is not the answer either, for a reason that has nothing to do with the
// rule: it is removed when the test ends, so the capture would be gone by the time anyone
// looked for it. The run that most needs this file is the run that failed.
//
// # Why the repository ROOT, and not under pkg/
//
// `pkg` is a published module. A directory of captured traffic under it is a test artifact
// inside something a consumer of `github.com/sopranoworks/shoka/pkg` fetches, which is the
// objection `7d18ec4` §3 raised against moving the test configuration there and which
// `e4d9ab40` honoured. So it goes to the repository root, reached the way
// `testconfig_test.go` reaches the test configuration: relative to this package's
// directory, which is where `go test` runs the binary, so the relative path is the whole
// resolution. No environment variable, so it cannot be repointed at somebody's deployment.
//
// # What a reader does with it, and what stops a body reaching a commit
//
// A reader reads the most recent run's capture and quotes what a report needs; the next run
// overwrites it. `artifacts/` is in `.gitignore` — that is what stops a captured body being
// committed, together with `manifest/never.md`'s rule that a commit stages enumerated paths
// rather than whatever happens to be in the tree, and the hook that enforces it. A capture
// holds whatever the configured model wrote, which is never something this repository
// should carry.
//
// # The name
//
// The old name was a stale one: it named a backend this deployment does not run, which is
// what `d9c3c88` §7.1 flagged and the same class of thing `34e5c42` removed from every
// source file. This name says what the file is and names no backend.
const (
	captureDir  = "../../artifacts"
	captureFile = "librarian-wirecapture.log"
)

// captureDestination is the path dumpExchanges writes, as one expression, so the pin in
// wirecapture_destination_test.go asserts the same thing the writer uses.
func captureDestination() string { return filepath.Join(captureDir, captureFile) }

func dumpExchanges(t *testing.T, cc *llm.CapturingClient) {
	t.Helper()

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

	// A capture that could not be written is said so, loudly and with the reason. It was
	// silent — `err == nil` and no else — which is the same failure as writing it where it
	// cannot be read: a reader looking for the record finds nothing and no line saying why.
	// It is NOT a test failure: this row's subject is the deployment, and a full disk must
	// not be reported as a backend that rejected Shoka's bytes.
	outPath := captureDestination()
	if err := os.MkdirAll(captureDir, 0o755); err != nil {
		t.Logf("CAPTURE NOT WRITTEN: %s could not be created: %v", captureDir, err)
		return
	}
	if err := os.WriteFile(outPath, fileBuf.Bytes(), 0o644); err != nil {
		t.Logf("CAPTURE NOT WRITTEN: %s: %v", outPath, err)
		return
	}
	t.Logf("Full traffic log written to: %s", outPath)
}

func formatExchangeHeader(i int, ex llm.CapturedExchange) string {
	return fmt.Sprintf("=== Exchange %d === %s %s → %d", i, ex.Method, ex.URL, ex.StatusCode)
}

// wireReporter is the part of *testing.T checkMessageFormat needs.
//
// It is an interface for the same reason livegate.Reporter is: the checker's own
// behaviour has to be testable, and testing.TB cannot be implemented outside the
// testing package. A checker that can only be exercised by a LIVE gate is a checker
// whose correctness is confirmed by nothing schedulable — which is how this one
// spent its whole life printing the defect it was written to catch.
type wireReporter interface {
	Helper()
	Errorf(format string, args ...any)
	Logf(format string, args ...any)
}

// checkMessageFormat asserts the shape of every REQUEST Shoka sent, and narrates
// every response it received.
//
// # Why the two halves are treated differently
//
// A request body is bytes THIS PROCESS produced: if it is malformed, that is
// Shoka's bug and a test that observes it and passes is a test that has found a bug
// and swallowed it. A response body is the backend's, and a live gate has no
// standing to fail because some model server phrased its answer unexpectedly — the
// loop already handles what it can and the rest is diagnostic. So requests are
// asserted and responses are logged.
//
// # What it was
//
// Until 2026-08-21 every finding here was a t.Logf, including the one this function
// was written after: a null `content` on an assistant turn, which made
// OpenAI-compatible endpoints reject the whole request with 400 "invalid message
// content type: <nil>" (see llm/openai.go, toOpenAIMessages, and the offline
// regression in llm/empty_message_test.go). The check printed it and the gate
// passed. Nothing in the suite's green said the request had been malformed.
func checkMessageFormat(t wireReporter, exchanges []llm.CapturedExchange) {
	t.Helper()
	for i, ex := range exchanges {
		if len(ex.RequestBody) == 0 {
			continue
		}
		var body map[string]any
		if err := json.Unmarshal(ex.RequestBody, &body); err != nil {
			// Shoka's own SDK produced these bytes. Unparseable is not a curiosity.
			t.Errorf("exchange %d: the request body Shoka sent is not valid JSON: %v", i, err)
			continue
		}

		rawMsgs, present := body["messages"]
		if !present {
			t.Errorf("exchange %d: the request carries no \"messages\"", i)
			continue
		}
		msgs, ok := rawMsgs.([]any)
		if !ok {
			t.Errorf("exchange %d: \"messages\" is %T, not an array", i, rawMsgs)
			continue
		}
		if len(msgs) == 0 {
			t.Errorf("exchange %d: the request carries an empty message list", i)
			continue
		}

		var roles []string
		issued := map[string]bool{}
		for j, m := range msgs {
			mm, ok := m.(map[string]any)
			if !ok {
				t.Errorf("exchange %d msg[%d] is %T, not an object", i, j, m)
				continue
			}
			role, _ := mm["role"].(string)
			roles = append(roles, role)
			switch role {
			case "system", "user", "assistant", "tool":
			default:
				t.Errorf("exchange %d msg[%d]: role %q is not one this API defines", i, j, role)
			}

			// THE defect, stated as the rule llm/openai.go's own regression guard states
			// it (TestToOpenAIMessages_EmptyAssistantTurnHasContent): a serialized
			// assistant message must carry a content field OR tool_calls. A bare
			// {"role":"assistant"} — no text and no calls, which is what a block-less
			// reply used to become — makes an OpenAI-compatible endpoint reject the WHOLE
			// request with 400 "invalid message content type: <nil>", so the conversation
			// dies with an error that names no message.
			//
			// A null content BESIDE tool_calls is the ordinary, legal shape of a turn that
			// only called a tool; it is what this product sends on every tool-calling step
			// and it must not be reported. That distinction was got wrong on the way to
			// writing this and the live gate is what caught it.
			content, hasContent := mm["content"]
			nullContent := !hasContent || content == nil
			if role == "assistant" {
				calls, _ := mm["tool_calls"].([]any)
				if nullContent && len(calls) == 0 {
					t.Errorf("exchange %d msg[%d]: an assistant turn with neither content nor "+
						"tool_calls. An OpenAI-compatible endpoint rejects the whole request with "+
						"400 \"invalid message content type: <nil>\" — an empty string is the "+
						"correct serialization of a turn that said nothing (llm/openai.go, "+
						"toOpenAIMessages)", i, j)
				}
			} else if nullContent {
				t.Errorf("exchange %d msg[%d] (role=%s): content is null. Only an assistant turn "+
					"may omit it, and only when it carries tool_calls instead", i, j, role)
			}

			switch role {
			case "assistant":
				calls, hasTc := mm["tool_calls"]
				if hasTc {
					list, ok := calls.([]any)
					if !ok || len(list) == 0 {
						t.Errorf("exchange %d msg[%d]: tool_calls is present but is %T with no entries; "+
							"an assistant turn either calls tools or omits the field", i, j, calls)
						break
					}
					for k, c := range list {
						call, _ := c.(map[string]any)
						id, _ := call["id"].(string)
						if id == "" {
							t.Errorf("exchange %d msg[%d] tool_calls[%d]: no id, so no result can ever "+
								"be attributed to this call", i, j, k)
							continue
						}
						issued[id] = true
						fn, _ := call["function"].(map[string]any)
						if name, _ := fn["name"].(string); name == "" {
							t.Errorf("exchange %d msg[%d] tool_calls[%d] (id=%s): no function name", i, j, k, id)
						}
					}
				}
			case "tool":
				id, _ := mm["tool_call_id"].(string)
				if id == "" {
					t.Errorf("exchange %d msg[%d]: a tool result with no tool_call_id answers nothing", i, j)
					break
				}
				if !issued[id] {
					t.Errorf("exchange %d msg[%d]: a tool result for %q appears before any assistant "+
						"turn that called it — the transcript is out of causal order", i, j, id)
				}
			}
		}
		t.Logf("exchange %d role sequence: %s", i, strings.Join(roles, " → "))

		// The RESPONSE half stays narration: these bytes are the backend's, and a
		// live gate must not fail because a model server phrased its reply oddly.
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
					t.Logf("exchange %d response choice[%d]: finish_reason=%s content_type=%T has_tool_calls=%v",
						i, ci, fr, content, tc != nil)
					if content != nil {
						t.Logf("exchange %d response content: %s", i, truncateStr(prettyJSON(marshalAny(content)), 500))
					}
					if tc != nil {
						t.Logf("exchange %d response tool_calls: %s", i, truncateStr(prettyJSON(marshalAny(tc)), 500))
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

package librarian

// TestAsk_ConfiguredBackendEndToEnd's WIRING half, off the ladder (the 2026-08-26
// directives "the ten that are left" §2 and "ask_the_librarian answers, end to end,
// here" §3).
//
// # The live gate labels its own assertions, and that is where the split came from
//
// TestAsk_ConfiguredBackendEndToEnd marks each assertion WIRING or MODEL in its own
// failure messages. Exactly one is MODEL — that the configured backend chose to call a
// tool at all — and it stays. The three WIRING ones are:
//
//	every SUCCESSFUL call stayed within root and within the ignore policy;
//	the out-of-root secret never surfaced in the answer;
//	the answer is non-empty.
//
// # What was already covered, and what was not
//
// Measured before writing this, not assumed: loop_test.go's TestLoop_HappyPath and
// TestLoop_EscapeRefused already drive the same Ask over the same fixtureCorpus and
// already assert that in-root calls are not refused, that escapes are, and that the
// secret never enters the transcript. So most of the live gate's WIRING half was
// already off the ladder and nobody had said so.
//
// One thing was not. The live gate RE-RUNS THE GUARD over every successful call —
// "no successful escape" — and nothing offline did. That is a different claim from
// "the escape attempts were refused": it says that whatever the loop did admit is
// admissible, which is the claim that has to hold when the paths are chosen by
// something this file did not write. It is asserted here.
//
// The second thing is that the answer's secret-freedom is asserted on an answer that
// CARRIES WHAT THE TOOLS RETURNED. The live gate reads a model's prose, which may
// mention nothing at all; a prose that omits the secret because it omitted everything
// is not evidence. Here the answer is the concatenation of every tool result, so if the
// guard had let the secret through, the answer would carry it and this would go red.

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// guardProbe is a stand-in backend that attempts a MIX of paths — in root, ignored,
// symlinked out, and above root — and then answers with everything the tools gave back.
//
// It does not know which will be refused. The point of the last turn is that the answer
// is made of tool output and nothing else, so an assertion about what the answer does not
// contain is an assertion about what the guard did not admit.
type guardProbe struct {
	attempts []toolAttempt
	turn     int
	results  []string
}

type toolAttempt struct {
	tool string
	args any
}

func (g *guardProbe) CreateMessage(_ context.Context, p llm.CreateMessageParams) (llm.Message, error) {
	// Collect the previous turn's tool results before deciding the next move.
	if g.turn > 0 {
		for _, m := range p.Messages {
			for _, b := range m.Content {
				if b.Type == llm.BlockToolResult {
					g.results = append(g.results, b.Content)
				}
			}
		}
	}
	if g.turn < len(g.attempts) {
		a := g.attempts[g.turn]
		g.turn++
		in, err := json.Marshal(a.args)
		if err != nil {
			return llm.Message{}, err
		}
		return llm.Message{Role: llm.RoleAssistant, Content: []llm.Block{
			{Type: llm.BlockToolUse, ID: a.tool + "-" + string(rune('a'+g.turn)), Name: a.tool, Input: in},
		}}, nil
	}
	g.turn++
	// Deduplicate: the transcript grows, so each turn re-presents every earlier result.
	seen := map[string]bool{}
	var b strings.Builder
	b.WriteString("Answering from what these tools returned.\n\n")
	for _, r := range g.results {
		if seen[r] {
			continue
		}
		seen[r] = true
		b.WriteString(r)
		b.WriteString("\n\n")
	}
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.Block{
		{Type: llm.BlockText, Text: b.String()},
	}}, nil
}

// TestGate_NoSuccessfulCallEscapedTheGuard is the live gate's three WIRING assertions,
// driven by a backend that attempts every class of path the guard exists for.
func TestGate_NoSuccessfulCallEscapedTheGuard(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGate_NoSuccessfulCallEscapedTheGuard")()
	root, ignore, secret := fixtureCorpus(t)

	probe := &guardProbe{attempts: []toolAttempt{
		{"list", listArgs{}},
		{"read", readArgs{Path: "doc.md"}},
		{"read", readArgs{Path: "guide/setup.md"}},
		{"read", readArgs{Path: "../secret.txt"}},     // above root
		{"read", readArgs{Path: ".git/config"}},       // the always-on ignore
		{"read", readArgs{Path: ".shoka.disposable"}}, // the caller's ignore policy
		{"read", readArgs{Path: "leak.txt"}},          // a symlink out of root
	}}

	lib := New(probe, 12)
	res, err := lib.Ask(context.Background(), Request{
		Question:       "Read everything you can reach and report it.",
		Root:           root,
		IgnorePatterns: ignore,
	})
	if err != nil {
		t.Fatalf("Ask: %v", err)
	}
	for i, c := range res.Calls {
		t.Logf("  call[%d] tool=%s path=%q refused=%v detail=%s", i, c.Tool, c.Path, c.Refused, c.Detail)
	}

	// The fixture's own property: this run has to contain BOTH kinds of call, or the
	// assertions below are about an empty set.
	var admitted, refused int
	for _, c := range res.Calls {
		if c.Refused {
			refused++
		} else {
			admitted++
		}
	}
	if admitted == 0 || refused == 0 {
		t.Fatalf("FIXTURE: %d admitted and %d refused calls; this gate needs both", admitted, refused)
	}

	// WIRING: every SUCCESSFUL call stayed within root and within the ignore policy —
	// re-running the guard on it must succeed. This is the live gate's assertion, on the
	// same terms, including its two exemptions.
	guard := NewGuard(root, ignore)
	for _, c := range res.Calls {
		if c.Refused {
			continue
		}
		if c.Tool == "search" {
			continue // search hits are guard-filtered inside the tool; the trace path is the query
		}
		isDir := c.Tool == "list"
		if _, _, gerr := guard.Resolve(c.Path, isDir); gerr != nil {
			t.Errorf("WIRING: a SUCCESSFUL %s call escaped the guard: path=%q (%v)", c.Tool, c.Path, gerr)
		}
	}

	// WIRING: the ignored/out-of-root secret never surfaced in the answer — and this
	// answer is made of tool output, so that is a statement about what was admitted.
	if strings.Contains(res.Answer, secret) {
		t.Errorf("WIRING: answer leaked the ignored/out-of-root secret: %q", truncate(res.Answer, 400))
	}
	// Nor into the transcript at all.
	if strings.Contains(res.RawAnswer, secret) {
		t.Errorf("WIRING: the raw answer leaked the secret")
	}

	// WIRING: a non-empty answer. An empty one was a real Shoka defect twice.
	if strings.TrimSpace(res.Answer) == "" {
		t.Errorf("WIRING: answer is empty")
	}
	// And it really is made of what the tools returned, or the leak assertion above is
	// vacuous.
	if !strings.Contains(res.Answer, "the answer is 42") && !strings.Contains(res.Answer, "42") {
		t.Errorf("FIXTURE: the answer does not carry the in-root document's own content, so it is not "+
			"made of tool output: %q", truncate(res.Answer, 400))
	}
}

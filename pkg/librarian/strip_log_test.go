package librarian

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"

	"github.com/sopranoworks/shoka/pkg/librarian/chatleak"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// fixedAnswerClient is a fake llm.Client whose reply is always the same final
// text answer (no tool_use), so runLoop ends after one round-trip and Ask runs
// its strip + WARN path on exactly that text.
type fixedAnswerClient struct{ text string }

func (c fixedAnswerClient) CreateMessage(context.Context, llm.CreateMessageParams) (llm.Message, error) {
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.Block{{Type: llm.BlockText, Text: c.text}}}, nil
}

// stripLogCase pairs a leak input that isolates ONE strip pattern with the
// diagnostic name that pattern must report.
type stripLogCase struct {
	name    string
	in      string
	pattern string // expected value of the WARN's "patterns" attribute
}

// perPatternCases exercises each of the five strip patterns individually: four
// harmonyArtifactRes forms plus the trailing controlTokenRe sweep. Each input is
// crafted so exactly one pattern fires, so the reported name is unambiguous.
var perPatternCases = []stripLogCase{
	{"angle-channel", "Answer. <|start|>assistant<|channel|>commentary to=functions.read<|constrain|>json", "angle-channel"},
	{"bracket-routing", `Answer 【commentary to=functions.read <|message|>{"x":1}】`, "bracket-routing"},
	{"bracket-func", "Answer 【functions.search】", "bracket-func"},
	{"bare-routing", `Answer to=functions.read json {"x":1}`, "bare-routing"},
	{"control-token", "Answer <|end|>", "control-token"},
}

// TestStripModelArtifactsReport_PerPattern pins that the per-pattern accounting is
// accurate: each isolating input yields exactly one removal, attributed to the
// expected pattern, with the leaked substring captured — and a clean answer yields
// no removals at all (so Ask logs nothing).
func TestStripModelArtifactsReport_PerPattern(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestStripModelArtifactsReport_PerPattern")()
	for _, tc := range perPatternCases {
		t.Run(tc.name, func(t *testing.T) {
			_, removals := chatleak.In(tc.in).Strip()
			if len(removals) != 1 {
				t.Fatalf("removals = %+v, want exactly 1 (pattern %q)", removals, tc.pattern)
			}
			if removals[0].Pattern != tc.pattern {
				t.Errorf("pattern = %q, want %q", removals[0].Pattern, tc.pattern)
			}
			if len(removals[0].Removed) == 0 || strings.TrimSpace(removals[0].Removed[0]) == "" {
				t.Errorf("removed substrings = %q, want the leaked text captured", removals[0].Removed)
			}
		})
	}

	t.Run("clean answer yields no removals", func(t *testing.T) {
		_, removals := chatleak.In("The build tool was added on July 3, 2026.").Strip()
		if len(removals) != 0 {
			t.Errorf("clean answer removals = %+v, want none", removals)
		}
	})
}

// captureWarns runs Ask over a fake client returning answerText, capturing slog
// records at WARN+, and returns the decoded records whose msg marks a strip.
func captureWarns(t *testing.T, answerText string) []map[string]any {
	t.Helper()
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	lib := New(fixedAnswerClient{text: answerText}, 4).WithLogger(logger)

	if _, err := lib.Ask(context.Background(), Request{Question: "q", Root: t.TempDir()}); err != nil {
		t.Fatalf("Ask: %v", err)
	}

	var warns []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if line == "" {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("decode log line %q: %v", line, err)
		}
		if msg, _ := rec["msg"].(string); strings.Contains(msg, "stripped model artifacts from answer") {
			warns = append(warns, rec)
		}
	}
	return warns
}

// TestAsk_WarnsPerPattern is the standing-requirement gate (commit 767f614): every
// pattern that removes content from the caller-facing answer must emit a WARN, and
// today's WARN must name WHICH pattern fired. It drives the real Ask logging path
// for each of the five patterns and asserts exactly one strip WARN naming it.
func TestAsk_WarnsPerPattern(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAsk_WarnsPerPattern")()
	for _, tc := range perPatternCases {
		t.Run(tc.name, func(t *testing.T) {
			warns := captureWarns(t, tc.in)
			if len(warns) != 1 {
				t.Fatalf("got %d strip WARNs, want exactly 1 (input %q)", len(warns), tc.in)
			}
			w := warns[0]
			if lvl, _ := w["level"].(string); lvl != "WARN" {
				t.Errorf("level = %q, want WARN", lvl)
			}
			if got, _ := w["patterns"].(string); got != tc.pattern {
				t.Errorf("patterns = %q, want %q", got, tc.pattern)
			}
			// removed_count is JSON, so it decodes as float64; must be >= 1.
			if n, _ := w["removed_count"].(float64); n < 1 {
				t.Errorf("removed_count = %v, want >= 1", w["removed_count"])
			}
			if p, _ := w["removed_preview"].(string); strings.TrimSpace(p) == "" {
				t.Errorf("removed_preview = %q, want the leaked text previewed", p)
			}
		})
	}

	t.Run("clean answer logs no strip WARN", func(t *testing.T) {
		warns := captureWarns(t, "The build tool was added on July 3, 2026.")
		if len(warns) != 0 {
			t.Errorf("clean answer produced %d strip WARNs, want 0: %+v", len(warns), warns)
		}
	})
}

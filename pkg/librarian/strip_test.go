package librarian

import (
	"testing"

	"github.com/sopranoworks/shoka/pkg/librarian/chatleak"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// TestStripModelArtifacts covers the gpt-oss harmony/control-token leaks that
// different serving backends emit in different delimiter forms — ollama's CJK
// 【…】, llama.cpp/LM Studio's raw <|channel|>… angle-bracket tokens, and an older
// [ … ] square-bracket capture — plus the bare to=functions routing form. It also
// pins that legitimate 【path】 / 【N†Lx-Ly】 citations and ordinary prose using the
// word "commentary" are preserved (never over-stripped).
//
// The strip runs unconditionally against EVERY provider/model's output (Claude,
// Gemini, and any ollama-hosted non-harmony model — not just gpt-oss), so the
// preservation cases below deliberately include bracketed prose that a
// non-gpt-oss model can legitimately produce over a docs corpus —
// "[analysis of the tradeoffs]", a markdown reference link "[commentary]" — to
// prove the patterns anchor on prose-impossible harmony syntax (to=functions /
// <|…|>), not on the ordinary English words "commentary" / "analysis".
func TestStripModelArtifacts(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestStripModelArtifacts")()
	cases := []struct {
		name string
		in   string
		want string
	}{
		// --- leaks that must be removed ---
		{
			name: "cjk commentary tool-call leak (ollama form)",
			in:   `The tool was added on July 3, 2026【commentary to=functions.read <|constrain|>json<|message|>{"limit":200,"offset":0}】`,
			want: "The tool was added on July 3, 2026",
		},
		{
			name: "cjk unterminated commentary leak (runs to end)",
			in:   `Added on July 3, 2026【commentary to=functions.read <|constrain|>json<|message|>{"limit":200,"offset":0,`,
			want: "Added on July 3, 2026",
		},
		{
			name: "cjk bare functions.search reference",
			in:   `Added on July 3, 2026【functions.search】.`,
			want: "Added on July 3, 2026.",
		},
		{
			name: "angle-bracket commentary leak (llama.cpp / LM Studio 2026-07-06 form)",
			in:   `The answer is July 3, 2026 <|start|>assistant<|channel|>commentary to=functions.read<|constrain|>json<|message|>{"path":"file2.md"}`,
			want: "The answer is July 3, 2026",
		},
		{
			name: "square-bracket commentary leak (2026-07-07 E2E form)",
			in:   `July 3, 2026 [commentary to=functions.search <|constrain|>json<|message|>{"x":1}]`,
			want: "July 3, 2026",
		},
		{
			name: "bare to=functions routing",
			in:   `The date is July 3, 2026 to=functions.read json {"path":"a.md"}`,
			want: "The date is July 3, 2026",
		},
		{
			name: "standalone control token",
			in:   "The answer is 42 <|end|>",
			want: "The answer is 42",
		},
		// --- content that must be preserved ---
		{
			name: "legit path citation preserved",
			in:   "Added on July 3, 2026 【changelog/2026-07-03-fuigo-install.md】",
			want: "Added on July 3, 2026 【changelog/2026-07-03-fuigo-install.md】",
		},
		{
			name: "harmony line citation preserved",
			in:   "Added on July 3, 2026【2†L1-L4】.",
			want: "Added on July 3, 2026【2†L1-L4】.",
		},
		{
			name: "path containing functions.go preserved",
			in:   "See 【src/functions.go】 for details",
			want: "See 【src/functions.go】 for details",
		},
		{
			name: "prose word commentary preserved (no harmony markers)",
			in:   "The commentary in the code explains the design decision.",
			want: "The commentary in the code explains the design decision.",
		},
		{
			// A non-gpt-oss model (e.g. Claude/Gemini/Llama) may legitimately
			// bracket a phrase beginning with "analysis"; without harmony routing
			// syntax it is prose, not a leak, and must survive.
			name: "square-bracket analysis prose preserved (no routing syntax)",
			in:   "The document offers two views: [analysis of the tradeoffs] and raw data.",
			want: "The document offers two views: [analysis of the tradeoffs] and raw data.",
		},
		{
			name: "square-bracket commentary prose preserved (no routing syntax)",
			in:   "It includes [commentary from the author] on each section.",
			want: "It includes [commentary from the author] on each section.",
		},
		{
			name: "markdown reference-style link label preserved",
			in:   "See the [analysis]: https://example.com/report for details.",
			want: "See the [analysis]: https://example.com/report for details.",
		},
		{
			name: "cjk bracket analysis prose preserved (no routing syntax)",
			in:   "The report's 【analysis section】 covers the rollout.",
			want: "The report's 【analysis section】 covers the rollout.",
		},
		{
			name: "clean answer unchanged",
			in:   "The build tool was added on July 3, 2026.",
			want: "The build tool was added on July 3, 2026.",
		},
		// The three qwen3.8-27b reasoning-block fixtures (open.md item BE, 2026-09-12),
		// the same bodies pkg/librarian/chatleak/chatleak_test.go's
		// TestEveryRemovableFormIsAlsoReported already carries for this template: the
		// paired block, the block whose close never arrived, and the orphaned tag.
		{
			name: "qwen reasoning block, paired",
			in:   "The answer.<think>\nWe need answer user: \"Two trains leave at the same time.\"</think>",
			want: "The answer.",
		},
		{
			name: "qwen reasoning block, close never arrived",
			in:   "The answer.<think>\nWe need answer user: the close never arrived",
			want: "The answer.",
		},
		{
			name: "qwen reasoning block, orphaned closing tag",
			in:   "The answer.</think>",
			want: "The answer.",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got, _ := chatleak.In(tc.in).Strip(); got != tc.want {
				t.Errorf("chatleak.In(%q).Strip()\n = %q\nwant %q", tc.in, got, tc.want)
			}
		})
	}
}

package librarian

import "testing"

// TestStripModelArtifacts covers the gpt-oss harmony/control-token leaks that
// different serving backends emit in different delimiter forms — ollama's CJK
// 【…】, llama.cpp/LM Studio's raw <|channel|>… angle-bracket tokens, and an older
// [ … ] square-bracket capture — plus the bare to=functions routing form. It also
// pins that legitimate 【path】 / 【N†Lx-Ly】 citations and ordinary prose using the
// word "commentary" are preserved (never over-stripped).
func TestStripModelArtifacts(t *testing.T) {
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
			name: "clean answer unchanged",
			in:   "The build tool was added on July 3, 2026.",
			want: "The build tool was added on July 3, 2026.",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := stripModelArtifacts(tc.in); got != tc.want {
				t.Errorf("stripModelArtifacts(%q)\n = %q\nwant %q", tc.in, got, tc.want)
			}
		})
	}
}

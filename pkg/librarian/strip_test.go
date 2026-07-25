package librarian

import "testing"

// TestStripModelArtifacts covers the gpt-oss harmony/control-token leaks that
// ollama emits into answer text, and — importantly — that legitimate 【path】
// source citations (which the model also brackets with 【…】) are preserved.
func TestStripModelArtifacts(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "terminated commentary tool-call leak",
			in:   `The tool was added on July 3, 2026【commentary to=functions.read <|constrain|>json<|message|>{"limit":200,"offset":0}】`,
			want: "The tool was added on July 3, 2026",
		},
		{
			name: "unterminated commentary leak (runs to end)",
			in:   `Added on July 3, 2026【commentary to=functions.read <|constrain|>json<|message|>{"limit":200,"offset":0,`,
			want: "Added on July 3, 2026",
		},
		{
			name: "bare functions.search reference",
			in:   `Added on July 3, 2026【functions.search】.`,
			want: "Added on July 3, 2026.",
		},
		{
			name: "standalone control token",
			in:   "The answer is 42 <|end|>",
			want: "The answer is 42",
		},
		{
			name: "legit path citation preserved",
			in:   "Added on July 3, 2026 【changelog/2026-07-03-fuigo-install.md】",
			want: "Added on July 3, 2026 【changelog/2026-07-03-fuigo-install.md】",
		},
		{
			name: "path containing functions.go preserved",
			in:   "See 【src/functions.go】 for details",
			want: "See 【src/functions.go】 for details",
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

package document

import "testing"

// The parse's own cost, isolated: one NewFileRef per iteration, over the shapes whose
// cost differs. This benchmark is TIP-ONLY — at the campaign's base column NewFileRef
// does not exist, so there is nothing there to compare it against; the cross-column
// numbers come from the scan benchmarks in internal/storage, and this one supplies
// the per-construction arithmetic (what a parse costs, and whether it allocates).
func BenchmarkNewFileRef(b *testing.B) {
	for _, tc := range []struct{ name, path string }{
		// The convention's own form: the leading separated parse matches
		// immediately and the normalized label is built — the allocating path.
		{"dated-leading", "2026-08-15-fileref-carries-the-date.md"},
		// The embedded form: the scan walks the basename to the date, then builds
		// the label.
		{"dated-embedded", "reports/progress/report-2026-07-22-foo.md"},
		// A short dateless name: every form rejects in a handful of byte reads.
		{"dateless-short", "notes.md"},
		// A long dateless name: the embedded scan's worst case, a whole basename
		// walked with nothing to find.
		{"dateless-long", "a-fairly-long-basename-with-no-date-anywhere-in-it-at-all.md"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				f := NewFileRef(tc.path)
				if f.Path() == "" {
					b.Fatal("the constructor lost the path")
				}
			}
		})
	}
}

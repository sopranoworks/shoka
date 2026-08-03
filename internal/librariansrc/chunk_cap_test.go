package librariansrc

import "testing"

// Layer 1's per-document cap (2026-07-31 context budget). Before it, chunkFilter
// kept EVERY chunk above the similarity threshold — ten relevant sections kept all
// ten — so it improved which material was chosen and bounded nothing.

func capChunk(line int, body string, sim float64) scored {
	return scored{ch: chunk{content: body, startLine: line, endLine: line + 1}, sim: sim}
}

func TestApplyChunkCap(t *testing.T) {
	// Three 100-char chunks; the most relevant is LAST in document order, which is
	// what makes the selection order observable.
	in := []scored{
		capChunk(0, str(100, 'a'), 0.40),
		capChunk(10, str(100, 'b'), 0.90),
		capChunk(20, str(100, 'c'), 0.60),
	}

	t.Run("uncapped keeps everything, in document order", func(t *testing.T) {
		got, dropped := applyChunkCap(in, 0)
		if len(got) != 3 || dropped != 0 {
			t.Fatalf("got %d chunks, %d dropped; want 3, 0 — maxChars<=0 is the historical behaviour",
				len(got), dropped)
		}
		if got[0].startLine != 0 || got[2].startLine != 20 {
			t.Errorf("document order not preserved: %d,%d,%d",
				got[0].startLine, got[1].startLine, got[2].startLine)
		}
	})

	t.Run("the cap keeps the most relevant, not the earliest", func(t *testing.T) {
		got, dropped := applyChunkCap(in, 210) // room for two
		if len(got) != 2 || dropped != 1 {
			t.Fatalf("got %d chunks, %d dropped; want 2, 1", len(got), dropped)
		}
		// 0.90 and 0.60 survive; the 0.40 chunk at line 0 is the one dropped.
		if got[0].startLine != 10 || got[1].startLine != 20 {
			t.Errorf("kept lines %d,%d; want 10,20 — selection must be by similarity",
				got[0].startLine, got[1].startLine)
		}
	})

	t.Run("survivors are restored to document order", func(t *testing.T) {
		got, _ := applyChunkCap(in, 210)
		if got[0].startLine >= got[1].startLine {
			t.Errorf("kept out of document order (%d then %d) — a digest assembled out of "+
				"order reads as non-sequitur", got[0].startLine, got[1].startLine)
		}
	})

	t.Run("a single chunk larger than the cap is still admitted", func(t *testing.T) {
		big := []scored{capChunk(0, str(5000, 'x'), 0.8)}
		got, dropped := applyChunkCap(big, 100)
		if len(got) != 1 || dropped != 0 {
			t.Fatalf("got %d chunks, %d dropped; want 1, 0 — returning nothing would lose "+
				"the document entirely; the admission point truncates what it cannot fit",
				len(got), dropped)
		}
	})
}

func str(n int, c byte) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = c
	}
	return string(b)
}

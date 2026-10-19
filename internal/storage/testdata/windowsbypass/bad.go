// Package windowsbypass is the fixture TestNothingOutsideTheStoreWalksAChunksWindows
// points its own scanner at: one case per rule, written the way somebody would plausibly
// write it. The go tool ignores testdata, so it never reaches a build.
package windowsbypass

// walksTheWindows takes the maximum itself — the loop the chunk exists to own.
func walksTheWindows(c Chunk, q *EvaluationVector) float64 {
	best := 0.0
	c.EachWindow(func(w Window) {
		if sim, err := Cosine(q, w.Vec); err == nil && sim > best {
			best = sim
		}
	})
	return best
}

// comparesAQuestionToAChunk scores a chunk against a question by ONE of its vectors —
// the representative some earlier question chose, or the first — instead of asking it.
func comparesAQuestionToAChunk(q Query, c Chunk) (float64, error) {
	return document.Cosine(q, c)
}

// Package vecwrite is a DELIBERATELY BAD fixture for TestVectorsAreNeverWritten's
// self-test. It never builds and is never imported: the go tool ignores testdata.
//
// Every function here writes a chunk vector in a way the rule must catch, plus one
// that only reads and must NOT be caught — because a rule that flags everything
// catches nothing.
package vecwrite

type ChunkVec struct {
	Ordinal int
	Vector  []float64
}

// replacesAVector swaps a chunk's embedding for another. Since ranking.Add takes the
// caller's slice without copying, this would reach every candidate set already
// holding it.
func replacesAVector(c *ChunkVec, v []float64) {
	c.Vector = v
}

// writesAVectorElement is the same hazard one component at a time.
func writesAVectorElement(c *ChunkVec, i int, x float64) {
	c.Vector[i] = x
}

// normalisesInPlace is the plausible one — the change somebody makes meaning well,
// having decided a unit vector would be tidier. Normalising must produce a NEW
// vector; done in place it rewrites history for every set that already read this one.
func normalisesInPlace(c *ChunkVec) {
	var n float64
	for _, x := range c.Vector {
		n += x * x
	}
	for i := range c.Vector {
		c.Vector[i] = c.Vector[i] / n
	}
}

// decodeChunkLookalike carries the one permitted NAME in a file that is not the one
// permitted file. The exemption is a (function, file) pair precisely so a lookalike
// cannot inherit it by being called the right thing.
func decodeChunkLookalike(v []byte) ChunkVec {
	c := ChunkVec{}
	c.Vector = make([]float64, len(v))
	return c
}

// readsAVector is the legitimate shape and must not be flagged: every operation in
// the ranking path reads vectors, and that is the whole reason sharing them is worth
// anything.
func readsAVector(a, b ChunkVec) float64 {
	var dot float64
	for i := range a.Vector {
		dot += a.Vector[i] * b.Vector[i]
	}
	return dot
}

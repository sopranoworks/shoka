// Package bypass is a DELIBERATELY BAD fixture for TestAddIsTheOnlyWayIn's
// self-test. It never builds and is never imported: the go tool ignores testdata
// entirely, so nothing here reaches a compiler.
//
// Every function below is one of the bypasses the anchor exists to catch, written
// the way somebody would plausibly write it while meaning well. The self-test scans
// this directory and fails if any of them slips through — because a rule whose
// detector has quietly stopped working looks exactly like a rule that is passing.
package bypass

type candidate struct {
	key       string
	relevance float64
	vector    []float64
}

type VectorSearchCandidates struct {
	dims  int
	seen  map[string]struct{}
	items []candidate
}

// r1FillsASetLiteral assembles a set past both writers. The zero value
// VectorSearchCandidates{} is fine and must stay fine; this is not the zero value.
func r1FillsASetLiteral(items []candidate) VectorSearchCandidates {
	return VectorSearchCandidates{items: items, dims: 3}
}

// r2ConstructsACandidate is the shape that matters most: a helper that makes a
// candidate out of data nothing validated. It does not even have to reach items to
// be a way in.
func r2ConstructsACandidate(key string, vec []float64) candidate {
	return candidate{key: key, relevance: 1, vector: vec}
}

// r3WritesItems is the original bypass shape — a helper that appends to the ranking
// without going through either permitted writer.
func r3WritesItems(c *VectorSearchCandidates, extra []candidate) {
	c.items = append(c.items, extra...)
}

// r3WritesBookkeeping widens the set's own description of itself.
func r3WritesBookkeeping(c *VectorSearchCandidates, n int) {
	c.dims = n
	c.seen = make(map[string]struct{})
}

// r4WritesAVector replaces an admitted vector. Sets derived through fromAdmitted
// share backing arrays, so this would reach through every set derived from this one.
func r4WritesAVector(c *VectorSearchCandidates, vec []float64) {
	c.items[0].vector = vec
}

// r4WritesAVectorElement is the same hazard one level down, and the reason the rule
// looks at indexed writes as well as whole-field ones.
func r4WritesAVectorElement(c *candidate, i int, v float64) {
	c.vector[i] = v
}

// zeroValueIsFine exists so the fixture also proves the rule is not simply
// flagging everything: this is the legitimate construction and must NOT be flagged.
func zeroValueIsFine() VectorSearchCandidates {
	return VectorSearchCandidates{}
}

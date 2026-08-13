// Package bypass is a DELIBERATELY BAD fixture for TestAddIsTheOnlyWayIn's
// self-test. It never builds and is never imported: the go tool ignores testdata
// entirely, so nothing here reaches a compiler.
//
// Every declaration below is one of the bypasses the anchor exists to catch, written
// the way somebody would plausibly write it while meaning well. The self-test scans
// this directory and fails if any of them slips through — because a rule whose
// detector has quietly stopped working looks exactly like a rule that is passing.
//
// Two of them are the shapes the two-type split created, and they are the reason the
// fixture grew: a whole base swapped between the leaves, and a lexical set's items
// handed to the vector re-emitter. Both type-check. Neither writes a vector, fills a
// literal or constructs a candidate, so every rule that existed before the split
// passes them.
package bypass

type FileRef struct{ Path string }

type Candidate struct {
	file      FileRef
	chunk     int
	relevance float64
	vector    []float64
}

type Candidates struct {
	seen  map[string]struct{}
	items []Candidate
}

type VectorSearchCandidates struct {
	base Candidates
	dims int
}

type LexicalSearchCandidates struct {
	base Candidates
}

// r1FillsASetLiteral assembles a set past every writer. The zero value
// VectorSearchCandidates{} is fine and must stay fine; this is not the zero value.
func r1FillsASetLiteral(base Candidates) VectorSearchCandidates {
	return VectorSearchCandidates{base: base, dims: 3}
}

// r1FillsALexicalSetLiteral is the same shape on the other leaf. It matters even
// though the lexical type constrains nothing: a set assembled here is one whose
// uniqueness map and ranking were never agreed with each other, and it is one
// conversion away from the vector side.
func r1FillsALexicalSetLiteral(base Candidates) LexicalSearchCandidates {
	return LexicalSearchCandidates{base: base}
}

// r2ConstructsACandidate is the shape that matters most: a helper that makes a
// candidate out of data nothing validated. It does not even have to reach a ranking
// to be a way in.
func r2ConstructsACandidate(f FileRef, vec []float64) Candidate {
	return Candidate{file: f, relevance: 1, vector: vec}
}

// r2ScoresACandidateItself is the shape CalcRelevanceBetween exists to prevent: a
// vector candidate assembled with a relevance nobody computed from the two vectors.
// It looks harmless — the number is even plausible — and it is how a ranking ends up
// ordered by something no measurement produced.
func r2ScoresACandidateItself(f FileRef, vec []float64) Candidate {
	return Candidate{file: f, relevance: 0.99, vector: vec}
}

// r3WritesItems is the original bypass shape — a helper that appends to the ranking
// without going through the one permitted writer.
func r3WritesItems(c *Candidates, extra []Candidate) {
	c.items = append(c.items, extra...)
}

// r3WritesBookkeeping widens a set's own description of itself.
func r3WritesBookkeeping(c *VectorSearchCandidates, b *Candidates, n int) {
	c.dims = n
	b.seen = make(map[string]struct{})
}

// r3SwapsTheBase is the first bypass the split created. Both leaves hold a
// Candidates, so this type-checks, writes no vector, constructs no candidate and
// fills no literal — and it installs a ranking the vector constraint never saw into
// the type whose entire promise is that it did.
func r3SwapsTheBase(v *VectorSearchCandidates, l LexicalSearchCandidates) {
	v.base = l.base
}

// r4WritesAVector replaces an admitted vector. Sets derived through a re-emission
// share backing arrays, so this would reach through every set derived from this one.
func r4WritesAVector(c *Candidate, vec []float64) {
	c.vector = vec
}

// r4WritesAVectorElement is the same hazard one level down, and the reason the rule
// looks at indexed writes as well as whole-field ones.
func r4WritesAVectorElement(c *Candidate, i int, v float64) {
	c.vector[i] = v
}

// r9WritesTheFile re-points an admitted candidate at another document. Its vector,
// its relevance and its chunk all still say they measured the first one — so the
// ranking now holds a measurement of one file under the name of another, and there is
// nothing in the output to show it happened.
func r9WritesTheFile(c *Candidate, f FileRef) {
	c.file = f
}

// r9WritesTheChunk is the same hazard one level down: the file is right and the part
// of it is wrong, which is the version that survives review because the path looks
// correct everywhere it is printed.
func r9WritesTheChunk(c *Candidate, ord int) {
	c.chunk = ord
}

// r6EmbedsTheBase is the bypass the SHAPE would have created. Embedding promotes
// Candidates.admit into this type, so `x.admit(cd)` compiles and reads exactly like
// a method the type declares — and it appends a candidate without anything having
// applied that type's constraint. Nothing here has to be written wrong; the
// declaration is the bypass.
type r6EmbedsTheBase struct {
	Candidates
	dims int
}

// r7ReEmitsLexicalItems is the second bypass the split created, and the quietest.
// fromAdmitted's parameter is []Candidate, which a lexical set's items satisfy, so
// this produces a VectorSearchCandidates every one of whose members may have a nil
// vector — with no assignment, no literal and no construction for the other rules to
// notice.
func r7ReEmitsLexicalItems(l LexicalSearchCandidates) VectorSearchCandidates {
	return fromAdmitted(l.base.items)
}

// r8ComputesACosine puts vector arithmetic on the type that promises no vectors.
// This is 8cb435c in miniature: once the operation exists, something has to guarantee
// its input, and the only place left to put that guarantee is a gate over a path that
// never needed one.
func (c LexicalSearchCandidates) r8ComputesACosine(v []float64) float64 {
	return cosine(c.base.items[0].vector, v)
}

// lexicalAddIsAllowedToSkipTheVectorRule is the DESIGN, not a bypass, and must NOT be
// flagged: the lexical set constrains nothing, so its Add constructing a candidate
// with no vector at all is the whole point of there being two types.
func (c *LexicalSearchCandidates) Add(f FileRef, relevance float64) error {
	return c.base.admit(Candidate{file: f, relevance: relevance})
}

// zeroValueIsFine exists so the fixture also proves the rule is not simply flagging
// everything: this is the legitimate construction and must NOT be flagged.
func zeroValueIsFine() VectorSearchCandidates {
	return VectorSearchCandidates{}
}

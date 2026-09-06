// Package bypass is a DELIBERATELY BAD fixture for TestAddIsTheOnlyWayIn's
// self-test. It never builds and is never imported: the go tool ignores testdata
// entirely, so nothing here reaches a compiler.
//
// Every declaration below is one of the bypasses the anchor exists to catch, written
// the way somebody would plausibly write it while meaning well. The self-test scans
// this directory and fails if any of them slips through — because a rule whose
// detector has quietly stopped working looks exactly like a rule that is passing.
//
// Two of them are the shapes a set that belongs to a FIELD creates: a ranking
// re-emitted by something that is not one of the path's stages, and the field itself
// rewritten under the candidates it selected. Both type-check. Neither writes a
// vector, fills a governed literal or constructs a candidate.
package bypass

// FileRef mirrors the real type's shape since it grew the parsed basename date: a
// path, the date derived from it, and the discriminant that records a dateless
// basename as an answer. The fields are what the new bypass shapes below write.
// Since fileref-is-a-reference it is held by POINTER — one shared reference per
// file — which opens the write-through shape r9WritesThroughTheSharedFile catches.
type FileRef struct {
	path  string
	date  string
	dated bool
}

type Part struct {
	ordinal int
	line    int
	known   bool
}

// EvaluationVector mirrors pkg/vector's type in name only. In the real package its
// fields are unexported in ANOTHER package, so writing them from ranking does not
// compile — the fixture keeps a local stand-in purely so the rewrite shapes around it
// stay expressible here.
type EvaluationVector struct {
	values []float64
	norm   float64
}

type Span struct {
	StartLine, EndLine, StartByte, EndByte int
}

type Chunk struct {
	file       *FileRef
	part       Part
	byteOffset int
	span       Span
	vec        *EvaluationVector
	windows    []Window
	rep        int
}

// Window mirrors document.Window: one window of a chunk's text and what it embedded to.
type Window struct {
	Offset, Length int
	Vec            *EvaluationVector
}

// Candidate's real shape today is {chunk, relevance}. The fixture keeps a `vector`
// field beside them so the two r4 cases below still exercise R4's STALE-NAME rows —
// the rule keeps governing the old names precisely so a field reintroduced under one
// is caught on arrival.
type Candidate struct {
	chunk     Chunk
	relevance float64
	vector    []float64
}

// field mirrors the real CTX: what a question opens, held by the set the question
// selected. Its members are named by R3 so `c.q.in.seats = 0` — the seat limit
// removed with no trim ever written — is caught.
type field struct {
	phrase   string
	corpus   Corpus
	searchIn int
	mode     int
	limit    int
	seats    int
}

// Corpus mirrors the port. The fixture only needs the name.
type Corpus interface{}

type Q struct {
	in  field
	vec *EvaluationVector
}

type C struct {
	q     Q
	seen  map[string]struct{}
	items []Candidate
}

// r1FillsASetLiteral assembles a set past the gate. The zero value C{} is fine and
// must stay fine; this is not the zero value.
func r1FillsASetLiteral(items []Candidate, q Q) C {
	return C{q: q, items: items}
}

// r1FillsASetLiteralWithBookkeeping is the same shape with the uniqueness map written
// too — a set whose ranking and whose map were never agreed with each other.
func r1FillsASetLiteralWithBookkeeping(items []Candidate, seen map[string]struct{}) C {
	return C{items: items, seen: seen}
}

// r2ConstructsACandidate is the shape that matters most: a helper that makes a
// candidate out of data nothing validated. It does not even have to reach a ranking
// to be a way in.
func r2ConstructsACandidate(ch Chunk, vec []float64) Candidate {
	return Candidate{chunk: ch, relevance: 1, vector: vec}
}

// r2ScoresACandidateItself is the shape CalcRelevanceBetween exists to prevent: a
// vector candidate assembled with a relevance nobody computed from the two vectors.
// It looks harmless — the number is even plausible — and it is how a ranking ends up
// ordered by something no measurement produced.
func r2ScoresACandidateItself(ch Chunk, vec []float64) Candidate {
	return Candidate{chunk: ch, relevance: 0.99, vector: vec}
}

// r3WritesItems is the original bypass shape — a helper that appends to the ranking
// without going through the gate.
func r3WritesItems(c *C, extra []Candidate) {
	c.items = append(c.items, extra...)
}

// r3WritesBookkeeping widens a set's own description of itself.
func r3WritesBookkeeping(b *C) {
	b.seen = make(map[string]struct{})
}

// r3WritesTheField installs another question's field under candidates this one
// selected. It type-checks, writes no vector, constructs no candidate and fills no
// governed literal — and it is exactly the "candidates of two fields meet" that RRF
// refuses, defeated one level down.
func r3WritesTheField(c *C, other Q) {
	c.q = other
}

// r3RemovesTheSeatLimit is the same rule one level further in. No trim is written
// anywhere; the bound simply stops existing, and every later admission succeeds.
func r3RemovesTheSeatLimit(c *C) {
	c.seats = 0
}

// r3WritesTheIdentity rewrites WHICH CORPUS a field is. The port under it is
// untouched, so every retrieval keeps answering from the same project while the
// field claims to be another one — and sameField, which compares this, would let two
// searches' candidates meet.
func r3WritesTheIdentity(c *C, id Identity) {
	c.q.in.id = id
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

// r9WritesTheChunk re-points an admitted candidate at another document, or another
// part of one. Its vector and its relevance still say they measured the first — so the
// ranking now holds a measurement of one thing under the name of another, and there is
// nothing in the output to show it happened.
func r9WritesTheChunk(c *Candidate, ch Chunk) {
	c.chunk = ch
}

// r9WritesTheFile is the same rewrite reaching INSIDE the chunk. It matters because
// the chunk became a type: a rule that governed only the candidate's own field would
// pass this, and it undoes NewChunk's check on a value that has already been admitted.
func r9WritesTheFile(c *Candidate, f *FileRef) {
	c.chunk.file = f
}

// r9WritesThroughTheSharedFile is the shape sharing opens: not re-pointing ONE
// chunk's field but writing through the pointer every chunk of the file holds —
// one assignment relabeling a whole file's candidates at once, with no field of
// any candidate visibly written.
func r9WritesThroughTheSharedFile(c *Candidate, other Candidate) {
	*c.chunk.file = *other.chunk.file
}

// r9WritesThePath is the same rewrite one level further in: the candidate keeps its
// vector, its relevance and its parsed date, and the path all three claim to describe
// is replaced — so the date now belongs to a basename nobody parsed.
func r9WritesThePath(c *Candidate, p string) {
	c.chunk.file.path = p
}

// r9WritesTheDate rewrites the fact the constructor derived: the path is right, the
// vector is right, and the date the ranking will someday order by came from nowhere.
func r9WritesTheDate(c *Candidate, d string) {
	c.chunk.file.date = d
}

// r9ClaimsADate is the FileRef's analogue of r9PromotesAProvisionalChunk: it does not
// change the date, it changes whether the file CLAIMS to have one — a dateless answer
// promoted into a date nobody parsed, with whatever was in the field standing in.
func r9ClaimsADate(c *Candidate) {
	c.chunk.file.dated = true
}

// r10BuildsAFileRef assembles a FileRef past the one place the basename date is
// parsed — which is exactly how one comes to carry a date that does not match its
// path. This is the way in the type's growth opened, and the reason FileRef literals
// joined the governed set.
func r10BuildsAFileRef(p, d string) FileRef {
	return FileRef{path: p, date: d, dated: true}
}

// r10ReturnsTheZeroFileRef manufactures the file-that-names-nothing on a miss.
// NewFileRef("") already spells that value as a constructor call; a literal helper
// would be a second route to it, unparsed.
func r10ReturnsTheZeroFileRef() FileRef {
	return FileRef{}
}

// r9WritesTheOrdinal is the quietest of the three: the document is right and the part
// of it is wrong, which is the version that survives review because the path looks
// correct everywhere it is printed.
func r9WritesTheOrdinal(c *Candidate, ord int) {
	c.chunk.part.ordinal = ord
}

// r9WritesTheOffset moves the position under a measurement that has already been made.
// The file is right, the part is right, and the candidate now points somewhere nothing
// looked.
func r9WritesTheOffset(c *Candidate, at int) {
	c.chunk.byteOffset = at
}

// r9WritesTheWithinPartOffset rewrites where in its part the position is. It is the
// quietest of the family and the one this design has to keep out: that number is the
// chunk's own offset minus the part's start, and a function able to write it can put a
// candidate somewhere its part does not reach while every other field still agrees.
func r9WritesTheWithinPartOffset(c *Candidate, within int) {
	c.chunk.part.offset = within
}

// r9PromotesAProvisionalChunk is the bypass this design creates and the one worth the
// most care: it does not change which document or which part, it changes whether the
// chunk CLAIMS to have been resolved against a partition. A provisional chunk promoted
// this way passes every resolution check in the conversion while naming a part nobody
// read, which is the whole difference the type exists to carry.
func r9PromotesAProvisionalChunk(c *Candidate) {
	c.chunk.part.known = true
}

// r11BuildsAPart claims a partition was in hand without one having been read. The empty
// Part is fine and must stay fine — it is what every provisional chunk holds — but this
// is not the empty one.
func r11BuildsAPart(ordinal, line int) Part {
	return Part{ordinal: ordinal, line: line, known: true}
}

// unknownPartIsFine is the legitimate construction and must NOT be flagged: the zero
// Part is "no partition is known", which is a value, not an omission.
func unknownPartIsFine() Part {
	return Part{}
}

// r10BuildsAChunk assembles a chunk past the one place a chunk is checked to name
// something. It looks like a convenience — the fields are right there — and it is how
// a candidate comes to refer to a part of a document that does not have one.
func r10BuildsAChunk(f *FileRef, p Part, at int) Chunk {
	return Chunk{file: f, part: p, byteOffset: at}
}

// r10ReturnsTheZeroChunk is the shape that reads as careful error handling and is the
// worst of the two: a lookup that returns the ZERO chunk when it finds nothing hands
// back a value naming no document at all, which is precisely what admission refuses.
// Reporting the miss is the caller's job; manufacturing a chunk for it is not.
func r10ReturnsTheZeroChunk(m map[string]Chunk, path string) Chunk {
	if ch, ok := m[path]; ok {
		return ch
	}
	return Chunk{}
}

// r6EmbedsTheBase is the bypass the SHAPE would create. Embedding promotes C.admit
// into this type, so `x.admit(ch, e)` compiles and reads exactly like a method the
// type declares — and it appends a candidate without the gate having decided.
// Nothing here has to be written wrong; the declaration is the bypass.
type r6EmbedsTheBase struct {
	C
	tag int
}

// r7ReEmitsItems is the quietest one. reEmitted takes []Candidate and installs it as
// the ranking, so a helper outside the path's own stages can replace an order and a
// membership with no assignment, no literal and no construction for the other rules
// to notice — including putting back candidates a stage had dropped.
func r7ReEmitsItems(c C, items []Candidate) C {
	return c.reEmitted(items)
}

// zeroValueIsFine exists so the fixture also proves the rule is not simply flagging
// everything: this is the legitimate construction and must NOT be flagged.
func zeroValueIsFine() C {
	return C{}
}

// r10BuildsAQuestion assembles a question past Ask, where the field is opened, the
// corpus resolved and the names validated.
func r10BuildsAQuestion(in field, v *EvaluationVector) Q {
	return Q{in: in, vec: v}
}

// r10ReturnsTheZeroQuestion manufactures the question of no corpus — the miss-case
// helper every derivation then has to refuse.
func r10ReturnsTheZeroQuestion() Q {
	return Q{}
}

// r4SwapsTheVec is the rewrite that survived the layer moving down: the candidate
// keeps its chunk's name, its part and its relevance, and the vector that relevance
// was computed from is replaced — norm and all, because they travel as one value.
// Nothing downstream can tell: the number still looks computed. (The finer rewrites —
// a component, the norm alone — no longer compile from this package at all, because
// pkg/vector's fields are unexported there; the compiler took those two cases over
// from this rule.)
func r4SwapsTheVec(c *Candidate, e *EvaluationVector) {
	c.chunk.vec = e
}

// r4WritesTheWindows is r4SwapsTheVec on the field that holds the vectors now: the
// candidate keeps its name, its part and its relevance, and the window set the relevance
// was the maximum over is replaced. The number still looks computed.
func r4WritesTheWindows(c *Candidate, ws []Window) {
	c.chunk.windows = ws
}

// r9WritesTheRepresentative chooses, from outside, which window represents the chunk —
// the decision Meets makes where the question meets the chunk, made by a consumer with
// no question in hand. Vector would then return a window the question did not choose,
// and MMR and spread would compare by it.
func r9WritesTheRepresentative(c *Candidate, i int) {
	c.chunk.rep = i
}

// r9WritesTheScores writes what the windows scored from outside Meets — numbers nothing
// measured, under which the excerpt would then grow toward a neighbour no question
// preferred. Meets is the one place a score is computed and the one place it is kept.
func r9WritesTheScores(c *Candidate, s []float64) {
	c.chunk.scores = s
}

// r9WritesTheSpan moves the part's coordinates under a stored measurement. The file,
// the ordinal and the vector all still agree; the span now points the resolution —
// and every byte-containment answer derived from it — at lines nothing measured.
func r9WritesTheSpan(c *Candidate, sp Span) {
	c.chunk.span = sp
}

// r10BuildsAQualifiedZeroChunk is r10ReturnsTheZeroChunk in the spelling the type's
// move to internal/storage/document made possible: from outside that package the
// only literal that compiles is the qualified zero value, and it is the same
// manufactured miss. This case exists to prove typeNameOf resolves `document.Chunk{}`
// to the governed name — without it, moving the type would have narrowed R10 to the
// bare spelling. (The fixture is parsed, never compiled, so the qualifier needs no
// import.)
func r10BuildsAQualifiedZeroChunk(m map[string]document.Chunk, path string) document.Chunk {
	if ch, ok := m[path]; ok {
		return ch
	}
	return document.Chunk{}
}

// Query mirrors document.Query the way Chunk mirrors document.Chunk above: a local
// stand-in so the bypass shapes stay expressible in one fixture file.
type Query struct {
	text string
	vec  *EvaluationVector
}

// r10BuildsAQuery assembles a query past the place "a query asks something" is
// checked — the plausible helper shape: wrap a string, skip the constructor.
func r10BuildsAQuery(text string, v *EvaluationVector) Query {
	return Query{text: text, vec: v}
}

// r10ReturnsTheZeroQuery manufactures the query that asks nothing — the miss-case
// helper that would put the meaningless query-shaped value back in circulation.
func r10ReturnsTheZeroQuery() Query {
	return Query{}
}

// r9WritesTheChunkText rewrites what a candidate SAYS. The document, the part and the
// vector are untouched, so the candidate still claims to have been measured where it
// was, while the words the judge and the answer read are somebody else's.
func r9WritesTheChunkText(c *Candidate, s string) {
	c.chunk.text = s
}

// r9WritesTheText rewrites the question under its embedding: the query now carries
// an answer to something it no longer asks.
func r9WritesTheText(q *Query, s string) {
	q.text = s
}

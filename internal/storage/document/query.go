package document

import (
	"errors"

	"github.com/sopranoworks/shoka/pkg/vector"
)

// ErrEmptyQuery is a query with no text. It is what the ZERO VALUE is: the one
// Query another package can produce without calling NewQuery, and the one the
// constructor refuses — a query that asks nothing names no question.
var ErrEmptyQuery = errors.New("document: query has no text")

// Query is what a caller asks a search with: the question's text, and — once an
// embedder has answered — the vector that text embedded to.
//
// # Why this is a type and not a Chunk
//
// A chunk is what a document was split into; a query is what a caller asks with.
// They have different origins and different fields, and until this type existed a
// query was built as a Chunk with a literal path of "query", a zero Part, a zero
// Span and byte offset 0 — one field meaning something and four meaning nothing.
// What the two genuinely share is one property: either may carry a vector. That
// property has a name (HasVector), and the one comparison consumes it without
// caring which type answers (Cosine), so sharing a type was never needed for
// sharing the comparison.
//
// # Where it lives, and why
//
// On the same grounds Chunk and Cosine live here: the lowest layer every consumer
// reaches, and no lower. The store (internal/storage) asks with it and the search
// path (internal/storage/search) measures against it; the path cannot import
// storage back, and the floor they share is this package. A package below this
// one would be lower than any consumer requires — and it would split the two
// operand types of one comparison across two packages while the comparison and
// its constraint sit in a third. This package's charter widens by exactly one
// noun: the positions documents were split into, and the question asked of them.
// It still imports pkg/vector, pkg/doctime and the standard library, and nothing else.
//
// # What it holds, and why only that
//
//   - the text — the question itself. Every consumer of a query takes it: the
//     substring half, the term half, the embedder, the judge. It is what makes a
//     query a query, and the constructor refuses a Query without it.
//   - the vector — what the text embedded to, or nil while nothing has embedded
//     it. nil is an ORDINARY state (the no-embedding path, an unreachable
//     backend), spelled the same way Chunk spells it: one pointer, judged inside
//     vector.Cosine, checked by no caller.
//
// What is deliberately NOT here:
//
//   - the TERMS the lexical half splits the text into. The tokenizer is a scoring
//     layer's business (lexicalTokens, internal/storage), and this package must
//     not import a layer above it or grow a second tokenizer of its own; a terms
//     field could therefore only be handed in by a caller, and text beside terms
//     somebody else split is two facts that can disagree — the exact shape this
//     vocabulary exists to remove. The repeated splitting the 2026-08-14 reading
//     found is duplication BETWEEN private functions that each take the raw
//     string, and it is theirs to fix by passing what they already hold.
//   - a name, key or id. The old "query" path literal existed only so a log line
//     could say which side failed; a Query in hand IS the query, and a log can
//     print its text. A query is not a candidate, so it has no identity in any
//     ranking and no Key.
//
// # The zero value is not a query
//
// Both fields are unexported and NewQuery is the only way in (the entry anchor's
// rules govern Query literals exactly as they govern Chunk's). The only Query
// another package can build is Query{}, which asks nothing — and which NewQuery
// is the one place to refuse.
type Query struct {
	// text is the question as the caller asked it. It is what every consumer of
	// a query reads, and it is fixed at construction: a query whose text moved
	// under its vector would carry an embedding of something it no longer says.
	text string
	// vec is what the text embedded to, or nil while nothing has embedded it —
	// the same optional-pointer spelling as Chunk.vec, for the same reason: the
	// vector and its norm travel as one value, absence is one state, and the
	// judgement lives inside vector.Cosine.
	vec *vector.EvaluationVector
}

// NewQuery names a question, and what it embedded to when an embedder has
// answered.
//
// It is the ONLY constructor. It refuses an empty text — a query that asks
// nothing names no question, and admitting one would put a meaningless zero
// value back in circulation one field at a time, which is how the "query" path
// literal happened. The vector needs no check here: a *vector.EvaluationVector
// is validated where it comes into existence, and nil is the ordinary "not
// embedded".
//
//	NewQuery("how are drafts persisted", nil)  the no-embedding path's state
//	NewQuery("how are drafts persisted", v)    the same question, embedded
func NewQuery(text string, vec *vector.EvaluationVector) (Query, error) {
	if text == "" {
		return Query{}, ErrEmptyQuery
	}
	return Query{text: text, vec: vec}, nil
}

// Text is the question as the caller asked it.
func (q Query) Text() string { return q.text }

// Vector is what this query's text embedded to, or nil while nothing has — the
// method that satisfies HasVector, so a query stands on either side of Cosine
// exactly as a chunk does, boxing nothing.
func (q Query) Vector() *vector.EvaluationVector { return q.vec }

package search

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/sopranoworks/shoka/pkg/vector"
)

// The hypothetical judge: the way a deployment ranks when it has no ranking service.
//
// A chat model writes the answer the question WOULD have, as though it were an excerpt
// from the documents being searched; that answer is embedded once; and the candidates are
// ordered by the cosine between it and the vector the index already measured for each of
// them. It needs no fifth vendor, no server of the operator's and no credential the
// deployment does not already hold — only the chat model and the embedder it is already
// configured with.
//
// # Why it is here and not beside the four ranking providers
//
// Because it is not a client of anything that ranks. The four are: they send text to a
// service and read numbers back, which is a role client's work and is why they live with
// the chat and embedding clients (pkg/librarian/llm). This is a scoring rule over the
// candidates the derivation has already measured, which happens to use a chat model and
// an embedder as tools — so it lives where the candidates are, and reaches the two tools
// through the interfaces below, declared here because this is where they are used.
//
// The dependency runs derivation → clients and never the reverse. Putting this in the
// client package would have inverted that for one provider, and a consumer wanting a chat
// client would have acquired the whole derivation with it.
//
// # What it does NOT do
//
// It does not embed a passage. The vectors are in the set — a candidate holds a chunk, a
// chunk holds the vector the index measured for the part it names — and re-embedding them
// would pay, per ranking, for work the index did when the documents were written. It is
// also what keeps every number in one verdict the same KIND of number: a cosine between
// the hypothetical and a vector the index measured, all from one model, over spans chosen
// the same way. A candidate the index has not measured is scored by nothing at all rather
// than by a freshly embedded substitute, which would put a second basis in one ranking.
//
// This makes no claim about how WELL it ranks. What it establishes is that a deployment
// with a chat model and an embedder can rank at all.

// Writer writes the hypothetical answer: one call, a system prompt and the question, and
// the model's text back.
//
// It is deliberately narrower than a chat client — no tools, no message list, no
// conversation. What this judge needs is a completion, and a seam that offered more would
// be a seam a later edit could hold a conversation through. Shoka satisfies it with an
// adapter over its own chat client (internal/libconfig), so the request goes through the
// chat role's pool like every other chat request.
type Writer interface {
	Write(ctx context.Context, system, question string) (string, error)
}

// Embedding embeds one text. It is llm.Embedder's shape, named here because this is where
// it is used, and what Shoka satisfies it with is THE EMBEDDER THE INDEX WAS BUILT WITH —
// which is not a convenience: the score is a cosine between this vector and one the index
// measured, and a cosine between two models' vectors is not a number.
type Embedding interface {
	Embed(ctx context.Context, text string) (*vector.EvaluationVector, error)
}

// hypotheticalPrompt is what the writer is asked for.
//
// It is written in terms of THE QUESTION and nothing else: no corpus, no document kind, no
// vocabulary, no example, and nothing from any corpus this repository holds. A prompt
// tuned against a corpus would be a measurement written into the product.
//
// "A short paragraph" is the only bound available — the seam has no token limit to set —
// and the ranking's own request ceiling is the backstop, since the whole ranking waits on
// this one generation.
const hypotheticalPrompt = `You are writing a passage for a search system. Given a question, write the passage that would answer it, as though it were an excerpt from the documents being searched. Write only that passage: no preamble, no restatement of the question, no apology, no note about what you do or do not know. Write in the language the question is asked in. Keep it to a short paragraph.`

// ErrNothingMeasured is a set in which no candidate carries a vector — an unbuilt or
// partial vector index, in a search whose other half found the documents anyway. There is
// nothing here for this judge to rank, and saying so is honest: the ranking degrades, the
// caller's order stands, and the degrade is counted.
//
// It is checked BEFORE the writer is asked, so a set this judge cannot rank costs no
// generation.
var ErrNothingMeasured = errors.New("search: no candidate carries a vector the index measured")

// ErrNoHypothetical is a writer that answered with nothing — no text, or whitespace.
//
// It is an error rather than a fallback, and the fallback that is not taken is worth
// naming: embedding the QUESTION instead would order the candidates by their cosine to the
// question, which is the number the meaning retrieval already produced and the fusion
// already used. That is not a ranking; it is the order the set already had, reported as a
// verdict.
var ErrNoHypothetical = errors.New("search: the writer returned no hypothetical answer")

// Hypothetical is the judge that ranks with the deployment's own models. Both tools are
// required: a judge missing one of them could not rank anything, so it is refused here
// rather than at the first search.
func Hypothetical(w Writer, e Embedding) (Judge, error) {
	if w == nil {
		return nil, errors.New("search: the hypothetical judge needs a writer")
	}
	if e == nil {
		return nil, errors.New("search: the hypothetical judge needs an embedder")
	}
	return hypothetical{write: w, embed: e}, nil
}

type hypothetical struct {
	write Writer
	embed Embedding
}

// Rank writes the hypothetical answer, embeds it once, and scores every candidate the
// index has measured against it.
//
// Every unhappy path is an error, and the stage's rule then keeps the caller's order: a
// set with nothing measured, a writer that will not answer or answers with nothing, an
// embedder that will not answer, and a vector that cannot be compared with the index's —
// which means the hypothetical was embedded by a different model from the one the index
// was built with, so every score would be meaningless and the whole ranking is refused
// rather than partially reported.
func (h hypothetical) Rank(ctx context.Context, phrase string, cs []Candidate) ([]Score, error) {
	measured := 0
	for _, it := range cs {
		if it.chunk.Vector() != nil {
			measured++
		}
	}
	if measured == 0 {
		return nil, ErrNothingMeasured
	}

	answer, err := h.write.Write(ctx, hypotheticalPrompt, phrase)
	if err != nil {
		return nil, fmt.Errorf("search: the hypothetical answer: %w", err)
	}
	if strings.TrimSpace(answer) == "" {
		return nil, ErrNoHypothetical
	}
	hv, err := h.embed.Embed(ctx, answer)
	if err != nil {
		return nil, fmt.Errorf("search: embedding the hypothetical answer: %w", err)
	}

	scores := make([]Score, 0, measured)
	for i, it := range cs {
		cv := it.chunk.Vector()
		if cv == nil {
			// Not scored, and not scored ZERO: the stage leaves an unscored
			// candidate exactly where the fusion put it.
			continue
		}
		sim, cerr := vector.Cosine(hv, cv)
		if cerr != nil {
			return nil, fmt.Errorf("search: the hypothetical answer cannot be compared with the index's vectors: %w", cerr)
		}
		scores = append(scores, Score{At: i, Value: sim})
	}
	return scores, nil
}

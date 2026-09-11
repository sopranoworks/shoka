package llm

import (
	"context"
	"errors"
	"strings"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/openai/openai-go/v3"
	"google.golang.org/genai"
)

// Asking an embedding endpoint what it will take, BEFORE anything is chunked (2026-09-02).
//
// # What this replaces
//
// The request width (until 2026-09-06 the chunk-size bound) had two branches: one official model family got its published
// limit, and every other endpoint in the world got one constant. The configured backend is
// "everything else", and on 2026-09-02 a 113-document project failed to index against it
// because that constant was four times what the endpoint would take (`61c5a1c1` §5.1).
//
// `61c5a1c1` added a correction — a file the endpoint refuses is re-split at a bound its
// refusal gave — and left the first guess a vendor constant. **A guess that is corrected is
// still a guess**, and it costs a refused request per file on every backend that is not
// that one family. So the limit is asked for, and the correction stays for what asking
// cannot settle.
//
// # The endpoint is asked the way it can answer
//
// There is no single place an embedding endpoint states its input limit, so there is a
// ladder, and every rung is something the endpoint said rather than something a table said
// about it:
//
//   - its METADATA, read by field name — the same walk the chat window already uses
//     (window.go), which reads names rather than detecting providers, so a proxy or an
//     unfamiliar server is read correctly or not at all;
//   - a PROBE — one embedding request, of the size the caller is about to chunk at. Its
//     refusal names the endpoint's own context (`InputLimitFrom`), and its acceptance is
//     the endpoint demonstrating that this size is one it takes.
//
// A published-name table still exists for a managed API, where the name IS a stable
// identifier, and it is applied by the caller (internal/storage, where the host set that
// decides "managed" already lives) between those two rungs. Neither it nor the fallback is
// reached while the endpoint itself has answered.
//
// # What the probe is a probe OF, and what it does not establish
//
// It is a probe of THE BOUND. Not of an arbitrary size somebody picked: the caller says
// what it intends to send, and the endpoint answers about that. A refusal is worth more
// than an acceptance — it states a token limit, which is the endpoint's own property and
// does not vary with the material — but an acceptance is worth exactly what it says: this
// size was taken.
//
// It does NOT establish a bytes-per-token ratio, and it is not used for one. A refusal
// does carry a token count for a text of known length, so a ratio can be computed; it is
// **that text's** ratio. The spread measured on real material — 1.40 to 4.80 over 124
// chunks (`61c5a1c1` §1.3) — was measured against ONE tokenizer on ONE endpoint, so what
// it documents is a property of the MATERIAL, and no number attached to an endpoint can
// absorb it. Worse, it would err the unsafe way: probe text is prose-like and tokenizes
// sparsely, so a bound derived from its ratio is larger than one derived from the
// conservative constant, and the documents it then refuses are the dense ones — which is
// the failure being fixed. The limit is asked for because it belongs to the endpoint; the
// ratio stays a conservative first guess because it belongs to the material, and the
// material is not known until it is chunked. That is the division of labour between this
// and the per-file narrowing in internal/storage, and it is why both exist.

// Where an input capacity came from. The three that coincide with a context window's
// sources ARE those constants rather than copies of their spellings, so the two ladders
// cannot drift into disagreeing about what "api" means.
const (
	// InputSourceConfig is the operator stating it in configuration. It outranks
	// everything, including the endpoint: an operator who has set it knows something
	// the endpoint is not saying.
	InputSourceConfig = "config"
	// InputSourceAPI is the endpoint's own metadata stating it.
	InputSourceAPI = WindowSourceAPI
	// InputSourceTable is a published-name lookup, valid only where the model name is a
	// stable identifier — a managed API.
	InputSourceTable = WindowSourceTable
	// InputSourceRefusal is a probe the endpoint refused, naming its own context.
	InputSourceRefusal = "refusal"
	// InputSourceRemembered is a limit THIS endpoint stated in a refusal of real work,
	// kept and asked again the next time a bound is derived. It is the same kind of
	// fact as InputSourceRefusal — the endpoint's own context, in its own words — and
	// it is spelled differently only so that a bound can be diagnosed: `refusal` means
	// the endpoint was asked just now, `remembered` means it was asked once and has
	// not been asked since.
	InputSourceRemembered = "remembered"
	// InputSourceAccepted is a probe the endpoint took. It states a SIZE that works,
	// not a limit: the endpoint may well take more.
	InputSourceAccepted = "accepted"
	// InputSourceFallback is "nothing answered".
	InputSourceFallback = WindowSourceFallback
	// InputSourceNone is what an asker reports when it established nothing. The caller
	// decides what to do about it; this reports no number rather than a guessed one.
	InputSourceNone = "none"
)

// InputCapacity is what was established about an embedding endpoint's input limit, in
// whichever of the two units the endpoint actually answered in.
//
// The two are not interchangeable and neither is derived from the other here, because
// converting between them needs a bytes-per-token ratio and this package has none to
// offer — see the file comment. Exactly one of them is set, or neither.
type InputCapacity struct {
	// Tokens is the endpoint's stated limit. It is the endpoint's own property and does
	// not vary with what is sent.
	Tokens int
	// Bytes is an input size the endpoint DEMONSTRABLY accepted. It is a lower bound on
	// what it will take, established by it taking it.
	Bytes int
	// Source is which rung answered — one of the InputSource constants.
	Source string
}

// Stated reports whether anything at all was established.
func (c InputCapacity) Stated() bool { return c.Tokens > 0 || c.Bytes > 0 }

// InputCapacityAsker is an OPTIONAL capability an Embedder may offer: an endpoint behind
// it that can be asked what it will take.
//
// It is optional for the reason BatchEmbedder is — the caller type-asserts, and an
// Embedder without it still works. That is not a convenience here, it is the design: a
// stand-in embedder in a test has no endpoint, nothing to ask, and must not be sent a
// probe request it would have to pretend to answer. What NewEmbedder returns implements
// this; nothing else does.
//
// The two methods are separate because they cost different things and the caller ranks
// something between them. StatedInputCapacity spends metadata GETs; ProbeInputCapacity
// spends an embedding request, and a caller with a published name for a managed API
// should not spend one.
type InputCapacityAsker interface {
	Embedder
	// StatedInputCapacity asks what the endpoint says about ITSELF, without sending it
	// anything to embed. Source is InputSourceNone when it says nothing, which is the
	// ordinary answer for a local runtime and for hosted OpenAI alike.
	StatedInputCapacity(ctx context.Context) InputCapacity
	// ProbeInputCapacity sends embedding requests of probeBytes and, while the endpoint
	// refuses without saying why, of half that again — up to inputProbeAttempts times.
	// It returns what the endpoint stated or demonstrated, or InputSourceNone.
	ProbeInputCapacity(ctx context.Context, probeBytes int) InputCapacity
}

// inputCapacityStater is the provider embedder's half: what its own surface says. It is
// unexported because a provider embedder is never reached from outside this package —
// NewEmbedder returns it behind the queue, and the queue is what implements the exported
// capability, so that a probe is a request like any other and waits its turn like one.
type inputCapacityStater interface {
	statedInputCapacity(ctx context.Context) InputCapacity
}

// managedEmbedderInputs maps a published embedding-model name to its documented input
// limit, for a managed API where that name is a stable identifier.
//
// This is the former `deriveMaxBytes` vendor branch, and moving it here is the point: it
// was the implementation for one family with every other backend as the fallback, and it
// is now one rung of a ladder that every endpoint climbs, ranked BELOW whatever the
// endpoint says about itself. Its standing is exactly that of managedWindows in window.go
// and it is legitimate for exactly the same reason — a managed API's published name
// identifies fixed weights with a documented limit, and a local runtime's tag does not.
//
// 8191 is OpenAI's documented maximum input for the text-embedding-3 family. It is
// documentation, not a measurement: nothing in this repository measured it and nothing
// may.
var managedEmbedderInputs = []struct {
	prefix string
	tokens int
}{
	{"text-embedding-3", 8191},
}

// RestingInputTokens is the RESTING WIDTH: the widest input limit this repository
// documents, read off the published table above rather than restated — so there is no
// second spelling of 8191, and adding a row to the table cannot leave this behind.
//
// It is one value with three uses that used to be a constant pretending to be one
// (storage's `fallbackMaxTokens = 2048`, whose own comment gave its provenance as one
// backend's observed cap): the size the probe ASKS about before anything has answered;
// the bound when nothing answered; and the bound when the embedder cannot be asked at
// all. Why the widest, argued from what an endpoint is: every correction in the design
// descends — the probe halves on a refusal that states nothing, the per-file narrowing
// halves or takes the endpoint's ratio — and nothing ascends. So an overstatement is
// corrected automatically and an understatement never is; asking at the widest
// documented figure costs at most three extra requests, once, at construction, and is
// the only way an endpoint that would take more than a small constant is ever asked to.
//
// It is NOT a claim that any endpoint takes this many tokens, and it is not a
// measurement: nothing in this repository measured it and nothing may.
// reports/progress/2026-09-05-where-the-width-starts.md §1.
func RestingInputTokens() int {
	widest := 0
	for _, e := range managedEmbedderInputs {
		if e.tokens > widest {
			widest = e.tokens
		}
	}
	return widest
}

// ManagedEmbedderInput looks a published embedding-model name up. ok is false when the
// name is unrecognised, and the caller must then ask the endpoint rather than guess.
//
// The caller decides whether the name is entitled to be looked up at all — a table is only
// valid where the name is a stable identifier, and whether THIS endpoint is a managed API
// is not knowable from the name.
func ManagedEmbedderInput(model string) (tokens int, ok bool) {
	m := strings.ToLower(strings.TrimSpace(model))
	for _, e := range managedEmbedderInputs {
		if strings.HasPrefix(m, e.prefix) {
			return e.tokens, true
		}
	}
	return 0, false
}

// inputProbeAttempts bounds how many times one endpoint is asked.
//
// It is not tuned and it is not measured. The FIRST refusal that names a context ends the
// loop exactly, so on a backend that answers structurally this is one request. The
// attempts after the first exist only for a refusal that says nothing usable, where the
// only signal is accept/refuse and the only move is to halve — three halvings reach an
// eighth of the size the caller intended to chunk at, which is below a paragraph. An
// endpoint that refuses that is refusing everything, and that is a failure to state rather
// than a bound to narrow.
const inputProbeAttempts = 4

// probeInputCapacity asks the endpoint by sending it something.
//
// # Adopting a bound only on success is what makes the halving safe
//
// Halving after a refusal that carries no fields ASSUMES the refusal was about size. It is
// an assumption and it is marked as one: a backend broken for some other reason refuses
// identically. What keeps that assumption cheap is that a size is adopted only when a
// probe SUCCEEDS — so an endpoint refusing for a different reason exhausts the attempts,
// establishes nothing, and leaves the caller exactly where it would have been. Being wrong
// costs requests. It never costs a wrong bound.
//
// What is excluded from the halving is what the transport can distinguish STRUCTURALLY:
// no response at all, and the statuses that state a different problem. Nothing is read out
// of a message.
func probeInputCapacity(ctx context.Context, e Embedder, probeBytes int) InputCapacity {
	size := probeBytes
	for attempt := 0; attempt < inputProbeAttempts && size > 0; attempt++ {
		if _, err := e.Embed(ctx, probeText(size)); err != nil {
			// The endpoint stating its own context ends this exactly, and is worth
			// more than any number of acceptances: it is a token limit, which does
			// not vary with what is sent, where an acceptance is a statement about
			// one size of one text.
			if lim := InputLimitFrom(err); lim != nil && lim.MaxTokens > 0 {
				return InputCapacity{Tokens: lim.MaxTokens, Source: InputSourceRefusal}
			}
			if !refusalNarrows(err) {
				return InputCapacity{Source: InputSourceNone}
			}
			size /= 2
			continue
		}
		return InputCapacity{Bytes: size, Source: InputSourceAccepted}
	}
	return InputCapacity{Source: InputSourceNone}
}

// refusalNarrows reports whether a failed embedding request is one a smaller input could
// plausibly succeed at.
//
// It is decided on the response STATUS and on nothing else. A status that names a
// different problem — the key, the model, the rate — is a fact about the configuration and
// not about the size, and asking again with half the text would establish nothing while
// spending another request. No response at all is `never.md`'s *Stopping* rule in this
// small: an endpoint that does not answer is ONE fact.
//
// Every other answered status narrows. That includes statuses nobody here has observed
// (413 from a proxy, 422, a 502) and it is deliberate: the alternative is a list of
// statuses that mean "too large", which would be a guess about servers this project has
// never seen, and getting it wrong there would mean not narrowing where narrowing was the
// answer.
func refusalNarrows(err error) bool {
	switch responseStatus(err) {
	case 0, 401, 403, 404, 429:
		return false
	}
	return true
}

// responseStatus reports the HTTP status a provider answered with, or 0 when no response
// reached the caller — a dial failure, a timeout, a cancellation, or an SDK error raised
// without a round-trip.
//
// It reads the SDK error types' STRUCTURED status field, which is the same read
// health.go's classifier makes, and never .Error() — which dereferences the nil
// Request/Response of a synthetic error — and never the message.
func responseStatus(err error) int {
	if err == nil {
		return 0
	}
	var oerr *openai.Error
	if errors.As(err, &oerr) {
		return oerr.StatusCode
	}
	var aerr *anthropic.Error
	if errors.As(err, &aerr) {
		return aerr.StatusCode
	}
	var gerr genai.APIError
	if errors.As(err, &gerr) {
		return gerr.Code
	}
	return 0
}

// probeFiller is the text a probe is built from, repeated to length.
//
// Nothing about it is calibrated and nothing may be: its own tokenization is not known
// here and does not need to be. A refusal states the ENDPOINT's context, which is a
// property of the endpoint and not of this text; an acceptance states that this many bytes
// were taken, which is true of these bytes whatever they tokenize to. It is ordinary ASCII
// prose because that is the shape an embedding endpoint is built to accept, and a probe
// refused for being strange would answer a question nobody asked.
const probeFiller = "the quick brown fox jumps over the lazy dog. "

// probeText builds a probe of exactly n bytes.
func probeText(n int) string {
	if n <= 0 {
		return ""
	}
	var b strings.Builder
	b.Grow(n)
	for b.Len()+len(probeFiller) <= n {
		b.WriteString(probeFiller)
	}
	for b.Len() < n {
		b.WriteByte('.')
	}
	return b.String()
}

package llm

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"
)

// The ranking role: the third of the librarian's three clients, beside chat (chat.go) and
// embedding (embedding.go). It is what the search path's last stage calls
// (pkg/search, C.rerank, through the search.Judge seam), and this file is the
// ROLE — what every provider has in common — and nothing of any one provider.
//
// # What the role needs, from the path
//
// The stage hands it a query and the passages of the candidates the answer can hold —
// each one a chunk's own text, at most the answer's width of them — and needs one score
// per passage, in passage order, higher meaning more relevant, or an error. The scores
// are compared only with one another inside that one call (a stable sort, then the top
// few promoted), so their scale is nobody's business but the provider's: a logit and a
// probability rank the same set the same way. Any error means "keep the order you had";
// the stage counts the degrade and asks again next time. A ranking runs inside a tool
// call, so it is one job on the ranking pool and it is bounded by the operator's request
// ceiling like every other request. That is the whole of the contract, and every hosted
// ranking service and every self-hosted cross-encoder server meets it the same way: a
// query and a list of documents in, a score per document out, keyed by position or by id.
//
// # What the role is NOT
//
// Until 2026-09-07 this role was pkg/librarian/crossencoder.go: one client, speaking one
// server family's wire (`/v1/rerank`, one pair per request, a verification re-read), with
// a bare http.Client, a five-minute constant, no credential, string statuses and no
// provider selection. Every one of those was an accommodation of one unauthenticated
// cross-encoder on localhost, and the role was defined by it — a deployment that could not
// host such a server could not rank at all. That shape is now ONE provider,
// RankProviderCrossEncoder (rank_crossencoder.go), chosen by configuration, and its wire,
// its one-pair form, its re-read and its pool default of one are carried there and nowhere
// else. The hosted services are providers beside it, each with the credential its vendor
// documents, and a deployment with no inference host of its own selects one of them.
//
// What the role holds for every provider: the pool (one ranking is one job), the passage
// bound (`rerank_input_tokens`, boundPassage), the request ceiling (`request_timeout`,
// rankTransport), typed statuses (RankError), the credential rule (rank_credential.go),
// and no retry of its own — the dispatcher's retry is the only retry
// (progress/2026-09-07-the-dispatcher-retries.md), and nothing in this role's request
// layer re-issues a request.
//
// And one thing more, added 2026-09-08: what "a service that scores a whole list in one
// request" IS (rank_list.go). Three of the four providers are that service, and each
// carried the same middle — the scatter of a reply's (index, score) pairs back into the
// caller's order, the refusal of an index that was not sent or that repeats, the count
// check, and the error wrapping around them. It is written once now; a provider supplies
// its endpoint, its credential, its request body and the reading of its own reply, and
// nothing else.

// Ranker scores passages against a query: one score per passage, in the order the
// passages were given, a higher score being more relevant. It is search.Judge's shape
// (pkg/search/rerank.go), deliberately, because that package cannot import
// this module and an interface named where it is used is the seam that lets one value
// serve both.
//
// What NewRanker returns is also an io.Closer: the owner that replaces a ranker on a
// reload calls Close, after which a ranking still queued through it fails without being
// sent and nothing further is sent through it.
type Ranker interface {
	Rerank(ctx context.Context, query string, passages []string) ([]float64, error)
}

// Ranking provider names accepted by NewRanker. They are the values of
// `librarian.rerank_provider` (internal/config), where an absent key is
// RankProviderSystemOne (since 2026-10-19; before it, RankProviderCrossEncoder, which a
// deployment that runs a /v1/rerank server now names).
const (
	// RankProviderCrossEncoder is a self-hosted cross-encoder server speaking the
	// `/v1/rerank` shape (llama.cpp, TEI, vLLM), addressed by `rerank_url`. See
	// rank_crossencoder.go for what is that server family's and not the role's.
	RankProviderCrossEncoder = "crossencoder"
	// RankProviderVoyage is Voyage AI's hosted reranker, the service Anthropic's own
	// documentation delegates reranking to. See rank_voyage.go.
	RankProviderVoyage = "voyage"
	// RankProviderCohere is Cohere's hosted reranker. See rank_cohere.go.
	RankProviderCohere = "cohere"
	// RankProviderGoogle is Google Cloud's Ranking API (Discovery Engine). See
	// rank_google.go.
	RankProviderGoogle = "google"
	// RankProviderSystemOne is a decision-model server: one request carries the query as
	// the state and the candidates as the options of one choice, and the probabilities
	// are the scores. See rank_systemone.go.
	RankProviderSystemOne = "systemone"
	// The five above are WIRES: request shapes. `librarian.rerank_provider` also takes
	// the three CHAT wire names (RankChatWires), which name the judge that sends no
	// ranking request at all, and this constructor refuses those. There is no fifth
	// ranking name and no name outside these seven: see RankProviders.
)

// RankChatWires are the CHAT wire names `librarian.rerank_provider` also takes —
// ProviderAnthropic, ProviderOpenAI, ProviderGemini, the same three strings
// `librarian.provider` takes and spelled the same way.
//
// # Why a chat wire's name is a judge and can mean nothing else
//
// None of the three publishes a ranking service: Anthropic's own documentation delegates
// reranking to Voyage AI, OpenAI's API has no rerank endpoint, and the Gemini Developer
// API publishes none (Google's ranking service is a Cloud service under a project, whose
// wire name in this module is RankProviderGoogle and whose chat style is spelled
// differently — the two are different words in disjoint sets, so neither can be read as
// the other). So there is no ranking request one of these names could select, and what it
// does select is the judge that needs none: a chat model writes the answer the question
// would have, and the candidates are ordered by the cosine between that answer's embedding
// and the vector the index already measured.
//
// **A NAME IS A WIRE AND NOT A VENDOR**, here and on the ranking side alike. `openai` with
// an address of the operator's selects the OpenAI chat SHAPE spoken by whoever is at that
// address — a gateway, a third party, a local server — and `crossencoder`, `voyage`,
// `cohere`, `google` and `systemone` do the same for their five ranking shapes. That is what makes a
// server of the operator's expressible with no second key: the name says the shape, the
// address says who answers, and given an address the name contributes no endpoint and no
// vendor at all. Until 2026-09-08 this module also took `librarian.rerank_wire` beside the
// name, on the premise that the name was a free word that had to be resolved to a shape;
// the premise was wrong — the name was already the shape — and the key is gone.
//
// Nothing here builds one: they are refused by NewRanker and built where the candidates
// are (internal/libconfig, buildJudge; pkg/search, Hypothetical).
func RankChatWires() []string {
	return []string{ProviderAnthropic, ProviderOpenAI, ProviderGemini}
}

// RanksWithOwnModels reports whether provider names the judge that ranks with the
// deployment's own chat model and embedder rather than a ranking service — which, since
// `self` was removed on 2026-09-08, is exactly the question *is this name a CHAT wire*.
// It is the one reading of that question, so that the places which branch on it —
// NewRanker's refusal, the owner's build, the model a judge is described by — cannot come
// to differ about which names are which.
func RanksWithOwnModels(provider string) bool {
	switch strings.TrimSpace(provider) {
	case ProviderAnthropic, ProviderOpenAI, ProviderGemini:
		return true
	}
	return false
}

// RankProviders is every RANKING WIRE this module speaks, in the order the documentation
// lists them, for a message that has to name them. It is a fact about this module — these
// are the shapes it can send — and NOT a list of the ranking services that exist: every
// one of them is served by vendors and by servers of the operator's alike, because a name
// is a shape and an address says who speaks it.
//
// It is also, since 2026-09-08, the whole of what `librarian.rerank_provider` may be
// besides a chat wire. A name outside these five leaves the request shape undefined —
// there is nothing to send — so it is refused by NewRanker, which is the layer that cannot
// serve it, rather than by any configuration layer above.
func RankProviders() []string {
	return []string{RankProviderCrossEncoder, RankProviderVoyage, RankProviderCohere, RankProviderGoogle, RankProviderSystemOne}
}

// DefaultRankInFlight is how many rankings this process has at the ranking endpoint at
// once when `librarian.rerank_in_flight` does not say. It is the PROVIDER's, not the
// role's, because the argument for it is about what the endpoint does with two rankings
// at once, and that is a property of the endpoint.
//
// For RankProviderCrossEncoder it is one, argued from the server family measured: a
// server that fills one decode from every slot that is processing scores each pair as a
// function of the other slot's presence — four rankings issued at once gave four distinct
// score vectors, none of them the quiet one, and the same four serialised gave one
// (2026-08-11). Two of this process's rankings in flight are two sequences in one ubatch.
// Above one is a claim that the server isolates its slots, which the operator may have
// and this package does not; the verification re-read (rank_crossencoder.go) is what
// tells an operator who raised it that they were wrong.
//
// For RankProviderSystemOne it is one as well, for a different reason: not a measured
// interference but a measurement not taken. A ranking there is one request, so the
// cross-encoder's interleaving of pairs cannot happen, but nothing has been measured of two
// of this process's rankings at the decision endpoint together (the scatter measurement,
// reports/2026-10-17-does-d1s-scatter-matter.md, was of one serial client). One is the
// claim that stays inside what was measured; above one is the operator's, who knows the
// endpoint.
//
// For the hosted providers it is two, by the chat role's argument (DefaultChatInFlight):
// a hosted service scores each request on its own, so the smallest count at which a
// second caller's search is at the service beside a running one is two, and above two is
// a claim about the service's quota that only the operator can make. The measurement
// that argues one for the cross-encoder family was taken against one server family and
// is not carried to services it was never taken against.
//
// Its argument is the wire — `librarian.rerank_provider`, which IS the wire: the argument
// for the number is about what a server of that family does with two rankings at once, and
// a server of that family is what a wire names, wherever it is served.
//
// # What it means since 2026-09-10, and what the cross-encoder's one does to the level
//
// It is a CEILING (LLMConfig.InFlight): the pool runs at a level that starts at one and
// moves within it on what the endpoint does. For the cross-encoder that ceiling is one, so
// floor and ceiling coincide and the level cannot move at all — which is the right answer,
// because the operator's one is already the whole statement and there is nothing for a
// measurement to add to it.
//
// And the UNIT the level moves on is the JOB, which for this provider is a whole ranking:
// N+1 sequential round trips inside one job (rank_crossencoder.go). So a rank pool's
// evidence is N+1 times coarser than a chat pool's — one report per ranking rather than one
// per request. That does not need a second mechanism: the job is what the pool bounds, so
// the job is what its arithmetic is about, and for the hosted providers a job IS one round
// trip, so their level moves on exactly the same unit chat's does. A ranking that is not
// served falls the level once and not N+1 times, which falls out of the unit rather than
// needing a case.
func DefaultRankInFlight(wire string) int {
	if wire == RankProviderCrossEncoder || wire == RankProviderSystemOne {
		return 1
	}
	return 2
}

// rankProvider is what a provider implements: ONE ranking of passages already cut to the
// role's bound, issued however that provider's service takes them. It is unexported, and
// every implementation is unexported, so a provider value exists only behind the pool.
type rankProvider interface {
	rank(ctx context.Context, query string, passages []string) ([]float64, error)
}

// rankingPool is the ranking role's pool: one per process, as wide as the last ranker
// NewRanker built asked for. It is created at the cross-encoder provider's default and
// resized by every NewRanker call to the provider it builds for.
var rankingPool = newPool("ranking", DefaultRankInFlight(RankProviderCrossEncoder))

// NewRanker builds the ranking judge for cfg.Provider BEHIND THE RANKING POOL: every
// ranking the returned value issues is one job that waits its turn, and at most
// cfg.InFlight of this process's rankings (DefaultRankInFlight for the wire when unset)
// are at the endpoint at once. The provider types are unexported and this is their only
// constructor, so there is no way to a ranking endpoint from outside the package around
// the pool.
//
// **cfg.Provider is a free word and cfg.Wire is what is built.** The service is whatever
// the operator stood up and called something; the wire is which of RankProviders' shapes
// it speaks, and an absent cfg.Wire is the provider's own name, which is why the five
// wire names work as provider names with nothing else said. A name whose wire this module
// does not speak is refused HERE — the layer that cannot serve it — and by no
// configuration layer above, which is why an operator's own ranker needs no permission
// from a list to exist. RanksWithOwnModels' names are refused here too, and for the
// opposite reason: they are servable, but not by anything that sends a ranking request.
//
// cfg.BaseURL is `rerank_url`: the whole address for the cross-encoder provider, where it
// is required, and an optional override of the documented endpoint for a hosted one.
// cfg.Model is `rerank_model`, cfg.Project is `rerank_project`, cfg.InputTokens is
// `rerank_input_tokens` and cfg.RequestTimeout is `request_timeout` — the same ceiling
// the chat and embedding roles take, applied to each request the provider issues. A
// provider whose configuration is incomplete is an error here, before anything is
// installed; a provider whose CREDENTIAL is absent is not — the credential is read where
// the SDK-backed roles read theirs, from the environment, and its absence is reported by
// the first ranking as a MissingCredentialError, which the health classifier reads as
// auth_failed.
//
// **Which credential is one rule for every provider** (rank_credential.go): a documented
// vendor endpoint carries that vendor's credential, and an address the operator gave —
// cfg.BaseURL, `rerank_url` — carries the operator's, which may be none. Nothing here
// reads the address to decide; the question is only whether one was given.
//
// What this constructor requires of a configuration is what a SERVICE cannot do without:
// voyage and cohere a model, google a project, crossencoder an address. A Shoka
// deployment is held to more than that — internal/config's validateRerank has the
// operator state the address and the model for every provider — and these are the
// library's own minima, for a caller of this module that is not a configuration file.
func NewRanker(cfg LLMConfig) (Ranker, error) {
	wire := strings.TrimSpace(cfg.Provider)
	if RanksWithOwnModels(wire) {
		return nil, fmt.Errorf("ranking provider %q is not a ranking service: it is a CHAT wire, so it ranks with the deployment's own "+
			"chat model and embedder, and it is built where the candidates are (pkg/search) rather than here", wire)
	}
	var inner rankProvider
	var err error
	switch wire {
	case RankProviderCrossEncoder:
		inner, err = newCrossEncoderRanker(cfg)
	case RankProviderVoyage:
		inner, err = newVoyageRanker(cfg)
	case RankProviderCohere:
		inner, err = newCohereRanker(cfg)
	case RankProviderGoogle:
		inner, err = newGoogleRanker(cfg)
	case RankProviderSystemOne:
		inner, err = newSystemOneRanker(cfg)
	default:
		// The name reached here because no configuration layer refuses a ranking
		// name: whether a shape is servable is this module's business and not the
		// configuration file's. A name outside RankProviders leaves the request shape
		// undefined — there is nothing to send — and the list named is what this
		// module SPEAKS, not what exists.
		return nil, fmt.Errorf("ranking provider %q is not a wire this module speaks (it speaks %s), so there is no request shape to send; "+
			"a ranking server of your own is named by the wire it speaks and addressed by librarian.rerank_url",
			wire, strings.Join(RankProviders(), ", "))
	}
	if err != nil {
		return nil, err
	}
	rankingPool.setConsumers(orDefault(cfg.InFlight, DefaultRankInFlight(wire)))
	rankingPool.builtFor(endpointID(wire, cfg.BaseURL))
	return ranked(wire, inner, rankingPool.door(serviceOf, cfg.RequestTimeout), cfg.InputTokens), nil
}

// queuedRanker is what NewRanker returns: a provider behind a door onto the ranking pool.
// Rerank bounds the passages, submits the whole ranking as one job and resolves it; the
// inner provider is reached by the pool's workers alone.
//
// # Why a ranking is the unit
//
// A ranking is one job, not one job per request the provider makes of it. For a hosted
// provider the two coincide — one request carries the list. For the cross-encoder
// provider they do not: N one-pair requests and a verification re-read, and if the pair
// were the unit two rankings' pairs would interleave on the server's slots and the
// re-read would be separated from the reading it verifies, which is the condition the
// re-read exists to detect. The job is what keeps a ranking together, and it is the
// role's so that no provider has to know.
type queuedRanker struct {
	provider  string
	inner     rankProvider
	door      *door
	maxTokens int
}

// ranked puts a provider behind a door onto the ranking pool.
func ranked(provider string, inner rankProvider, d *door, maxTokens int) Ranker {
	return &queuedRanker{provider: provider, inner: inner, door: d, maxTokens: maxTokens}
}

// Rerank scores every passage and returns the scores in passage order, or an error on
// every unhappy path — never a partial or invented result, because the caller's contract
// is that an error means "keep the ranking you had" and a ranking assembled from some
// real scores and some zeros looks measured and is not.
//
// No passages is no ranking: nothing is submitted, so nothing queues behind whatever the
// pool is holding.
func (r *queuedRanker) Rerank(ctx context.Context, query string, passages []string) ([]float64, error) {
	if len(passages) == 0 {
		return nil, nil
	}
	bounded := make([]string, len(passages))
	for i, p := range passages {
		bounded[i] = boundPassage(p, r.maxTokens)
	}
	h := submit(r.door, ctx, func(ctx context.Context) ([]float64, error) {
		scores, err := r.inner.rank(ctx, query, bounded)
		if err != nil {
			return nil, err
		}
		if len(scores) != len(bounded) {
			return nil, &RankError{Provider: r.provider, StatusCode: http.StatusOK, Problem: fmt.Sprintf("scored %d passages of %d", len(scores), len(bounded))}
		}
		return scores, nil
	})
	return h.Resolve(ctx)
}

// Holding implements Held: whether the ranking endpoint has been measured to have stopped
// serving.
func (r *queuedRanker) Holding() (Failing, bool) { return r.door.holding() }

// Close retires this ranker's door: a ranking still queued through it fails without
// being sent, nothing more is accepted through it, and one in flight finishes. It is the
// io.Closer the configuration owner calls when a reload replaces the judge. The pool and
// every other ranker are unaffected.
func (r *queuedRanker) Close() error {
	r.door.close()
	return nil
}

// boundPassage cuts a passage to the role's limit at a RUNE boundary, or returns it
// unchanged when there is no limit or it already fits. It is the role's and not a
// provider's: `rerank_input_tokens` bounds what Shoka SENDS, whichever service it sends
// it to.
//
// The limit is in TOKENS and the cut is in BYTES, and one number serves both because a
// token spans at least one byte: a passage of at most N bytes is at most N tokens. That
// is the CEILING the embedder's bound uses too (internal/storage/vectorbuild.go), so an
// operator states one kind of number for every role and nothing here multiplies it by a
// bytes-per-token guess. The cut therefore errs SMALL — it sends no more than asked, and
// possibly less — which is the safe direction for a bound whose purpose is to avoid a
// refusal.
//
// A rune boundary for the reason the splitter has one (internal/chunking, linesplit.go,
// TestAnIndivisibleRuneIsNeverCut): half a rune is not text, and an endpoint tokenises
// bytes. Cutting from the HEAD keeps the beginning of the passage, which is where a
// chunk's heading and its topical anchor are.
//
// What it costs when it fires is stated rather than hidden: the judge scores a prefix and
// the tail is not read. That is a worse score than the whole passage would have got, and
// it is better than the alternative — a refusal fails the WHOLE ranking.
func boundPassage(p string, maxTokens int) string {
	if maxTokens <= 0 || len(p) <= maxTokens {
		return p
	}
	end := maxTokens
	for end > 0 && !utf8.RuneStart(p[end]) {
		end--
	}
	return p[:end]
}

// ErrJudgeNotReproducible reports that a cross-encoder server gave two different scores
// for one byte-identical pair within a single ranking. It is a distinct error rather than
// a generic failure because it means something specific: the server is evaluating pairs
// in company — with another caller's requests, since the provider sends one pair at a
// time — and the scores of this ranking were therefore not all measured under the same
// conditions. The remedy is not Shoka's: it is the server's slot configuration. It is
// raised by the cross-encoder provider only (rank_crossencoder.go, verify); a hosted
// service scores a list in one call and has no reading to reproduce.
var ErrJudgeNotReproducible = errors.New("ranking: the cross-encoder did not reproduce its own score")

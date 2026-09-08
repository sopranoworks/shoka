package llm

import (
	"context"
	"fmt"
	"net/http"
	"strings"
)

// A ranking service that scores a WHOLE LIST in one request (2026-09-08).
//
// Three of the four providers are that service — voyage, cohere, google — and until this
// file existed each carried the same middle: send one request, walk the reply's (index,
// score) pairs, refuse an index that was not sent or that arrives twice, refuse a count
// that is not the whole list, and hand back one score per passage in the CALLER's order.
// The scatter loop was eight lines written three times, the range refusal three times,
// the count check three times, and the RankError wrapping around them six.
//
// **Duplication is where a defect lives in one copy.** So the middle is here, once, and
// what a provider supplies is four things and nothing else:
//
//	endpoint()  where it is
//	headers()   what credential it carries (rank_credential.go — one rule for all of them)
//	body()      what its request looks like
//	read()      how its own reply spells the (position, score) pairs
//
// # What is NOT here, and why
//
//   - The cross-encoder provider is not a listService. Its one-pair-per-request form and
//     its verification re-read are a DIFFERENCE — measured, argued from one server
//     family's decode — and they stay on its own side (rank_crossencoder.go). It shares
//     the transport and the credential rule, which it already did.
//   - The `self` judge is not one either. It sends nothing: it reads the vectors the
//     candidates already carry, and it lives where the candidates are.
//   - A field name is not a parameter. `data`, `results` and `records` stay in each
//     service's own reply struct; nobody gets a "results field name" option.
//   - The credential is not one scheme. A bearer from an environment variable and an
//     OAuth token from Application Default Credentials are two different acquisitions;
//     each stays in its provider behind headers().
//
// The role's own parts stay the role's (ranking.go): the pool, the passage bound, the
// empty-set case, and the check over what a provider returned.

// scoredAt is one passage's score, named by the POSITION the service was given it at.
// It is what every list service's reply carries however it spells it — voyage and cohere
// as an `index`, google as a record `id` — and it is the only shape the shared middle
// reads.
type scoredAt struct {
	At    int
	Value float64
}

// listService is what a ranking service that scores a whole list in one request differs
// by, and nothing else.
type listService interface {
	// endpoint is the address one ranking is posted to.
	endpoint() string
	// headers carry this provider's credential, or refuse before any request is made.
	headers(ctx context.Context) (http.Header, error)
	// body is the request for this query over these passages, as the service's own
	// documentation spells it.
	body(query string, passages []string) any
	// read decodes this service's own reply and gives back the pairs it carries, in the
	// order the service listed them — which for all three is descending by score and
	// therefore not the caller's order. Refusing an index is NOT its business: what it
	// may refuse is a reply it cannot read as pairs at all.
	read(raw []byte) ([]scoredAt, error)
}

// listRanker is "a service that scores a list in one request", written once: one request,
// then the pairs back into the caller's order. It is the rankProvider the three list
// services are built as, and their own types are the wire behind it.
type listRanker struct {
	provider string
	svc      listService
	t        *rankTransport
}

// rank issues one ranking: the credential, one request, the service's own reading of its
// reply, and the scatter back into passage order.
func (l *listRanker) rank(ctx context.Context, query string, passages []string) ([]float64, error) {
	h, err := l.svc.headers(ctx)
	if err != nil {
		return nil, err
	}
	raw, err := l.t.send(ctx, l.svc.endpoint(), h, l.svc.body(query, passages))
	if err != nil {
		return nil, err
	}
	pairs, err := l.svc.read(raw)
	if err != nil {
		return nil, err
	}
	return scatter(l.provider, pairs, len(passages))
}

// scatter puts the pairs a service returned back into the caller's order: score i belongs
// to passage i, whatever order the service listed them in.
//
// It refuses rather than repairing, and there are three ways to be refused, all of them
// the same fact — the reply is not a ranking of what was sent:
//
//   - a position that was never sent, or one that arrives twice, so a score would be
//     invented for a passage or two scores would claim one;
//   - fewer or more pairs than passages, which is a service that was asked for the whole
//     list and answered about part of it.
//
// The caller's contract is that any error means "keep the order you had", so a
// half-answer must never become an order: a ranking assembled from some real scores and
// some zeros looks measured and is not.
func scatter(provider string, pairs []scoredAt, count int) ([]float64, error) {
	out := make([]float64, count)
	seen := make([]bool, count)
	for _, p := range pairs {
		if p.At < 0 || p.At >= count || seen[p.At] {
			return nil, &RankError{Provider: provider, StatusCode: http.StatusOK,
				Problem: fmt.Sprintf("index %d out of range or repeated for %d passages", p.At, count)}
		}
		seen[p.At] = true
		out[p.At] = p.Value
	}
	if len(pairs) != count {
		return nil, &RankError{Provider: provider, StatusCode: http.StatusOK,
			Problem: fmt.Sprintf("scored %d passages of %d", len(pairs), count)}
	}
	return out, nil
}

// endpointOr is `rerank_url` or the service's documented address: the key replaces the
// endpoint for every provider, which is what makes a provider a WIRE rather than a place
// — a Voyage-shaped or Cohere-shaped server the operator runs, or a gateway in front of
// the vendor, is the same provider addressed elsewhere.
func endpointOr(configured, documented string) string {
	if u := strings.TrimSpace(configured); u != "" {
		return u
	}
	return documented
}

// requireModel is the refusal shared by the services that require a model: the message
// names the key, the provider, and what the service's own documentation calls its models.
func requireModel(provider, configured, examples string) (string, error) {
	model := strings.TrimSpace(configured)
	if model == "" {
		return "", fmt.Errorf("ranking provider %s needs rerank_model: the service requires one (%s)", provider, examples)
	}
	return model, nil
}

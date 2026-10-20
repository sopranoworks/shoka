package llm

import "context"

// A Decision is one choice question put to the decision model: a state, an instruction, and
// the options to choose between, in the order they are to be read. The model answers with a
// probability per option.
//
// It is the ranking wire's own request (rank_systemone.go) with other options. A ranking
// asks which of the candidates best answers the question; a Decision asks whatever the
// caller's instruction asks. There is no second endpoint, key or pool: a Decision is sent
// through the ranking role's door, one job of one request, behind the rankings the process
// already has at the endpoint.
type Decision struct {
	State       string
	Instruction string
	Options     []DecisionOption
}

// DecisionOption is one option of a Decision. ID is what the reply is keyed by; Description
// is the text the model reads.
type DecisionOption struct {
	ID          string
	Description string
}

// A Decider answers a Decision with a probability per option id.
//
// It is what the ranking role's decision-model wire (RankProviderSystemOne) can be asked besides
// a ranking, and only that wire: no other ranking provider answers a question of this
// shape, so there is no Decider for them (DeciderOf).
type Decider interface {
	Decide(ctx context.Context, d Decision) (map[string]float64, error)
}

// DeciderOf returns the Decider behind a Ranker built by NewRanker, and false when that
// ranker's wire does not answer a decision. It builds nothing and opens no connection: it
// is the same value, seen through the other of the two things the wire answers, so the
// decision goes to the address, model, credential, pool and ceiling the ranking
// configuration already names.
func DeciderOf(r Ranker) (Decider, bool) {
	q, ok := r.(*queuedRanker)
	if !ok {
		return nil, false
	}
	s, ok := q.inner.(*systemOneRanker)
	if !ok {
		return nil, false
	}
	return &queuedDecider{q: q, s: s}, true
}

type queuedDecider struct {
	q *queuedRanker
	s *systemOneRanker
}

// Decide submits the decision as one job on the ranking pool and resolves it.
func (d *queuedDecider) Decide(ctx context.Context, dec Decision) (map[string]float64, error) {
	h := submit(d.q.door, ctx, func(ctx context.Context) (map[string]float64, error) {
		return d.s.decide(ctx, dec)
	})
	return h.Resolve(ctx)
}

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

// An Inquiry is several choice questions put to the decision model in ONE request, over one
// state. The endpoint answers each question on its own (reports/2026-10-14-is-a-decision-model-useful.md
// §1), so a caller that has several things to ask about the same material asks them together
// and pays one round trip.
type Inquiry struct {
	State     string
	Questions []InquiryQuestion
}

// InquiryQuestion is one question of an Inquiry. ID keys the reply and must be distinct within
// the Inquiry; the options are written in the order given.
type InquiryQuestion struct {
	ID          string
	Instruction string
	Options     []DecisionOption
}

// An Inquirer answers an Inquiry with a probability per option id, per question id. It is the
// same wire as a Decider, asked more than one thing at once.
type Inquirer interface {
	Inquire(ctx context.Context, in Inquiry) (map[string]map[string]float64, error)
}

// InquirerOf is DeciderOf for an Inquiry: the same ranker seen through the same door, and false
// for any wire that does not answer a decision.
func InquirerOf(r Ranker) (Inquirer, bool) {
	d, ok := DeciderOf(r)
	if !ok {
		return nil, false
	}
	qd, ok := d.(*queuedDecider)
	return qd, ok
}

// Inquire submits the inquiry as one job on the ranking pool and resolves it.
func (d *queuedDecider) Inquire(ctx context.Context, in Inquiry) (map[string]map[string]float64, error) {
	h := submit(d.q.door, ctx, func(ctx context.Context) (map[string]map[string]float64, error) {
		return d.s.inquire(ctx, in)
	})
	return h.Resolve(ctx)
}

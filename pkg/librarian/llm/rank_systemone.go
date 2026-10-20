package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// The systemone provider: a server that answers a decision, not a document score. The wire
// is the `/v1/systemone` request shape that TestDiagDecisionModel
// (internal/librariansrc/decisionmodel_diag_test.go) speaks: `{state, questions:{q:{type,
// instructions, criteria}}, model?}` in, `{answers:{q:{probabilities:{id: p}}}}` out. A
// question of type `choice` carries a set of options — here the candidates, each under an id
// with its text as the description — and the model answers with a probability per option.
// The probabilities are the scores.
//
// # Why the name is "systemone"
//
// A name is a wire and not a vendor or a model (ranking.go, RankChatWires): `crossencoder`
// is the `/v1/rerank` shape whoever serves it, `cohere` is Cohere's shape. This shape is
// spoken at `/v1/systemone` — the path the diagnostic's configuration (testdata/decision.yaml,
// `url`) and the machine's proxy route by — and the word is the one thing the three parts of
// the wire (path, request, reply) have in common. It is not named after d1, the model that
// has been measured behind it: any other decision model served on the same wire is the same
// provider with another `rerank_model` and `rerank_url`, a configuration change and not a
// new provider. The endpoint answers a model name it routes and sends any other to its chat
// model, which refuses it; an absent `rerank_model` omits the field and the endpoint's own
// default decides, as for every wire whose service has one.
//
// # One ranking is one request
//
// The query is the state. There is ONE choice question whose options are the candidates in
// the order the role hands them (ranking.go, queuedRanker.Rerank, which hands over the
// passages the search stage built from its pool, in the stage's order), under opaque ids
// c01, c02, …; each candidate's text is its option's description. Nothing is reordered
// here: the fused order, which is the order of the pool pkg/search's C.rerank passes to
// the judge (pkg/search/rerank.go, `pool := c.head(...)`) out of Q.ToCvec's fused set
// (pkg/search/derive.go, `fused, err := vecPicks.RRF(lexPicks)` then `located`), is the
// order the model reads. That order is part of what was measured
// (reports/2026-10-16-the-new-models.md §5.6: the Choice leans on the order it is handed).
//
// The scores are the probabilities, mapped back by id and not by position. Equal
// probabilities are returned equal: the tie is broken where the order is decided, by the
// stage's stable sort over positions (pkg/search/rerank.go, rerank), so an exact tie
// resolves to the input order — the earlier candidate first. It was an exact tie that
// produced the one first-place change in 7,240 rankings measured twice over
// (reports/2026-10-17-does-d1s-scatter-matter.md §2).
//
// # The instruction
//
// The diagnostic's, verbatim (decisionlayouts_diag_test.go, rankInstr via
// decisionmodel_diag_test.go) and not reworded: "Choose the document that best answers the
// question in the state." It is a constant; no retrieved text is ever placed in it. A
// candidate's text is data, in the field meant for it (the option's description).
//
// # No re-read check
//
// The cross-encoder provider verifies its first reading (rank_crossencoder.go, verify)
// because its ranking is N+1 requests whose scores can each have been taken beside another
// caller's. A ranking here is ONE request answering all the candidates together, so there
// is no second reading of the same thing in the same call to compare; the comparison the
// cross-encoder makes has no counterpart. What a server's own scatter does to the order was
// measured, not guarded (reports/2026-10-17-does-d1s-scatter-matter.md).
//
// # Limits come from the endpoint
//
// No number is written here. A ranking of more candidates than one choice accepts, or of
// a candidate longer than the endpoint takes, is sent as it is; the endpoint's own refusal
// (a status other than 200, or an `error` in a 200 reply) comes back as a RankError and
// the search keeps the fused order, counted as a refusal. The passage bound the role applies
// to every provider (`rerank_input_tokens`, boundPassage) is the operator's and applies
// here too; it is unset by default.
//
// # The pool
//
// A ranking is one job of one request, as for the hosted providers. DefaultRankInFlight
// gives this wire one: nothing has been measured of two of this process's rankings at the
// endpoint together — the measurements were of a serial client — so the smallest count is
// the claim that stays inside what was measured, and the operator who knows the endpoint
// raises `rerank_in_flight`. The level moves within that ceiling on what the endpoint does,
// as for every provider, and its unit is the job, which here is one round trip.
//
// # Errors
//
// A refused or failed ranking is an error, and the stage keeps the fused order and counts
// the degrade. An answer that does not give a probability for exactly the options sent —
// one missing, one not sent, one repeated — is refused rather than repaired: a ranking
// assembled from some real probabilities and some zeros looks measured and is not.

const (
	// systemOneInstruction is the choice question's instruction, quoted from the diagnostic
	// (rankInstr).
	systemOneInstruction = "Choose the document that best answers the question in the state."
	// systemOneQuestion is the key of the one question in the request and in the reply.
	systemOneQuestion = "q"
)

type systemOneRanker struct {
	url   string
	model string
	cred  credential
	t     *rankTransport
}

// newSystemOneRanker builds the provider for `rerank_url`, which is required: this wire has
// no documented endpoint of its own, so the operator's arm of the credential rule is the
// only one it can be on. The model is optional and omitted from the request when empty.
func newSystemOneRanker(cfg LLMConfig) (*systemOneRanker, error) {
	u := strings.TrimSpace(cfg.BaseURL)
	if u == "" {
		return nil, fmt.Errorf("ranking provider %q needs rerank_url: the address of the /v1/systemone server", RankProviderSystemOne)
	}
	return &systemOneRanker{
		url:   u,
		model: strings.TrimSpace(cfg.Model),
		cred:  credentialFor(cfg, nil),
		t:     newRankTransport(RankProviderSystemOne),
	}, nil
}

type systemOneReply struct {
	Answers map[string]struct {
		Probabilities map[string]float64 `json:"probabilities"`
	} `json:"answers"`
	Error json.RawMessage `json:"error"`
}

// optionID is the opaque id of the candidate at position i. It carries no meaning to the
// model; the mapping back is by this id through the table rank builds.
func optionID(i int) string { return fmt.Sprintf("c%02d", i+1) }

// body is the request for one ranking. The options' ORDER is the order of the passages, so
// the criteria object is written by hand: a Go map would write its keys sorted, and for
// more than ninety-nine candidates "c100" sorts before "c11".
func (s *systemOneRanker) body(query string, passages []string) (any, error) {
	ids := make([]string, len(passages))
	for i := range passages {
		ids[i] = optionID(i)
	}
	return s.choiceBody(query, systemOneInstruction, ids, passages)
}

// choiceBody is the request for one choice question: the state, the instruction, and the
// options in the order given, each under its id with its text as the description. A ranking
// and a Decision are the same request with different options; this is the one place the
// shape is written.
func (s *systemOneRanker) choiceBody(state, instruction string, ids, texts []string) (any, error) {
	var crit bytes.Buffer
	crit.WriteByte('{')
	for i, text := range texts {
		if i > 0 {
			crit.WriteByte(',')
		}
		k, err := json.Marshal(ids[i])
		if err != nil {
			return nil, err
		}
		d, err := json.Marshal(text)
		if err != nil {
			return nil, err
		}
		crit.Write(k)
		crit.WriteByte(':')
		crit.Write(d)
	}
	crit.WriteByte('}')
	question := map[string]any{
		"type":         "choice",
		"instructions": instruction,
		"criteria":     json.RawMessage(crit.Bytes()),
	}
	body := map[string]any{
		"state":     state,
		"questions": map[string]any{systemOneQuestion: question},
	}
	if s.model != "" {
		body["model"] = s.model
	}
	return body, nil
}

// rank issues one ranking: one request, and the probabilities back into passage order by id.
func (s *systemOneRanker) rank(ctx context.Context, query string, passages []string) ([]float64, error) {
	h, err := s.cred.headers(ctx)
	if err != nil {
		return nil, err
	}
	body, err := s.body(query, passages)
	if err != nil {
		return nil, fmt.Errorf("%s ranking: encode request: %w", RankProviderSystemOne, err)
	}
	raw, err := s.t.send(ctx, s.url, h, body)
	if err != nil {
		return nil, err
	}
	var reply systemOneReply
	if err := decodeReply(RankProviderSystemOne, raw, &reply); err != nil {
		return nil, err
	}
	if len(reply.Error) > 0 && string(reply.Error) != "null" {
		return nil, &RankError{Provider: RankProviderSystemOne, StatusCode: http.StatusOK, Problem: "backend error", Body: snippet(reply.Error)}
	}
	ans, ok := reply.Answers[systemOneQuestion]
	if !ok {
		return nil, &RankError{Provider: RankProviderSystemOne, StatusCode: http.StatusOK, Problem: "no answer to the question", Body: snippet(raw)}
	}
	position := make(map[string]int, len(passages))
	for i := range passages {
		position[optionID(i)] = i
	}
	pairs := make([]scoredAt, 0, len(ans.Probabilities))
	for id, p := range ans.Probabilities {
		at, sent := position[id]
		if !sent {
			return nil, &RankError{Provider: RankProviderSystemOne, StatusCode: http.StatusOK,
				Problem: fmt.Sprintf("a probability for %q, which was not an option sent", id)}
		}
		pairs = append(pairs, scoredAt{At: at, Value: p})
	}
	return scatter(RankProviderSystemOne, pairs, len(passages))
}

// decide issues one Decision: the same request as a ranking, with the decision's own state,
// instruction and options, and the probabilities back by option id. An answer that does not
// give a probability for exactly the options sent is refused, as a ranking's is.
func (s *systemOneRanker) decide(ctx context.Context, d Decision) (map[string]float64, error) {
	h, err := s.cred.headers(ctx)
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(d.Options))
	texts := make([]string, len(d.Options))
	sent := make(map[string]bool, len(d.Options))
	for i, o := range d.Options {
		ids[i], texts[i] = o.ID, o.Description
		sent[o.ID] = true
	}
	body, err := s.choiceBody(d.State, d.Instruction, ids, texts)
	if err != nil {
		return nil, fmt.Errorf("%s decision: encode request: %w", RankProviderSystemOne, err)
	}
	raw, err := s.t.send(ctx, s.url, h, body)
	if err != nil {
		return nil, err
	}
	var reply systemOneReply
	if err := decodeReply(RankProviderSystemOne, raw, &reply); err != nil {
		return nil, err
	}
	if len(reply.Error) > 0 && string(reply.Error) != "null" {
		return nil, &RankError{Provider: RankProviderSystemOne, StatusCode: http.StatusOK, Problem: "backend error", Body: snippet(reply.Error)}
	}
	ans, ok := reply.Answers[systemOneQuestion]
	if !ok {
		return nil, &RankError{Provider: RankProviderSystemOne, StatusCode: http.StatusOK, Problem: "no answer to the question", Body: snippet(raw)}
	}
	out := make(map[string]float64, len(ans.Probabilities))
	for id, p := range ans.Probabilities {
		if !sent[id] {
			return nil, &RankError{Provider: RankProviderSystemOne, StatusCode: http.StatusOK,
				Problem: fmt.Sprintf("a probability for %q, which was not an option sent", id)}
		}
		out[id] = p
	}
	for _, o := range d.Options {
		if _, ok := out[o.ID]; !ok {
			return nil, &RankError{Provider: RankProviderSystemOne, StatusCode: http.StatusOK,
				Problem: fmt.Sprintf("no probability for the option %q", o.ID)}
		}
	}
	return out, nil
}

// inquiryBody is the request for several choice questions over one state. The questions and each
// question's options are written by hand in the order given, for the reason body's criteria are.
func (s *systemOneRanker) inquiryBody(in Inquiry) (any, error) {
	var qs bytes.Buffer
	qs.WriteByte('{')
	for i, q := range in.Questions {
		if i > 0 {
			qs.WriteByte(',')
		}
		k, err := json.Marshal(q.ID)
		if err != nil {
			return nil, err
		}
		var crit bytes.Buffer
		crit.WriteByte('{')
		for j, o := range q.Options {
			if j > 0 {
				crit.WriteByte(',')
			}
			ok, err := json.Marshal(o.ID)
			if err != nil {
				return nil, err
			}
			od, err := json.Marshal(o.Description)
			if err != nil {
				return nil, err
			}
			crit.Write(ok)
			crit.WriteByte(':')
			crit.Write(od)
		}
		crit.WriteByte('}')
		body, err := json.Marshal(map[string]any{
			"type":         "choice",
			"instructions": q.Instruction,
			"criteria":     json.RawMessage(crit.Bytes()),
		})
		if err != nil {
			return nil, err
		}
		qs.Write(k)
		qs.WriteByte(':')
		qs.Write(body)
	}
	qs.WriteByte('}')
	body := map[string]any{"state": in.State, "questions": json.RawMessage(qs.Bytes())}
	if s.model != "" {
		body["model"] = s.model
	}
	return body, nil
}

// inquire issues one Inquiry: one request. Every question must come back with a probability for
// exactly the options sent, and no other question may come back; anything else is refused, as a
// ranking's reply is.
func (s *systemOneRanker) inquire(ctx context.Context, in Inquiry) (map[string]map[string]float64, error) {
	h, err := s.cred.headers(ctx)
	if err != nil {
		return nil, err
	}
	body, err := s.inquiryBody(in)
	if err != nil {
		return nil, fmt.Errorf("%s inquiry: encode request: %w", RankProviderSystemOne, err)
	}
	raw, err := s.t.send(ctx, s.url, h, body)
	if err != nil {
		return nil, err
	}
	var reply systemOneReply
	if err := decodeReply(RankProviderSystemOne, raw, &reply); err != nil {
		return nil, err
	}
	if len(reply.Error) > 0 && string(reply.Error) != "null" {
		return nil, &RankError{Provider: RankProviderSystemOne, StatusCode: http.StatusOK, Problem: "backend error", Body: snippet(reply.Error)}
	}
	asked := make(map[string]map[string]bool, len(in.Questions))
	for _, q := range in.Questions {
		opts := make(map[string]bool, len(q.Options))
		for _, o := range q.Options {
			opts[o.ID] = true
		}
		asked[q.ID] = opts
	}
	for id := range reply.Answers {
		if _, sent := asked[id]; !sent {
			return nil, &RankError{Provider: RankProviderSystemOne, StatusCode: http.StatusOK,
				Problem: fmt.Sprintf("an answer to %q, which was not a question sent", id)}
		}
	}
	out := make(map[string]map[string]float64, len(in.Questions))
	for _, q := range in.Questions {
		ans, ok := reply.Answers[q.ID]
		if !ok {
			return nil, &RankError{Provider: RankProviderSystemOne, StatusCode: http.StatusOK,
				Problem: fmt.Sprintf("no answer to the question %q", q.ID), Body: snippet(raw)}
		}
		got := make(map[string]float64, len(ans.Probabilities))
		for oid, p := range ans.Probabilities {
			if !asked[q.ID][oid] {
				return nil, &RankError{Provider: RankProviderSystemOne, StatusCode: http.StatusOK,
					Problem: fmt.Sprintf("a probability for %q, which was not an option of %q", oid, q.ID)}
			}
			got[oid] = p
		}
		for _, o := range q.Options {
			if _, ok := got[o.ID]; !ok {
				return nil, &RankError{Provider: RankProviderSystemOne, StatusCode: http.StatusOK,
					Problem: fmt.Sprintf("no probability for the option %q of %q", o.ID, q.ID)}
			}
		}
		out[q.ID] = got
	}
	return out, nil
}

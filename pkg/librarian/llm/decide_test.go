package llm

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// The Decision pins (decide.go). The server is a stand-in that speaks the `/v1/systemone`
// reply shape; no decision model is contacted.

func TestDecide_TheRequestCarriesTheCallersStateInstructionAndOptions(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDecide_TheRequestCarriesTheCallersStateInstructionAndOptions")()
	srv := newDecisionServer(t, func([]string) string { return probsReply(map[string]float64{"yes": 0.8, "no": 0.2}) })
	d, ok := DeciderOf(systemOneRankerFor(t, srv.URL, "d1-3b"))
	require.True(t, ok)

	got, err := d.Decide(context.Background(), Decision{
		State: "the state", Instruction: "the instruction",
		Options: []DecisionOption{{ID: "yes", Description: "it does"}, {ID: "no", Description: "it does not"}},
	})
	require.NoError(t, err)
	require.Equal(t, map[string]float64{"yes": 0.8, "no": 0.2}, got)

	require.Len(t, srv.raw, 1, "a decision is one request")
	var req map[string]any
	require.NoError(t, json.Unmarshal([]byte(srv.raw[0]), &req))
	require.Equal(t, "the state", req["state"])
	require.Equal(t, "d1-3b", req["model"])
	q := req["questions"].(map[string]any)["q"].(map[string]any)
	require.Equal(t, "choice", q["type"])
	require.Equal(t, "the instruction", q["instructions"])
	require.Equal(t, map[string]any{"yes": "it does", "no": "it does not"}, q["criteria"])
	require.Equal(t, []string{"yes", "no"}, criteriaIDs(t, srv.raw[0]), "the options are written in the order given")
}

func TestDecide_AReplyThatIsNotExactlyTheOptionsSentIsRefused(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDecide_AReplyThatIsNotExactlyTheOptionsSentIsRefused")()
	for name, reply := range map[string]map[string]float64{
		"one missing":  {"yes": 1},
		"one not sent": {"yes": 0.5, "no": 0.4, "maybe": 0.1},
	} {
		t.Run(name, func(t *testing.T) {
			srv := newDecisionServer(t, func([]string) string { return probsReply(reply) })
			d, _ := DeciderOf(systemOneRankerFor(t, srv.URL, ""))
			_, err := d.Decide(context.Background(), Decision{State: "s", Instruction: "i",
				Options: []DecisionOption{{ID: "yes", Description: "a"}, {ID: "no", Description: "b"}}})
			require.Error(t, err)
		})
	}
}

func TestDecide_OnlyTheDecisionWireAnswersADecision(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDecide_OnlyTheDecisionWireAnswersADecision")()
	r, err := NewRanker(LLMConfig{Provider: RankProviderCrossEncoder, BaseURL: "http://127.0.0.1:1/v1/rerank"})
	require.NoError(t, err)
	_, ok := DeciderOf(r)
	require.False(t, ok, "a cross-encoder scores pairs; it has no decision to answer")
	_, ok = DeciderOf(nil)
	require.False(t, ok)
}

func inquiryReply(answers map[string]map[string]float64) string {
	a := map[string]any{}
	for q, p := range answers {
		a[q] = map[string]any{"probabilities": p}
	}
	b, _ := json.Marshal(map[string]any{"answers": a})
	return string(b)
}

func TestInquire_SeveralQuestionsOverOneStateAreOneRequestAnsweredEach(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestInquire_SeveralQuestionsOverOneStateAreOneRequestAnsweredEach")()
	srv := newDecisionServer(t, func([]string) string {
		return inquiryReply(map[string]map[string]float64{
			"n01": {"a": 0.9, "b": 0.1},
			"n02": {"a": 0.2, "b": 0.8},
		})
	})
	d, ok := InquirerOf(systemOneRankerFor(t, srv.URL, "d1-3b"))
	require.True(t, ok)
	opts := []DecisionOption{{ID: "a", Description: "first"}, {ID: "b", Description: "second"}}
	got, err := d.Inquire(context.Background(), Inquiry{State: "the state", Questions: []InquiryQuestion{
		{ID: "n01", Instruction: "i1", Options: opts},
		{ID: "n02", Instruction: "i2", Options: opts},
	}})
	require.NoError(t, err)
	require.Equal(t, 0.9, got["n01"]["a"])
	require.Equal(t, 0.8, got["n02"]["b"])
	require.Len(t, srv.raw, 1, "an inquiry is one request however many questions it holds")
	var req map[string]any
	require.NoError(t, json.Unmarshal([]byte(srv.raw[0]), &req))
	require.Equal(t, "the state", req["state"])
	qs := req["questions"].(map[string]any)
	require.Len(t, qs, 2)
	require.Equal(t, "i2", qs["n02"].(map[string]any)["instructions"])
}

func TestInquire_AReplyThatIsNotExactlyTheQuestionsAndOptionsSentIsRefused(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestInquire_AReplyThatIsNotExactlyTheQuestionsAndOptionsSentIsRefused")()
	for name, reply := range map[string]map[string]map[string]float64{
		"a question missing":  {"n01": {"a": 0.5, "b": 0.5}},
		"a question not sent": {"n01": {"a": 0.5, "b": 0.5}, "n02": {"a": 0.5, "b": 0.5}, "n03": {"a": 1, "b": 0}},
		"an option missing":   {"n01": {"a": 1}, "n02": {"a": 0.5, "b": 0.5}},
		"an option not sent":  {"n01": {"a": 0.4, "b": 0.4, "c": 0.2}, "n02": {"a": 0.5, "b": 0.5}},
	} {
		t.Run(name, func(t *testing.T) {
			srv := newDecisionServer(t, func([]string) string { return inquiryReply(reply) })
			d, _ := InquirerOf(systemOneRankerFor(t, srv.URL, ""))
			opts := []DecisionOption{{ID: "a", Description: "x"}, {ID: "b", Description: "y"}}
			_, err := d.Inquire(context.Background(), Inquiry{State: "s", Questions: []InquiryQuestion{
				{ID: "n01", Instruction: "i", Options: opts}, {ID: "n02", Instruction: "i", Options: opts}}})
			require.Error(t, err)
		})
	}
}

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

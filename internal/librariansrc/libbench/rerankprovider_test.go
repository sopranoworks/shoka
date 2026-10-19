package libbench

// Judge and RankingService build whichever ranking provider RerankProvider names, not
// only crossencoder (open.md item CV). Proved hermetically, with no network and no
// credential: each provider's own constructor complains about a DIFFERENT missing key
// before it ever dials anything, so the error text alone tells the providers apart.

import (
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

func TestRankingServiceBuildsTheNamedProviderNotOnlyCrossEncoder(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRankingServiceBuildsTheNamedProviderNotOnlyCrossEncoder")()

	// RerankProvider: "voyage" with no rerank_model reaches voyage's OWN constructor,
	// which complains about rerank_model -- crossencoder never asks for one, so this
	// error could only come from the voyage path actually running.
	_, err := RankingService(Config{RerankProvider: llm.RankProviderVoyage})
	require.Error(t, err)
	require.Containsf(t, err.Error(), "voyage", "wanted the voyage constructor's own complaint, got: %v", err)
	require.Containsf(t, err.Error(), "rerank_model", "wanted voyage's rerank_model complaint, got: %v", err)

	// RerankProvider empty, RerankURL set: unchanged default behaviour -- still
	// crossencoder, still buildable with no model at all.
	r, err := RankingService(Config{RerankURL: "http://endpoint.invalid/v1/rerank"})
	require.NoError(t, err)
	require.NotNil(t, r)

	// RerankProvider named explicitly as crossencoder with no URL: crossencoder's OWN
	// complaint, distinguishing it from voyage's.
	_, err = RankingService(Config{RerankProvider: llm.RankProviderCrossEncoder})
	require.Error(t, err)
	require.Containsf(t, err.Error(), "rerank_url", "wanted crossencoder's rerank_url complaint, got: %v", err)
	require.Falsef(t, strings.Contains(err.Error(), "rerank_model"),
		"crossencoder does not require a model; this looks like the voyage path ran instead: %v", err)
}

func TestJudgeIsConfiguredByProviderAloneNotOnlyByURL(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestJudgeIsConfiguredByProviderAloneNotOnlyByURL")()

	// Before CV: an empty RerankURL meant Judge always returned (nil, nil), so a hosted
	// provider named with no address (voyage's documented endpoint, cohere's, google's
	// own Ranking API host) could never be expressed as a judge at all.
	j, err := Judge(Config{RerankProvider: llm.RankProviderVoyage, RerankModel: "rerank-2.5"})
	require.NoError(t, err)
	require.NotNilf(t, j, "a provider named with no URL must still configure a judge (open.md CV)")

	// Neither provider nor URL named: still no judge, exactly as before.
	j, err = Judge(Config{})
	require.NoError(t, err)
	require.Nil(t, j)
}

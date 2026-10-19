package storage

// TestSearchAgainstAHeldEmbedderDegradesAtOnceWithTheCause is open.md item DN: the pool
// already knows, from an earlier request, that the embedding endpoint has stopped serving
// (llm.Held) — the vector sweep already asks it before deciding whether to continue a
// pass — but a SEARCH's meaning half asked nothing and submitted the query embedding
// anyway, paying a whole ceiling before falling back to the term half with a generic
// "Semantic search backend is unavailable" notice naming no cause.
//
// Proved here: with the endpoint already reporting itself held, a search reaches its
// answer WITHOUT the embedder's Embed ever being called, and the notice names the probe's
// own cause rather than the generic sentence.

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

func TestSearchAgainstAHeldEmbedderDegradesAtOnceWithTheCause(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSearchAgainstAHeldEmbedderDegradesAtOnceWithTheCause")()
	e := newStandInEndpoint(4)
	e.track(doorMarker(0))
	files := map[string]string{"doc00.md": "The harbour keeps a record, and " + doorMarker(0) + " names it.\n"}
	s := doorStore(t, e, files)

	cause := errors.New("dial tcp 127.0.0.1:1: connect: connection refused")
	e.stopsServing(cause)

	res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", doorMarker(0), "content", 10, "", "")
	require.NoError(t, err)

	require.True(t, res.Degraded, "the embedder is held, so the meaning half must degrade")
	require.Contains(t, res.Notice, cause.Error(),
		"the notice must name the probe's own cause rather than a generic sentence: %q", res.Notice)
	require.Zero(t, e.callsFor(doorMarker(0)),
		"the search submitted the query embedding to an endpoint the pool had already measured as held")
}

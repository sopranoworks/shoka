package libbench

// CachingEmbedder and timedEmbedder forward llm.InputCapacityAsker (open.md item BP).
//
// storage.deriveInputBound reaches an endpoint's stated width and its probe through an
// OPTIONAL type assertion on the embedder it is handed. Measured, twice, in practice: a
// wrapper exposing only Embed/EmbedBatch/Submit turns that assertion silently false, and
// deriveInputBound falls straight to the blind resting-width fallback with nothing red —
// exactly the failure mode BatchEmbedder and Dispatcher are already forwarded to avoid.
// This pins the same discipline for the capacity asker.

import (
	"context"
	"testing"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// askingStandIn is an inner embedder that answers the capacity questions with a fixed,
// distinguishable value, so a wrapper's forwarding can be told apart from a wrapper making
// its own answer up.
type askingStandIn struct {
	HashEmbedder
	stated llm.InputCapacity
	probed llm.InputCapacity
}

func (a askingStandIn) StatedInputCapacity(context.Context) llm.InputCapacity { return a.stated }
func (a askingStandIn) ProbeInputCapacity(context.Context, int) llm.InputCapacity {
	return a.probed
}

var (
	_ llm.InputCapacityAsker = askingStandIn{}
	_ llm.InputCapacityAsker = (*CachingEmbedder)(nil)
	_ llm.InputCapacityAsker = (*timedEmbedder)(nil)
)

func TestTheCachingEmbedderForwardsInputCapacity(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheCachingEmbedderForwardsInputCapacity")()
	inner := askingStandIn{
		stated: llm.InputCapacity{Tokens: 4096, Source: llm.InputSourceTable},
		probed: llm.InputCapacity{Tokens: 2048, Source: llm.InputSourceAccepted},
	}
	e := NewCachingEmbedder(inner, NewVectorCache())

	require.Equal(t, inner.stated, e.StatedInputCapacity(context.Background()),
		"the cache answered its own thing instead of the inner endpoint's")
	require.Equal(t, inner.probed, e.ProbeInputCapacity(context.Background(), 999),
		"the cache answered its own thing instead of the inner endpoint's")
}

func TestTheCachingEmbedderReportsNoneWhenInnerCannotAnswer(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheCachingEmbedderReportsNoneWhenInnerCannotAnswer")()
	e := NewCachingEmbedder(HashEmbedder{}, NewVectorCache())

	require.False(t, e.StatedInputCapacity(context.Background()).Stated())
	require.Equal(t, llm.InputSourceNone, e.StatedInputCapacity(context.Background()).Source)
	require.False(t, e.ProbeInputCapacity(context.Background(), 999).Stated())
	require.Equal(t, llm.InputSourceNone, e.ProbeInputCapacity(context.Background(), 999).Source)
}

func TestTheTimedEmbedderForwardsInputCapacity(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheTimedEmbedderForwardsInputCapacity")()
	inner := askingStandIn{
		stated: llm.InputCapacity{Tokens: 8191, Source: llm.InputSourceTable},
		probed: llm.InputCapacity{Bytes: 1234, Source: llm.InputSourceAccepted},
	}
	e := &timedEmbedder{inner: inner, rec: newPhaseRecorder()}

	require.Equal(t, inner.stated, e.StatedInputCapacity(context.Background()),
		"the timer answered its own thing instead of the inner endpoint's")
	require.Equal(t, inner.probed, e.ProbeInputCapacity(context.Background(), 999),
		"the timer answered its own thing instead of the inner endpoint's")
}

func TestTheTimedEmbedderReportsNoneWhenInnerCannotAnswer(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheTimedEmbedderReportsNoneWhenInnerCannotAnswer")()
	e := &timedEmbedder{inner: HashEmbedder{}, rec: newPhaseRecorder()}

	require.False(t, e.StatedInputCapacity(context.Background()).Stated())
	require.Equal(t, llm.InputSourceNone, e.StatedInputCapacity(context.Background()).Source)
	require.False(t, e.ProbeInputCapacity(context.Background(), 999).Stated())
	require.Equal(t, llm.InputSourceNone, e.ProbeInputCapacity(context.Background(), 999).Source)
}

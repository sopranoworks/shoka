package storage

// Detecting a silently-truncating endpoint (open.md item AD).
//
// # What is wrong
//
// An endpoint that takes an over-long input, embeds only the first N tokens and answers
// 200 states no limit, refuses nothing, and cannot be asked. `deriveInputBound` adopts a
// byte bound and the index builds as though every accepted document were embedded whole;
// a chunk denser than the endpoint's REAL cutoff would be indexed as a truncated prefix
// with nothing — no counter, no log line, no pin — saying so.
//
// # What this pins, and what it does not yet
//
// `detectSilentTruncation` embeds two texts identical up to the adopted bound and
// differing only after it. An endpoint that embeds the whole of both must return two
// different vectors; one that truncates at or before the bound returns the same vector for
// both, because its own cutoff never reaches what differs between them. These two tests
// pin the function itself, hermetically.
//
// It is NOT yet wired into `SetVectorConfig`. A first attempt called it from a goroutine
// there, unawaited so a live-reload caller never waits on a second network round trip — and
// that goroutine calls `cfg.Embedder.Embed` concurrently with whatever the vector worker is
// already doing with the SAME embedder instance. `go test -race` caught it immediately:
// `TestWindows_AStoreAtSchema3IsRefusedAndRebuiltAndTheConditionIsNamed`'s stand-in embedder
// (`limitedEmbedder`, inputlimit_narrow_test.go) keeps unsynchronised state across calls,
// on the assumption — true of every OTHER caller in this package — that nothing calls
// `Embed` on a project's configured embedder except the worker itself. A real embedder is
// built to take concurrent calls (the queue behind it has goroutines of its own); the
// dozens of test stand-ins across this package were not all built to, and auditing each one
// was not this session's to do. Wiring this in safely needs the probe to go through the
// SAME dispatch path the worker uses, not a second direct caller of `Embed` — left open,
// see open.md item AD.
//
// The stand-in embedders below are hermetic, in this binary's own process, and are never
// installed on a `FSGitStorage` — this file tests `detectSilentTruncation` alone.

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// truncatingEmbedder embeds only the first limit bytes of whatever it is given, and never
// refuses — the shape AD names: "takes an over-long input, embeds the first N tokens and
// answers 200."
type truncatingEmbedder struct{ limit int }

func (e truncatingEmbedder) Embed(_ context.Context, text string) (*vector.EvaluationVector, error) {
	if len(text) > e.limit {
		text = text[:e.limit]
	}
	return hashVector(text), nil
}

// wholeEmbedder embeds everything it is given — the negative control: a normal endpoint
// must not be flagged.
type wholeEmbedder struct{}

func (wholeEmbedder) Embed(_ context.Context, text string) (*vector.EvaluationVector, error) {
	return hashVector(text), nil
}

func hashVector(text string) *vector.EvaluationVector {
	sum := sha256.Sum256([]byte(text))
	v := make([]float64, 8)
	for i := range v {
		h := sha256.Sum256(append(sum[:], byte(i)))
		v[i] = float64(binary.BigEndian.Uint32(h[:4])%1000)/1000 + 0.001
	}
	ev, err := vector.New(v)
	if err != nil {
		panic(err) // hermetic construction; a bad vector here is a test bug, not a result
	}
	return ev
}

func TestDetectSilentTruncation_FlagsAnEndpointThatEmbedsOnlyAPrefix(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDetectSilentTruncation_FlagsAnEndpointThatEmbedsOnlyAPrefix")()
	cfg := &VectorIndexConfig{Embedder: truncatingEmbedder{limit: 500}}
	got := detectSilentTruncation(context.Background(), cfg, inputBound{MaxBytes: 500})
	require.True(t, got, "an endpoint that embeds only the first 500 bytes must be flagged")
}

func TestDetectSilentTruncation_DoesNotFlagAnEndpointThatEmbedsTheWhole(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDetectSilentTruncation_DoesNotFlagAnEndpointThatEmbedsTheWhole")()
	cfg := &VectorIndexConfig{Embedder: wholeEmbedder{}}
	got := detectSilentTruncation(context.Background(), cfg, inputBound{MaxBytes: 500})
	require.False(t, got, "an endpoint that embeds the whole input must not be flagged")
}

// llm.Embedder compile-time checks, so a signature drift is caught here rather than at
// the two use sites above.
var (
	_ llm.Embedder = truncatingEmbedder{}
	_ llm.Embedder = wholeEmbedder{}
)

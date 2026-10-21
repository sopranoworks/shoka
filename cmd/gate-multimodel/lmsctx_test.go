package main

// open.md item GJ: listModels/loadModel/unloadModel used to build their requests with
// http.Get/http.Post — no context at all, so nothing but SIGKILL could stop one. They now
// take a context.Context and build the request with NewRequestWithContext. This proves the
// wiring is real: an already-cancelled context makes each call fail on the context, before
// any network attempt, rather than dialling *lmsBaseURL — the wiring is provable without a
// live LM Studio server.

import (
	"context"
	"errors"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

func TestLMStudioCallsHonourAnAlreadyCancelledContext(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLMStudioCallsHonourAnAlreadyCancelledContext")()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := listModels(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("listModels: want context.Canceled, got %v", err)
	}
	if err := loadModel(ctx, "some-model"); !errors.Is(err, context.Canceled) {
		t.Fatalf("loadModel: want context.Canceled, got %v", err)
	}
	if err := unloadModel(ctx, "some-model"); !errors.Is(err, context.Canceled) {
		t.Fatalf("unloadModel: want context.Canceled, got %v", err)
	}
}

// The program lists, loads and unloads models, so it does not run without the acknowledgement.
func TestTheSweepRefusesWithoutItsAcknowledgement(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheSweepRefusesWithoutItsAcknowledgement")()
	if ackRefusal(false) == "" {
		t.Fatal("no acknowledgement was given and the program would run")
	}
	if got := ackRefusal(true); got != "" {
		t.Fatalf("the acknowledgement was given and the program refuses: %s", got)
	}
}

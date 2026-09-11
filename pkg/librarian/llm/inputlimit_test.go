package llm

import (
	"errors"
	"fmt"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// What the endpoint actually sends, and what a client may take from it.
//
// The three bodies below are TRANSCRIPTS, quoted from the backend the repository's own test
// configuration names, on 2026-09-02. They are here as evidence rather than as thresholds:
// nothing in this package or in the store holds the numbers in them, and a backend that
// answers differently produces different ones. What is pinned is which SHAPES carry a limit
// a caller may derive from, and which do not.
//
// The measurement they come from: 124 chunks of `test_data`'s three projects, one embedding
// request each. 115 answered 200; 10 answered the 400 below (513 to 1747 tokens); 2 answered
// the 500 below (2052 and 2717 tokens) — a DIFFERENT limit, a batch size rather than a
// context, with the count in prose and no fields at all.

// The refusal a client can act on: two named fields, and the count exceeds the limit.
const transcript400 = `POST "http://localhost:11434/v1/embeddings": 400 Bad Request ` +
	`{"error":{"code":400,"message":"input (1747 tokens) is larger than the max context size (512 tokens). skipping",` +
	`"type":"exceed_context_size_error","n_prompt_tokens":1747,"n_ctx":512}}`

// The refusal a client CANNOT act on: a generic server error, a count only in prose, and a
// limit that is not a context at all.
const transcript500 = `POST "http://localhost:11434/v1/embeddings": 500 Internal Server Error ` +
	`{"error":{"code":500,"message":"input (2717 tokens) is too large to process. increase the ` +
	`physical batch size (current batch size: 2048)","type":"server_error"}}`

func TestInputLimitFrom_ReadsTheRefusalTheEndpointStatesALimitIn(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestInputLimitFrom_ReadsTheRefusalTheEndpointStatesALimitIn")()
	lim := InputLimitFrom(errors.New(transcript400))
	require.NotNil(t, lim, "the endpoint stated both of its numbers and nothing read them:\n%s", transcript400)
	assert.Equal(t, 1747, lim.PromptTokens, "the count the endpoint made of what it was sent")
	assert.Equal(t, 512, lim.MaxTokens, "the endpoint's own context, as it stated it")
	assert.Contains(t, lim.Error(), "1747")
	assert.Contains(t, lim.Error(), "512")
}

func TestInputLimitFrom_ReportsNothingWhenTheEndpointStatedNothing(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestInputLimitFrom_ReportsNothingWhenTheEndpointStatedNothing")()
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"the generic 500, whose count is prose and whose limit is a batch size", errors.New(transcript500)},
		{"no error at all", nil},
		{"an error with no body", errors.New("dial tcp 127.0.0.1:11434: connect: connection refused")},
		{"a body with neither field", errors.New(`{"error":{"message":"nope","type":"server_error"}}`)},
		{"a body with only the count", errors.New(`{"error":{"n_prompt_tokens":900}}`)},
		{"a body with only the limit", errors.New(`{"error":{"n_ctx":512}}`)},
		{"a count that does not exceed the limit", errors.New(`{"error":{"n_prompt_tokens":10,"n_ctx":512}}`)},
		{"fields that are zero", errors.New(`{"error":{"n_prompt_tokens":0,"n_ctx":0}}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Nil(t, InputLimitFrom(tc.err),
				"a limit was reported from an error that does not state one, so a caller would "+
					"derive a chunk bound from a number the endpoint never gave it")
		})
	}
}

func TestInputLimitFrom_ReadsABareBodyAndAWrappedOne(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestInputLimitFrom_ReadsABareBodyAndAWrappedOne")()
	bare := errors.New(`{"n_prompt_tokens":600,"n_ctx":512}`)
	lim := InputLimitFrom(bare)
	require.NotNil(t, lim, "a body that names the fields at the top level was not read")
	assert.Equal(t, 600, lim.PromptTokens)
	assert.Equal(t, 512, lim.MaxTokens)

	wrapped := fmt.Errorf("embedding chunk 3: %w", &InputTooLarge{PromptTokens: 600, MaxTokens: 512, RefusedBytes: 1800})
	got := InputLimitFrom(wrapped)
	require.NotNil(t, got, "an InputTooLarge already in the chain was not found through errors.As")
	assert.Equal(t, 1800, got.RefusedBytes, "the attributed length was lost on the way through")
}

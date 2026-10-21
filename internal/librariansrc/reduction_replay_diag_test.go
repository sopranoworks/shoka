package librariansrc_test

// WHERE THE WAITS IN THIS FILE COME FROM.
//
// DERIVED from the per-request ceiling. Each request below is one model round trip, bounded by
// `librarian.request_timeout` as resolved for the arm (gateBenchConfig's RequestTimeout, which is
// pkg/librarian/livecfg's DefaultRequestTimeout, 90 s, when the arm states none). The diagnostic's
// context is the product of that ceiling and the number of requests it states it will make, and
// not a figure chosen for it.

// The reduction request, replayed (2026-10-22, "compared with local").
//
// When the corpus exceeds the context budget the loop condenses each document with one
// request: the librarian's system prompt, which instructs the model to use the search, list and
// read tools, and a user turn asking for a summary, with NO tool declared. A model that is
// trained to call tools can answer that request with a call to a tool it was not given. Gemini
// does: the response is empty text with `finishReason: MALFORMED_FUNCTION_CALL`, and the loop
// records an empty summary as "(no relevant content)" - a statement about the document that the
// model never made.
//
// This diagnostic puts the same recorded reduction requests (SHOKA_REPLAY_FILE: a JSON list of
// {system, user}, written from a wire capture) to the configured arm in each of the variants
// below, SHOKA_REPLAY_REPEATS times each, and says how many came back with no text. It sends
// requests to the arm's own endpoint and nothing else; it records no header and no credential.
//
//	shoka-test -scope diag -diag TestDiagReductionReplay -i-understand-this-reaches-a-backend ...

import (
	"context"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/librarian/livecfg"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

type replayRequest struct {
	From   string `json:"from"`
	System string `json:"system"`
	User   string `json:"user"`
}

// replayVariant rewrites one recorded request.
type replayVariant struct {
	name  string
	apply func(replayRequest) replayRequest
}

func TestDiagReductionReplay(t *testing.T) {
	cfg := gateBenchConfig(t) // a ladder head: refuses in the hermetic scope by construction
	defer testspan.Open(t, testspan.Assert, "TestDiagReductionReplay")()
	path := os.Getenv("SHOKA_REPLAY_FILE")
	if path == "" {
		t.Fatalf("DIAG FAIL: SHOKA_REPLAY_FILE is required: the recorded reduction requests")
	}
	repeats := 3
	if v := os.Getenv("SHOKA_REPLAY_REPEATS"); v != "" {
		n, err := strconv.Atoi(v)
		require.NoError(t, err)
		repeats = n
	}
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	var reqs []replayRequest
	require.NoError(t, json.Unmarshal(raw, &reqs))
	require.NotEmpty(t, reqs)
	diagKey(t)

	variants := []replayVariant{
		{"as-recorded", func(r replayRequest) replayRequest { return r }},
		{"user-sentence", func(r replayRequest) replayRequest {
			r.User = strings.Replace(r.User, "\n\n---\n",
				" No tools are available in this step: reply with the summary as plain text.\n\n---\n", 1)
			return r
		}},
		{"toolless-system", func(r replayRequest) replayRequest {
			r.System = "You are a librarian condensing documents of a corpus for a question. Every " +
				"document you are handed carries a marker of the form [[ref:N]], next to its name. " +
				"Keep the marker of every statement you carry over, written exactly as it appears."
			return r
		}},
	}

	client, err := llm.NewClient(llm.LLMConfig{Provider: cfg.Provider, BaseURL: cfg.BaseURL, Model: cfg.Model,
		Temperature: 0, RequestTimeout: cfg.RequestTimeout})
	require.NoError(t, err)
	total := len(variants) * len(reqs) * repeats
	budget := time.Duration(total) * livecfg.DefaultRequestTimeout
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	t.Logf("arm provider=%s model=%s: %d request(s) = %d variant(s) x %d recorded x %d repeat(s)",
		cfg.Provider, cfg.Model, total, len(variants), len(reqs), repeats)

	for _, v := range variants {
		empty, text, errs := 0, 0, 0
		for rep := 0; rep < repeats; rep++ {
			for _, r0 := range reqs {
				r := v.apply(r0)
				reply, cerr := client.CreateMessage(ctx, llm.CreateMessageParams{
					System:   r.System,
					Messages: []llm.Message{{Role: llm.RoleUser, Content: []llm.Block{{Type: llm.BlockText, Text: r.User}}}},
				})
				switch {
				case cerr != nil:
					errs++
					t.Logf("  %s #%s: error: %v", v.name, r0.From, cerr)
				case replyText(reply) == "":
					empty++
					t.Logf("  %s #%s: NO TEXT (blocks=%d) %s", v.name, r0.From, len(reply.Content), clip(reply.RawResponse, 200))
				default:
					text++
				}
			}
		}
		t.Logf("VARIANT %-16s requests=%d with-text=%d no-text=%d error=%d", v.name, repeats*len(reqs), text, empty, errs)
	}
}

func replyText(m llm.Message) string {
	var b strings.Builder
	for _, bl := range m.Content {
		if bl.Type == llm.BlockText {
			b.WriteString(bl.Text)
		}
	}
	return strings.TrimSpace(b.String())
}

func clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

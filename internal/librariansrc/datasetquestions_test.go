package librariansrc_test

// The parts of the question generator (datasetquestions_diag_test.go) that need no model: how a
// reply is read, how the others are chosen, and that a call is made at temperature 0, kept whole,
// and not made again. The server here is a stand-in; no chat model is contacted.

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

func TestGenReadsAReplyAndAVerdict(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGenReadsAReplyAndAVerdict")()
	var g struct{ Question, Answer, Evidence string }
	require.NoError(t, genJSON("Sure!\n```json\n{\"question\": \"Who?\", \"answer\": \"Ann\", \"evidence\": \"Ann did.\"}\n```", &g))
	require.Equal(t, "Who?", g.Question)
	require.Error(t, genJSON("no object here", &g))

	require.Equal(t, "YES", genVerdict("YES"))
	require.Equal(t, "NO", genVerdict("No."))
	require.Equal(t, "YES", genVerdict("yes, it does"))
	require.Equal(t, "UNPARSED", genVerdict("maybe"))
	require.Equal(t, "UNPARSED", genVerdict(""))

	require.True(t, genMetaWords.MatchString("What does the passage say about it?"))
	require.True(t, genMetaWords.MatchString("As mentioned above, who left?"))
	require.False(t, genMetaWords.MatchString("Who wrote the first novel of the series?"))
	require.Equal(t, "a b c", genFold("  A\n b\tC "))
}

func TestGenFindsTheLongestRunOfWordsAQuestionSharesWithItsDocument(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGenFindsTheLongestRunOfWordsAQuestionSharesWithItsDocument")()
	doc := "The International Space Station must remain a viable and productive facility through 2030."
	n, run := genLongestRun("Until when must it remain a viable and productive facility?", doc)
	require.Equal(t, 6, n)
	require.Equal(t, "remain a viable and productive facility", strings.Join(run, " "))
	n, _ = genLongestRun("What orbiting laboratory is meant to stay useful?", doc)
	require.Less(t, n, 3, "a question that describes the subject in other words repeats no run of three")
	n, run = genLongestRun("", doc)
	require.Equal(t, 0, n)
	require.Empty(t, run)
	require.Equal(t, genFold("He said \u201chello\u201d \u2013 twice"), genFold("he said \"hello\" - twice"), "typographic quotes and dashes fold to the plain forms")
}

func TestGenChoosesTheOtherDocumentsByBM25(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGenChoosesTheOtherDocumentsByBM25")()
	docs := []libbench.PassageDoc{
		{Path: "a.md", Content: "the red fox jumps over the lazy dog"},
		{Path: "b.md", Content: "a river runs through the old town"},
		{Path: "c.md", Content: "the fox hunts at night and the fox sleeps by day"},
		{Path: "d.md", Content: "numbers and sums of numbers"},
	}
	bm := newGenBM25(docs)
	got := bm.rank("where does the fox sleep")
	require.Equal(t, "c.md", bm.paths[got[0]], "the document that says it most is first")
	require.Equal(t, "a.md", bm.paths[got[1]])
	require.Len(t, got, 4, "every document is ranked")
	require.Equal(t, got, bm.rank("where does the fox sleep"), "the ranking is deterministic")
}

func TestGenAskIsAtTemperatureZeroKeptWholeAndNotRepeated(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGenAskIsAtTemperatureZeroKeptWholeAndNotRepeated")()
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		bodies = append(bodies, m)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"chat-x","choices":[{"message":{"content":"YES"}}]}`))
	}))
	defer srv.Close()

	logPath := filepath.Join(t.TempDir(), "chat.jsonl")
	open := func() *genChat {
		done, err := genLoadCalls(logPath)
		require.NoError(t, err)
		f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		require.NoError(t, err)
		t.Cleanup(func() { f.Close() })
		return &genChat{url: srv.URL, model: "chat-x", noThink: true, hc: &http.Client{Timeout: 10 * time.Second}, log: f, done: done}
	}
	ctx := context.Background()

	g := open()
	out, err := g.ask(ctx, "others", "p1|p2", "Does it?", 16)
	require.NoError(t, err)
	require.Equal(t, "YES", out)
	require.Len(t, bodies, 1)
	require.EqualValues(t, 0, bodies[0]["temperature"], "temperature 0")
	require.Equal(t, "chat-x", bodies[0]["model"])
	require.Equal(t, map[string]any{"enable_thinking": false}, bodies[0]["chat_template_kwargs"])

	// the same call again, in a new process: answered from the record, nothing sent
	g2 := open()
	out, err = g2.ask(ctx, "others", "p1|p2", "Does it?", 16)
	require.NoError(t, err)
	require.Equal(t, "YES", out)
	require.Len(t, bodies, 1, "a call already on record is not made again")
	require.Equal(t, 1, g2.reused)

	// a changed prompt under the same key is a different question and is asked
	_, err = g2.ask(ctx, "others", "p1|p2", "Does it, really?", 16)
	require.NoError(t, err)
	require.Len(t, bodies, 2)

	// the record keeps the prompt, the parameters and the whole response
	done, err := genLoadCalls(logPath)
	require.NoError(t, err)
	c := done["others|p1|p2"]
	require.Contains(t, c.Params, `"temperature":0`)
	require.Contains(t, c.Response, `"choices"`)
	require.Equal(t, "chat-x", c.Model)
}

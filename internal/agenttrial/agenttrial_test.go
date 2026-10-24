package agenttrial

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sopranoworks/shoka/internal/config"
	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTheServerConfigIsOneTheServerAccepts(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheServerConfigIsOneTheServerAccepts")()
	arm := libbench.Config{
		Provider: "openai", BaseURL: "http://127.0.0.1:1/v1", Model: "chat-model", EmbedModel: "embed-model",
		RerankProvider: "systemone", RerankURL: "http://127.0.0.1:1/v1/systemone", RerankModel: "judge-model",
	}
	path := filepath.Join(t.TempDir(), "shoka.yaml")
	require.NoError(t, os.WriteFile(path, []byte(ServerConfigYAML(arm, "/data", 19311, 19312, false)), 0o600))
	cfg, err := config.Load(path) // strict: an unknown or misplaced key is an error
	require.NoError(t, err)
	assert.Equal(t, "chat-model", cfg.Librarian.Model)
	assert.Equal(t, "embed-model", cfg.Librarian.Classifier.EmbeddingModel)
	assert.True(t, cfg.Librarian.Classifier.Enabled)
	assert.Equal(t, "judge-model", cfg.Librarian.RerankModel)
	assert.Equal(t, "/data", cfg.Storage.BaseDir)
	assert.False(t, cfg.Librarian.ReturnPassages, "the passages switch is off unless the arm asks for it")

	path2 := filepath.Join(t.TempDir(), "shoka.yaml")
	require.NoError(t, os.WriteFile(path2, []byte(ServerConfigYAML(arm, "/data", 19311, 19312, true)), 0o600))
	cfg2, err := config.Load(path2)
	require.NoError(t, err)
	assert.True(t, cfg2.Librarian.ReturnPassages)
	assert.Zero(t, cfg2.Librarian.ContextTokens, "no window is declared to get round the derivation")
}

func TestASetIsSelectedByAFixedRule(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestASetIsSelectedByAFixedRule")()
	qs := []libbench.SetQuestion{
		{ID: "a1", Source: "a", Query: "qa1", Answers: []string{"x1.md"}},
		{ID: "b1", Source: "b", Query: "qb1", Answers: []string{"y1.md"}},
		{ID: "a2", Source: "a", Query: "qa2", Answers: []string{"x2.md"}},
		{ID: "a3", Source: "a", Query: "qa3", Answers: []string{"x3.md"}},
		{ID: "b2", Source: "b", Query: " qb2 ", Answers: []string{"y2.md"}},
	}
	got := SelectSet("s", qs, 2, "ns", "p")
	var ids []string
	for _, g := range got {
		ids = append(ids, g.ID)
	}
	assert.Equal(t, []string{"s/a1", "s/b1", "s/a2", "s/b2"}, ids, "the first two of each source, in file order")
	assert.Equal(t, "qb2", got[3].Prompt)
	assert.Equal(t, []string{"y2.md"}, got[3].Needed)
}

func TestTheOperatorTasksNameTheirDocumentsBeforeTheRun(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheOperatorTasksNameTheirDocumentsBeforeTheRun")()
	ts, err := OperatorTasks()
	require.NoError(t, err)
	assert.Len(t, ts, 20)
	seen := map[string]bool{}
	for _, tk := range ts {
		assert.False(t, seen[tk.ID], "duplicate id %s", tk.ID)
		seen[tk.ID] = true
		assert.NotEmpty(t, tk.Needed, tk.ID)
		in := map[string]bool{}
		for _, b := range tk.Bearing {
			in[b] = true
		}
		for _, n := range tk.Needed {
			assert.True(t, in[n], "%s: needed %s is not in bearing", tk.ID, n)
		}
		assert.NotContains(t, strings.ToLower(tk.Prompt), "ask_the_librarian", "%s: a prompt must not name the tool", tk.ID)
		assert.NotContains(t, strings.ToLower(tk.Prompt), "semantic", "%s: a prompt must not steer", tk.ID)
	}
}

func TestANeededDocumentThatIsNotThereRefusesTheRun(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestANeededDocumentThatIsNotThereRefusesTheRun")()
	base := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(base, "ns", "p", "d"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(base, "ns", "p", "d", "a.md"), []byte("x"), 0o644))
	ok := Task{ID: "t", Set: OperatorSet, Namespace: "ns", Project: "p", Needed: []string{"d/a.md"}, Bearing: []string{"d/a.md"}}
	require.NoError(t, CheckNeeded(base, []Task{ok}))
	bad := ok
	bad.Needed = []string{"d/missing.md"}
	err := CheckNeeded(base, []Task{bad})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "d/missing.md")
}

func TestResultsAreReadForTheDocumentsTheyName(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestResultsAreReadForTheDocumentsTheyName")()
	docs, ask := ParseResult(ToolAsk, `{"answer":"abc [[ref:1]]","sources":[{"path":"a.md","snippet":"s"},{"path":"b.md"}],`+
		`"references":[{"marker":"[[ref:1]]","path":"a.md","status":"read"},{"marker":"[[ref:2]]","path":"c.md","status":"listed"}],"unindexed":3}`)
	require.NotNil(t, ask)
	assert.Len(t, ask.Sources, 2)
	assert.Len(t, ask.References, 2)
	assert.Equal(t, 3, ask.Unindexed)
	assert.Len(t, docs, 4)
	assert.Equal(t, "listed", ask.References[1].Status)

	docs, ask = ParseResult(ToolSearch, `{"matches":[{"path":"x.md","match":"exact"},{"path":"y.md","match":"semantic","similarity":0.5}]}`)
	assert.Nil(t, ask)
	require.Len(t, docs, 2)
	assert.Equal(t, 2, docs[1].Place)
	assert.Equal(t, "semantic", docs[1].Status)
	require.NotNil(t, docs[1].Resembles)

	docs, _ = ParseResult(ToolList, `{"files":["a/","a/b.md"],"modified_at":{}}`)
	assert.Len(t, docs, 2)
	docs, _ = ParseResult(ToolSearch, `not json: an error message`)
	assert.Empty(t, docs)
}

func TestACallIsJudgedAgainstTheNeededDocuments(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestACallIsJudgedAgainstTheNeededDocuments")()
	needed := []string{"d/a.md", "r/a.md"}
	lvl, got, missed, place := judgeAsk(&AskResult{Sources: []DocRef{{Path: "z.md"}, {Path: "./d/a.md"}}}, needed)
	assert.Equal(t, LevelYes, lvl)
	assert.Equal(t, []string{"d/a.md"}, got)
	assert.Equal(t, []string{"r/a.md"}, missed)
	assert.Equal(t, 2, place)

	lvl, _, _, place = judgeAsk(&AskResult{References: []DocRef{{Path: "r/a.md", Status: "listed"}}}, needed)
	assert.Equal(t, LevelPartly, lvl, "a document only listed was not read")
	assert.Equal(t, 1, place)

	lvl, got, missed, place = judgeAsk(&AskResult{Sources: []DocRef{{Path: "z.md"}}}, needed)
	assert.Equal(t, LevelNo, lvl)
	assert.Empty(t, got)
	assert.Equal(t, needed, missed)
	assert.Zero(t, place)
}

func TestARunIsAnalysedByStringComparisonOnly(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestARunIsAnalysedByStringComparisonOnly")()
	task := Task{ID: "t", Needed: []string{"d/a.md"}, Bearing: []string{"d/a.md", "d/b.md"}}
	in := func(s string) json.RawMessage { return json.RawMessage(s) }
	miss := &AskResult{Sources: []DocRef{{Path: "other.md"}}}

	r := Run{Calls: []Call{
		{Seq: 1, Tool: ToolAsk, Input: in(`{"question":"q"}`), Ask: miss, Docs: miss.Sources},
		{Seq: 2, Tool: ToolSearch, Input: in(`{"query":"q"}`), Docs: []DocRef{{Path: "d/a.md", Place: 1}}},
		{Seq: 3, Tool: ToolRead, Input: in(`{"path":"d/a.md"}`)},
	}, Final: "nothing to score here"}
	r.Analyze(task)
	assert.Equal(t, ToolAsk, r.Derived.FirstTool)
	assert.Equal(t, 1, r.Derived.AskCalls)
	assert.Equal(t, []string{"d/a.md"}, r.Derived.ReadNeeded)
	assert.Equal(t, []string{"d/a.md"}, r.Derived.ShownNeeded)
	assert.True(t, r.Derived.Reached)
	require.Len(t, r.Derived.Asks, 1)
	a := r.Derived.Asks[0]
	assert.Equal(t, LevelNo, a.Level)
	assert.True(t, a.LookedElsewhere, "the call fell short and the agent called other tools after it")
	assert.True(t, a.ReachedAfter)
	assert.Equal(t, []string{ToolSearch, ToolRead}, a.LaterCalls)
	require.Len(t, r.Derived.Searches, 1)
	so := r.Derived.Searches[0]
	assert.Equal(t, "exact", so.Mode, "an absent mode is the tool's default, exact")
	assert.Equal(t, []string{"d/a.md"}, so.Returned)
	assert.Equal(t, 1, so.Place)
	assert.False(t, so.Semantic)

	// A hybrid search whose result carries a semantic-labelled match is a result meaning contributed to.
	r2 := Run{Calls: []Call{{Seq: 1, Tool: ToolSearch, Input: in(`{"query":"q","mode":"hybrid"}`),
		Docs: []DocRef{{Path: "x.md", Place: 1, Status: "exact"}, {Path: "d/a.md", Place: 2, Status: "semantic"}}}}}
	r2.Analyze(task)
	require.Len(t, r2.Derived.Searches, 1)
	assert.True(t, r2.Derived.Searches[0].Semantic)
	assert.Equal(t, 2, r2.Derived.Searches[0].Place)

	// Named in the final text counts as reached; a path the agent never saw does not.
	r = Run{Calls: []Call{{Seq: 1, Tool: ToolSearch, Input: in(`{}`)}}, Final: "see reports/x/d/a.md for it"}
	r.Analyze(task)
	assert.Equal(t, []string{"d/a.md"}, r.Derived.NamedNeeded)
	assert.True(t, r.Derived.Reached)
	r = Run{Final: "no path here"}
	r.Analyze(task)
	assert.False(t, r.Derived.Reached)

	// A call that returned what was needed is not a miss, whatever the agent does next.
	hit := &AskResult{Sources: []DocRef{{Path: "d/a.md"}}}
	r = Run{Calls: []Call{{Seq: 1, Tool: ToolAsk, Input: in(`{"question":"q"}`), Ask: hit}, {Seq: 2, Tool: ToolSearch, Input: in(`{}`)}}}
	r.Analyze(task)
	assert.Equal(t, LevelYes, r.Derived.Asks[0].Level)
	assert.False(t, r.Derived.Asks[0].LookedElsewhere)
}

func TestTheLibrariansSearchesAreReadFromTheServerLogByTime(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheLibrariansSearchesAreReadFromTheServerLogByTime")()
	t0 := time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC)
	line := func(at time.Time, msg, tool, input string) string {
		b, _ := json.Marshal(map[string]any{"time": at, "level": "DEBUG", "msg": msg, "tool": tool, "input": input})
		return string(b) + "\n"
	}
	log := line(t0.Add(time.Second), "librarian: tool call", "search", `{"query":"inside the call"}`) +
		line(t0.Add(2*time.Second), "librarian: tool call", "read", `{"path":"x.md"}`) +
		line(t0.Add(time.Minute), "librarian: tool call", "search", `{"query":"outside the call"}`) +
		line(t0.Add(3*time.Second), "something else", "search", `{"query":"not a tool call"}`) +
		"not json at all\n"
	path := filepath.Join(t.TempDir(), "server.log")
	require.NoError(t, os.WriteFile(path, []byte(log), 0o600))
	ss, err := ReadLibrarianSearches(path)
	require.NoError(t, err)
	require.Len(t, ss, 2, "only the librarian's search tool calls are searches")

	runs := []Run{{Calls: []Call{{Tool: ToolAsk, Ask: &AskResult{}, StartedAt: t0, EndedAt: t0.Add(10 * time.Second)}}}}
	AttachSearches(runs, ss)
	assert.Equal(t, []string{"inside the call"}, runs[0].Calls[0].Ask.Searches)
}

func TestTheArmsDifferByExactlyOneTool(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheArmsDifferByExactlyOneTool")()
	var tools []*mcp.Tool
	for _, n := range ToolsOffered {
		tools = append(tools, &mcp.Tool{Name: n})
	}
	a := &Agent{tools: tools}
	with, without := a.ToolsFor(ArmWith), a.ToolsFor(ArmWithout)
	assert.Len(t, with, len(ToolsOffered))
	assert.Len(t, without, len(ToolsOffered)-1)
	for _, tl := range without {
		assert.NotEqual(t, ToolAsk, tl.Name)
	}
	for _, n := range ToolsOffered {
		assert.NotContains(t, SystemPrompt, n, "the standing prompt names no tool")
	}
}

type fakeIn struct {
	Namespace   string `json:"namespace,omitempty"`
	ProjectName string `json:"project_name"`
	Question    string `json:"question,omitempty"`
	Path        string `json:"path,omitempty"`
}
type fakeOut struct {
	Answer  string `json:"answer,omitempty"`
	Content string `json:"content,omitempty"`
	Sources []struct {
		Path string `json:"path"`
	} `json:"sources,omitempty"`
}

// fakeMessages is a stand-in for the Messages endpoint: it asks for a tool on the first request and ends
// on the second, and records the tool names it was offered.
type fakeMessages struct {
	mu      sync.Mutex
	offered [][]string
	calls   int
	first   string
}

func (f *fakeMessages) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
		Messages []json.RawMessage `json:"messages"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	f.mu.Lock()
	var names []string
	for _, tl := range req.Tools {
		names = append(names, tl.Name)
	}
	f.offered = append(f.offered, names)
	f.calls++
	n := len(req.Messages)
	f.mu.Unlock()
	w.Header().Set("content-type", "application/json")
	if n == 1 {
		tool, input := f.first, `{"project_name":"p","question":"q"}`
		if tool == ToolRead {
			input = `{"project_name":"p","path":"d/a.md"}`
		}
		fmt.Fprintf(w, `{"id":"m1","type":"message","role":"assistant","model":"m","stop_reason":"tool_use","content":[{"type":"tool_use","id":"tu1","name":%q,"input":%s}],"usage":{"input_tokens":100,"output_tokens":10}}`, tool, input)
		return
	}
	fmt.Fprint(w, `{"id":"m2","type":"message","role":"assistant","model":"m","stop_reason":"end_turn","content":[{"type":"text","text":"The answer is in d/a.md."}],"usage":{"input_tokens":200,"output_tokens":20}}`)
}

func TestTheLoopRunsATaskThroughARealMCPSessionAndRecordsTheTrace(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheLoopRunsATaskThroughARealMCPSessionAndRecordsTheTrace")()
	ctx := context.Background()
	srv := mcp.NewServer(&mcp.Implementation{Name: "fake-shoka", Version: "0"}, nil)
	handler := func(name string) func(context.Context, *mcp.CallToolRequest, fakeIn) (*mcp.CallToolResult, fakeOut, error) {
		return func(_ context.Context, _ *mcp.CallToolRequest, in fakeIn) (*mcp.CallToolResult, fakeOut, error) {
			out := fakeOut{}
			switch name {
			case ToolAsk:
				out.Answer = "an answer"
				out.Sources = append(out.Sources, struct {
					Path string `json:"path"`
				}{Path: "other.md"})
			case ToolRead:
				out.Content = "the text of " + in.Path
			}
			return nil, out, nil
		}
	}
	for _, n := range ToolsOffered {
		mcp.AddTool(srv, &mcp.Tool{Name: n, Description: "the product's description of " + n}, handler(n))
	}
	ct, st := mcp.NewInMemoryTransports()
	_, err := srv.Connect(ctx, st, nil)
	require.NoError(t, err)
	sess, err := mcp.NewClient(&mcp.Implementation{Name: "t", Version: "0"}, nil).Connect(ctx, ct, nil)
	require.NoError(t, err)
	defer sess.Close()

	task := Task{ID: "t1", Set: "s", Namespace: "ns", Project: "p", Prompt: "find out", Needed: []string{"d/a.md"}, Bearing: []string{"d/a.md"}}
	for _, arm := range []Arm{ArmWith, ArmWithout} {
		fm := &fakeMessages{first: ToolRead}
		if arm == ArmWith {
			fm.first = ToolAsk
		}
		ts := httptest.NewServer(fm)
		t.Setenv("ANTHROPIC_API_KEY", "test")
		ag, err := NewAgent(ctx, Config{Model: "client", MaxTurns: 5, MaxTokens: 100, CallTimeout: time.Minute, BaseURL: ts.URL}, sess)
		require.NoError(t, err)
		run := ag.RunTask(ctx, task, arm, 1)
		ts.Close()

		require.Equal(t, "end_turn", run.Stop, run.Err)
		assert.Equal(t, 2, run.Turns)
		assert.Equal(t, 2, run.Usage.Requests)
		assert.Equal(t, 300, run.Usage.InputTokens)
		assert.Equal(t, 30, run.Usage.OutputTokens)
		require.Len(t, run.Calls, 1)
		assert.True(t, run.Derived.Reached, "the final text names d/a.md")
		offered := fm.offered[0]
		if arm == ArmWith {
			assert.Contains(t, offered, ToolAsk)
			assert.Len(t, offered, len(ToolsOffered))
			require.NotNil(t, run.Calls[0].Ask)
			assert.Equal(t, LevelNo, run.Derived.Asks[0].Level)
			assert.Equal(t, ToolAsk, run.Derived.FirstTool)
		} else {
			assert.NotContains(t, offered, ToolAsk, "the without arm is not offered the tool")
			assert.Len(t, offered, len(ToolsOffered)-1)
			assert.Equal(t, []string{"d/a.md"}, run.Derived.ReadNeeded)
		}
	}
}

func TestTheTablesKeepTheArmsApartAndCountFromTheTrace(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheTablesKeepTheArmsApartAndCountFromTheTrace")()
	task := Task{ID: "t", Needed: []string{"d/a.md"}, Bearing: []string{"d/a.md"}}
	mk := func(arm Arm, first string, ncalls, tokens int, reached bool) Run {
		r := Run{Task: "t", Arm: arm, Usage: Usage{InputTokens: tokens}, WallMS: 2000}
		for i := 0; i < ncalls; i++ {
			r.Calls = append(r.Calls, Call{Tool: first})
		}
		r.Derived = Derived{FirstTool: first, Reached: reached}
		if first == ToolAsk {
			r.Derived.AskCalls = ncalls
		}
		return r
	}
	passages := mk(ArmPassages, ToolAsk, 1, 1500, true)
	passages.Calls[0].Tool = ToolAsk
	passages.Calls = append(passages.Calls, Call{Tool: ToolRead})
	runs := []Run{mk(ArmWith, ToolAsk, 2, 1000, true), mk(ArmWithout, ToolSearch, 5, 4000, true), passages}
	pairs := Pairs([]Task{task}, runs)
	u := UptakeOf(pairs)
	assert.Equal(t, 1, u.CheaperByTokens)
	assert.Equal(t, 1, u.FirstCallAskTokens)
	assert.Equal(t, 1, u.AskAnywhereTokens)
	up := UptakeOfPassages(pairs)
	assert.Equal(t, 1, up.CheaperByTokens, "the passages arm is set against the without arm, not the composing one")
	tot := Sum(pairs)
	assert.Equal(t, 1, tot.With.Reached)
	assert.Equal(t, 1, tot.Without.Reached)
	assert.Equal(t, 1, tot.Passages.Reached)
	assert.InDelta(t, 2, tot.With.Calls, 0)
	assert.InDelta(t, 5, tot.Without.Calls, 0)
	assert.InDelta(t, 2, tot.Passages.Calls, 0)
	assert.Equal(t, 1, tot.Passages.TasksReadAfter, "a read_file after the ask is counted")
	assert.Equal(t, 0, tot.With.TasksReadAfter)
	assert.Contains(t, TaskTable(pairs), "| t | 1/1 · 1/1 · 1/1 |")
}

func TestAPassagesResultIsCountedAndTheServersLogIsRead(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAPassagesResultIsCountedAndTheServersLogIsRead")()
	_, a := ParseResult(ToolAsk, `{"answer":"","passages":[{"marker":"[[ref:1]]","path":"d/a.md","status":"read","text":"abcd"},{"marker":"[[ref:2]]","path":"d/b.md","status":"listed","text":"ef"}]}`)
	require.NotNil(t, a)
	assert.Equal(t, 2, a.Passages)
	assert.Equal(t, 6, a.PassageChars)
	assert.Zero(t, a.AnswerLen)
	lvl, got, _, _ := judgeAsk(a, []string{"d/a.md"})
	assert.Equal(t, LevelYes, lvl, "a needed document among the passages' read rows is returned")
	assert.Equal(t, []string{"d/a.md"}, got)
	lvl, _, _, _ = judgeAsk(a, []string{"d/b.md"})
	assert.Equal(t, LevelPartly, lvl, "a needed document only listed with its snippet is partly returned")

	log := filepath.Join(t.TempDir(), "server.log")
	require.NoError(t, os.WriteFile(log, []byte(
		`{"time":"2026-10-24T10:00:00Z","level":"DEBUG","msg":"librarian: context window derived","tokens":1047576,"source":"resting"}`+"\n"+
			`{"time":"2026-10-24T10:00:05Z","level":"WARN","msg":"librarian: no answer at this budget; asking again with less","reason":"overflow-error","budget_tokens":1047576,"next_tokens":32768,"next_source":"corrected"}`+"\n"), 0o600))
	w, err := ReadWindow(log)
	require.NoError(t, err)
	assert.Equal(t, 1047576, w.Tokens)
	assert.Equal(t, "resting", w.Source)
	assert.Equal(t, 32768, w.Learned)
	assert.Equal(t, "corrected", w.LearnedSource)
	require.Len(t, w.Steps, 1)
	assert.Equal(t, "overflow-error", w.Steps[0].Reason)
}

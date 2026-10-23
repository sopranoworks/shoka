package agenttrial

// The client agent (directive section 1): a real agent loop, a commercial chat model as the client,
// Shoka's MCP tools as an agent has them. The tool descriptions and input schemas are the ones the
// running server lists, passed through unchanged; the prompt says what to find out and nothing about
// which tool to use; nothing steers the agent toward any tool and no tool is withdrawn but the one the
// "without" arm exists to leave out.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
)

// ToolsOffered are the tools the agent is given: the product's read side. The write and admin tools are
// not offered because the tasks are questions, and an agent that could rewrite the corpus mid-run would
// be measuring something else.
var ToolsOffered = []string{ToolAsk, ToolSearch, ToolRead, ToolList, ToolProjects, ToolSummary, ToolListSince}

// SystemPrompt is the agent's standing instruction, the same for every task and both arms. It names no tool.
const SystemPrompt = "You are an agent working for a user. Complete the task you are given using the tools you have. " +
	"When you are done, reply with your answer and the paths of the documents you relied on."

// Config is what a run needs of the client side.
type Config struct {
	// Model is the client model's id, supplied by the operator's invocation, never written in code.
	Model string
	// MaxTurns bounds one run's model requests: a bound on a loop that has not ended, not a budget the
	// agent is told about.
	MaxTurns int
	// MaxTokens is the cap on one reply.
	MaxTokens int64
	// CallTimeout bounds one tool call.
	CallTimeout time.Duration
	// BaseURL points the client at another endpoint than the provider's own; a test's stand-in. Empty is the provider's.
	BaseURL string
}

// Agent drives runs against one MCP session. The model is reached through the product's own client
// seam (pkg/librarian/llm), in its capturing form, because the wire response carries the token usage the
// neutral reply does not.
type Agent struct {
	cfg     Config
	model   *llm.CapturingClient
	session *mcp.ClientSession
	tools   []*mcp.Tool
}

// NewAgent connects the loop to a session and lists the tools the server offers. The key is read from
// the environment by the client; nothing here sees it.
func NewAgent(ctx context.Context, cfg Config, session *mcp.ClientSession) (*Agent, error) {
	lt, err := session.ListTools(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("tools/list: %w", err)
	}
	have := map[string]*mcp.Tool{}
	for _, t := range lt.Tools {
		have[t.Name] = t
	}
	var tools []*mcp.Tool
	for _, n := range ToolsOffered {
		t, ok := have[n]
		if !ok {
			return nil, fmt.Errorf("the server does not list %q", n)
		}
		tools = append(tools, t)
	}
	cc := llm.NewCapturingClient(llm.LLMConfig{Provider: llm.ProviderAnthropic, Model: cfg.Model, BaseURL: cfg.BaseURL})
	return &Agent{cfg: cfg, model: cc, session: session, tools: tools}, nil
}

// ToolsFor is the toolset an arm runs with.
func (a *Agent) ToolsFor(arm Arm) []*mcp.Tool {
	var out []*mcp.Tool
	for _, t := range a.tools {
		if arm == ArmWithout && t.Name == ToolAsk {
			continue
		}
		out = append(out, t)
	}
	return out
}

func toolDefs(tools []*mcp.Tool) ([]llm.ToolDef, error) {
	var out []llm.ToolDef
	for _, t := range tools {
		raw, err := json.Marshal(t.InputSchema)
		if err != nil {
			return nil, err
		}
		var sc struct {
			Properties map[string]any `json:"properties"`
			Required   []string       `json:"required"`
		}
		if err := json.Unmarshal(raw, &sc); err != nil {
			return nil, fmt.Errorf("%s: input schema: %w", t.Name, err)
		}
		out = append(out, llm.ToolDef{Name: t.Name, Description: t.Description, Properties: sc.Properties, Required: sc.Required})
	}
	return out, nil
}

// usageOf reads the token usage out of the exchanges the capturing client recorded since it was last
// emptied: the 200 responses' `usage` objects.
func usageOf(ex []llm.CapturedExchange) (u Usage) {
	for _, e := range ex {
		if e.StatusCode != 200 {
			continue
		}
		var raw struct {
			Usage struct {
				InputTokens              int `json:"input_tokens"`
				OutputTokens             int `json:"output_tokens"`
				CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
				CacheReadInputTokens     int `json:"cache_read_input_tokens"`
			} `json:"usage"`
		}
		if json.Unmarshal(e.ResponseBody, &raw) != nil {
			continue
		}
		u.Requests++
		u.InputTokens += raw.Usage.InputTokens
		u.OutputTokens += raw.Usage.OutputTokens
		u.CacheCreation += raw.Usage.CacheCreationInputTokens
		u.CacheRead += raw.Usage.CacheReadInputTokens
	}
	return u
}

// RunTask runs one task in one arm and returns the trace with its Derived fields filled.
func (a *Agent) RunTask(ctx context.Context, t Task, arm Arm, trial int) Run {
	run := Run{Task: t.ID, Set: t.Set, Arm: arm, Trial: trial, Model: a.cfg.Model, Started: time.Now()}
	tools, err := toolDefs(a.ToolsFor(arm))
	if err != nil {
		run.Stop, run.Err = "error", err.Error()
		return run
	}
	msgs := []llm.Message{{Role: llm.RoleUser, Content: []llm.Block{{Type: llm.BlockText, Text: t.Framed()}}}}
	seq := 0
	for turn := 1; turn <= a.cfg.MaxTurns; turn++ {
		a.model.Exchanges = nil // nothing is in flight: the runs are sequential
		params := llm.CreateMessageParams{System: SystemPrompt, Messages: msgs, Tools: tools, MaxTokens: int(a.cfg.MaxTokens)}
		reply, err := a.model.CreateMessage(ctx, params)
		var spent []llm.CapturedExchange
		if err != nil && ctx.Err() == nil {
			// The client makes no retry of its own (the product's dispatcher does, and this is not behind
			// it), so a transient refusal would end a run that the agent was not responsible for. One
			// retry, after a pause.
			spent = append(spent, a.model.Exchanges...)
			// DERIVED: the SDK's own first retry backoff is 0.5s (requestconfig.go: 0.5s x 2^retryCount);
			// this waits the second one's, 1s, because the first is what just failed.
			time.Sleep(time.Second)
			a.model.Exchanges = nil
			reply, err = a.model.CreateMessage(ctx, params)
		}
		u := usageOf(append(spent, a.model.Exchanges...))
		run.Usage.Requests += u.Requests
		run.Usage.InputTokens += u.InputTokens
		run.Usage.OutputTokens += u.OutputTokens
		run.Usage.CacheCreation += u.CacheCreation
		run.Usage.CacheRead += u.CacheRead
		if err != nil {
			run.Stop, run.Err = "error", err.Error()
			break
		}
		run.Turns = turn

		var results []llm.Block
		var text strings.Builder
		for _, blk := range reply.Content {
			switch blk.Type {
			case llm.BlockText:
				text.WriteString(blk.Text)
			case llm.BlockToolUse:
				seq++
				call := a.callTool(ctx, seq, turn, blk.Name, blk.Input)
				results = append(results, llm.Block{Type: llm.BlockToolResult, ToolUseID: blk.ID, Content: call.Result, IsError: call.IsError})
				run.Calls = append(run.Calls, call)
			}
		}
		if len(results) == 0 {
			run.Final = text.String()
			run.Stop = "end_turn"
			break
		}
		msgs = append(msgs, reply, llm.Message{Role: llm.RoleUser, Content: results})
		if turn == a.cfg.MaxTurns {
			run.Final = text.String()
			run.Stop = "turn_cap"
		}
	}
	run.WallMS = time.Since(run.Started).Milliseconds()
	run.Analyze(t)
	return run
}

func (a *Agent) callTool(ctx context.Context, seq, turn int, name string, input json.RawMessage) Call {
	c := Call{Seq: seq, Turn: turn, Tool: name, Input: input, StartedAt: time.Now()}
	var args map[string]any
	if len(input) > 0 {
		_ = json.Unmarshal(input, &args)
	}
	// DERIVED: the bound on one tool call is Config.CallTimeout, which the invocation states from the
	// server's own per-round-trip ceiling and step budget; this applies it and decides nothing.
	cctx, cancel := context.WithTimeout(ctx, a.cfg.CallTimeout)
	defer cancel()
	res, err := a.session.CallTool(cctx, &mcp.CallToolParams{Name: name, Arguments: args})
	c.EndedAt = time.Now()
	c.MS = c.EndedAt.Sub(c.StartedAt).Milliseconds()
	if err != nil {
		c.IsError, c.Result = true, "tool call failed: "+err.Error()
		return c
	}
	c.IsError = res.IsError
	var sb strings.Builder
	for _, ct := range res.Content {
		if tc, ok := ct.(*mcp.TextContent); ok {
			sb.WriteString(tc.Text)
		}
	}
	c.Result = sb.String()
	c.ResultChars = len(c.Result)
	if !c.IsError {
		c.Docs, c.Ask = ParseResult(name, c.Result)
	}
	return c
}

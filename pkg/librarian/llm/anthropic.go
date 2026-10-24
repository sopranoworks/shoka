package llm

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
	"github.com/anthropics/anthropic-sdk-go/packages/param"
)

// defaultMaxTokens caps a single model reply. The Anthropic API requires
// max_tokens; the librarian's answers and tool-call arguments are small, so a
// modest default suffices for both live and ollama.
const defaultMaxTokens = 2048

// anthropicClient adapts the official anthropic-sdk-go to the neutral Client
// seam. The SAME type serves live Anthropic and local ollama — the difference
// is entirely in the base URL / key / model passed to NewAnthropicClient.
type anthropicClient struct {
	client      anthropic.Client
	model       anthropic.Model
	maxTokens   int64
	temperature float64

	// baseURL decides whether the window derivation has anything to ask beyond the
	// SDK's typed answer. Empty means Anthropic's own service, whose ModelInfo is
	// definitive; a set value means something else may be listening, and only then
	// is the blind ladder worth a request. The SDK bakes the URL into its own
	// client, so it is kept here too — the same reason openaiClient keeps it.
	baseURL string

	// noTemperature is set when the endpoint has refused `temperature` for this model. A
	// model can deprecate the parameter (claude-haiku-5-5 answers 400 "`temperature` is
	// deprecated for this model"), and which models do is the vendor's to say and changes on
	// its schedule, so no model name is written here: the refusal is read once, the request is
	// sent again without the parameter, and later requests of this client omit it.
	noTemperature atomic.Bool
}

// newAnthropicClient builds a Client over the Anthropic SDK. A non-empty
// BaseURL points the SDK at an Anthropic-compatible endpoint (e.g. ollama's
// /v1/messages at http://localhost:11434); an empty BaseURL uses the real
// Anthropic API. No key option is set — the SDK reads ANTHROPIC_API_KEY from
// the environment (Shoka never handles the key).
func newAnthropicClient(cfg LLMConfig, extra ...option.RequestOption) Client {
	var opts []option.RequestOption
	if cfg.BaseURL != "" {
		opts = append(opts, option.WithBaseURL(cfg.BaseURL))
	}
	// The SDK's own two retries are OFF, and the dispatcher's one replaces them
	// (progress/2026-09-07-the-dispatcher-retries.md §1.2). With them on, a request
	// that reached this client was one, two or three attempts at the endpoint and
	// nothing above could tell which: the pool's handle closes Started once, the
	// worker saw one call and one outcome, and RequestTimeout — documented as the
	// ceiling on ONE round trip — bounded all three of them together. The retry is
	// now the pool worker's, where it is one decision for the three roles, visible,
	// and countable by a pin.
	opts = append(opts, option.WithMaxRetries(0))
	// extra is the capture's middleware (NewCapturingClient) and nothing else: the one thing
	// a capturing client differs by, added after every option the product sets.
	opts = append(opts, extra...)
	return &anthropicClient{
		client:      anthropic.NewClient(opts...),
		model:       anthropic.Model(cfg.Model),
		maxTokens:   defaultMaxTokens,
		temperature: cfg.Temperature,
		baseURL:     cfg.BaseURL,
	}
}

// CreateMessage performs one round-trip via client.Messages.New, converting
// neutral params in and the SDK reply out. It does NOT set tool_choice —
// ollama does not support it (design report §3.2); the loop lets the model
// choose to call a tool or answer.
func (a *anthropicClient) CreateMessage(ctx context.Context, params CreateMessageParams) (Message, error) {
	maxTokens := a.maxTokens
	if params.MaxTokens > 0 {
		maxTokens = int64(params.MaxTokens)
	}
	body := anthropic.MessageNewParams{
		Model:     a.model,
		MaxTokens: maxTokens,
		Messages:  toSDKMessages(params.Messages),
	}
	if !a.noTemperature.Load() {
		body.Temperature = anthropic.Float(a.temperature)
	}
	if params.System != "" {
		body.System = []anthropic.TextBlockParam{{Text: params.System}}
	}
	if len(params.Tools) > 0 {
		body.Tools = toSDKTools(params.Tools)
	}

	resp, err := a.client.Messages.New(ctx, body)
	if err != nil && body.Temperature.Valid() && refusesTemperature(err) {
		a.noTemperature.Store(true)
		body.Temperature = param.Opt[float64]{}
		resp, err = a.client.Messages.New(ctx, body)
	}
	if err != nil {
		return Message{}, err
	}
	return fromSDKMessage(resp), nil
}

// refusesTemperature reports an endpoint's 400 that names the `temperature` parameter: the
// model does not take it. It reads the endpoint's own words and the status, nothing else.
func refusesTemperature(err error) bool {
	var aerr *anthropic.Error
	return errors.As(err, &aerr) && aerr.StatusCode == http.StatusBadRequest &&
		strings.Contains(aerr.Error(), "`temperature`")
}

// toSDKMessages converts neutral messages to SDK MessageParams.
func toSDKMessages(msgs []Message) []anthropic.MessageParam {
	out := make([]anthropic.MessageParam, 0, len(msgs))
	for _, m := range msgs {
		blocks := make([]anthropic.ContentBlockParamUnion, 0, len(m.Content))
		for _, b := range m.Content {
			switch b.Type {
			case BlockText:
				blocks = append(blocks, anthropic.NewTextBlock(b.Text))
			case BlockToolUse:
				// json.RawMessage marshals to its raw bytes, so the original
				// argument JSON round-trips unchanged.
				blocks = append(blocks, anthropic.NewToolUseBlock(b.ID, b.Input, b.Name))
			case BlockToolResult:
				blocks = append(blocks, anthropic.NewToolResultBlock(b.ToolUseID, b.Content, b.IsError))
			}
		}
		// A turn with no usable blocks would serialize to an empty content array,
		// which the Anthropic API (and ollama's Anthropic-compat endpoint) reject.
		// This mirrors the empty-content guard in the OpenAI path: a block-less
		// reply (e.g. a model that returned neither text nor tool_use) must still
		// carry a non-empty content block. A single space is the minimal value
		// that satisfies the "text content blocks must be non-empty" rule.
		if len(blocks) == 0 {
			blocks = append(blocks, anthropic.NewTextBlock(" "))
		}
		if m.Role == RoleAssistant {
			out = append(out, anthropic.NewAssistantMessage(blocks...))
		} else {
			out = append(out, anthropic.NewUserMessage(blocks...))
		}
	}
	return out
}

// toSDKTools converts neutral tool definitions to SDK tool params.
func toSDKTools(tools []ToolDef) []anthropic.ToolUnionParam {
	out := make([]anthropic.ToolUnionParam, 0, len(tools))
	for _, t := range tools {
		schema := anthropic.ToolInputSchemaParam{
			Properties: t.Properties,
			Required:   t.Required,
		}
		tu := anthropic.ToolUnionParamOfTool(schema, t.Name)
		if t.Description != "" {
			tu.OfTool.Description = anthropic.String(t.Description)
		}
		out = append(out, tu)
	}
	return out
}

// fromSDKMessage converts an SDK reply to a neutral assistant Message, keeping
// only the text and tool_use blocks the loop acts on.
func fromSDKMessage(resp *anthropic.Message) Message {
	out := Message{Role: RoleAssistant, RawResponse: rawSnapshot(resp)}
	// This SDK nests differently: StopReason is a TYPED value on the Message
	// itself, not per-choice, and the count is Usage.InputTokens.
	// (anthropic-sdk-go@v1.51.0 message.go:3528, :8313.)
	out.Overflow.Truncated = truncatedFromStop(string(resp.StopReason))
	out.Overflow.PromptTokens = int(resp.Usage.InputTokens)
	for _, blk := range resp.Content {
		switch blk.Type {
		case "text":
			out.Content = append(out.Content, Block{Type: BlockText, Text: blk.Text})
		case "tool_use":
			out.Content = append(out.Content, Block{
				Type:  BlockToolUse,
				ID:    blk.ID,
				Name:  blk.Name,
				Input: blk.Input,
			})
		}
	}
	return out
}

// ContextWindow implements ContextWindower.
//
// Anthropic's models endpoint DOES carry the window: ModelInfo.MaxInputTokens,
// documented as "Maximum input context window size in tokens for this model"
// (confirmed 2026-08-01 — an earlier design assumed it did not and reached for a
// table, which was wrong). Authoritative, one cheap GET, no inference.
//
// A zero is treated as "not reported" rather than as a window of zero, since the
// field is required-but-may-be-unset for some entries.
//
// # When the typed answer is empty (2026-08-05)
//
// Models.Get requests {base}/v1/models/{model} and reads exactly one field. Until
// this change, a response without max_input_tokens ended the derivation at the
// floor — which is what an Anthropic-COMPATIBLE server produces, because the field
// belongs to Anthropic's own ModelInfo and nothing obliges anyone else to serve it.
// Measured on the machine this was found on: ollama serves an Anthropic-style
// /v1/messages, its models metadata is OpenAI-shaped, and so `provider: anthropic`
// derived 4,096 while `provider: openai` against the SAME server and model derived
// 131,072.
//
// So an empty typed answer now falls through to the shared blind ladder, and only
// when a base_url is configured. That gate is not an inference about who is
// listening: with no base_url this IS Anthropic's own service, its ModelInfo is the
// definitive statement, and Models.Get has already requested the one URL a blind
// read would request — there is nothing further to ask. With a base_url set there
// may be, so it is asked.
func (c *anthropicClient) ContextWindow(ctx context.Context) (int, string, error) {
	if info, err := c.client.Models.Get(ctx, string(c.model), anthropic.ModelGetParams{}); err == nil && info != nil && info.MaxInputTokens > 0 {
		return int(info.MaxInputTokens), WindowSourceAPI, nil
	}
	if base := strings.TrimSpace(c.baseURL); base != "" {
		if n := blindWindow(ctx, base, string(c.model), "/v1/models"); n > 0 {
			return n, WindowSourceAPI, nil
		}
	}
	// Nothing stated: the budget starts from the resting window and the correction
	// descends. The typed read's own error is not returned as one - it would leave the
	// caller at a floor that can never be refused for size (RestingWindowTokens).
	return RestingWindowTokens(), WindowSourceResting, nil
}

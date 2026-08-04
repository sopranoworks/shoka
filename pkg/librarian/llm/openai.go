package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
	"github.com/openai/openai-go/v3/shared"
)

// openaiClient adapts the official openai-go SDK to the neutral Client seam,
// behind the same CreateMessage round-trip the tool-call loop drives. Like the
// Anthropic client, only the base URL varies (set for ollama's
// OpenAI-compatible /v1/chat/completions); the key comes from OPENAI_API_KEY in
// the environment, never from config.
type openaiClient struct {
	client      openai.Client
	model       string
	maxTokens   int64
	temperature float64
	// baseURL is retained because it decides HOW the context window is derived: an
	// empty value means hosted OpenAI (published-name table), a set one means a
	// local runtime whose name is not a stable identifier and which must be asked
	// directly. The SDK bakes the URL into its own client, so it is kept here too.
	baseURL string
}

// newOpenAIClient builds a Client over the OpenAI SDK. A non-empty BaseURL
// points it at an OpenAI-compatible endpoint (e.g. ollama at
// http://localhost:11434/v1); an empty BaseURL uses OpenAI's production default.
// No key option is set — the SDK reads OPENAI_API_KEY from the environment.
func newOpenAIClient(cfg LLMConfig) Client {
	var opts []option.RequestOption
	if cfg.BaseURL != "" {
		opts = append(opts, option.WithBaseURL(cfg.BaseURL))
	}
	return &openaiClient{
		client:      openai.NewClient(opts...),
		model:       cfg.Model,
		maxTokens:   defaultMaxTokens,
		temperature: cfg.Temperature,
		baseURL:     cfg.BaseURL,
	}
}

// CreateMessage performs one round-trip via Chat.Completions.New, converting
// neutral params in and the SDK reply out. It does NOT set tool_choice — ollama
// does not support it; the loop lets the model choose to call a tool or answer.
func (o *openaiClient) CreateMessage(ctx context.Context, params CreateMessageParams) (Message, error) {
	body := openai.ChatCompletionNewParams{
		Model:               o.model,
		MaxCompletionTokens: openai.Int(o.maxTokens),
		Temperature:         openai.Float(o.temperature),
		Messages:            toOpenAIMessages(params.System, params.Messages),
	}
	if len(params.Tools) > 0 {
		body.Tools = toOpenAITools(params.Tools)
	}

	resp, err := o.client.Chat.Completions.New(ctx, body)
	if err != nil {
		return Message{}, err
	}
	return fromOpenAIMessage(resp), nil
}

// toOpenAIMessages converts neutral messages to OpenAI chat messages. A neutral
// user turn may carry text and/or tool_result blocks (the latter become OpenAI
// tool messages); an assistant turn carries text and/or tool_use blocks (the
// latter become assistant tool_calls).
func toOpenAIMessages(system string, msgs []Message) []openai.ChatCompletionMessageParamUnion {
	var out []openai.ChatCompletionMessageParamUnion
	if system != "" {
		out = append(out, openai.SystemMessage(system))
	}
	for _, m := range msgs {
		switch m.Role {
		case RoleAssistant:
			var text string
			var toolCalls []openai.ChatCompletionMessageToolCallUnionParam
			for _, b := range m.Content {
				switch b.Type {
				case BlockText:
					text += b.Text
				case BlockToolUse:
					toolCalls = append(toolCalls, openai.ChatCompletionMessageToolCallUnionParam{
						OfFunction: &openai.ChatCompletionMessageFunctionToolCallParam{
							ID: b.ID,
							Function: openai.ChatCompletionMessageFunctionToolCallFunctionParam{
								Name:      b.Name,
								Arguments: string(b.Input),
							},
						},
					})
				}
			}
			var asst openai.ChatCompletionAssistantMessageParam
			switch {
			case text != "":
				asst.Content.OfString = openai.String(text)
			case len(toolCalls) == 0:
				// An assistant turn with neither text nor tool_calls must still
				// carry a content field. gpt-oss:20b sometimes replies with empty
				// content (its text lands in the non-standard "reasoning" field)
				// and no tool_calls; fromOpenAIMessage then yields a block-less
				// assistant Message. Emitting that as bare {"role":"assistant"}
				// makes OpenAI-compatible endpoints (ollama) reject the whole
				// request with 400 "invalid message content type: <nil>". An empty
				// string keeps the message well-formed.
				asst.Content.OfString = openai.String("")
			}
			asst.ToolCalls = toolCalls
			out = append(out, openai.ChatCompletionMessageParamUnion{OfAssistant: &asst})
		default: // RoleUser
			for _, b := range m.Content {
				switch b.Type {
				case BlockText:
					out = append(out, openai.UserMessage(b.Text))
				case BlockToolResult:
					out = append(out, openai.ToolMessage(b.Content, b.ToolUseID))
				}
			}
		}
	}
	return out
}

// toOpenAITools converts neutral tool definitions to OpenAI function tools.
func toOpenAITools(tools []ToolDef) []openai.ChatCompletionToolUnionParam {
	out := make([]openai.ChatCompletionToolUnionParam, 0, len(tools))
	for _, t := range tools {
		fn := shared.FunctionDefinitionParam{
			Name: t.Name,
			Parameters: shared.FunctionParameters{
				"type":       "object",
				"properties": t.Properties,
				"required":   t.Required,
			},
		}
		if t.Description != "" {
			fn.Description = openai.String(t.Description)
		}
		out = append(out, openai.ChatCompletionFunctionTool(fn))
	}
	return out
}

// openaiEmbedder adapts the openai-go SDK's Embeddings service.
type openaiEmbedder struct {
	client openai.Client
	model  string
}

func newOpenAIEmbedder(cfg LLMConfig) Embedder {
	var opts []option.RequestOption
	if cfg.BaseURL != "" {
		opts = append(opts, option.WithBaseURL(cfg.BaseURL))
	}
	return &openaiEmbedder{
		client: openai.NewClient(opts...),
		model:  cfg.Model,
	}
}

func (e *openaiEmbedder) Embed(ctx context.Context, text string) (*EmbeddingVector, error) {
	resp, err := e.client.Embeddings.New(ctx, openai.EmbeddingNewParams{
		Model: openai.EmbeddingModel(e.model),
		Input: openai.EmbeddingNewParamsInputUnion{OfString: openai.String(text)},
	})
	if err != nil {
		return nil, err
	}
	if len(resp.Data) == 0 {
		return nil, fmt.Errorf("embedding response contained no data")
	}
	embedding := resp.Data[0].Embedding
	return &EmbeddingVector{
		Model:      resp.Model,
		Dimensions: len(embedding),
		Values:     embedding,
	}, nil
}

// fromOpenAIMessage converts an OpenAI reply to a neutral assistant Message,
// keeping the text and the function tool_calls the loop acts on.
func fromOpenAIMessage(resp *openai.ChatCompletion) Message {
	out := Message{Role: RoleAssistant, RawResponse: rawSnapshot(resp)}
	// The verdict, reached with THIS SDK's field names and types: a plain-string
	// FinishReason nested per-choice, and CompletionUsage.PromptTokens.
	// (openai-go/v3@v3.41.0 chatcompletion.go:258, completion.go:177.)
	out.Overflow.PromptTokens = int(resp.Usage.PromptTokens)
	if len(resp.Choices) == 0 {
		return out
	}
	out.Overflow.Truncated = truncatedFromStop(resp.Choices[0].FinishReason)
	msg := resp.Choices[0].Message
	if msg.Content != "" {
		out.Content = append(out.Content, Block{Type: BlockText, Text: msg.Content})
	}
	for _, tc := range msg.ToolCalls {
		if tc.Type != "" && tc.Type != "function" {
			continue
		}
		out.Content = append(out.Content, Block{
			Type:  BlockToolUse,
			ID:    tc.ID,
			Name:  tc.Function.Name,
			Input: json.RawMessage(tc.Function.Arguments),
		})
	}
	return out
}

// ContextWindow implements ContextWindower.
//
// Hosted OpenAI exposes NOTHING: /v1/models returns id, object, created and
// owned_by, with no capability or window information (confirmed 2026-08-01), so the
// published-name table is the mechanism — legitimate precisely because a managed
// API's name is a stable identifier. An unrecognised name yields FloorManaged, not
// 4096.
//
// With a base_url set the endpoint is a local runtime (ollama, LM Studio, other),
// where the name is NOT an identifier and the table must not be used. See
// localRuntimeWindow for why /api/ps is preferred over /api/show.
func (c *openaiClient) ContextWindow(ctx context.Context) (int, string, error) {
	if strings.TrimSpace(c.baseURL) != "" {
		return localRuntimeWindow(ctx, c.baseURL, c.model)
	}
	if n, ok := ManagedWindow(c.model); ok {
		return n, WindowSourceTable, nil
	}
	return FloorManaged, WindowSourceFallback, nil
}

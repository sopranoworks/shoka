package llm

import (
	"time"

	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
	"github.com/openai/openai-go/v3/shared"

	"github.com/sopranoworks/shoka/pkg/vector"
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
	// requestTimeout is the per-round-trip ceiling from LLMConfig.RequestTimeout.
	// Zero means none; see requestBound.
	requestTimeout time.Duration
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
	// The SDK's own two retries are OFF, and the dispatcher's one replaces them
	// (progress/2026-09-07-the-dispatcher-retries.md §1.2). With them on, a request
	// that reached this client was one, two or three attempts at the endpoint and
	// nothing above could tell which: the pool's handle closes Started once, the
	// worker saw one call and one outcome, and RequestTimeout — documented as the
	// ceiling on ONE round trip — bounded all three of them together. The retry is
	// now the pool worker's, where it is one decision for the three roles, visible,
	// and countable by a pin.
	opts = append(opts, option.WithMaxRetries(0))
	return &openaiClient{
		client:         openai.NewClient(opts...),
		model:          cfg.Model,
		maxTokens:      defaultMaxTokens,
		temperature:    cfg.Temperature,
		baseURL:        cfg.BaseURL,
		requestTimeout: cfg.RequestTimeout,
	}
}

// CreateMessage performs one round-trip via Chat.Completions.New, converting
// neutral params in and the SDK reply out. It does NOT set tool_choice — ollama
// does not support it; the loop lets the model choose to call a tool or answer.
func (o *openaiClient) CreateMessage(ctx context.Context, params CreateMessageParams) (Message, error) {
	ctx, cancel := requestBound(ctx, o.requestTimeout)
	defer cancel()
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
	// baseURL is retained for the same reason openaiClient retains it: it is where the
	// endpoint's own metadata is read from when it is asked what input it will take
	// (statedInputCapacity). An empty value means the SDK's default, hosted OpenAI.
	baseURL string
	// requestTimeout is the per-request ceiling from LLMConfig.RequestTimeout — the SAME
	// field, applied the same way, as openaiClient.requestTimeout above. Until 2026-08-30
	// this struct had no such field: newOpenAIEmbedder built its client from the base URL
	// alone and dropped the value, so an embedding request ran for as long as its caller's
	// context allowed, and on 2026-08-29 the same unanswered probe cost one gate 90s,
	// another 600s, another 900s and another 1801s. Zero means none; see requestBound.
	requestTimeout time.Duration
}

func newOpenAIEmbedder(cfg LLMConfig) Embedder {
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
	return &openaiEmbedder{
		client:         openai.NewClient(opts...),
		model:          cfg.Model,
		baseURL:        cfg.BaseURL,
		requestTimeout: cfg.RequestTimeout,
	}
}

// statedInputCapacity reads what the endpoint says about the embedding model's input
// limit, and sends it nothing to embed.
//
// It is the SAME field-name walk the chat window uses (blindWindow): the openai style's
// models path, then each compatible implementation's own documented route. Reading field
// NAMES rather than branching on the configured provider is the whole design there and it
// carries over unchanged — an operator may put llama.cpp, ollama, LM Studio, vLLM or a
// proxy behind one address and this is read correctly or reports nothing.
//
// What it deliberately does NOT read is /props. llama.cpp serves an n_ctx there and it is
// the CHAT model's — measured 2026-09-02 at 32768 against an embedder serving 512, sixty-
// four times over. A client that read it would have made the bound worse while looking
// like it was asking the endpoint.
//
// It reports InputSourceNone far more often than not: hosted OpenAI's /v1/models carries
// no window, and neither does llama.cpp's. That is the ordinary answer and the caller has
// rungs below this one.
func (e *openaiEmbedder) statedInputCapacity(ctx context.Context) InputCapacity {
	base := strings.TrimSpace(e.baseURL)
	if base == "" {
		base = defaultOpenAIBase
	}
	if n := blindWindow(ctx, base, e.model, "/models"); n > 0 {
		return InputCapacity{Tokens: n, Source: InputSourceAPI}
	}
	return InputCapacity{Source: InputSourceNone}
}

func (e *openaiEmbedder) Embed(ctx context.Context, text string) (*vector.EvaluationVector, error) {
	// The ceiling starts HERE, when the request is issued, and not when the caller asked
	// for it: a wait in the embedding pool (pool.go) is bounded by the caller's
	// context alone, and a request that had to wait its turn still gets the whole ceiling.
	rctx, cancel := requestBound(ctx, e.requestTimeout)
	defer cancel()
	resp, err := e.client.Embeddings.New(rctx, openai.EmbeddingNewParams{
		Model: openai.EmbeddingModel(e.model),
		Input: openai.EmbeddingNewParamsInputUnion{OfString: openai.String(text)},
	})
	if err != nil {
		return nil, ceilingError(ctx, e.requestTimeout, err)
	}
	if len(resp.Data) == 0 {
		return nil, fmt.Errorf("embedding response contained no data")
	}
	// The norm is settled HERE, when the embedder answers — and so is the
	// validation, so a backend that answers successfully and uselessly (empty,
	// all-zero, non-finite) is an error from this call rather than a stored value
	// every later reader must guard against.
	return vector.New(resp.Data[0].Embedding)
}

// EmbedBatch sends every text in ONE request, which is what the endpoint's array input is
// for. Measured against this environment's ollama + nomic-embed-text, the vectors are
// BYTE-IDENTICAL to the ones the same texts produce one at a time — batching changes what
// the transport carries, not what the model computes.
//
// The response is placed by each datum's Index rather than by arrival order. The API
// documents Index as "the index of the embedding in the list of embeddings", so it is the
// authority on which input a vector belongs to; relying on array order instead would be
// relying on something the contract does not promise, and a silent mis-association would
// put one document's vector under another document's chunk.
func (e *openaiEmbedder) EmbedBatch(ctx context.Context, texts []string) ([]*vector.EvaluationVector, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	// One batch is one request, so it gets one ceiling — the same as a single text. See
	// Embed for when it starts.
	rctx, cancel := requestBound(ctx, e.requestTimeout)
	defer cancel()
	resp, err := e.client.Embeddings.New(rctx, openai.EmbeddingNewParams{
		Model: openai.EmbeddingModel(e.model),
		Input: openai.EmbeddingNewParamsInputUnion{OfArrayOfStrings: texts},
	})
	if err != nil {
		return nil, ceilingError(ctx, e.requestTimeout, err)
	}
	if len(resp.Data) != len(texts) {
		return nil, fmt.Errorf("embedding response carried %d vectors for %d inputs", len(resp.Data), len(texts))
	}
	out := make([]*vector.EvaluationVector, len(texts))
	for _, d := range resp.Data {
		if d.Index < 0 || int(d.Index) >= len(out) {
			return nil, fmt.Errorf("embedding response index %d is outside the %d inputs sent", d.Index, len(texts))
		}
		if out[d.Index] != nil {
			return nil, fmt.Errorf("embedding response repeated index %d", d.Index)
		}
		ev, verr := vector.New(d.Embedding)
		if verr != nil {
			return nil, fmt.Errorf("embedding response vector for input %d: %w", d.Index, verr)
		}
		out[d.Index] = ev
	}
	for i, v := range out {
		if v == nil {
			return nil, fmt.Errorf("embedding response carried no vector for input %d", i)
		}
	}
	return out, nil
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

// ContextWindow implements ContextWindower, blind.
//
// It reads the ONE thing the openai style documents about a model — GET /v1/models
// and /v1/models/{id} — and takes a window from whatever field the response
// carries. It does not ask who is on the other end, and it must not: an operator
// may swap ollama, LM Studio, vLLM or OpenAI itself behind one address without
// telling Shoka, and a proxy makes the address say nothing about the backend at
// all.
//
// What that yields in practice, measured and cited in window.go: OpenAI's own
// service and ollama both return id/object/created/owned_by and no window, so the
// read finds nothing; LM Studio and vLLM add fields that state it, so it does.
//
// When the read finds nothing the published-name table is tried, and it is
// deliberately LAST. A name is weaker evidence than a response — anything can
// answer to the name "gpt-4o" — so it never overrides a number the backend stated,
// and it is reported as source "table" so a wrong budget is diagnosable. An
// unrecognised name yields the floor, never a guess.
func (c *openaiClient) ContextWindow(ctx context.Context) (int, string, error) {
	base := strings.TrimSpace(c.baseURL)
	if base == "" {
		base = defaultOpenAIBase
	}
	// 1 and 2. The style's own endpoint read by field name — which also carries LM
	//    Studio's and vLLM's fields — then, if nothing answered (which OBSERVES that
	//    this is not the vendor's own service), each compatible implementation asked
	//    its documented way. Since 2026-08-05 that ladder is `blindWindow`, shared
	//    with the anthropic and gemini clients; the behaviour here is unchanged.
	if n := blindWindow(ctx, base, c.model, "/models"); n > 0 {
		return n, WindowSourceAPI, nil
	}
	if n, ok := ManagedWindow(c.model); ok {
		return n, WindowSourceTable, nil
	}
	// Nothing stated and no recognised name. The floor depends on what kind of
	// backend stayed silent, and with no base_url the caller is on a managed API.
	if strings.TrimSpace(c.baseURL) == "" {
		return FloorManaged, WindowSourceFallback, nil
	}
	return FloorLocal, WindowSourceFallback, nil
}

// defaultOpenAIBase is where the SDK points when no base_url is configured. It is
// used only to address the documented models path; nothing is inferred from it.
const defaultOpenAIBase = "https://api.openai.com/v1"

package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"

	"google.golang.org/genai"

	"github.com/sopranoworks/shoka/pkg/vector"
)

// geminiClient adapts the official google.golang.org/genai SDK to the neutral
// Client seam, behind the same one-round-trip CreateMessage the loop drives.
// Like the anthropic/openai clients, only the base URL varies (HTTPOptions.BaseURL,
// for a proxy/gateway); the key is read by the SDK from the environment —
// GEMINI_API_KEY or GOOGLE_API_KEY (GOOGLE_API_KEY wins if both are set) — never
// from config. The native genai function-calling surface (functionDeclarations /
// functionCall / functionResponse) is used, not Gemini's OpenAI-compat endpoint:
// that compat path would just be openai-go pointed at a Gemini base URL (already
// the openai provider) and would never exercise a Gemini SDK.
//
// The genai SDK validates auth at construction (unlike the anthropic/openai SDKs,
// whose constructors never fail), so the underlying client is built LAZILY on
// first use. That keeps newGeminiClient non-failing — matching the other
// constructors and the registration invariant (a missing key surfaces via the
// health-check / first call; it does not prevent the tool from registering).
type geminiClient struct {
	cfg       LLMConfig
	maxTokens int32

	once    sync.Once
	client  *genai.Client
	initErr error

	// transport, when set, carries every request of the genai client. It is the capture's
	// (NewCapturingClient) and nothing else; nil is the SDK's own transport.
	transport http.RoundTripper
}

// newGeminiClient builds a Client over the genai SDK. A non-empty BaseURL points
// the SDK at a custom endpoint (proxy/gateway); an empty BaseURL uses Gemini's
// production default. No key is set in config — the SDK reads it from the
// environment (Shoka never handles the key).
func newGeminiClient(cfg LLMConfig) Client {
	return &geminiClient{cfg: cfg, maxTokens: defaultMaxTokens}
}

// ensure lazily constructs the genai client. genai.NewClient verifies that some
// auth (env key) or a custom base URL is present, so construction can fail — we
// defer it here rather than in the constructor so a missing key never prevents
// the tool from registering (it is reported by the health-check instead).
func (g *geminiClient) ensure(ctx context.Context) (*genai.Client, error) {
	g.once.Do(func() {
		cc := &genai.ClientConfig{Backend: genai.BackendGeminiAPI}
		if g.cfg.BaseURL != "" {
			cc.HTTPOptions = genai.HTTPOptions{BaseURL: g.cfg.BaseURL}
		}
		if g.transport != nil {
			cc.HTTPClient = &http.Client{Transport: g.transport}
		}
		g.client, g.initErr = genai.NewClient(ctx, cc)
	})
	return g.client, g.initErr
}

// CreateMessage performs one round-trip via Models.GenerateContent, converting
// neutral params in and the SDK reply out. It does NOT constrain tool choice; the
// loop lets the model choose to call a tool or answer.
func (g *geminiClient) CreateMessage(ctx context.Context, params CreateMessageParams) (Message, error) {
	client, err := g.ensure(ctx)
	if err != nil {
		return Message{}, err
	}

	maxTokens := g.maxTokens
	if params.MaxTokens > 0 {
		maxTokens = int32(params.MaxTokens)
	}
	temp := float32(g.cfg.Temperature)
	cfg := &genai.GenerateContentConfig{MaxOutputTokens: maxTokens, Temperature: &temp}
	if params.System != "" {
		cfg.SystemInstruction = &genai.Content{Parts: []*genai.Part{{Text: params.System}}}
	}
	if len(params.Tools) > 0 {
		cfg.Tools = toGeminiTools(params.Tools)
	}

	resp, err := client.Models.GenerateContent(ctx, g.cfg.Model, toGeminiContents(params.Messages), cfg)
	if err != nil {
		return Message{}, err
	}
	if uerr := unusableGeminiReply(resp); uerr != nil {
		return Message{}, uerr
	}
	return fromGeminiResponse(resp), nil
}

// unusableGeminiReply names a response that ended for a reason other than finishing and carries
// neither text nor a tool call: Gemini's MALFORMED_FUNCTION_CALL (the model tried to call a tool
// and the call did not parse - observed against a request that declared NO tools, whose system
// prompt nonetheless tells the model to use them), and its SAFETY, RECITATION and other refusals.
//
// Without this such a response became a Message with no content, and a caller read an empty
// reply as the model having said nothing - the librarian's reduction recorded it as "(no relevant
// content)" about a document the model never judged. It is an error now, with the endpoint's own
// reason and message, so a caller marks the request as not served instead of as empty. A reply
// that finished (STOP) or ran out of tokens (MAX_TOKENS) is the model's, empty or not, and is
// returned as it always was; so is any reply that carries a part.
func unusableGeminiReply(resp *genai.GenerateContentResponse) error {
	if resp == nil || len(resp.Candidates) == 0 {
		return nil
	}
	c := resp.Candidates[0]
	switch c.FinishReason {
	case "", genai.FinishReasonStop, genai.FinishReasonMaxTokens:
		return nil
	}
	if c.Content != nil {
		for _, p := range c.Content.Parts {
			if p != nil && !p.Thought && (p.FunctionCall != nil || p.Text != "") {
				return nil
			}
		}
	}
	detail := strings.TrimSpace(c.FinishMessage)
	if len(detail) > 200 {
		detail = detail[:200] + "…"
	}
	// The genai SDK copies FinishMessage from some backends' responses and not others (the
	// Developer API's is dropped on the way in), so the reason is the part that is always there.
	if detail != "" {
		detail = ": " + detail
	}
	return fmt.Errorf("gemini: the response ended with %s and carried neither text nor a tool call%s",
		c.FinishReason, detail)
}

// geminiPendingCall pairs a tool_use ID with its function name, so a later
// tool_result (which carries only the ID) can be given the name Gemini's
// FunctionResponse requires.
type geminiPendingCall struct{ id, name string }

// toGeminiContents converts neutral messages to genai Contents. The assistant
// role maps to Gemini's "model"; user and tool-result turns map to "user".
//
// Gemini's FunctionResponse requires the function NAME, but the neutral
// tool_result block carries only the originating tool_use ID. The id→name pairing
// lives in the assistant tool_use blocks earlier in the same message list, so we
// resolve it here. Gemini's Developer API may emit empty function-call IDs (it
// correlates by name + order), so we match by ID when one is present and fall
// back to call order otherwise.
func toGeminiContents(msgs []Message) []*genai.Content {
	var pending []geminiPendingCall
	out := make([]*genai.Content, 0, len(msgs))

	for _, m := range msgs {
		role := genai.RoleUser
		if m.Role == RoleAssistant {
			role = genai.RoleModel
		}
		parts := make([]*genai.Part, 0, len(m.Content))
		for _, b := range m.Content {
			switch b.Type {
			case BlockText:
				parts = append(parts, &genai.Part{Text: b.Text, ThoughtSignature: b.OpaqueRoundTrip})
			case BlockToolUse:
				pending = append(pending, geminiPendingCall{id: b.ID, name: b.Name})
				// Rebuilding this part from the neutral block is what stripped the
				// signature and made Gemini reject every second round-trip with 400.
				// The bytes go back exactly as they arrived — never parsed, never
				// regenerated — and per-part, so a step that issued several tool calls
				// returns the right one with each.
				parts = append(parts, &genai.Part{
					FunctionCall: &genai.FunctionCall{
						ID:   b.ID,
						Name: b.Name,
						Args: jsonToMap(b.Input),
					},
					ThoughtSignature: b.OpaqueRoundTrip,
				})
			case BlockToolResult:
				name, id := resolvePendingCall(&pending, b.ToolUseID)
				parts = append(parts, &genai.Part{FunctionResponse: &genai.FunctionResponse{
					ID:       id,
					Name:     name,
					Response: toolResponse(b.Content, b.IsError),
				}})
			}
		}
		if len(parts) > 0 {
			out = append(out, &genai.Content{Role: role, Parts: parts})
		}
	}
	return out
}

// resolvePendingCall returns the function name (and matching ID) for a
// tool_result, consuming the pending call it corresponds to. It prefers an exact
// ID match; absent that (Gemini may issue empty IDs), it consumes the oldest
// pending call, which is the order the API expects responses in.
func resolvePendingCall(pending *[]geminiPendingCall, toolUseID string) (name, id string) {
	q := *pending
	if toolUseID != "" {
		for i, p := range q {
			if p.id == toolUseID {
				*pending = append(q[:i:i], q[i+1:]...)
				return p.name, p.id
			}
		}
	}
	if len(q) > 0 {
		p := q[0]
		*pending = q[1:]
		return p.name, p.id
	}
	return "", toolUseID
}

// toGeminiTools converts neutral tool definitions to a single genai Tool holding
// all function declarations. The neutral tool's object schema is passed straight
// through as ParametersJsonSchema (a raw JSON-schema object), mirroring how the
// OpenAI client passes its FunctionParameters map.
func toGeminiTools(tools []ToolDef) []*genai.Tool {
	decls := make([]*genai.FunctionDeclaration, 0, len(tools))
	for _, t := range tools {
		schema := map[string]any{
			"type":       "object",
			"properties": t.Properties,
		}
		if len(t.Required) > 0 {
			schema["required"] = t.Required
		}
		decls = append(decls, &genai.FunctionDeclaration{
			Name:                 t.Name,
			Description:          t.Description,
			ParametersJsonSchema: schema,
		})
	}
	return []*genai.Tool{{FunctionDeclarations: decls}}
}

// signatureInSnapshot matches the base64 value json.Marshal produces for the []byte
// ThoughtSignature field, so the debug snapshot can name the field without carrying
// its value. The token is opaque and must not be logged; the snapshot exists to make
// a misparsed response debuggable, and "a signature was present" is all of it that is
// diagnostic.
var signatureInSnapshot = regexp.MustCompile(`"thoughtSignature":"[^"]*"`)

func redactSignatures(s string) string {
	return signatureInSnapshot.ReplaceAllString(s, `"thoughtSignature":"<redacted>"`)
}

// fromGeminiResponse converts a genai reply to a neutral assistant Message,
// keeping the text and the function calls the loop acts on. Thought (reasoning)
// parts are skipped — they are not the answer, and Shoka never sends them back, so
// any signature riding on one is not needed.
func fromGeminiResponse(resp *genai.GenerateContentResponse) Message {
	out := Message{Role: RoleAssistant, RawResponse: redactSignatures(rawSnapshot(resp))}
	// A third shape again: a TYPED FinishReason per CANDIDATE, whose "cut off"
	// value is the shouted "MAX_TOKENS", and UsageMetadata as a nullable pointer.
	// (genai@v1.61.0 types.go:339-356, :3364, :3449.)
	if resp != nil {
		if resp.UsageMetadata != nil {
			out.Overflow.PromptTokens = int(resp.UsageMetadata.PromptTokenCount)
		}
		if len(resp.Candidates) > 0 {
			out.Overflow.Truncated = truncatedFromStop(string(resp.Candidates[0].FinishReason))
		}
	}
	if resp == nil || len(resp.Candidates) == 0 || resp.Candidates[0].Content == nil {
		return out
	}
	for _, p := range resp.Candidates[0].Content.Parts {
		switch {
		case p == nil || p.Thought:
			continue
		case p.FunctionCall != nil:
			out.Content = append(out.Content, Block{
				Type:  BlockToolUse,
				ID:    p.FunctionCall.ID,
				Name:  p.FunctionCall.Name,
				Input: mapToJSON(p.FunctionCall.Args),
				// ThoughtSignature is a field of PART, not of FunctionCall
				// (genai@v1.61.0 types.go:1490), so it is inherently per-part and each
				// functionCall is its own part. Capturing it here — rather than from
				// anything response-level — is what makes several tool calls in one
				// response each carry their own.
				OpaqueRoundTrip: p.ThoughtSignature,
			})
		case p.Text != "":
			// A signature may ride on any part, text included, and this loop re-sends
			// assistant text, so it is carried here too.
			out.Content = append(out.Content, Block{
				Type: BlockText, Text: p.Text, OpaqueRoundTrip: p.ThoughtSignature,
			})
		}
	}
	return out
}

// jsonToMap parses raw tool-call argument JSON into the map Gemini's FunctionCall
// expects. Empty or invalid input yields a nil map (no arguments).
func jsonToMap(raw json.RawMessage) map[string]any {
	if len(raw) == 0 {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil
	}
	return m
}

// mapToJSON marshals Gemini's function-call arguments back to the raw JSON the
// neutral tool_use block carries. An empty or unmarshalable map yields "{}".
func mapToJSON(args map[string]any) json.RawMessage {
	if len(args) == 0 {
		return json.RawMessage(`{}`)
	}
	b, err := json.Marshal(args)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return b
}

// toolResponse wraps a tool's string result in the JSON object Gemini's
// FunctionResponse requires — under "error" for a failure, "output" otherwise
// (the keys Gemini documents for function output vs error detail).
func toolResponse(content string, isError bool) map[string]any {
	key := "output"
	if isError {
		key = "error"
	}
	return map[string]any{key: content}
}

// geminiEmbedder adapts the genai SDK's Models.EmbedContent method.
type geminiEmbedder struct {
	cfg     LLMConfig
	once    sync.Once
	client  *genai.Client
	initErr error
}

func newGeminiEmbedder(cfg LLMConfig) Embedder {
	return &geminiEmbedder{cfg: cfg}
}

func (g *geminiEmbedder) ensure(ctx context.Context) (*genai.Client, error) {
	g.once.Do(func() {
		cc := &genai.ClientConfig{Backend: genai.BackendGeminiAPI}
		if g.cfg.BaseURL != "" {
			cc.HTTPOptions = genai.HTTPOptions{BaseURL: g.cfg.BaseURL}
		}
		g.client, g.initErr = genai.NewClient(ctx, cc)
	})
	return g.client, g.initErr
}

func (g *geminiEmbedder) Embed(ctx context.Context, text string) (*vector.EvaluationVector, error) {
	// No ceiling here, as there is none in geminiClient.CreateMessage or in
	// openaiEmbedder.Embed: `request_timeout` is applied once, at submission, in the pool
	// (pool.go, submit), and covers the door, the queue, this request and the one retry
	// together. See LLMConfig.RequestTimeout for what it used to be and why that was wrong.
	client, err := g.ensure(ctx)
	if err != nil {
		return nil, err
	}
	resp, err := client.Models.EmbedContent(ctx, g.cfg.Model, []*genai.Content{
		{Parts: []*genai.Part{{Text: text}}},
	}, nil)
	if err != nil {
		return nil, err
	}
	if len(resp.Embeddings) == 0 {
		return nil, fmt.Errorf("gemini embedding response contained no embeddings")
	}
	vals32 := resp.Embeddings[0].Values
	vals := make([]float64, len(vals32))
	for i, v := range vals32 {
		vals[i] = float64(v)
	}
	// The norm is settled when the embedder answers; see openaiEmbedder.Embed.
	return vector.New(vals)
}

// ContextWindow implements ContextWindower.
//
// Gemini exposes the window outright: models.get returns InputTokenLimit.
// Authoritative and cheap — one GET, no inference.
//
// # When the typed answer is empty (2026-08-05)
//
// Models.Get requests {base}/v1beta/models/{model} and reads exactly one field.
// Until this change, anything else — a construction failure, a transport error, a
// response without inputTokenLimit — ended the derivation at the floor, which is
// what a Gemini-COMPATIBLE server produces, since inputTokenLimit belongs to
// Google's own Model resource. It now falls through to the same blind ladder the
// openai and anthropic clients use, gated on a configured base_url for the reason
// given in anthropic.go: with none, this is Google's own service and Models.Get has
// already asked the only URL a blind read would ask.
//
// UNVERIFIED against a real Gemini service and against any Gemini-compatible
// server: neither exists in the environment this was written in, which serves no
// /v1beta route at all. Only the hermetic tests exercise this path.
func (c *geminiClient) ContextWindow(ctx context.Context) (int, string, error) {
	if cl, cerr := c.ensure(ctx); cerr == nil {
		if m, gerr := cl.Models.Get(ctx, c.cfg.Model, nil); gerr == nil && m != nil && m.InputTokenLimit > 0 {
			return int(m.InputTokenLimit), WindowSourceAPI, nil
		}
	}
	if base := strings.TrimSpace(c.cfg.BaseURL); base != "" {
		if n := blindWindow(ctx, base, c.cfg.Model, "/v1beta/models"); n > 0 {
			return n, WindowSourceAPI, nil
		}
	}
	// Nothing stated: the budget starts from the resting window and the correction
	// descends (see anthropicClient.ContextWindow).
	return RestingWindowTokens(), WindowSourceResting, nil
}

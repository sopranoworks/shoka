package llm

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Context-window derivation (2026-08-01). The window is a property of the MODEL,
// and Shoka changes the model and the endpoint at runtime, so it cannot be a
// startup constant. This is where each provider answers "what is my window", using
// whatever its own API actually offers — which differs sharply.

// Window sources, in the order they are preferred. Reported alongside the number so
// a wrong budget can be diagnosed without guessing which layer supplied it.
const (
	// WindowSourceAPI is the backend stating its own limit. Authoritative.
	WindowSourceAPI = "api"
	// WindowSourceTable is a published-name lookup — valid only where the model
	// name is a stable identifier, i.e. a managed API.
	WindowSourceTable = "table"
	// WindowSourceCeiling is a reported UPPER BOUND clamped to a conservative
	// floor. Never the raw ceiling: see ContextWindow on the openai client.
	WindowSourceCeiling = "ceiling"
	// WindowSourceFallback is "nothing answered".
	WindowSourceFallback = "fallback"
	// WindowSourceResting is "no step stated a window, so the budget starts from the widest
	// documented chat window and every correction descends" (RestingWindowTokens). It is the
	// chat counterpart of the embedding input bound's resting width, and it is not a claim
	// that the backend serves that much: it is where the descent starts.
	WindowSourceResting = "resting"
)

// Floors. The universal 4096 that preceded this was right for a bare local runtime
// and absurd for a hosted 200k-token model, which would summarise constantly for no
// reason. The floor now depends on what kind of backend failed to answer.
const (
	// FloorManaged is the floor for a managed API whose model name is not in the
	// table. Managed models are large; 4096 would be punitive.
	FloorManaged = 8192
	// FloorLocal is the floor for a local runtime that told us nothing. This is the
	// only place 4096 remains, and it is right here: it is ollama's own documented
	// default, and a local runtime genuinely may be serving that little.
	FloorLocal = 4096
)

// ContextWindower is an OPTIONAL capability a Client may implement to report its
// model's context window. Following the pattern established by BudgetedCorpus and
// the overflow seam: the consumer type-asserts, and a client without it still works
// — it simply falls to the caller's floor.
//
// source is one of the WindowSource constants. A returned error means "I could not
// determine it"; the caller uses its floor and must NOT invent a number.
type ContextWindower interface {
	ContextWindow(ctx context.Context) (tokens int, source string, err error)
}

// managedWindows maps a published model name to its context window, for the ONE
// provider that exposes nothing: hosted OpenAI, whose /v1/models returns only id,
// object, created and owned_by. A table is legitimate there precisely because a
// managed API's published name is a stable identifier — the same reasoning the
// model-identity work settled on.
//
// It is deliberately NOT used for a local runtime, where a tag can be re-pointed
// and a quantisation changes nothing about the name.
//
// Matched as a lowercase prefix so a dated snapshot (gpt-4o-2024-11-20) resolves to
// its family. A name absent from the table falls to FloorManaged, never to 4096.
var managedWindows = []struct {
	prefix string
	tokens int
}{
	{"gpt-5", 400000},
	{"gpt-4.1", 1047576},
	{"gpt-4o", 128000},
	{"gpt-4-turbo", 128000},
	{"gpt-4", 8192},
	{"gpt-3.5-turbo", 16385},
	{"o3", 200000},
	{"o1", 200000},
}

// ManagedWindow looks a published model name up in the table. ok is false when the
// name is unrecognised, and the caller must then use FloorManaged rather than
// guessing.
func ManagedWindow(model string) (tokens int, ok bool) {
	m := strings.ToLower(strings.TrimSpace(model))
	for _, e := range managedWindows {
		if strings.HasPrefix(m, e.prefix) {
			return e.tokens, true
		}
	}
	return 0, false
}

// --- the blind read -----------------------------------------------------------

// windowHTTPTimeout bounds the one metadata GET made before a query. It is a
// single request on a path the configured API style documents; a server that
// cannot answer it in this long is one we fall back from rather than wait for,
// because the caller is deriving a budget, not serving a request.
const windowHTTPTimeout = 3 * time.Second

// windowFields are the response fields, across the three API styles and the
// compatible implementations of them, that state a model's input window.
//
// This is a list of FIELD NAMES, and that distinction is the whole design. Shoka
// does not detect which server is present, does not infer it from the address, and
// does not branch on the configured provider to decide who is listening: it reads
// whichever of these fields the response happens to carry. An operator may put
// ollama, LM Studio, vLLM, a vendor's own service or a proxy in front of any of
// them behind one address, tell Shoka nothing, and the same read applies.
//
// Documented, per style:
//   - gemini: inputTokenLimit is part of the Model resource
//     (pkg.go.dev/google.golang.org/genai, Model).
//   - openai: /v1/models documents id, object, created, owned_by and NOTHING about
//     the window. Verified against ollama 2026-08-04: exactly those four fields.
//   - anthropic: /v1/models documents id, type, created_at, display_name and no
//     window either (anthropic-sdk-go, ModelInfo).
//
// The remaining names are extensions that compatible implementations add to the
// openai style — vLLM's max_model_len, LM Studio's max_context_length and its
// loaded_context_length. Reading them is not an assumption about who answered; a
// server that does not serve them simply has none of these keys, and the caller
// falls back rather than guessing.
//
// # What inputTokenLimit and max_input_tokens are here (2026-08-05)
//
// They are NOT "how gemini and anthropic answer". Those two providers get their
// window from their SDK's TYPED Models.Get — geminiClient reads
// Model.InputTokenLimit, anthropicClient reads ModelInfo.MaxInputTokens — and never
// pass through this list to do it. `9524047` §1 said otherwise and was describing a
// code path that did not exist; see
// reports/2026-08-05-what-can-this-environment-verify-complete.md §3.4.
//
// What they are is names a COMPATIBLE server may borrow — the same status as
// max_model_len and loaded_context_length, neither more nor less. They earn their
// place here because the ladder this list belongs to is now shared by all three
// clients (blindWindow), so a server answering the anthropic wire format while
// stating its window as max_input_tokens on its models path is read correctly
// whichever style is configured against it. That is the whole point of scanning for
// FIELD NAMES rather than branching on the configured provider.
//
// NOT VERIFIED against any real service: no response carrying inputTokenLimit,
// max_input_tokens, max_model_len, max_context_length or loaded_context_length has
// ever been received from any server in this project's environment. Every one of
// those five is documentation or an SDK type definition encoded into an httptest
// stub. Only context_length (via ollama's /api/show) and the ABSENCE of all of them
// (ollama's /v1/models) have been observed.
var windowFields = []string{
	"inputTokenLimit",       // gemini style, as a compatible server may state it
	"max_input_tokens",      // anthropic style, as a compatible server may state it
	"loaded_context_length", // LM Studio: the window actually being served
	"max_context_length",    // LM Studio: the model's ceiling
	"max_model_len",         // vLLM
	"context_length",        // generic
	"n_ctx",                 // llama.cpp lineage
}

// modelsEndpointWindow performs the ONE blind read: a GET to the models path the
// configured API style documents, scanning the response for any field that states
// the window.
//
// It never issues a request outside that path. In particular it does not touch
// /api/ps or /api/show — those are one vendor's private interface, and a
// derivation built on them silently breaks the moment anything else is listening
// (which is exactly what happened: a cloud-hosted model, absent from /api/ps
// forever, was pinned at the 4,096 floor).
//
// Returns 0 with no error when the response carries no window: that is the normal
// case for OpenAI's own service, for ollama's openai style, and for the anthropic
// style, and the caller must then fall back rather than invent a number.
func modelsEndpointWindow(ctx context.Context, base, model, modelsPath string) int {
	root := strings.TrimRight(base, "/")
	hc := &http.Client{Timeout: windowHTTPTimeout}
	// The per-model resource first — it is the more specific statement — then the
	// list, from which the matching entry is selected.
	for _, u := range []string{
		root + modelsPath + "/" + url.PathEscape(model),
		root + modelsPath,
	} {
		if n := readWindowFrom(ctx, hc, u, model); n > 0 {
			return n
		}
	}
	return 0
}

// blindWindow is the ladder every style shares once its OWN typed answer has
// yielded nothing: the style's models path read by field name. It returns 0 when
// nothing stated a window, and the caller must then START FROM THE RESTING WINDOW
// and let the overflow correction descend (RestingWindowTokens) rather than fall to a
// floor or invent a number.
//
// # What this ladder no longer asks (2026-10-24)
//
// It used to ask, after the models path, each compatible implementation's OWN route —
// ollama's /api/show, LM Studio's /api/v0/models. Both are removed. Each was a request
// built for one server and made of every other: the shape the blind-window design
// rejects ("no path for one server named as the cause"), kept only because nothing else
// covered those backends. Something does now. A backend that states its window only in
// its refusal is covered by the correction in the librarian's Ask — the budget starts
// from the resting window, the refusal (ClassifyOverflow) or the empty reply is the
// observation, and the next attempt is smaller — and the blind swap pins the backends
// those two routes used to serve (TestRefusalLearning_*, window_blind_test.go).
//
// modelsPath is the style's own documented models path: "/models" for the openai
// style (whose base already ends in /v1), "/v1/models" for the anthropic style and
// "/v1beta/models" for the gemini style, because those two SDKs take a bare host as
// their base URL and append the version themselves.
func blindWindow(ctx context.Context, base, model, modelsPath string) int {
	return modelsEndpointWindow(ctx, base, model, modelsPath)
}

// RestingWindowTokens is the chat RESTING WINDOW: the widest context window this
// repository documents for a chat model, read off the published table above
// (managedWindows) rather than restated, so there is no second spelling of it and
// adding a row cannot leave this behind. It is the chat counterpart of
// RestingInputTokens, and it is taken from the same kind of source for the same reason.
//
// Why the widest: every correction in the design descends — the in-call budget
// correction halves on a refusal that states nothing and takes the stated number when it
// states one, and nothing ascends. So an overstatement is corrected automatically and an
// understatement never is: a floor-sized budget refuses before it ever overflows, so the
// correction can never fire. That is the defect this replaces — a backend that stated
// nothing was given the floor, and a floor-sized request is never refused for size.
//
// It is NOT a claim that any endpoint takes this many tokens and it is not a
// measurement: it is documentation, and nothing in this repository measured it.
func RestingWindowTokens() int {
	widest := 0
	for _, e := range managedWindows {
		if e.tokens > widest {
			widest = e.tokens
		}
	}
	return widest
}

func readWindowFrom(ctx context.Context, hc *http.Client, u, model string) int {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return 0
	}
	resp, err := hc.Do(req)
	if err != nil {
		return 0
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0
	}
	var body any
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body) != nil {
		return 0
	}
	return windowIn(body, model, false)
}

// windowIn walks a decoded JSON document for a window field.
//
// An object that names a model matches only when it names THIS model, so a list
// response cannot contribute another model's window; an object with no name at all
// (the single-resource case) is read as being about the model that was asked for.
func windowIn(v any, model string, insideNamed bool) int {
	switch t := v.(type) {
	case map[string]any:
		named, matches := modelIdentity(t, model)
		if named && !matches {
			return 0
		}
		for _, f := range windowFields {
			if n := positiveInt(t[f]); n > 0 {
				return n
			}
		}
		for _, sub := range t {
			if n := windowIn(sub, model, insideNamed || named); n > 0 {
				return n
			}
		}
	case []any:
		for _, sub := range t {
			if n := windowIn(sub, model, insideNamed); n > 0 {
				return n
			}
		}
	}
	return 0
}

// modelIdentity reports whether an object identifies a model, and whether that is
// the one asked for. The three styles name it differently — openai and anthropic
// use "id", gemini uses "name" — so all are accepted.
func modelIdentity(obj map[string]any, model string) (named, matches bool) {
	for _, key := range []string{"id", "name", "model"} {
		if s, ok := obj[key].(string); ok && s != "" {
			return true, sameModel(s, model)
		}
	}
	return false, false
}

func positiveInt(v any) int {
	switch n := v.(type) {
	case float64:
		if n > 0 && n < math.MaxInt32 {
			return int(n)
		}
	case string:
		if i, err := strconv.Atoi(n); err == nil && i > 0 {
			return i
		}
	}
	return 0
}

func sameModel(a, b string) bool {
	norm := func(s string) string {
		s = strings.ToLower(strings.TrimSpace(s))
		return strings.TrimSuffix(s, ":latest")
	}
	return norm(a) != "" && norm(a) == norm(b)
}

// NewOpenAICompatibleForTest builds an openai-provider client pointed at a local
// base URL, for exercising the local-runtime derivation against a fake server. It
// is exported for the librarian package's hermetic tests; nothing in production
// calls it.
func NewOpenAICompatibleForTest(baseURL, model string) Client {
	return pooled(newOpenAIClient(LLMConfig{Provider: ProviderOpenAI, BaseURL: baseURL, Model: model}), 0)
}

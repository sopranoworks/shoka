package llm

import (
	"bytes"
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
// yielded nothing: the style's models path read by field name, then each
// compatible implementation's documented way. It returns 0 when nothing stated a
// window, and the caller must then fall back rather than invent one.
//
// It exists because until 2026-08-05 only the openai client ran any of this. The
// gemini and anthropic clients called their SDK's typed Models.Get and, when that
// carried no window, went straight to the floor — so `9524047` §1's account of
// step 1 answering "for gemini (inputTokenLimit), for anthropic … max_input_tokens"
// described a code path those two providers did not take
// (reports/2026-08-05-what-can-this-environment-verify-complete.md §3.4).
//
// The concrete cost of that asymmetry, on the machine this was found on: ollama
// serves an Anthropic-style /v1/messages alongside its openai style, and its models
// metadata carries no max_input_tokens. So `provider: anthropic` against it derived
// the 4,096 floor while `provider: openai` against the SAME server, model and
// served window derived 131,072 from /api/show. Two budgets differing by 32x,
// decided by nothing but which wire format the operator configured.
//
// modelsPath is the style's own documented models path: "/models" for the openai
// style (whose base already ends in /v1), "/v1/models" for the anthropic style and
// "/v1beta/models" for the gemini style, because those two SDKs take a bare host as
// their base URL and append the version themselves.
func blindWindow(ctx context.Context, base, model, modelsPath string) int {
	if n := modelsEndpointWindow(ctx, base, model, modelsPath); n > 0 {
		return n
	}
	if n, _ := askCompatible(ctx, base, model); n > 0 {
		return n
	}
	return 0
}

// compatibleProbe is one compatible implementation's documented way of stating a
// window, for use only after the configured style's own endpoint has failed to
// answer.
type compatibleProbe struct {
	name string
	ask  func(ctx context.Context, hc *http.Client, root, model string) int
}

// compatibleProbes are asked IN ORDER, and the order is the point.
//
// Reaching them at all is an observation, not an inference: the style's own
// endpoint was asked first and stated nothing, so whatever is listening is not the
// vendor's own service. Nothing here is derived from the address — each probe is a
// request that either answers or does not, which is why a proxy or a DNS entry
// cannot defeat it.
//
// vLLM states its window on the models endpoint itself, so it is already answered by
// the first ask — MEASURED 2026-08-05 against vLLM 0.26.0: max_model_len sits at the
// top level of each /v1/models entry and tracked --max-model-len across restarts
// (1024, then 777, against a model whose own maximum is 2048).
//
// LM Studio does NOT, and that was the correction of 2026-08-05. Its /v1/models
// returns id, object and owned_by and nothing else — with a model loaded and
// without one — while loaded_context_length and max_context_length live on
// /api/v0/models, its own REST route. So it needs a probe here for exactly the
// reason ollama does: the vendor's own endpoint carries what the compatible surface
// omits. Within that response the field order in windowFields puts
// loaded_context_length ahead of max_context_length, and 2026-08-05 measured that
// ordering rather than assuming it: reloading the same model at -c 4096 and then
// -c 16384 moved loaded_context_length to match while max_context_length stayed at
// the model's 262144 ceiling — a 64x overstatement if the ceiling were taken.
//
// Both are asked LAST, after the style's own endpoint has stated nothing, because
// they are the only sources needing a request outside that surface. A server that is
// neither costs one 404 per probe and falls through.
var compatibleProbes = []compatibleProbe{
	{"ollama /api/show", ollamaShowWindow},
	{"lmstudio /api/v0/models", lmStudioModelsWindow},
}

// chatWindow is blindWindow for a CHAT model's window: the shared ladder, then the
// compatible implementations whose documented answer is about the server's served context
// and not about a model (chatOnlyProbes).
//
// It is not part of blindWindow because the embedding read shares that ladder and must not
// ask those: a server-level context is the chat model's, and an embedder reading it was
// sixty-four times wrong (statedInputCapacity, pinned by
// TestInputCapacity_TheMetadataReadDoesNotAskForSomeoneElsesContext).
func chatWindow(ctx context.Context, base, model, modelsPath string) int {
	if n := blindWindow(ctx, base, model, modelsPath); n > 0 {
		return n
	}
	root := trimAPIRoot(base)
	hc := &http.Client{Timeout: windowHTTPTimeout}
	for _, p := range chatOnlyProbes {
		if n := p.ask(ctx, hc, root, model); n > 0 {
			return n
		}
	}
	return 0
}

// chatOnlyProbes are asked after every compatibleProbe, in order, and only for a chat window.
// Like the others each is a request that answers or does not; nothing is inferred from the
// address, and a server that does not serve the route costs one 404.
var chatOnlyProbes = []compatibleProbe{
	{"server properties /props", serverPropsWindow},
}

// serverPropsWindow asks the route a server documents for its own properties - llama.cpp's
// server documents GET /props, whose default_generation_settings.n_ctx is the context each
// slot is served with, the window a request can actually use and not the model's ceiling.
//
// This is a compatible implementation's documented way, asked in the same position and by
// the same rule as ollama's /api/show: the style's own endpoint stated nothing, so
// whatever is listening is not the vendor's service. It is read for what it says and not
// for who said it - a response that names a model_alias must name THIS model (a proxy may
// route the path to another instance), and the n_ctx is taken from the settings object,
// never from a key found anywhere in the document.
func serverPropsWindow(ctx context.Context, hc *http.Client, root, model string) int {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, root+"/props", nil)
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
	var out struct {
		ModelAlias string `json:"model_alias"`
		Settings   struct {
			NCtx any `json:"n_ctx"`
		} `json:"default_generation_settings"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&out) != nil {
		return 0
	}
	if out.ModelAlias != "" && !sameModel(out.ModelAlias, model) {
		return 0
	}
	return positiveInt(out.Settings.NCtx)
}

// lmStudioModelsWindow asks LM Studio's own model-metadata route.
//
// The LIST form alone is sufficient and is all that is requested: /api/v0/models
// returns every model with its own id, and windowIn already selects the entry whose
// identity matches the configured model before reading any field — the same walk
// that serves every other source. The per-model form (/api/v0/models/{model})
// carries the identical object, so asking it too would be a second request for the
// same answer.
//
// Nothing here parses LM Studio's schema: the response is handed to the same
// field-name walk as any other, which is why loaded_context_length and
// max_context_length needed no new code once the endpoint was reachable. A server
// that is not LM Studio answers 404 and readWindowFrom returns 0.
func lmStudioModelsWindow(ctx context.Context, hc *http.Client, root, model string) int {
	return readWindowFrom(ctx, hc, root+"/api/v0/models", model)
}

// ollamaShowWindow asks ollama's documented model-metadata endpoint and returns the
// architecture's context_length AS REPORTED.
//
// The number is deliberately NOT clamped to FloorLocal. That clamp is what made the
// previous implementation useless: it turned every answer into 4,096 and then relied
// on an "error oracle will raise it" that cannot fire, because a too-small budget
// refuses before it can overflow. A model served by a hosted or cloud backend is not
// shipped with a deliberately narrowed window, so the reported length is the served
// window in the overwhelming majority of deployments. The one case where it
// overstates — a local model whose operator set a smaller num_ctx — is exactly the
// case the overflow error corrects, and it corrects DOWNWARD, which is the safe
// direction.
//
// Unlike /api/ps, which is deleted, this answers regardless of whether the model is
// resident, so a cloud-served model derives correctly instead of never at all.
func ollamaShowWindow(ctx context.Context, hc *http.Client, root, model string) int {
	body, err := json.Marshal(map[string]string{"model": model})
	if err != nil {
		return 0
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, root+"/api/show", bytes.NewReader(body))
	if err != nil {
		return 0
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return 0
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0
	}
	var out struct {
		ModelInfo map[string]any `json:"model_info"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out) != nil {
		return 0
	}
	// The key is architecture-prefixed — llama.context_length, gptoss.context_length
	// — so it is matched by suffix rather than by a table of architectures.
	//
	// Sibling keys can also end in "context_length" without being the window:
	// gpt-oss reports gptoss.rope.scaling.original_context_length (4096, the
	// pre-scaling length) alongside gptoss.context_length (131072). Requiring the
	// dot immediately before the field excludes those, and the shortest remaining
	// key wins so the result cannot depend on Go's map iteration order.
	best, bestKey := 0, ""
	for k, v := range out.ModelInfo {
		if k != "context_length" && !strings.HasSuffix(k, ".context_length") {
			continue
		}
		n := positiveInt(v)
		if n <= 0 {
			continue
		}
		if bestKey == "" || len(k) < len(bestKey) || (len(k) == len(bestKey) && k < bestKey) {
			best, bestKey = n, k
		}
	}
	return best
}

// askCompatible runs the compatible-implementation probes in order, returning the
// first answer and which probe gave it.
func askCompatible(ctx context.Context, base, model string) (int, string) {
	root := trimAPIRoot(base)
	hc := &http.Client{Timeout: windowHTTPTimeout}
	for _, p := range compatibleProbes {
		if n := p.ask(ctx, hc, root, model); n > 0 {
			return n, p.name
		}
	}
	return 0, ""
}

// trimAPIRoot strips a style's path suffix so a sibling endpoint can be addressed.
// This is string handling, not an inference about who is listening: the request
// still either answers or does not.
func trimAPIRoot(base string) string {
	b := strings.TrimRight(base, "/")
	for _, suffix := range []string{"/v1beta", "/v1"} {
		if strings.HasSuffix(b, suffix) {
			return strings.TrimSuffix(b, suffix)
		}
	}
	return b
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

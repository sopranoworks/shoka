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

// The models-endpoint read (2026-08-01): a model's stated limit, read blind from the configured API
// style's models endpoint. It once answered "what is my chat window" for the librarian's loop; the
// loop is gone, and what remains is the embedding endpoint's input limit (inputcapacity.go), which
// is read the same way.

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
// They are NOT "how gemini and anthropic answer". Those two providers' SDKs state a
// model's window on a TYPED Models.Get (Model.InputTokenLimit, ModelInfo.MaxInputTokens),
// which never passed through this list; nothing in this package reads those typed answers
// now. `232d659` §1 said otherwise and was describing a code path that did not exist; see
// reports/2026-08-05-what-can-this-environment-verify-complete.md §3.4.
//
// What they are is names a COMPATIBLE server may borrow — the same status as
// max_model_len and loaded_context_length, neither more nor less. They earn their
// place here because the ladder this list belongs to (blindWindow) is not specific to one
// style, so a server answering the anthropic wire format while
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

// blindWindow is the ladder every style shares: the style's models path read by field
// name. It returns 0 when nothing stated a window, and the caller must then fall back
// (for the embedding endpoint, the rungs below this one in inputcapacity.go) rather than
// invent a number.
//
// # What this ladder no longer asks (2026-10-24)
//
// It used to ask, after the models path, each compatible implementation's OWN route —
// ollama's /api/show, LM Studio's /api/v0/models. Both are removed. Each was a request
// built for one server and made of every other: the shape the blind-window design
// rejects ("no path for one server named as the cause"), kept only because nothing else
// covered those backends. A backend that states its limit only in its refusal is covered
// for the embedding endpoint by the probe and the remembered refusal (inputcapacity.go,
// InputLimitFrom); the chat-side correction that once covered it (the librarian's Ask, with
// ClassifyOverflow and TestRefusalLearning_*) went with the chat window.
//
// modelsPath is the style's own documented models path: "/models" for the openai
// style (whose base already ends in /v1), "/v1/models" for the anthropic style and
// "/v1beta/models" for the gemini style, because those two SDKs take a bare host as
// their base URL and append the version themselves.
func blindWindow(ctx context.Context, base, model, modelsPath string) int {
	return modelsEndpointWindow(ctx, base, model, modelsPath)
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

package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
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

// --- local runtimes (ollama and compatible) ---------------------------------

// localWindowHTTPTimeout bounds the two metadata GETs. They are local calls; a
// backend that cannot answer in this long is one we fall back from rather than
// wait for, because the caller is deriving a budget, not serving a request.
const localWindowHTTPTimeout = 3 * time.Second

// localRuntimeWindow asks a local OpenAI-compatible runtime for its window.
//
// It prefers /api/ps, and that preference is the whole point. /api/show reports
// <arch>.context_length, which is the model's TRAINED length — on the measured
// machine 131072 against a served window of 65536, exactly twice the truth.
// Adopting that as the value would make the budget LARGER than the window, which is
// the failure this entire line of work exists to prevent. /api/ps reports the
// LOADED RUNNER's actual context_length, which is the number that governs.
//
// So: /api/ps when the model is loaded (authoritative, source "api"); otherwise
// /api/show clamped to the floor (source "ceiling"); otherwise nothing.
//
// THE CEILING PATH IS A PLACEHOLDER AND DOES NOT SELF-CORRECT. /api/ps lists only
// RESIDENT models, so this path is taken whenever the model is simply not loaded —
// after an idle unload, or when another model evicted it — and it then reports
// 4,096 against a window that is really 65,536. An earlier version of this comment
// claimed the clamp was safe because "the error oracle will raise it on evidence".
// That is false and it cost days: the oracle only ever NARROWS, because it is fed
// by backend overflow errors, and a 4,096-token budget refuses the query long
// before anything overflows. Nothing raises a too-small window on its own.
//
// What makes the clamp acceptable is instead that the caller treats it as
// provisional and ASKS AGAIN — see Librarian.refreshProvisionalWindow, which
// re-derives after the first round-trip has loaded the runner. If you add another
// caller of this function, it must do the same or accept a wrong budget.
//
// base is the configured base_url, which for ollama points at the /v1 compatible
// path — the metadata endpoints live one level up, so it is trimmed.
func localRuntimeWindow(ctx context.Context, base, model string) (int, string, error) {
	root := strings.TrimSuffix(strings.TrimSuffix(strings.TrimRight(base, "/"), "/v1"), "/v1/")
	hc := &http.Client{Timeout: localWindowHTTPTimeout}

	// /api/ps — the loaded runner's ACTUAL window.
	if n := psContextLength(ctx, hc, root, model); n > 0 {
		return n, WindowSourceAPI, nil
	}

	// /api/show — a CEILING only. Clamped, never adopted raw.
	if n := showContextLength(ctx, hc, root, model); n > 0 {
		if n > FloorLocal {
			// The model can do more than the floor, but nothing here says the
			// SERVER will serve more, so the floor is what we can honestly claim.
			// This value is PROVISIONAL, not conservative-and-final: nothing raises
			// it later on its own (see this function's doc), so the caller must
			// re-derive once the runner is loaded.
			return FloorLocal, WindowSourceCeiling, nil
		}
		return n, WindowSourceCeiling, nil
	}
	return 0, WindowSourceFallback, fmt.Errorf("local runtime at %s reported no context length", root)
}

// psContextLength reads the loaded runner's effective window from /api/ps. Returns
// 0 when the model is not loaded or the endpoint does not exist.
func psContextLength(ctx context.Context, hc *http.Client, root, model string) int {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, root+"/api/ps", nil)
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
	var body struct {
		Models []struct {
			Name          string `json:"name"`
			Model         string `json:"model"`
			ContextLength int    `json:"context_length"`
		} `json:"models"`
	}
	if json.NewDecoder(resp.Body).Decode(&body) != nil {
		return 0
	}
	for _, m := range body.Models {
		if sameModel(m.Name, model) || sameModel(m.Model, model) {
			return m.ContextLength
		}
	}
	return 0
}

// showContextLength reads the model's TRAINED length from /api/show. The key is
// architecture-prefixed (llama.context_length, gptoss.context_length, …), so any
// key ending in ".context_length" is taken — except the rope-scaling original,
// which is a different quantity entirely.
func showContextLength(ctx context.Context, hc *http.Client, root, model string) int {
	payload, err := json.Marshal(map[string]string{"model": model})
	if err != nil {
		return 0
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, root+"/api/show", strings.NewReader(string(payload)))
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
	var body struct {
		ModelInfo map[string]any `json:"model_info"`
	}
	if json.NewDecoder(resp.Body).Decode(&body) != nil {
		return 0
	}
	for k, v := range body.ModelInfo {
		if !strings.HasSuffix(k, ".context_length") || strings.Contains(k, "original_context_length") {
			continue
		}
		if f, ok := v.(float64); ok && f > 0 {
			return int(f)
		}
	}
	return 0
}

// sameModel compares model identifiers tolerantly: ollama reports "gpt-oss:20b"
// where a config may say the same, but a ":latest" suffix is implicit either side.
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
	return newOpenAIClient(LLMConfig{Provider: ProviderOpenAI, BaseURL: baseURL, Model: model})
}

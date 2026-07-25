// Package backendprobe provides read-only, never-pulling probes of an
// OpenAI-compatible LLM backend (ollama at :11434/v1, LM Studio at :1234/v1) that
// the librarian config-bench needs before running a matrix: is a named model
// already present, and what is the backend's effective context window.
//
// It deliberately lives in the root module beside internal/librariansrc (so the
// future libbench can import it) rather than in pkg/librarian: these are dev/bench
// backend HTTP helpers, not part of the reusable librarian module. Neither probe
// ever triggers a model download or load beyond the single tiny generation the
// context probe issues against an ALREADY-present model — the presence check is a
// pure catalog read (per the design's cost-safety requirement).
package backendprobe

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
)

// httpClient is the shared client; callers pass a context for timeouts/cancel.
var httpClient = &http.Client{}

// apiKey returns the bearer token to send. Local backends (ollama, LM Studio)
// ignore it; a placeholder keeps the request well-formed when no key is set.
func apiKey() string {
	if k := os.Getenv("OPENAI_API_KEY"); k != "" {
		return k
	}
	return "probe"
}

// joinURL joins an OpenAI-style base URL (which already ends in /v1) with a path.
func joinURL(baseURL, path string) string {
	return strings.TrimRight(baseURL, "/") + "/" + strings.TrimLeft(path, "/")
}

// ModelPresent reports whether model is already available on the OpenAI-compatible
// backend at baseURL, by listing GET {baseURL}/models and checking the returned
// ids. Both ollama and LM Studio expose /v1/models. It NEVER pulls or loads a
// model — it only reads the catalog. A transport/HTTP error is returned; a
// well-formed list that simply lacks the model yields (false, nil).
func ModelPresent(ctx context.Context, baseURL, model string) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, joinURL(baseURL, "models"), nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Authorization", "Bearer "+apiKey())

	resp, err := httpClient.Do(req)
	if err != nil {
		return false, fmt.Errorf("list models at %s: %w", baseURL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("list models at %s: status %d", baseURL, resp.StatusCode)
	}

	var body struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return false, fmt.Errorf("decode models list: %w", err)
	}
	for _, m := range body.Data {
		if m.ID == model {
			return true, nil
		}
	}
	return false, nil
}

// ContextProbe is the result of ProbeContextWindow.
type ContextProbe struct {
	SentApproxTokens     int  // our char/4 estimate of the prompt we sent
	ReportedPromptTokens int  // the backend's usage.prompt_tokens for that prompt
	Truncated            bool // the backend reported materially fewer tokens than sent
}

// probeChars is the size of the needle prompt. ~64k chars ≈ ~16k tokens — large
// enough to exceed the common 4k/8k serving defaults so truncation is visible; a
// window larger than this simply reports Truncated=false (window ≥ sent).
const probeChars = 64000

// ProbeContextWindow measures a backend's effective context window by sending a
// large needle prompt to POST {baseURL}/chat/completions and reading back
// usage.prompt_tokens. If the backend serves a window smaller than the prompt it
// silently truncates, so the reported prompt_tokens reveals the effective window
// (the technique from the synthesis-filler investigation, §1b). It requests a
// single output token and temperature 0; it uses the given, ALREADY-present model
// and never pulls. The model must exist (check ModelPresent first).
func ProbeContextWindow(ctx context.Context, baseURL, model string) (ContextProbe, error) {
	needle := strings.Repeat("The quarterly logistics report notes that throughput stayed stable. ", probeChars/67)
	sentApprox := len(needle) / 4

	reqBody, _ := json.Marshal(map[string]any{
		"model":                 model,
		"messages":              []map[string]string{{"role": "user", "content": needle}},
		"max_completion_tokens": 1,
		"temperature":           0,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, joinURL(baseURL, "chat/completions"), bytes.NewReader(reqBody))
	if err != nil {
		return ContextProbe{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+apiKey())

	resp, err := httpClient.Do(req)
	if err != nil {
		return ContextProbe{}, fmt.Errorf("probe context at %s: %w", baseURL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ContextProbe{}, fmt.Errorf("probe context at %s: status %d", baseURL, resp.StatusCode)
	}

	var body struct {
		Usage struct {
			PromptTokens int `json:"prompt_tokens"`
		} `json:"usage"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return ContextProbe{}, fmt.Errorf("decode probe response: %w", err)
	}
	reported := body.Usage.PromptTokens
	return ContextProbe{
		SentApproxTokens:     sentApprox,
		ReportedPromptTokens: reported,
		// A small margin absorbs char/4-vs-tokenizer estimation error; a real
		// truncation (e.g. 16k sent, 4095 reported) is far outside it.
		Truncated: reported > 0 && reported+256 < sentApprox,
	}, nil
}

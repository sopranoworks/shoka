package llm

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"sync"

	anthropicopt "github.com/anthropics/anthropic-sdk-go/option"
	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
)

// CapturedExchange is one HTTP request/response pair captured by a
// CapturingClient. Bodies are the raw bytes read from the wire.
//
// Headers are captured too, because "the requests are identical" is a claim about
// the whole request and a body-only capture cannot make it: a header that varied
// per run — a nonce, a session id, an ordering — would be invisible to it. They are
// REDACTED (see redactHeader): the one header that carries a secret is the one this
// diagnostic would otherwise write to disk.
type CapturedExchange struct {
	Method         string
	URL            string
	RequestHeader  http.Header
	RequestBody    []byte
	StatusCode     int
	ResponseHeader http.Header
	ResponseBody   []byte
}

// sensitiveHeaders are replaced by a fixed marker before a header map is recorded.
// The value never enters the capture, so it cannot reach a log, a file or a report.
// The KEY is kept, so its presence and count stay diffable.
var sensitiveHeaders = map[string]bool{
	"authorization":       true,
	"proxy-authorization": true,
	"x-api-key":           true,
	"x-goog-api-key":      true, // the genai SDK's credential header (found by the capture's own test, 2026-10-22)
	"api-key":             true,
	"cookie":              true,
	"set-cookie":          true,
}

// isSensitiveHeader is the list above plus a shape: a header whose NAME says it carries a
// credential is redacted although no one listed it. The list alone missed `x-goog-api-key`.
func isSensitiveHeader(name string) bool {
	n := strings.ToLower(name)
	if sensitiveHeaders[n] {
		return true
	}
	for _, frag := range []string{"api-key", "apikey", "token", "secret", "auth"} {
		if strings.Contains(n, frag) {
			return true
		}
	}
	return false
}

// redactHeader copies h, replacing every sensitive value with "(redacted)". A nil
// header copies to nil.
func redactHeader(h http.Header) http.Header {
	if h == nil {
		return nil
	}
	out := make(http.Header, len(h))
	for k, vs := range h {
		if isSensitiveHeader(k) {
			out[k] = []string{"(redacted)"}
			continue
		}
		out[k] = append([]string(nil), vs...)
	}
	return out
}

// CapturingClient is an llm.Client that records the raw HTTP request/response body for every
// API call, over any of the three providers. Intended for integration test diagnostics — not
// for production use.
//
// It is the provider's own client with a capture on its transport, and nothing else: the
// embedded Client is the same pooled door every other chat client is (chat.go), so a capturing
// run is bounded exactly as the product is, and the pin that says no request leaves this
// package outside a pool worker (internal/archlint) holds over it too. Until 2026-09-07
// this built the SDK client itself and called it directly; until 2026-10-22 it was the
// OpenAI wire only, and the anthropic and gemini clients had no capture at all.
//
// # What a capture holds, and what it cannot
//
// The bytes the SDK put on the wire and the bytes that came back. Headers are recorded with
// the credential's value replaced by a marker (redactHeader), and the URL is recorded as the
// SDK built it — Gemini's API key travels in a header and not in the query, so the URL carries
// none (the genai SDK sends `x-goog-api-key`; the capture's tests pin that no recorded URL or
// header value carries the key from the environment).
type CapturingClient struct {
	Client

	mu        sync.Mutex
	Exchanges []CapturedExchange
}

// NewCapturingClient builds a Client over cfg.Provider that captures raw HTTP traffic,
// through the same construction as NewClient with the capture as its one difference. An empty
// provider is the OpenAI wire, as it always was for this constructor.
func NewCapturingClient(cfg LLMConfig) *CapturingClient {
	cc := &CapturingClient{}
	var inner Client
	switch cfg.Provider {
	case ProviderAnthropic:
		inner = newAnthropicClient(cfg, anthropicopt.WithMiddleware(
			func(req *http.Request, next anthropicopt.MiddlewareNext) (*http.Response, error) {
				return cc.exchange(req, next)
			}))
	case ProviderGemini:
		g := newGeminiClient(cfg).(*geminiClient)
		g.transport = capturingTransport{cc: cc, base: http.DefaultTransport}
		inner = g
	default:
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
		opts = append(opts, option.WithMiddleware(
			func(req *http.Request, next option.MiddlewareNext) (*http.Response, error) {
				return cc.exchange(req, next)
			}))
		inner = &openaiClient{
			client:      openai.NewClient(opts...),
			model:       cfg.Model,
			maxTokens:   defaultMaxTokens,
			temperature: cfg.Temperature,
			// baseURL decides HOW the window is derived. Omitting it made a capturing
			// run derive the hosted-OpenAI path and fall to a floor, so the diagnostic
			// measured a budget the product never uses.
			baseURL: cfg.BaseURL,
		}
	}
	chatPool.setConsumers(orDefault(cfg.InFlight, DefaultChatInFlight))
	chatPool.builtFor(endpointID(cfg.Provider, cfg.BaseURL))
	cc.Client = pooled(inner, cfg.RequestTimeout)
	return cc
}

// capturingTransport is the capture for a client whose SDK takes an http.Client (genai).
type capturingTransport struct {
	cc   *CapturingClient
	base http.RoundTripper
}

func (t capturingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return t.cc.exchange(req, t.base.RoundTrip)
}

// exchange sends req through next and records what went out and what came back.
func (cc *CapturingClient) exchange(req *http.Request, next func(*http.Request) (*http.Response, error)) (*http.Response, error) {
	var reqBody []byte
	if req.Body != nil {
		reqBody, _ = io.ReadAll(req.Body)
		req.Body = io.NopCloser(bytes.NewReader(reqBody))
	}

	// Snapshot the request header BEFORE next() runs: the transport adds its own
	// (Content-Length, Accept-Encoding) and a middleware chain may add more, and a
	// capture taken afterwards would attribute those to the client.
	reqHdr := redactHeader(req.Header)

	resp, err := next(req)
	if err != nil {
		cc.mu.Lock()
		cc.Exchanges = append(cc.Exchanges, CapturedExchange{
			Method:        req.Method,
			URL:           req.URL.String(),
			RequestHeader: reqHdr,
			RequestBody:   reqBody,
		})
		cc.mu.Unlock()
		return resp, err
	}

	var respBody []byte
	if resp.Body != nil {
		respBody, _ = io.ReadAll(resp.Body)
		resp.Body = io.NopCloser(bytes.NewReader(respBody))
	}

	cc.mu.Lock()
	cc.Exchanges = append(cc.Exchanges, CapturedExchange{
		Method:         req.Method,
		URL:            req.URL.String(),
		RequestHeader:  reqHdr,
		RequestBody:    reqBody,
		StatusCode:     resp.StatusCode,
		ResponseHeader: redactHeader(resp.Header),
		ResponseBody:   respBody,
	})
	cc.mu.Unlock()

	return resp, nil
}

// ContextWindow forwards the optional capability. Without this the wrapper HIDES
// it from the type assertion in DeriveWindow, the budget falls to the local floor,
// and a diagnostic run measures the harness instead of the product — a mistake
// already made once, in the 2026-08-01 step-budget investigation.
func (cc *CapturingClient) ContextWindow(ctx context.Context) (int, string, error) {
	return cc.Client.(ContextWindower).ContextWindow(ctx)
}

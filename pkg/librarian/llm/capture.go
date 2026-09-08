package llm

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"sync"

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
	"api-key":             true,
	"cookie":              true,
	"set-cookie":          true,
}

// redactHeader copies h, replacing every sensitive value with "(redacted)". A nil
// header copies to nil.
func redactHeader(h http.Header) http.Header {
	if h == nil {
		return nil
	}
	out := make(http.Header, len(h))
	for k, vs := range h {
		if sensitiveHeaders[strings.ToLower(k)] {
			out[k] = []string{"(redacted)"}
			continue
		}
		out[k] = append([]string(nil), vs...)
	}
	return out
}

// CapturingClient is an OpenAI-compatible llm.Client that records the raw HTTP
// request/response body for every API call. Intended for integration test diagnostics —
// not for production use.
//
// It is NewClient's client with a middleware on the SDK, and nothing else: the embedded
// Client is the same pooled door every other chat client is (chat.go), so a capturing
// run is bounded exactly as the product is, and the pin that says no request leaves this
// package outside a pool worker (internal/archlint) holds over it too. Until 2026-09-07
// this built the SDK client itself and called it directly.
type CapturingClient struct {
	Client

	mu        sync.Mutex
	Exchanges []CapturedExchange
}

// NewCapturingClient builds an OpenAI-compatible Client that captures raw HTTP traffic,
// through the same construction as NewClient with the capture as its one difference.
func NewCapturingClient(cfg LLMConfig) *CapturingClient {
	cc := &CapturingClient{}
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
	opts = append(opts, option.WithMiddleware(cc.middleware))
	inner := &openaiClient{
		client:      openai.NewClient(opts...),
		model:       cfg.Model,
		maxTokens:   defaultMaxTokens,
		temperature: cfg.Temperature,
		// baseURL decides HOW the window is derived. Omitting it made a capturing
		// run derive the hosted-OpenAI path and fall to a floor, so the diagnostic
		// measured a budget the product never uses.
		baseURL:        cfg.BaseURL,
		requestTimeout: cfg.RequestTimeout,
	}
	chatPool.setConsumers(orDefault(cfg.InFlight, DefaultChatInFlight))
	chatPool.clientBuilt(cfg.RequestTimeout)
	cc.Client = pooled(inner)
	return cc
}

func (cc *CapturingClient) middleware(req *http.Request, next option.MiddlewareNext) (*http.Response, error) {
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

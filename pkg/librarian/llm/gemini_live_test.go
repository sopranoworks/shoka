package llm

// WHERE THE WAIT IN THIS FILE COMES FROM.
//
// DERIVED from the per-request ceiling, because that is the only thing about a live model
// this repository gets to bound. One model round trip is capped by `librarian.request_timeout`,
// which resolves to pkg/librarian/livecfg's DefaultRequestTimeout — 90 s, itself derived
// from how long the CALLER waits and not from how fast a model is. A row's budget is
// therefore counted in ceilings: at 300 s it is three and a third of them, at 600 s six and
// two thirds, at 900 s ten. A row that has spent that many consecutive full ceilings is not
// a slow model, it is one that has stopped answering — and manifest/never.md's *Stopping*
// forbids raising a gate's budget to find out which.
//
// It has never fired in a recorded run; when a row fails, it fails on its rubric.

import (
	"bufio"
	"context"
	"fmt"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// The gemini path against the REAL service (2026-08-05).
//
// Everything about this path had been asserted from an SDK type definition:
// reports/2026-08-05-what-can-this-environment-verify-complete.md §2 rows 5 and 21
// recorded it as such, and reports/2026-08-05-fix-derivation-structure-complete.md
// §5 stated the gemini ladder unverified in plain terms — no Gemini service, no
// Gemini-compatible server, and no /v1beta route anywhere on this host.
//
// INERT unless SHOKA_LIVE_GEMINI is set. It performs a METADATA read only: no
// completion is sent, and no oversized prompt is sent to provoke a refusal. Run:
//
//	SHOKA_LIVE_GEMINI=1 go test ./pkg/librarian/llm/ -run TestGemini_Live -v -count=1
//
// It NEVER logs a credential. The recording proxy redacts the key header and any
// key query parameter before anything is written to the test log.

// geminiUpstream is the real service the recording proxy forwards to.
const geminiUpstream = "https://generativelanguage.googleapis.com"

// redactKeys are the places a Google API key can ride. Their VALUES are never
// recorded; only the fact that the field was present.
var redactKeys = []string{"x-goog-api-key", "x-api-key", "authorization", "key"}

// recordingProxy is a reverse proxy that records the exact request line the SDK
// produced and forwards it verbatim to the real service, returning the real
// response. It is how the URL the SDK constructs becomes observable without
// terminating TLS.
type recordingProxy struct {
	mu       sync.Mutex
	seen     []string
	srv      *httptest.Server
	upstream string
}

func newRecordingProxy(t *testing.T) *recordingProxy {
	return newRecordingProxyTo(t, geminiUpstream)
}

// newRecordingProxyTo is the same instrument aimed at any upstream, so the anthropic
// run can reuse it (2026-08-05).
func newRecordingProxyTo(t *testing.T, upstream string) *recordingProxy {
	t.Helper()
	p := &recordingProxy{upstream: upstream}
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Record the path exactly, and the query with every value redacted so a key
		// carried as ?key= can never reach the log.
		q := r.URL.Query()
		var params []string
		for k := range q {
			params = append(params, k+"=<redacted>")
		}
		line := r.Method + " " + r.URL.EscapedPath()
		if len(params) > 0 {
			line += "?" + strings.Join(params, "&")
		}
		var authHeaders []string
		for _, h := range redactKeys {
			if r.Header.Get(h) != "" {
				authHeaders = append(authHeaders, h)
			}
		}
		if len(authHeaders) > 0 {
			line += "  [auth headers present: " + strings.Join(authHeaders, ",") + "]"
		}
		p.mu.Lock()
		p.seen = append(p.seen, line)
		p.mu.Unlock()

		// Forward verbatim, including whatever credential header the SDK set.
		outURL := p.upstream + r.URL.RequestURI()
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		req, err := http.NewRequestWithContext(r.Context(), r.Method, outURL, strings.NewReader(string(body)))
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		for k, vs := range r.Header {
			if strings.EqualFold(k, "Host") || strings.EqualFold(k, "Accept-Encoding") {
				continue
			}
			for _, v := range vs {
				req.Header.Add(k, v)
			}
		}
		resp, err := (&http.Client{Timeout: 30 * time.Second, Transport: testspan.Transport(t, "proxy", nil)}).Do(req)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, err.Error())
			return
		}
		defer resp.Body.Close()
		for k, vs := range resp.Header {
			for _, v := range vs {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	}))
	t.Cleanup(p.srv.Close)
	return p
}

func (p *recordingProxy) requests() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.seen...)
}

// connectProxy records the HOSTS an https client connects to, without terminating
// TLS. It is how "with no base_url, nothing but the typed read is attempted" becomes
// an observation rather than a reading of the code.
type connectProxy struct {
	mu    sync.Mutex
	hosts []string
	ln    net.Listener
}

func newConnectProxy(t *testing.T) *connectProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("connect proxy listen: %v", err)
	}
	p := &connectProxy{ln: ln}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go p.handle(c)
		}
	}()
	t.Cleanup(func() { _ = ln.Close() })
	return p
}

func (p *connectProxy) handle(c net.Conn) {
	defer c.Close()
	br := bufio.NewReader(c)
	line, err := br.ReadString('\n')
	if err != nil {
		return
	}
	parts := strings.Fields(line)
	if len(parts) < 2 || !strings.EqualFold(parts[0], "CONNECT") {
		return
	}
	host := parts[1]
	p.mu.Lock()
	p.hosts = append(p.hosts, host)
	p.mu.Unlock()
	// Drain the rest of the CONNECT headers.
	for {
		h, err := br.ReadString('\n')
		if err != nil || strings.TrimSpace(h) == "" {
			break
		}
	}
	up, err := net.DialTimeout("tcp", host, 15*time.Second)
	if err != nil {
		_, _ = io.WriteString(c, "HTTP/1.1 502 Bad Gateway\r\n\r\n")
		return
	}
	defer up.Close()
	if _, err := io.WriteString(c, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}
	go func() { _, _ = io.Copy(up, br) }()
	_, _ = io.Copy(c, up)
}

func (p *connectProxy) contacted() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.hosts...)
}

func (p *connectProxy) addr() string { return p.ln.Addr().String() }

func TestGemini_Live(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGemini_Live")()
	if os.Getenv("SHOKA_LIVE_GEMINI") == "" {
		t.Skip("SHOKA_LIVE_GEMINI unset — needs Gemini credentials, not part of the gate")
	}
	if os.Getenv("GEMINI_API_KEY") == "" && os.Getenv("GOOGLE_API_KEY") == "" {
		t.Skip("no Gemini credential in the environment (the SDK reads it, Shoka never handles it)")
	}
	model := os.Getenv("SHOKA_LIVE_GEMINI_MODEL")
	if model == "" {
		model = "gemini-2.5-flash"
	}

	// The CONNECT proxy must be installed BEFORE any request in this process, because
	// Go caches the proxy environment on first use.
	cp := newConnectProxy(t)
	t.Setenv("HTTPS_PROXY", "http://"+cp.addr())

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	// --- §1.1: the URL the SDK actually constructs -------------------------------
	rp := newRecordingProxy(t)
	viaProxy := newGeminiClient(LLMConfig{Provider: ProviderGemini, BaseURL: rp.srv.URL, Model: model})
	tokens, source, err := viaProxy.(ContextWindower).ContextWindow(ctx)
	t.Logf("=== §1.1 with base_url set (recording proxy in front of the real service) ===")
	for i, req := range rp.requests() {
		t.Logf("  request[%d] %s", i, req)
	}
	t.Logf("  derived: tokens=%d source=%s", tokens, source)
	if err != nil {
		t.Logf("  err (verbatim): %v", err)
	}

	// --- §2: no base_url — the typed read must be the ONLY ask -------------------
	t.Logf("  hosts contacted during §1.1 (via the CONNECT proxy): %v", cp.contacted())

	// §1.1b: the canonical Gemini resource name contains a slash, which is what
	// url.PathEscape would turn into %2F. Observe what the SDK actually sends.
	rp2 := newRecordingProxy(t)
	slashed := newGeminiClient(LLMConfig{Provider: ProviderGemini, BaseURL: rp2.srv.URL, Model: "models/" + model})
	_, _, _ = slashed.(ContextWindower).ContextWindow(ctx)
	t.Logf("=== §1.1b model name given as \"models/%s\" ===", model)
	for i, req := range rp2.requests() {
		t.Logf("  request[%d] %s", i, req)
	}

	cpBefore := len(cp.contacted())
	direct := newGeminiClient(LLMConfig{Provider: ProviderGemini, Model: model})
	tokens2, source2, err2 := direct.(ContextWindower).ContextWindow(ctx)
	hosts := cp.contacted()[cpBefore:]
	t.Logf("=== §2 with NO base_url ===")
	t.Logf("  hosts contacted: %v", hosts)
	t.Logf("  derived: tokens=%d source=%s", tokens2, source2)
	if err2 != nil {
		t.Logf("  err (verbatim): %v", err2)
	}

	// §2.3: whatever the service said, a failed read must NEVER fabricate a number.
	if err2 != nil {
		if tokens2 != 0 {
			t.Errorf("a failed typed read returned tokens=%d; it must return 0 and let the "+
				"caller keep the floor, never a guessed window", tokens2)
		}
		if source2 != WindowSourceFallback {
			t.Errorf("source=%q on a failed read, want %q", source2, WindowSourceFallback)
		}
	}

	// The credential must never appear in anything this test emitted.
	for _, k := range []string{os.Getenv("GEMINI_API_KEY"), os.Getenv("GOOGLE_API_KEY")} {
		if k == "" {
			continue
		}
		for _, line := range append(rp.requests(), fmt.Sprint(err, err2)) {
			if strings.Contains(line, k) {
				t.Fatalf("a credential leaked into the test output")
			}
		}
	}
}

// geminiRealEntry is the models/gemini-2.5-flash resource EXACTLY as the service
// returned it on 2026-08-05, complete field set and all. It is real captured data,
// not a reconstruction, and it is here so the blind ladder can be exercised against
// what Gemini genuinely sends without spending a request.
const geminiRealEntry = `{
  "name": "models/gemini-2.5-flash",
  "version": "001",
  "displayName": "Gemini 2.5 Flash",
  "description": "Stable version of Gemini 2.5 Flash, our mid-size multimodal model that supports up to 1 million tokens, released in June of 2025.",
  "inputTokenLimit": 1048576,
  "outputTokenLimit": 65536,
  "supportedGenerationMethods": ["generateContent","countTokens","createCachedContent","batchGenerateContent"],
  "temperature": 1, "topP": 0.95, "topK": 64, "maxTemperature": 2, "thinking": true
}`

// TestGemini_BlindLadderAgainstTheRealShape: the typed read is what serves the gemini
// PROVIDER, and it wins before the ladder is reached (observed live). windowFields'
// inputTokenLimit entry therefore exists for a different case — an openai-style
// endpoint serving a gemini-shaped body — and this exercises exactly that, against
// the real shape.
//
// The point of interest is the identity check: Gemini's canonical `name` carries a
// "models/" prefix, and sameModel compares for equality after lowering and trimming
// ":latest" only.
func TestGemini_BlindLadderAgainstTheRealShape(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGemini_BlindLadderAgainstTheRealShape")()
	serve := func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/models") {
			_, _ = io.WriteString(w, `{"models":[`+geminiRealEntry+`]}`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}
	for _, tc := range []struct {
		configured string
		want       int
	}{
		{"gemini-2.5-flash", 0},              // the natural configuration
		{"models/gemini-2.5-flash", 1048576}, // the canonical resource name
	} {
		t.Run(tc.configured, func(t *testing.T) {
			s := newSwapServer(t, serve)
			got := readWindowFrom(context.Background(), &http.Client{Timeout: 5 * time.Second, Transport: testspan.Transport(t, "window", nil)},
				s.srv.URL+"/v1beta/models", tc.configured)
			t.Logf("  configured %q -> window %d", tc.configured, got)
			if got != tc.want {
				t.Errorf("window = %d, want %d", got, tc.want)
			}
		})
	}
}

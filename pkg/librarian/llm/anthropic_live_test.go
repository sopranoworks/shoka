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
	"context"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"testing"
	"time"
)

// The anthropic path against the REAL service (2026-08-05).
//
// ModelInfo.MaxInputTokens has been asserted from an SDK type definition since
// faab784 — a type, never a response. And bfcb8ec found something sharper:
// anthropic-sdk-go fails Models.Get WITHOUT ISSUING A REQUEST when no key is
// configured, which is the normal state for an operator pointing `provider:
// anthropic` at a compatible server. This exercises both, live.
//
// INERT unless SHOKA_LIVE_ANTHROPIC is set. METADATA ONLY: no message is sent, and
// no oversized prompt is sent. It never logs a credential — the recording proxy
// redacts the key header and every query value.
//
//	SHOKA_LIVE_ANTHROPIC=1 go test ./pkg/librarian/llm/ -run TestAnthropic_Live -v -count=1
const anthropicUpstream = "https://api.anthropic.com"

func TestAnthropic_Live(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAnthropic_Live")()
	if os.Getenv("SHOKA_LIVE_ANTHROPIC") == "" {
		t.Skip("SHOKA_LIVE_ANTHROPIC unset — needs Anthropic credentials, not part of the gate")
	}
	if os.Getenv("ANTHROPIC_API_KEY") == "" {
		t.Skip("no Anthropic credential in the environment (the SDK reads it, Shoka never handles it)")
	}
	model := os.Getenv("SHOKA_LIVE_ANTHROPIC_MODEL")
	if model == "" {
		model = "claude-opus-5"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	// --- WITH a key: the typed read should send, succeed, and stop the ladder ----
	withKey := newRecordingProxyTo(t, anthropicUpstream)
	c1 := newAnthropicClient(LLMConfig{Provider: ProviderAnthropic, BaseURL: withKey.srv.URL, Model: model})
	tokens, source, err := c1.(ContextWindower).ContextWindow(ctx)
	t.Logf("=== WITH a key ===")
	for i, req := range withKey.requests() {
		t.Logf("  request[%d] %s", i, req)
	}
	t.Logf("  derived: tokens=%d source=%s err=%v", tokens, source, err)

	// --- how the credential is carried, captured LOCALLY (no external request) ---
	// The header names the SDK sets are a property of the SDK, so a plain local
	// server that records names and 404s answers this without spending anything.
	var seenHeaders []string
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for k := range r.Header {
			seenHeaders = append(seenHeaders, strings.ToLower(k))
		}
		if r.URL.RawQuery != "" {
			seenHeaders = append(seenHeaders, "QUERY:"+r.URL.RawQuery)
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer local.Close()
	c0 := newAnthropicClient(LLMConfig{Provider: ProviderAnthropic, BaseURL: local.URL, Model: model})
	_, _, _ = c0.(ContextWindower).ContextWindow(ctx)
	sort.Strings(seenHeaders)
	t.Logf("=== header names the SDK set (values never read) ===")
	t.Logf("  %v", seenHeaders)

	// --- WITHOUT a key: bfcb8ec §1.3 says the SDK never sends --------------------
	// The ladder still runs, because a base_url is configured, so the request list
	// itself distinguishes "the typed read returned nothing" from "the typed read
	// never happened".
	t.Setenv("ANTHROPIC_API_KEY", "")
	noKey := newRecordingProxyTo(t, anthropicUpstream)
	c2 := newAnthropicClient(LLMConfig{Provider: ProviderAnthropic, BaseURL: noKey.srv.URL, Model: model})
	tokens2, source2, err2 := c2.(ContextWindower).ContextWindow(ctx)
	t.Logf("=== WITHOUT a key ===")
	for i, req := range noKey.requests() {
		t.Logf("  request[%d] %s", i, req)
	}
	t.Logf("  derived: tokens=%d source=%s", tokens2, source2)
	if err2 != nil {
		t.Logf("  err (verbatim): %v", err2)
	}
}

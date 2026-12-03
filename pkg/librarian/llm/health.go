package llm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/openai/openai-go/v3"
	"google.golang.org/genai"
)

// HealthKind classifies whether the librarian's LLM config is actually usable.
type HealthKind string

const (
	HealthReady         HealthKind = "ready"           // a minimal call succeeded
	HealthModelNotFound HealthKind = "model_not_found" // the model name is wrong (the common typo)
	HealthAuthFailed    HealthKind = "auth_failed"     // missing/invalid env API key
	HealthUnreachable   HealthKind = "unreachable"     // endpoint down / network / 5xx
	HealthMisconfigured HealthKind = "misconfigured"   // provider/model unset or other bad request

	// HealthCancelled is the one value in this type that is NOT a verdict about the
	// backend. The caller's own context was cancelled — an agent gave up, an MCP
	// client disconnected, a UI's user navigated away — and the call ended before
	// anything was learned. See IsBackendVerdict.
	//
	// It is separated from HealthUnreachable because those two say opposite things
	// about the evidence. "unreachable" is a measurement: something was tried and the
	// endpoint did not serve it, so retrying is sound advice and the status card is
	// entitled to record it. A cancellation measures nothing. Reporting it as
	// unreachable told the party that had just decided to stop that the backend was
	// down and it should try again, and wrote that verdict onto a status card for a
	// backend nothing had shown to be unwell.
	//
	// A DEADLINE is deliberately not this kind. A deadline that expired is consistent
	// with a backend too slow to serve the request in the time it was given — the work
	// may well succeed with more of it — so it stays a measurement, stays
	// "unreachable", and stays retryable.
	//
	// EXCEPT a deadline, or any error, that ended a request BEFORE IT WAS SENT: one
	// abandoned while it waited in the role's pool (pool.go), or one whose client was
	// retired by a reload while it was queued. Nothing reached the endpoint, so nothing
	// was measured about it, whichever context error the pool's error wraps. Since
	// 2026-09-07 those are this kind too.
	HealthCancelled HealthKind = "cancelled"
)

// HealthResult is the outcome of a one-call health-check. Detail is a short,
// secret-free message (it NEVER contains the API key).
type HealthResult struct {
	Kind   HealthKind
	Detail string
}

// IsBackendVerdict reports whether this result is evidence ABOUT THE BACKEND, and
// so whether it may be recorded as the backend's health.
//
// Every kind but HealthCancelled is such evidence: a call was made and the endpoint
// answered, refused, mis-answered or did not answer in the time allowed. A
// cancellation is the caller's decision and carries no information about the
// backend at all, so a health card that recorded it would be stating a fact it does
// not have. Callers that report call outcomes to a status snapshot must consult
// this first (classifyError produces the results).
func (r HealthResult) IsBackendVerdict() bool { return r.Kind != HealthCancelled }

// CheckHealth makes ONE minimal LLM call (no tools) to verify the config end to
// end: provider + model + the env API key + endpoint reachability. It catches
// the common failures — a mistyped model, a missing/invalid key, an unreachable
// endpoint — that otherwise only surface at first real use. It never returns the
// key or any secret.
func CheckHealth(ctx context.Context, cfg LLMConfig) HealthResult {
	if !cfg.IsConfigured() {
		return HealthResult{Kind: HealthMisconfigured, Detail: "provider and model are required"}
	}
	// The two basic key states are knowable without a round-trip, so name them
	// plainly instead of letting them fall through to a vaguer bucket. A missing
	// env key is auth_failed — say which variable(s), never the value. The key is
	// "missing" only when EVERY accepted variable is empty (gemini reads either
	// GEMINI_API_KEY or GOOGLE_API_KEY). (For the ollama debug loop the placeholder
	// ANTHROPIC_API_KEY=ollama is non-empty, so this passes through to the call.)
	if envs := requiredKeyEnvs(cfg); len(envs) > 0 && allEnvEmpty(envs) {
		return HealthResult{Kind: HealthAuthFailed, Detail: missingKeyDetail(envs)}
	}
	client, err := NewClient(cfg)
	if err != nil {
		return HealthResult{Kind: HealthMisconfigured, Detail: clip(err.Error())}
	}
	_, err = client.CreateMessage(ctx, CreateMessageParams{
		Messages: []Message{{Role: RoleUser, Content: []Block{{Type: BlockText, Text: "ping"}}}},
	})
	if err != nil {
		return classifyError(err)
	}
	return HealthResult{Kind: HealthReady}
}

// CheckEmbedHealth is the embedding role's equivalent of CheckHealth: it makes ONE
// minimal EMBEDDING call to verify the embedder config end to end (provider +
// embedding model + the env API key + endpoint reachability) and requires a
// non-empty vector back. It is deliberately cheap — a single one-word input, far
// less than a chat completion — so a declared embedding can be probed at startup
// without meaningful cost. It reuses CheckHealth's error→kind classification, so
// the same taxonomy (and the same abort table) applies to both capabilities. It
// never returns the key or any secret.
func CheckEmbedHealth(ctx context.Context, cfg LLMConfig) HealthResult {
	if cfg.Provider == "" || cfg.Model == "" {
		return HealthResult{Kind: HealthMisconfigured, Detail: "provider and embedding model are required"}
	}
	if envs := requiredKeyEnvs(cfg); len(envs) > 0 && allEnvEmpty(envs) {
		return HealthResult{Kind: HealthAuthFailed, Detail: missingKeyDetail(envs)}
	}
	embedder, err := NewEmbedder(cfg)
	if err != nil {
		return HealthResult{Kind: HealthMisconfigured, Detail: clip(err.Error())}
	}
	// This embedder lives for one probe. Its queue's goroutines do not, unless it is
	// closed, and a health check runs on every reload.
	if c, ok := embedder.(io.Closer); ok {
		defer c.Close()
	}
	vec, err := embedder.Embed(ctx, "ping")
	if err != nil {
		return classifyError(err)
	}
	if vec == nil || vec.Width() == 0 {
		// A 200 that carries no vector is not usable. The constructor inside Embed
		// refuses an empty or unusable vector already, so this branch is a backstop
		// for an Embedder implementation that returns (nil, nil).
		return HealthResult{Kind: HealthMisconfigured, Detail: "the embedding endpoint returned an empty vector"}
	}
	return HealthResult{Kind: HealthReady}
}

// CheckRankHealth is CheckHealth for a RANKING SERVICE (one of RankProviders' wires): it
// makes ONE minimal RERANK call — a single query against a single passage — to verify the
// ranking config end to end (provider + model/project + the env credential + endpoint
// reachability). It goes through the SAME ranking pool every real ranking does
// (NewRanker), so a probe is a request like any other, and it reuses CheckHealth's
// error→kind classification — classifyError already reads *RankError and
// *MissingCredentialError — so the same taxonomy applies to every role. It never returns
// the key or any secret.
//
// It is not the probe for a CHAT-wire judge (RanksWithOwnModels): that judge sends no
// ranking request at all, so there is nothing here to send it. Its own probe is
// CheckHealth against its resolved writer configuration, made by the caller that holds
// it (internal/libconfig, Owner.CheckRankBackend) — handing that provider name here is a
// configuration error, reported without a call.
func CheckRankHealth(ctx context.Context, cfg LLMConfig) HealthResult {
	if RanksWithOwnModels(strings.TrimSpace(cfg.Provider)) {
		return HealthResult{Kind: HealthMisconfigured,
			Detail: "this provider is a chat wire, not a ranking service; it is probed against the chat role's own check"}
	}
	ranker, err := NewRanker(cfg)
	if err != nil {
		return HealthResult{Kind: HealthMisconfigured, Detail: clip(err.Error())}
	}
	// This ranker lives for one probe, like CheckEmbedHealth's embedder: its door onto the
	// ranking pool closes when the probe returns, and a health check runs on every reload.
	if c, ok := ranker.(io.Closer); ok {
		defer c.Close()
	}
	scores, err := ranker.Rerank(ctx, "ping", []string{"ping"})
	if err != nil {
		return classifyError(err)
	}
	if len(scores) != 1 {
		return HealthResult{Kind: HealthMisconfigured, Detail: "the ranking endpoint returned an unexpected number of scores"}
	}
	return HealthResult{Kind: HealthReady}
}

// ClassifyError exposes the same error→HealthResult mapping the health-checks use,
// for callers that already HAVE a failed call and must classify it WITHOUT making
// another request. The librarian's loop used it to turn a call-time failure into the
// curated kind/detail an agent could act on (the loop wrapped the SDK error with %w, so
// errors.As reaches it here); nothing in the product calls it now. The returned Detail is
// secret-free — the api key lives only in a request header, which none of the
// fields read here expose.
func ClassifyError(err error) HealthResult {
	if err == nil {
		return HealthResult{Kind: HealthReady}
	}
	return classifyError(err)
}

// apiKeyEnvVars names the environment variable(s) each provider's SDK reads its
// key from, primary first, or nil for an unknown provider. Gemini's genai SDK
// reads either GEMINI_API_KEY or GOOGLE_API_KEY (GOOGLE_API_KEY wins if both are
// set), so the key is present when EITHER is set. We only ever check these
// variables' PRESENCE to phrase a message — a value is never read or logged.
func apiKeyEnvVars(provider string) []string {
	switch provider {
	case ProviderAnthropic:
		return []string{"ANTHROPIC_API_KEY"}
	case ProviderOpenAI:
		return []string{"OPENAI_API_KEY"}
	case ProviderGemini:
		return []string{"GEMINI_API_KEY", "GOOGLE_API_KEY"}
	default:
		return nil
	}
}

// requiredKeyEnvs is apiKeyEnvVars for a config whose key is REQUIRED: the variables the
// health checks demand before any request. An openai-provider config with a base_url is an
// operator's own address (ollama, LM Studio, a proxy) and takes the key optionally — the
// runtime ignores the bearer token and the SDK sends the request without one — so nothing
// is demanded and the request itself says whether the endpoint answers. Without a base_url
// the endpoint is hosted OpenAI, where the key is what authorises the call.
func requiredKeyEnvs(cfg LLMConfig) []string {
	if cfg.Provider == ProviderOpenAI && strings.TrimSpace(cfg.BaseURL) != "" {
		return nil
	}
	return apiKeyEnvVars(cfg.Provider)
}

// allEnvEmpty reports whether every named environment variable is empty/unset.
func allEnvEmpty(envs []string) bool {
	for _, e := range envs {
		if os.Getenv(e) != "" {
			return false
		}
	}
	return true
}

// missingKeyDetail names the accepted env var(s) — never a value — for the
// auth_failed detail. With more than one accepted variable the primary is named
// with the alternative(s) in parentheses.
func missingKeyDetail(envs []string) string {
	switch len(envs) {
	case 0:
		return ""
	case 1:
		return envs[0] + " is empty or unset"
	default:
		return envs[0] + " (or " + strings.Join(envs[1:], ", ") + ") is empty or unset"
	}
}

// classifyError maps an SDK / transport error to a HealthResult. On EVERY
// non-ready outcome it populates Detail with the underlying error — for the SDK
// errors, the structured status/type/body fields (read directly, never via
// .Error(), which dereferences the nil Request/Response of a synthetic test
// error); for any other error, its err.Error() text. The api key is NEVER
// included: it lives only in the Authorization header, which none of these fields
// expose. result() guarantees Detail is never empty on a non-ready kind.
func classifyError(err error) HealthResult {
	// A request the pool HELD is answered before everything, including the caller's own
	// cancellation, and this is the one place in this function where the caller's own
	// context does not win.
	//
	// It is deliberate. A held request never left, so it looks like a cancellation and
	// used to be classified as one — right for a queue that was merely full, wrong here:
	// the reason it never left is that the PROBE measured the endpoint not serving, and
	// that measurement is a fact about the backend whichever way this caller's own wait
	// ended. The caller is entitled to it, the status card is entitled to it, and calling
	// it "cancelled" would throw away the only thing that was learned.
	var hb *held
	if errors.As(err, &hb) {
		return result(HealthUnreachable, clip(hb.Error()))
	}
	// The caller's own cancellation is answered BEFORE any SDK error is unwrapped,
	// because it is not a classification of a response — there is no response. It is
	// checked with errors.Is so it is found however deep the SDK, the http transport
	// and a caller's own wrapping put around it (a %w wrap, and net/http
	// returns a *url.Error whose Err is the context error).
	//
	// context.Canceled ONLY. context.DeadlineExceeded falls through to the transport
	// arm below and stays HealthUnreachable: see HealthCancelled for why the two are
	// not the same case.
	if errors.Is(err, context.Canceled) {
		return result(HealthCancelled, clip(err.Error()))
	}
	// A request the pool never sent — abandoned while queued, or queued through a
	// client that was then retired — is answered before the transport arm too, and by
	// TYPE rather than by the context error it wraps: a queued deadline wraps
	// DeadlineExceeded, and the arm below would call that unreachable.
	var u *unsent
	if errors.As(err, &u) {
		return result(HealthCancelled, clip(err.Error()))
	}
	var aerr *anthropic.Error
	if errors.As(err, &aerr) {
		kind := classifyStatus(aerr.StatusCode, aerr.RawJSON())
		// A body-level auth/permission error reads as auth_failed even if the
		// status line didn't say so (a 401/403 already maps to auth_failed).
		if t := aerr.Type(); t == "authentication_error" || t == "permission_error" {
			kind = HealthAuthFailed
		}
		return result(kind, detailFromAnthropic(aerr))
	}
	var oerr *openai.Error
	if errors.As(err, &oerr) {
		kind := classifyStatus(oerr.StatusCode, oerr.Message)
		if oerr.Code == "invalid_api_key" || oerr.Type == "authentication_error" {
			kind = HealthAuthFailed
		}
		return result(kind, detailFromOpenAI(oerr))
	}
	var gerr genai.APIError
	if errors.As(err, &gerr) {
		kind := classifyStatus(gerr.Code, gerr.Message)
		// Gemini reports a rejected key two ways the status code alone misses: a
		// 403/401 with status PERMISSION_DENIED/UNAUTHENTICATED, and a 400
		// INVALID_ARGUMENT whose message is "API key not valid". Force auth_failed.
		if geminiAuthError(&gerr) {
			kind = HealthAuthFailed
		}
		return result(kind, detailFromGemini(&gerr))
	}
	// The ranking role's own errors (rankhttp.go). A service's status is a value here,
	// which is what lets a 401 from a reranker be read as auth_failed and a 503 as
	// unreachable rather than both being text; a credential that was never there is
	// auth_failed with the variable's NAME, no request having been made.
	var rerr *RankError
	if errors.As(err, &rerr) {
		return result(classifyStatus(rerr.StatusCode, rerr.Problem+" "+rerr.Body), clip(rerr.Error()))
	}
	var merr *MissingCredentialError
	if errors.As(err, &merr) {
		return result(HealthAuthFailed, clip(merr.Error()))
	}
	// No HTTP status reached us: a dial/timeout/DNS or a local SDK error (e.g. a
	// missing key surfaced without a round-trip). Surface its raw text verbatim.
	return result(HealthUnreachable, clip(err.Error()))
}

// result builds a HealthResult, guaranteeing a non-empty Detail for any non-ready
// outcome. The misconfigured fallback in particular must never log detail="".
func result(kind HealthKind, detail string) HealthResult {
	if kind != HealthReady && strings.TrimSpace(detail) == "" {
		detail = "the LLM call failed (no further detail available)"
	}
	return HealthResult{Kind: kind, Detail: detail}
}

// classifyStatus maps an HTTP status (and the response message, for the 400
// model-vs-other ambiguity) to a HealthKind. Exposed to tests as the pure core
// of the classifier.
func classifyStatus(code int, msg string) HealthKind {
	switch {
	case code == 401 || code == 403:
		return HealthAuthFailed
	case code == 404:
		return HealthModelNotFound
	case code == 400:
		if strings.Contains(strings.ToLower(msg), "model") {
			return HealthModelNotFound
		}
		return HealthMisconfigured
	case code == 429:
		// Rate-limited, but auth + model are valid — the config works.
		return HealthReady
	case code == 0 || code >= 500:
		return HealthUnreachable
	default:
		return HealthMisconfigured
	}
}

// detailFromAnthropic assembles a non-empty, secret-free detail from an Anthropic
// SDK error's structured fields (status, body error-type, raw body). It reads no
// Request/Response, so it is safe on the synthetic errors built in tests, and it
// never contains the api key (which is only ever in the Authorization header).
func detailFromAnthropic(e *anthropic.Error) string {
	return clip(joinNonEmpty(statusToken(e.StatusCode), string(e.Type()), e.RawJSON()))
}

// detailFromOpenAI assembles the equivalent from an OpenAI SDK error's structured
// fields (status, error type, message). Same safety guarantees as above.
func detailFromOpenAI(e *openai.Error) string {
	return clip(joinNonEmpty(statusToken(e.StatusCode), e.Type, e.Message))
}

// detailFromGemini assembles a non-empty, secret-free detail from a genai
// APIError's structured fields (HTTP code, status string, message — all from the
// response body). It is panic-safe (the value Error() reads no Request/Response)
// and never contains the api key, which the genai SDK sends only in the
// x-goog-api-key request header — never in the response body these fields come
// from.
func detailFromGemini(e *genai.APIError) string {
	return clip(joinNonEmpty(statusToken(e.Code), e.Status, e.Message))
}

// geminiAuthError reports whether a genai APIError indicates an auth/permission
// failure. A 401/403 already maps to auth_failed by status, but Gemini also
// returns a 403/401 with status PERMISSION_DENIED/UNAUTHENTICATED and a 400
// INVALID_ARGUMENT whose message is "API key not valid" for a rejected key.
func geminiAuthError(e *genai.APIError) bool {
	switch e.Status {
	case "UNAUTHENTICATED", "PERMISSION_DENIED":
		return true
	}
	msg := strings.ToLower(e.Message)
	return strings.Contains(msg, "api key not valid") || strings.Contains(msg, "api_key_invalid")
}

func statusToken(code int) string {
	if code == 0 {
		return ""
	}
	return fmt.Sprintf("HTTP %d", code)
}

// joinNonEmpty joins the non-blank parts with ": ", dropping empties so a sparse
// synthetic error (e.g. only a status code) still yields a tidy single line.
func joinNonEmpty(parts ...string) string {
	var kept []string
	for _, p := range parts {
		if strings.TrimSpace(p) != "" {
			kept = append(kept, strings.TrimSpace(p))
		}
	}
	return strings.Join(kept, ": ")
}

// clip reduces a message to a single concise line and caps its length, so a large
// response body never floods the startup log or the WebUI status card.
func clip(msg string) string {
	msg = strings.TrimSpace(msg)
	if i := strings.IndexAny(msg, "\n\r"); i >= 0 {
		msg = msg[:i]
	}
	const max = 200
	if len(msg) > max {
		msg = msg[:max] + "…"
	}
	return msg
}

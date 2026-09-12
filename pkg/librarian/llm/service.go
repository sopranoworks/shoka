package llm

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/openai/openai-go/v3"
	"google.golang.org/genai"
)

// What one attempt says about the ENDPOINT, as opposed to what it says about the
// configuration. This is the reading the dispatcher takes; health.go's classifyError is
// the reading the status card takes; and they are two readings of one unwrapping on
// purpose.
//
// # Why there are two and not one
//
// `manifest/never.md`'s *Shape* forbids a second derivation of one fact, and this is not
// one: the two functions answer different questions of the same error.
//
//   - classifyError asks **is this configuration usable** — a provider, a model, a
//     credential, an address. Its answer goes on a status card an operator reads.
//   - this asks **was this request served, and if not, is that about the request or about
//     the endpoint** — which decides whether the dispatcher sends it again and whether the
//     next request is sent at all.
//
// They share every row but two, and the two are what make one function impossible
// (progress/2026-09-07-the-dispatcher-retries.md §2.5):
//
//   - **429** is HealthReady to the card, and correctly: auth and model are valid, so the
//     configuration works. To the dispatcher it is *not served, wait as the endpoint said*.
//   - **the request ceiling firing** is HealthUnreachable to the card and "retryable", which
//     is true of a later attempt. To the dispatcher it is *not sent again now*: a second
//     attempt costs a second ceiling and the caller has just spent one.
//
// The unwrapping itself — the caller's cancellation, the pool's own unsent, the three SDK
// error types, the ranking role's typed status, no-status-reached-us — is the same
// sequence in the same order, and neither function reads a message's text to decide.
type endpointReading int

const (
	// nothingMeasured: this attempt says nothing about the endpoint. The caller stopped,
	// the request was never sent, or a credential that was never there stopped it before
	// a request existed. It neither retries nor changes what the pool believes.
	nothingMeasured endpointReading = iota

	// endpointServed: the endpoint answered. A result, or its VERDICT on the request — a
	// 400, a 401, a model that is not there, a body it would not accept. A verdict is the
	// endpoint working: the same request would get the same answer, so it is not sent
	// again, and it says nothing is wrong with the endpoint.
	endpointServed

	// endpointUnserved: the endpoint did not serve this request — a transport failure, a
	// 5xx, a 429. ONE of these is an event, and the answer to an event is to send the
	// same request again; two of them is endpointNotServing.
	endpointUnserved

	// endpointNotServing: the endpoint is not serving. Either the same request was sent
	// twice and not served twice, or it took the request and did not finish it inside the
	// ceiling it was given — which is the same observation at the ceiling's price, so it
	// is not paid for twice.
	endpointNotServing
)

// serviceOf is the reading, and it is what every role's door hands the pool. One function
// for the three roles: what a 503 means about an endpoint does not depend on whether the
// request was a chat step, an embedding or a ranking.
//
// The second return is the wait the endpoint STATED, and nothing else — no backoff, no
// jitter, no default. An endpoint that refused a connection is not made ready by a wait
// of a length this process can know, so where the endpoint said nothing the answer is
// zero and the retry is immediate.
func serviceOf(err error) (endpointReading, time.Duration) {
	if err == nil {
		return endpointServed, 0
	}
	// The caller's own cancellation, first, for classifyError's reason: there is no
	// response to classify. context.DeadlineExceeded is NOT here — a deadline that
	// expired against a request that was sent is consistent with an endpoint too slow to
	// serve it, which is a measurement. Whose deadline it was is decided by the caller of
	// this function, which holds the context; see job.exec.
	if errors.Is(err, context.Canceled) {
		return nothingMeasured, 0
	}
	// A request the pool never sent, and a request it held back: neither reached the
	// endpoint, so neither measured it. By TYPE rather than by the context error each
	// wraps, exactly as classifyError does it.
	var u *unsent
	if errors.As(err, &u) {
		return nothingMeasured, 0
	}
	var hb *held
	if errors.As(err, &hb) {
		return nothingMeasured, 0
	}
	// A credential that was never there: no request was made.
	var merr *MissingCredentialError
	if errors.As(err, &merr) {
		return nothingMeasured, 0
	}
	// The ceiling fired: the endpoint took the request and did not finish it in the time
	// the operator gave it. One observation, at the price of one whole ceiling.
	var ce *ceilingExceeded
	if errors.As(err, &ce) {
		return endpointNotServing, 0
	}
	var aerr *anthropic.Error
	if errors.As(err, &aerr) {
		return byStatus(aerr.StatusCode, statedWait(aerr.Response))
	}
	var oerr *openai.Error
	if errors.As(err, &oerr) {
		return byStatus(oerr.StatusCode, statedWait(oerr.Response))
	}
	var gerr genai.APIError
	if errors.As(err, &gerr) {
		// genai.APIError carries a code, a message, a status and details, and NO
		// headers — so a Gemini 429's Retry-After header is not reachable from an
		// error this module receives. Google's standard error model states the same
		// fact a different way for a caller who has no header to read: a
		// google.rpc.RetryInfo entry in Details, carrying retryDelay as a protobuf
		// Duration string (item DO). Read it if it is there; an endpoint that stated
		// nothing this way either gets an immediate retry, as before.
		return byStatus(gerr.Code, retryInfoWait(gerr.Details))
	}
	var rerr *RankError
	if errors.As(err, &rerr) {
		return byStatus(rerr.StatusCode, rerr.RetryAfter)
	}
	// No status reached us. "Not served" is recognised POSITIVELY here, and the
	// remainder is the endpoint having answered — not the other way round.
	//
	// That direction is the whole of this arm's correctness. Both roles compose plain
	// errors ABOVE the transport for a reply that arrived and was not usable —
	// "embedding response contained no data", "embedding response carried 3 vectors for
	// 4 inputs", "embedding response repeated index 2" (openai.go), "gemini embedding
	// response contained no embeddings" (gemini.go), ErrJudgeNotReproducible
	// (rank_crossencoder.go) — and none of them has a type or a status. Read as "not
	// served" they would each be sent again, and a model answering the same wrong shape
	// twice would put the whole role into holding: an endpoint that is answering every
	// request, stopped because Shoka would not use its answers. So the fall-through is
	// endpointServed, which retries nothing and holds nothing, and the endpoint's own
	// error still reaches the caller unchanged.
	if didNotServe(err) {
		return endpointUnserved, 0
	}
	return endpointServed, 0
}

// didNotServe recognises a request that never got an answer, by the shapes net/http and
// the SDKs actually produce. It is the enumeration
// progress/2026-09-07-the-dispatcher-retries.md §1.3 gives — "dial refused, DNS, reset,
// EOF, dial timeout" — read as types rather than as text.
func didNotServe(err error) bool {
	// net.Error covers a dial that was refused, a DNS failure, a reset and every
	// timeout: net/http wraps each in *url.Error over *net.OpError, and both implement
	// it. rankhttp.withoutURL strips the *url.Error and keeps the *net.OpError, so this
	// finds the ranking role's transport failures too.
	var nerr net.Error
	if errors.As(err, &nerr) {
		return true
	}
	// A connection that closed mid-answer. The endpoint began serving and did not
	// finish, which is the same fact for a caller as never having been served.
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	// A deadline that was not the caller's — door.read has already answered for that
	// one — and was not the ceiling, which is answered above.
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	// The syscalls a refused or broken connection surfaces where no net.Error wraps
	// them, as when a client returns the cause rather than the operation.
	return errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.EPIPE) ||
		errors.Is(err, syscall.EHOSTUNREACH) ||
		errors.Is(err, syscall.ENETUNREACH)
}

// byStatus is the status half of the reading. It is deliberately NOT classifyStatus: the
// two rows where they differ are the whole reason this function exists, and a shared
// helper with a flag would hide them.
//
//   - 429 — the endpoint answered that it could not serve this request now. The card
//     reads it as HealthReady, because the configuration works; the dispatcher reads it
//     as not served, with the wait the endpoint stated.
//   - 0 or 5xx — not served.
//   - everything else, 4xx included — the endpoint's verdict on the request, which is the
//     endpoint working.
func byStatus(code int, wait time.Duration) (endpointReading, time.Duration) {
	switch {
	case code == 429:
		return endpointUnserved, wait
	case code == 0 || code >= 500:
		return endpointUnserved, wait
	default:
		return endpointServed, 0
	}
}

// statedWait reads the endpoint's Retry-After, in either form RFC 9110 allows: a count of
// seconds, or an HTTP date. It is the ONE duration a retry honours, and it comes from the
// endpoint rather than from this process.
//
// A nil response is a synthetic error — the SDKs' error types are constructed with nil
// Request/Response in tests, which is why health.go reads their fields directly and never
// their .Error() — and it states no wait. A date already past, or a non-positive count,
// states none either.
func statedWait(resp *http.Response) time.Duration {
	if resp == nil {
		return 0
	}
	v := strings.TrimSpace(resp.Header.Get("Retry-After"))
	if v == "" {
		return 0
	}
	if secs, err := strconv.Atoi(v); err == nil {
		if secs <= 0 {
			return 0
		}
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := time.Until(t); d > 0 {
			return d
		}
	}
	return 0
}

// retryInfoWait reads a google.rpc.RetryInfo entry out of a genai.APIError's Details, per
// Google's standard error model (https://cloud.google.com/apis/design/errors#error_details):
// an error's `details` array may carry `{"@type": ".../google.rpc.RetryInfo", "retryDelay":
// "<seconds>s"}`. retryDelay is a protobuf Duration, always serialised as a bare seconds
// string (e.g. "30s", "5.5s") that time.ParseDuration reads directly. Absent, malformed, or
// carrying no positive delay all return zero — the wire's existing behaviour for an endpoint
// that stated nothing this way either.
func retryInfoWait(details []map[string]any) time.Duration {
	for _, d := range details {
		t, _ := d["@type"].(string)
		if !strings.HasSuffix(t, "google.rpc.RetryInfo") {
			continue
		}
		s, _ := d["retryDelay"].(string)
		dur, err := time.ParseDuration(s)
		if err != nil || dur <= 0 {
			return 0
		}
		return dur
	}
	return 0
}

// Served reports whether the endpoint ANSWERED about the request that produced err — its
// answer was a verdict on that request — as opposed to the request never having been
// served at all.
//
// It is the one reading, exported. A caller outside this package that needs to tell a
// document the endpoint refused from a document the endpoint never received asks THIS,
// rather than unwrapping the error a second time somewhere else: `manifest/never.md`'s
// *Shape* forbids a second derivation of one fact, and the enumeration didNotServe holds
// is the fact.
//
// # Its one caller, and what that caller does with the answer
//
// The vector sweep (internal/storage). A document the endpoint gave a VERDICT on is
// remembered by its content hash and is not handed in again until its content changes —
// so a pass stops paying the narrowing's four requests per unembeddable file every five
// minutes. A document that was NOT SERVED is not remembered and is handed in again by the
// next pass, exactly as before. The two classes must not blur, and this is where they are
// told apart (progress/2026-09-08-what-the-sweep-stops-on.md §5.2).
//
// # What it says about an error no endpoint produced
//
// True. A nil error is the endpoint serving; and an error composed ABOVE the transport for
// a reply that arrived and was not usable is the endpoint serving too, which is exactly
// what serviceOf's fall-through decides and why that direction is the one it takes. An
// error that never went near an endpoint — a configuration that was cleared, a store that
// would not open — is NOT this function's subject: a caller asks it about the outcome of a
// request it made, and asking it about anything else gets a true that means nothing.
//
// STATED 2026-09-11 (open.md item DS): the vector sweep (internal/storage/vector_store.go)
// is its only caller across the module boundary this crosses. A second caller is a second
// place deciding what an endpoint's error means to something that is not the dispatcher, and
// is worth arguing when it appears, not pre-emptively guarded against here.
func Served(err error) bool {
	reading, _ := serviceOf(err)
	return reading == endpointServed
}

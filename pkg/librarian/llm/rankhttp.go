package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// The ranking role's request layer: the one place a ranking request is built, sent,
// bounded and read for every provider. None of the four ranking services has an SDK this
// module already carries — Voyage publishes none for Go, Cohere's and Google's would each
// be a new dependency serving one provider, and the self-hosted family has none — so the
// layer the chat and embedding roles get from their SDKs is written here once and every
// ranking provider sends through it. What it does, and what the bare client it replaces
// (pkg/librarian/crossencoder.go until 2026-09-07) did not:
//
//   - the request CEILING is `request_timeout` (LLMConfig.RequestTimeout) — not a
//     five-minute constant nothing could reach from configuration. It is applied ONCE,
//     at submission, in the pool (pool.go, submit), and NOT here: a ranking is one job,
//     the cross-encoder provider issues N+1 round trips inside it, and giving each of
//     them its own ceiling is what made an operator's number say nothing about what a
//     ranking could cost. See LLMConfig.RequestTimeout;
//   - a status is a VALUE (RankError.StatusCode) that the health classifier reads
//     (health.go, classifyError), not text nothing can tell a 503 from a 401 in;
//   - the provider's headers carry its CREDENTIAL, and no credential, token, project or
//     address appears in an error: a transport error is unwrapped from its *url.Error so
//     the URL — which for Google carries the project — is not repeated, and what an error
//     names is the provider and the host;
//   - the reply is read under a size cap, so a page of HTML from a misaddressed server
//     cannot fill the log;
//   - NO RETRY. The dispatcher's retry is the only retry
//     (progress/2026-09-07-the-dispatcher-retries.md): one call here is one request, so
//     the ceiling bounds exactly one attempt and a refusal is seen once, by the pool.

// rankReplyMax caps how much of a reply is read. A ranking reply is a few hundred bytes;
// this is generous by design and exists only so a wrong address cannot stream a body of
// arbitrary size into memory.
const rankReplyMax = 8 << 20

// rankTransport issues a provider's requests. One per ranker; it carries the provider's
// name for messages and the http.Client whose connections the provider reuses. It carries
// no ceiling: the pool applies the caller's one to the whole job.
type rankTransport struct {
	provider string
	client   *http.Client
}

func newRankTransport(provider string) *rankTransport {
	return &rankTransport{provider: provider, client: &http.Client{}}
}

// post sends body as JSON to endpoint with the provider's headers and decodes a 200 reply
// into out. Every other outcome is an error: a transport failure (wrapped without its URL),
// a non-200 status (a RankError carrying it), or a reply that does not parse (a RankError
// saying so). The ceiling is the pool's and is not named here.
//
// It is send followed by decodeReply, and the two are separable because a provider that
// scores a whole list reads its OWN reply (rank_list.go, listService.read): the bytes are
// the service's to parse, the sending is not.
func (t *rankTransport) post(ctx context.Context, endpoint string, headers http.Header, body any, out any) error {
	raw, err := t.send(ctx, endpoint, headers, body)
	if err != nil {
		return err
	}
	return decodeReply(t.provider, raw, out)
}

// send issues one request and returns the bytes of a 200 reply, read under the size cap.
func (t *rankTransport) send(ctx context.Context, endpoint string, headers http.Header, body any) ([]byte, error) {
	buf, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("%s ranking: encode request: %w", t.provider, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(buf))
	if err != nil {
		return nil, fmt.Errorf("%s ranking: %w", t.provider, withoutURL(err))
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	for k, vs := range headers {
		req.Header[k] = vs
	}

	resp, err := t.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s ranking at %s: %w", t.provider, req.URL.Host, withoutURL(err))
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, rankReplyMax))
	if resp.StatusCode != http.StatusOK {
		return nil, &RankError{
			Provider:   t.provider,
			StatusCode: resp.StatusCode,
			Body:       snippet(raw),
			// The wait the service stated, if it stated one. It is read HERE
			// because this is the only place the reply's headers exist: the
			// error is what leaves, and the dispatcher's retry honours the
			// endpoint's own word and no other (service.go, serviceOf).
			RetryAfter: statedWait(resp),
		}
	}
	return raw, nil
}

// decodeReply reads a service's reply into its own shape, and says which provider's reply
// would not parse. A 200 that is not the documented body is a misconfiguration — most
// often an address that answers something else — and the classifier reads it as one.
func decodeReply(provider string, raw []byte, out any) error {
	if err := json.Unmarshal(raw, out); err != nil {
		return &RankError{Provider: provider, StatusCode: http.StatusOK, Problem: "unparseable reply: " + err.Error(), Body: snippet(raw)}
	}
	return nil
}

// withoutURL strips the *url.Error net/http wraps a transport failure in, keeping its
// cause. The URL it would have carried is the provider's address, which for the Google
// provider names the project; the host is named by the caller instead.
func withoutURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

// RankError is a ranking service's answer that was not a ranking: a status other than
// 200, a reply that did not parse, or a body that carries the service's own error. It is a
// value so that the health classifier can read the status (classifyStatus) instead of a
// message, and it never carries a credential — the request's headers are not part of it,
// and Body is the reply's, clipped.
type RankError struct {
	Provider   string
	StatusCode int
	// Problem is what was wrong with a reply whose status was fine: "unparseable reply",
	// a body-level error, the wrong number of scores. Empty for a refused status.
	Problem string
	// Body is a clipped snippet of the reply, for the log.
	Body string
	// RetryAfter is how long the service said to wait, from the reply's Retry-After
	// header, and zero when it said nothing. It is the ONE duration the dispatcher's
	// retry honours for this role; the two SDK-backed roles reach the same header
	// through their error's *http.Response, and this role has no SDK to reach it
	// through. It is not part of the message: a wait is not what went wrong.
	RetryAfter time.Duration
}

func (e *RankError) Error() string {
	var b strings.Builder
	if e.Provider != "" {
		b.WriteString(e.Provider)
		b.WriteString(" ")
	}
	b.WriteString("ranking: ")
	switch {
	case e.Problem != "":
		b.WriteString(e.Problem)
	default:
		fmt.Fprintf(&b, "status %d", e.StatusCode)
	}
	if e.Body != "" {
		b.WriteString(": ")
		b.WriteString(e.Body)
	}
	return b.String()
}

// MissingCredentialError is a ranking that was not attempted because the provider's
// credential is absent: the named environment variable is empty, or Application Default
// Credentials could not be found. No request was made, so nothing about the endpoint was
// measured; the classifier reads it as auth_failed and names the variable, never a value.
type MissingCredentialError struct {
	Provider string
	// Vars names the environment variable(s) the provider reads, primary first; empty
	// for a provider whose credential is not one variable (Google's ADC), where Detail
	// says what was looked for.
	Vars   []string
	Detail string
}

func (e *MissingCredentialError) Error() string {
	if len(e.Vars) > 0 {
		return e.Provider + " ranking: " + missingKeyDetail(e.Vars)
	}
	return e.Provider + " ranking: " + e.Detail
}

// snippet bounds a reply for a message so a backend that returns a page of HTML cannot
// fill the log with it.
func snippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 200 {
		return s[:200] + "…"
	}
	return s
}

// bearer is the Authorization header the key-authenticated providers send.
func bearer(key string) http.Header {
	h := http.Header{}
	h.Set("Authorization", "Bearer "+key)
	return h
}

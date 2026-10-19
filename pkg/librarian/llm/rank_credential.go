package llm

import (
	"context"
	"net/http"
	"os"
	"strings"
)

// The ranking role's credential rule, one rule for every provider (2026-09-08).
//
// **A documented vendor endpoint carries that vendor's credential; an address the
// operator supplied carries the operator's, which may be none.**
//
// Until this file existed the rule was per provider and it was two rules: the
// cross-encoder's key was OPTIONAL, because a server the operator runs may want none,
// and the hosted providers' keys were REQUIRED, refused before any request. Against a
// vendor's own endpoint the second is right — it turns a certain 401 into a message
// naming the variable. Against an operator's own Voyage-shaped or Cohere-shaped service,
// or a gateway in front of one, it is wrong twice over: it refuses a deployment that
// needs no key at all, and, if the vendor's variable happens to be set for something
// else, it sends A VENDOR'S KEY TO AN ADDRESS THE VENDOR DOES NOT OWN.
//
// So the two arms are chosen by ONE fact, and it is a fact about the configuration file:
// whether the operator gave `rerank_url`. Nothing here parses the address, matches a
// hostname, tests a scheme or looks for localhost — inferring the deployment from the
// address is the shape 2026-08-30's record is about, and the question this asks is
// answered before any packet moves.
//
// What an operator says with it:
//   - "this one needs no key" — set `rerank_url`, leave RerankKeyEnv unset;
//   - "this one needs a different key" — set both;
//   - "this is the vendor's own service" — set no `rerank_url`, and the vendor's own
//     variable is required.

// RerankKeyEnv is the bearer key Shoka sends to a ranking endpoint THE OPERATOR
// ADDRESSED, whichever wire that endpoint speaks. It is Shoka's own name rather than a
// server's because the address is the operator's and the service behind it may be
// anything: llama.cpp's `--api-key`, vLLM's, a gateway's own, or nothing at all.
//
// It was CrossEncoderKeyEnv until 2026-09-08, when the rule it expressed — the operator's
// address carries the operator's key, and none is a configuration rather than a fault —
// stopped being one provider's peculiarity and became the role's.
const RerankKeyEnv = "SHOKA_RERANK_API_KEY"

// credential is how one ranking provider authenticates. It is a value rather than a
// method so that the rule is written once and every provider carries the same one.
type credential struct {
	// addressed is whether the operator gave `rerank_url`. It is read from the
	// configuration at construction, so no request can change what it means.
	addressed bool
	// vendor is what the provider carries AT ITS OWN documented endpoint, where the
	// credential is required and its absence is refused before any request. It is nil
	// for a provider that has no documented endpoint to be at (crossencoder), for which
	// `rerank_url` is required and the operator's arm is therefore the only one.
	vendor func(ctx context.Context) (string, error)
}

// credentialFor reads the one fact the rule turns on out of the configuration. The
// provider names itself in its own vendor arm, which is the only place a provider's name
// reaches a message from here.
func credentialFor(cfg LLMConfig, vendor func(ctx context.Context) (string, error)) credential {
	return credential{
		addressed: strings.TrimSpace(cfg.BaseURL) != "",
		vendor:    vendor,
	}
}

// headers is the credential as request headers, or a refusal before any request is made.
//
// The operator's arm returns an EMPTY header set rather than an error when no key is
// present: a service the operator runs may need none, and that is a configuration and not
// a fault. The vendor's arm returns MissingCredentialError, which the health classifier
// reads as auth_failed and which names the variable and never a value.
func (c credential) headers(ctx context.Context) (http.Header, error) {
	if c.addressed || c.vendor == nil {
		if key := os.Getenv(RerankKeyEnv); key != "" {
			return bearer(key), nil
		}
		return http.Header{}, nil
	}
	tok, err := c.vendor(ctx)
	if err != nil {
		return nil, err
	}
	return bearer(tok), nil
}

// fromEnv is the vendor arm of a provider whose credential is one environment variable:
// read at the moment the ranking is issued, so a key put in place after the process
// started is found without a restart — the property the Google provider's token lookup
// has had since it was written.
func fromEnv(provider, name string) func(context.Context) (string, error) {
	return func(context.Context) (string, error) {
		if v := os.Getenv(name); v != "" {
			return v, nil
		}
		return "", &MissingCredentialError{Provider: provider, Vars: []string{name}}
	}
}

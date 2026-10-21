// Package livecfg reads the librarian backend a DEPLOYMENT is configured with,
// out of the same YAML file the server is started with (`shoka --config <path>`).
//
// # Why it exists
//
// A live gate is only worth running if it asks what the live server runs. When a
// model name is written into a test's source, the gate and the deployment become
// two independent declarations of the same fact, and two declarations drift. On
// 2026-08-20 they had: pkg/librarian's end-to-end gate still named a model chosen
// for the dev environment in June, which this deployment does not run. Every run
// of that gate evicted the resident model to load an unverified one, and then
// asserted tool-calling behaviour that had never been established for it — so
// when it went red, the red could not be read.
//
// # The one knob
//
// SHOKA_CONFIG names the config FILE. It is deliberately a file and not a set of
// per-field overrides: provider, base URL and model then always arrive together,
// out of one document, and cannot be assembled from different places — which is
// exactly how the drift above happened. There is no default model, no default
// endpoint, and no fallback chain. When the variable is unset, or the file names
// no model, Resolve fails and the caller skips saying so.
//
// # What it is not
//
// This is not a second config loader. internal/config owns loading, strict
// decoding and validation of the whole document for the server; livecfg reads
// the librarian block's backend keys out of the same file for callers in this
// module, which cannot import internal/config (the root module depends on this
// one, not the reverse). The two are held to the same key names — and to the same
// resolved default for request_timeout — by a test in internal/config, so a rename
// or a drift on either side is a red rather than a silent skip.
//
// # What belongs here
//
// A key belongs in Doc when a GATE that omits it would exercise something the
// deployment does not: the provider, endpoint and model it asks, the reranker that
// decides its ranking's final order, the ceiling that bounds its generation. A key
// that only affects the SERVER's own behaviour — enabled, startup_probe_timeout —
// does not, because no gate registers a tool or performs a startup probe.
package livecfg

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	yaml "go.yaml.in/yaml/v4"
)

// PathEnv names the environment variable that holds the path of the config file
// the server is started with. It is the only input this package takes.
const PathEnv = "SHOKA_CONFIG"

// DefaultRequestTimeout is what an absent, zero or negative `librarian.request_timeout`
// resolves to — the same number internal/config resolves it to for the server.
//
// It is DECLARED TWICE, here and there, for the same reason every key name in Doc is:
// this module cannot import internal/config (the root module depends on this one, not
// the reverse). Two declarations of one fact drift, so the answer is the same as for the
// keys — they are held equal by a test in internal/config, which can see both.
const DefaultRequestTimeout = 90 * time.Second

// duration decodes a YAML duration scalar exactly as internal/config.Duration does,
// so `request_timeout: "90s"` means here what it means to the server. It is a distinct
// type rather than a time.Duration because a bare time.Duration would decode "90s" as
// an integer parse failure, and because its Kind must match the server's for the
// agreement test to compare them.
type duration time.Duration

// UnmarshalYAML parses the node's scalar with time.ParseDuration. An empty or "0"
// scalar is zero, which Read then resolves like any other unset value.
func (d *duration) UnmarshalYAML(value *yaml.Node) error {
	raw := value.Value
	if raw == "" || raw == "0" {
		*d = 0
		return nil
	}
	parsed, err := time.ParseDuration(raw)
	if err != nil {
		return fmt.Errorf("invalid duration %q: %w", raw, err)
	}
	*d = duration(parsed)
	return nil
}

var (
	// ErrNoPath means nothing told us where the deployment's config file is.
	// A deployment's config path is not discoverable from the repository — the
	// server is invoked with --config and its own working directory — so this is
	// a skip, not a guess.
	ErrNoPath = errors.New(PathEnv + " is unset: nothing names the config file the server is started with")
	// ErrNoModel means the config file was read and names no librarian model.
	// The librarian is optional; a deployment that does not configure it has no
	// backend for a live gate to ask.
	ErrNoModel = errors.New("the config file names no librarian model")
)

// Doc is the subset of the Shoka config document this package decodes. Its YAML
// tags are the same keys internal/config.LLMConfig declares, and a test in that
// package asserts they still are.
type Doc struct {
	Librarian struct {
		Provider    string `yaml:"provider"`
		BaseURL     string `yaml:"base_url"`
		Model       string `yaml:"model"`
		MaxSteps    int    `yaml:"max_steps"`
		RerankURL   string `yaml:"rerank_url"`
		RerankModel string `yaml:"rerank_model"`
		// RerankProvider / RerankProject name the ranking WIRE and its project, agreed
		// with internal/config's own keys (open.md item CV): without them a gate could
		// only ever express the self-hosted cross-encoder shape rerank_url/rerank_model
		// carry, never one of the server's other six wires.
		RerankProvider string `yaml:"rerank_provider"`
		RerankProject  string `yaml:"rerank_project"`
		// RequestTimeout is the deployment's per-round-trip ceiling. It is decoded
		// here because a gate that runs a generation the server would have cut off
		// is grading an answer the deployment could never deliver: until 2026-08-26
		// libbench built its client with no ceiling at all, and every live quality
		// result on this branch was taken that way.
		RequestTimeout duration `yaml:"request_timeout"`
		Classifier     struct {
			Enabled          bool   `yaml:"enabled"`
			Provider         string `yaml:"provider"`
			EmbeddingModel   string `yaml:"embedding_model"`
			EmbeddingBaseURL string `yaml:"embedding_base_url"`
		} `yaml:"embedding"`
	} `yaml:"librarian"`
}

// Backend is the librarian backend the deployment is configured to use. Source
// records the file it came out of so a skip or a failure can name it.
type Backend struct {
	Source   string
	Provider string
	BaseURL  string
	Model    string
	MaxSteps int

	// Window and ContextTokens are the arm's choice of context window (libbench's `window` and
	// `context_tokens`): "floor" or "own", empty being floor, and the operator's declared window
	// for an "own" arm. They are carried to the bench configuration unread.
	Window        string
	ContextTokens int

	// RerankURL / RerankModel address the optional cross-encoder rerank endpoint.
	// It is a THIRD API shape, neither chat nor embeddings, so it has its own
	// address in the config and its own fields here. Empty means the deployment
	// configures no reranker.
	RerankURL   string
	RerankModel string
	// RerankProvider / RerankProject name the ranking wire and its project, the same
	// two keys that let a deployment address any of the server's seven wires rather
	// than only a self-hosted cross-encoder. Both empty resolves to `crossencoder` at
	// RerankURL, exactly as it always has.
	RerankProvider string
	RerankProject  string

	// RequestTimeout is the RESOLVED per-round-trip ceiling: the file's value when
	// it states a positive one, else DefaultRequestTimeout — the same resolution
	// internal/config.applyDefaults performs for the server, so a deployment that
	// omits the key gets the ceiling it actually runs with rather than none.
	RequestTimeout time.Duration

	// Classifier is the embedding backend, resolved: an omitted provider or
	// base_url takes the librarian's own, which is what internal/config's
	// ResolvedBaseURL does for the server. Zero EmbeddingModel means the
	// deployment configures no embedding.
	Classifier Embeddings
}

// Embeddings is the resolved embedding backend of the configured embedding block.
type Embeddings struct {
	Enabled  bool
	Provider string
	BaseURL  string
	Model    string
}

// Resolve reads the backend out of the file PathEnv names.
func Resolve() (Backend, error) {
	path := strings.TrimSpace(os.Getenv(PathEnv))
	if path == "" {
		return Backend{}, ErrNoPath
	}
	return Read(path)
}

// Read decodes the librarian block of the config file at path.
//
// The decode is NOT strict: this reads four keys out of a document whose other
// sections belong to the server, so an unknown key here is somebody else's key,
// not an error. Strictness is still the server's guarantee — internal/config
// decodes the same file with KnownFields(true) at startup. The failure mode a
// loose decode leaves is safe for a gate: a mistyped `mdoel:` yields no model,
// and no model is a skip that names the file, never a silently wrong default.
func Read(path string) (Backend, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Backend{}, fmt.Errorf("read %s: %w", path, err)
	}
	var doc Doc
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return Backend{}, fmt.Errorf("parse %s: %w", path, err)
	}
	lib := doc.Librarian
	if strings.TrimSpace(lib.Model) == "" {
		return Backend{}, fmt.Errorf("%s: %w", path, ErrNoModel)
	}
	b := Backend{
		Source:         path,
		Provider:       lib.Provider,
		BaseURL:        lib.BaseURL,
		Model:          lib.Model,
		MaxSteps:       lib.MaxSteps,
		RerankURL:      lib.RerankURL,
		RerankModel:    lib.RerankModel,
		RerankProvider: lib.RerankProvider,
		RerankProject:  lib.RerankProject,
		// Absent, zero and negative all resolve to the default, which is what
		// applyDefaults does for the server. A gate must not run unbounded because
		// the deployment left a key out.
		RequestTimeout: resolveTimeout(lib.RequestTimeout),
		Classifier: Embeddings{
			Enabled:  lib.Classifier.Enabled,
			Provider: firstNonEmpty(lib.Classifier.Provider, lib.Provider),
			BaseURL:  firstNonEmpty(lib.Classifier.EmbeddingBaseURL, lib.BaseURL),
			Model:    lib.Classifier.EmbeddingModel,
		},
	}
	return b, nil
}

func resolveTimeout(d duration) time.Duration {
	if d <= 0 {
		return DefaultRequestTimeout
	}
	return time.Duration(d)
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// KeyEnvs names the environment variables the configured provider's SDK reads
// its key from. The config file deliberately holds no key — Shoka never handles
// one — so the environment IS the key's configuration, for a gate exactly as for
// the server.
func (b Backend) KeyEnvs() []string {
	switch b.Provider {
	case "anthropic":
		return []string{"ANTHROPIC_API_KEY"}
	case "openai":
		return []string{"OPENAI_API_KEY"}
	case "gemini":
		return []string{"GEMINI_API_KEY", "GOOGLE_API_KEY"}
	default:
		return nil
	}
}

// KeyPresent reports whether any of the provider's key variables is set, and
// names them for a skip message when none is.
//
// An openai-provider backend at an operator's base_url takes the key optionally (the local
// runtime ignores the token and the SDK sends without one; llm.requiredKeyEnvs is the same
// rule), so it is never reported as missing one.
func (b Backend) KeyPresent() (bool, []string) {
	names := b.KeyEnvs()
	if b.Provider == "openai" && strings.TrimSpace(b.BaseURL) != "" {
		return true, names
	}
	for _, n := range names {
		if os.Getenv(n) != "" {
			return true, names
		}
	}
	return false, names
}

// HostPort is the dial target of a base URL, for a reachability probe.
func HostPort(baseURL string) string {
	u, err := url.Parse(baseURL)
	if err != nil || u.Host == "" {
		h := strings.TrimPrefix(strings.TrimPrefix(baseURL, "http://"), "https://")
		if i := strings.IndexByte(h, '/'); i >= 0 {
			h = h[:i]
		}
		return h
	}
	if u.Port() != "" {
		return u.Host
	}
	if u.Scheme == "https" {
		return u.Hostname() + ":443"
	}
	return u.Hostname() + ":80"
}

// Origin is scheme://host of a base URL, with any API path (/v1, /v1/chat/…)
// removed. It is what a message names when it says WHERE something was asked, so
// that a reader sees the endpoint rather than the route.
//
// Its second reason is gone as of 2026-09-03 (open.md item AO): it used to say
// "the residency endpoint is a peer of the API path, not under it", because it
// was the base for GET {origin}/api/ps. That reading has been removed from this
// package entirely — see the note at the foot of this file.
func Origin(baseURL string) string {
	u, err := url.Parse(baseURL)
	if err != nil || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// # What is NOT here, and why — AO, 2026-09-03
//
// This package held a residency reading: `Resident` and `ResidentNames`, both
// `GET {origin}/api/ps`, and `SameTag`/`normTag` which existed to compare the
// names it returned. They are deleted, along with every caller.
//
// They were there to keep a gate from being the thing that loads a model, on the
// premise that a load evicts what the deployment is serving. **That premise was
// answered and it does not hold.** An endpoint that evicts what it holds in order
// to serve the model it is configured for is doing what it was configured to do,
// and the side hosting the model is what logs it; an endpoint that rejects the
// request instead states its reason, and the request that got it fails carrying
// those words. Neither outcome needs Shoka to ask, in advance, what is held.
//
// What remains true without any of it: a run asks for the models the
// configuration names and no others, which is `manifest/never.md`'s *The model*
// and is enforced by there being no model name in a source file. That was always
// the guarantee; the reading added nothing to it.
//
// It is written here rather than in a report because the next reader's question
// is "why does this package know an endpoint's origin but not what it holds",
// and the answer should be at the file.

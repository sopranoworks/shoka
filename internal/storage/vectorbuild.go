package storage

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/sopranoworks/shoka/internal/storage/vectorindex"
)

// embedInputVersion identifies how chunk text is presented to the embedder before
// embedding (currently raw text, no task prefix/normalisation). Bump if that
// changes — it is part of BuildConditions, so a change invalidates stored vectors.
const embedInputVersion = 1

// Chunk-size derivation constants (portability, per revise-chunking-portability
// §2.2). maxBytes is NEVER hardcoded — it derives from the configured embedder's
// input-token limit via a conservative chars-per-token ratio and a safety margin,
// so the same code yields ~5.5 KB on ollama+nomic (~2048 tok) and ~22 KB on
// OpenAI text-embedding-3-large (8191 tok).
const (
	charsPerToken        = 3.0
	maxBytesSafetyMargin = 0.9
	// fallbackMaxTokens is the conservative small limit assumed when the embedder's
	// real limit is unknown — erring small only costs a few extra sub-splits;
	// erring large would truncate. It also matches ollama's realized ~2048-token cap.
	fallbackMaxTokens    = 2048
	defaultMinSimilarity = 0.45
)

// officialHosts is a SMALL convenience set for auto-classification only; the
// operator's explicit EndpointKind / ModelIdentity always wins (see
// deriveModelIdentity), so a host missing here degrades to the conservative
// unknown/local path rather than to wrong-but-silent attribution — Shoka never
// depends on keeping this table current for correctness.
var officialHosts = map[string]bool{
	"api.openai.com":                    true,
	"generativelanguage.googleapis.com": true,
}

func isOfficialHost(host string) bool {
	if officialHosts[host] {
		return true
	}
	return strings.HasSuffix(host, ".openai.azure.com")
}

// hostOf extracts host[:port] from a base URL, or "" if empty/unparseable.
func hostOf(baseURL string) string {
	if baseURL == "" {
		return ""
	}
	h := baseURL
	if i := strings.Index(h, "://"); i >= 0 {
		h = h[i+3:]
	}
	if i := strings.IndexByte(h, '/'); i >= 0 {
		h = h[:i]
	}
	return h
}

// isOfficialEndpoint reports whether the configured embedder is an official
// managed API (recognized host or the SDK default when base_url is omitted), where
// a published model name is a stable identifier (no digest needed).
func isOfficialEndpoint(cfg *VectorIndexConfig) bool {
	switch cfg.EndpointKind {
	case "official":
		return true
	case "local", "unknown":
		return false
	}
	return cfg.BaseURL == "" || isOfficialHost(hostOf(cfg.BaseURL))
}

// deriveMaxBytes computes the chunk-size bound from the configured embedder's
// input-token limit: explicit override → per-provider default (official
// text-embedding-3 = 8191) → conservative fallback. Converted to bytes with the
// stated chars-per-token ratio and margin. Verified by TestDeriveMaxBytes.
func deriveMaxBytes(cfg *VectorIndexConfig) int {
	toks := cfg.MaxInputTokens
	if toks <= 0 {
		switch {
		case isOfficialEndpoint(cfg) && strings.HasPrefix(cfg.Model, "text-embedding-3"):
			toks = 8191
		default:
			toks = fallbackMaxTokens
		}
	}
	return int(float64(toks) * charsPerToken * maxBytesSafetyMargin)
}

func minSimilarity(cfg *VectorIndexConfig) float64 {
	if cfg.MinSimilarity > 0 {
		return cfg.MinSimilarity
	}
	return defaultMinSimilarity
}

// deriveModelIdentity composes the kind-aware identity per refine-model-identity
// §2.1/§2.2: explicit override → explicit endpoint_kind → auto-classify
// (official host → official; obtainable /api/tags digest → local; else unknown).
// Returns the identity string and the resolved kind (for the unknown WARN).
func deriveModelIdentity(cfg *VectorIndexConfig) (identity, kind string) {
	if cfg.ModelIdentity != "" {
		return cfg.ModelIdentity, "explicit"
	}
	host := hostOf(cfg.BaseURL)
	hostLabel := host
	if hostLabel == "" {
		hostLabel = "default"
	}

	kind = cfg.EndpointKind
	if kind == "" {
		switch {
		case cfg.BaseURL == "" || isOfficialHost(host):
			kind = "official"
		default:
			if _, ok := fetchOllamaDigest(cfg.BaseURL, cfg.Model); ok {
				kind = "local"
			} else {
				kind = "unknown"
			}
		}
	}

	switch kind {
	case "official":
		return fmt.Sprintf("official:%s:%s", hostLabel, cfg.Model), kind
	case "local":
		dig, _ := fetchOllamaDigest(cfg.BaseURL, cfg.Model)
		return fmt.Sprintf("local:%s:%s@%s", hostLabel, cfg.Model, dig), kind
	default:
		return fmt.Sprintf("unknown:%s:%s", hostLabel, cfg.Model), "unknown"
	}
}

// fetchOllamaDigest reads the weights (manifest) digest for a model from an
// ollama-style GET /api/tags at the configured base URL's host. Best-effort:
// returns ("", false) on any error or if the endpoint exposes no such digest.
func fetchOllamaDigest(baseURL, model string) (string, bool) {
	host := hostOf(baseURL)
	if host == "" {
		return "", false
	}
	url := "http://" + host + "/api/tags"
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return "", false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", false
	}
	var body struct {
		Models []struct {
			Name   string `json:"name"`
			Digest string `json:"digest"`
		} `json:"models"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return "", false
	}
	want := strings.TrimSuffix(model, ":latest")
	for _, m := range body.Models {
		if m.Name == model || strings.TrimSuffix(m.Name, ":latest") == want {
			if m.Digest != "" {
				return m.Digest, true
			}
		}
	}
	return "", false
}

// BuildConditions is everything a stored chunk vector is a function of beyond the
// source file content (which the per-file content hash covers). A change in ANY
// field invalidates every stored vector for a project — see
// design-vector-invalidation. Compared per-field at project open so the WARN can
// name which condition changed.
type BuildConditions struct {
	SchemaVersion     string
	Model             string
	Dimensions        int
	Provider          string
	BaseURL           string
	ChunkerVersion    int
	MaxBytes          int
	EmbedInputVersion int
	ModelIdentity     string
}

// extraMeta returns the BuildConditions meta keys NOT written by vectorindex.Create
// (which owns schema_version/model/dimensions). These are PutMeta'd after Create.
func (b BuildConditions) extraMeta() map[string]string {
	return map[string]string{
		"provider":            b.Provider,
		"base_url":            b.BaseURL,
		"chunker_version":     strconv.Itoa(b.ChunkerVersion),
		"max_bytes":           strconv.Itoa(b.MaxBytes),
		"embed_input_version": strconv.Itoa(b.EmbedInputVersion),
		"model_identity":      b.ModelIdentity,
	}
}

func (b BuildConditions) toMeta() map[string]string {
	return map[string]string{
		vectorindex.MetaSchemaVersion: b.SchemaVersion,
		vectorindex.MetaModel:         b.Model,
		vectorindex.MetaDimensions:    strconv.Itoa(b.Dimensions),
		"provider":                    b.Provider,
		"base_url":                    b.BaseURL,
		"chunker_version":             strconv.Itoa(b.ChunkerVersion),
		"max_bytes":                   strconv.Itoa(b.MaxBytes),
		"embed_input_version":         strconv.Itoa(b.EmbedInputVersion),
		"model_identity":              b.ModelIdentity,
	}
}

// storedBuildConditions reads the BuildConditions recorded in a store's _meta.
func storedBuildConditions(st *vectorindex.Store) BuildConditions {
	geti := func(k string) int { v, _ := st.GetMeta(k); n, _ := strconv.Atoi(v); return n }
	gets := func(k string) string { v, _ := st.GetMeta(k); return v }
	return BuildConditions{
		SchemaVersion:     gets(vectorindex.MetaSchemaVersion),
		Model:             gets(vectorindex.MetaModel),
		Dimensions:        geti(vectorindex.MetaDimensions),
		Provider:          gets("provider"),
		BaseURL:           gets("base_url"),
		ChunkerVersion:    geti("chunker_version"),
		MaxBytes:          geti("max_bytes"),
		EmbedInputVersion: geti("embed_input_version"),
		ModelIdentity:     gets("model_identity"),
	}
}

// firstDiff returns the name of the first field that differs between the stored
// conditions (receiver) and the current ones, with old→new values for the WARN,
// or ok=false when they match. Dimensions of 0 in current (dims not yet resolved)
// is treated as "matches" so an un-resolved startup does not force a rebuild.
func (b BuildConditions) firstDiff(cur BuildConditions) (field, oldV, newV string, differs bool) {
	type cmp struct {
		name     string
		old, new string
		skip     bool
	}
	fields := []cmp{
		{"schema_version", b.SchemaVersion, cur.SchemaVersion, false},
		{"model", b.Model, cur.Model, false},
		{"dimensions", strconv.Itoa(b.Dimensions), strconv.Itoa(cur.Dimensions), cur.Dimensions == 0},
		{"provider", b.Provider, cur.Provider, false},
		{"base_url", b.BaseURL, cur.BaseURL, false},
		{"chunker_version", strconv.Itoa(b.ChunkerVersion), strconv.Itoa(cur.ChunkerVersion), false},
		{"max_bytes", strconv.Itoa(b.MaxBytes), strconv.Itoa(cur.MaxBytes), false},
		{"embed_input_version", strconv.Itoa(b.EmbedInputVersion), strconv.Itoa(cur.EmbedInputVersion), false},
		{"model_identity", b.ModelIdentity, cur.ModelIdentity, false},
	}
	for _, f := range fields {
		if f.skip {
			continue
		}
		if f.old != f.new {
			return f.name, f.old, f.new, true
		}
	}
	return "", "", "", false
}

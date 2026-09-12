package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/sopranoworks/shoka/internal/storage/vectorindex"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
)

// embedInputVersion identifies how chunk text is presented to the embedder before
// embedding (currently raw text, no task prefix/normalisation). Bump if that
// changes — it is part of BuildConditions, so a change invalidates stored vectors.
const embedInputVersion = 1

// The request width is NEVER hardcoded — it derives from what the configured embedder
// answered (deriveInputBound's ladder), and where nothing answered it is the RESTING
// WIDTH, llm.RestingInputTokens: the widest limit the repository documents, derived from
// the published table rather than restated.
//
// # There is no conservative fallback constant here any more
//
// Until 2026-09-06 a `fallbackMaxTokens = 2048` stood here, and its own comment gave its
// provenance: "it also matches ollama's realized ~2048-token cap" — one backend's observed
// behaviour standing as a constant in code. It had three jobs (the size the probe asked
// about, the bound when nothing answered, the bound when there is no endpoint to ask) and
// was wrong for the first: the probe was asked about the blind constant, so the accepted
// rung could never report more than the constant below it — a rung that cannot report
// more than the rung below it is not a rung. The resting width takes all three jobs, and
// why it is the WIDEST documented figure is argued at llm.RestingInputTokens: every
// correction descends and nothing ascends, so starting wide is nearly free and starting
// narrow is never corrected. reports/progress/2026-09-05-where-the-width-starts.md §1.
//
// # There is no bytes-per-token ratio here any more
//
// Until 2026-09-05 every rung that stated a TOKEN limit was converted to bytes by
// `charsPerToken = 3.0` and discounted by `maxBytesSafetyMargin = 0.9`. The 3.0 came from
// `design/2026-07-25-embedding-and-semantic-search-findings.md` §7.3 — one corpus, one
// tokeniser — and this project has since measured 1.206 to 4.299 bytes to the token on
// material it holds. That spread is open.md BL, and what BL is about is not the number: a
// ratio is a property of the MATERIAL, and it was being applied where the material is not
// yet known.
//
// It is gone because it was never needed. A token spans AT LEAST ONE BYTE, so a text of N
// bytes is at most N tokens; sending at most N bytes therefore satisfies a bound of N
// tokens, exactly, for every tokeniser and every script. `bytesFor` is that ceiling. It
// errs small, it errs by a knowable amount, and because nothing is estimated there is
// nothing for a safety margin to absorb — see `maxBytesSafetyMargin`, which survives only
// where an estimate does (narrowedWidth, in vector_store.go).
//
// What the ceiling does NOT cover, recorded rather than compensated: a tokeniser's special
// tokens (BOS/CLS/SEP/EOS) span zero bytes of input, so N bytes can present as N+k tokens
// for a small constant k, typically 2. No margin is added for it — the refusal-and-narrow
// path (embedNarrowed) already covers a miss of that size, and a percentage discount on an
// otherwise exact bound would cost every chunk to insure against two tokens.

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

// inputAskBudget bounds the WHOLE ask — every metadata GET and every probe request — so
// that installing a vector configuration cannot hang on an endpoint.
//
// It is not measured and it is not a timeout anyone tuned: it is a statement that a
// backend which cannot answer one metadata read and one embedding request in this long is
// not a backend an index build would have finished against either. Exceeding it costs the
// blind fallback bound, which is exactly where this rung stood before it was asked.
//
// DERIVED from the caller's patience, which is the same anchor internal/config uses for
// defaultLibrarianRequestTimeout. Installing a vector configuration happens under an
// operator's MCP tool call, and a Claude Code client abandons a call that has sent no byte
// after 60 s (internal/config's callerFirstByteTimeout). Thirty seconds is half of it: the
// ask gets one half and the build that follows gets the other, so a backend that is merely
// slow to answer cannot spend the whole of a patience that has work to do after it.
const inputAskBudget = 30 * time.Second

// inputBound is the request width and where it came from. The source is carried rather
// than reconstructed because a wrong bound is diagnosed by knowing which rung supplied it,
// and every rung answers with the same number shape.
type inputBound struct {
	MaxBytes int
	Tokens   int // 0 when the bound is a size the endpoint accepted rather than a limit
	Source   string
}

// bytesFor is the CEILING, and it is the only place in this package a token limit becomes
// a byte width. A token spans at least one byte, so a text of at most N bytes is at most N
// tokens — there is no ratio, no discount and no margin, and every rung of the ladder
// below converts by this one function, the operator's rung included.
//
// It is package-level rather than a closure inside deriveInputBound because it has a
// second caller: a limit the endpoint states DURING a build is adopted as the bound by
// the same arithmetic (vector_store.go, adoptStatedInputLimit). Two spellings of one
// conversion is `manifest/never.md`'s *Shape*, and one of them would eventually be the
// one with a ratio in it.
func bytesFor(toks int) inputBound {
	return inputBound{MaxBytes: toks, Tokens: toks}
}

// deriveInputBound ASKS the configured embedder what it will take, and derives the
// request width from the answer.
//
// # The ladder
//
//  1. `embedding_input_tokens`. The operator's answer, and it outranks the endpoint: an
//     operator who set it knows something the endpoint is not saying — a truncating
//     backend, a shared context, a proxy. It is the FIRST rung, so nothing below it is
//     even asked, and that is what keeps it no harder to use than it was.
//
//     It is in TOKENS, like every rung below it, and it reaches bytes by the same
//     ceiling they do. That is the point of the ceiling: five rungs state the same kind
//     of number and one conversion serves all five, so the operator's rung is not a
//     special case and cannot drift from the rest.
//
//  2. A limit THIS ENDPOINT ALREADY STATED, in a refusal of real work, remembered since
//     (statedbound.go). It sits here — under the operator and over everything else —
//     because of what it is: the endpoint's own context, said by the endpoint, about an
//     input it actually refused. Rung 4 is what a table says a NAME means and rung 5 is
//     what one text of one density demonstrated; a refusal is neither a claim about a
//     model nor a fact about a probe's prose, and it is the only rung below the operator
//     that has ever been observed to be right when the rungs under it were wrong. It
//     outranks rung 3's metadata for the same reason at one remove: metadata describes
//     the MODEL, and a local runtime's context is set when the server is launched, so a
//     server that publishes 8192 and was started with 2048 states one number in its
//     metadata and the other in its refusals. The refusal is the one that decides
//     whether a document is indexed.
//
//     It is 0 — not consulted at all — whenever the endpoint's identity has changed, so
//     nothing here is carried across a different server, a different model or a
//     different declared identity.
//
//  3. The endpoint's own METADATA (llm.InputCapacityAsker.StatedInputCapacity). Nothing is
//     sent to be embedded. On the backend this was written against it answers nothing —
//     which is a measurement, not a shortcoming of the read.
//
//  4. A PUBLISHED NAME, for a managed API only. This is the former vendor branch, and the
//     condition it now carries is the one that makes a table legitimate at all: the name
//     must be a stable identifier, which is what isOfficialEndpoint already decides here.
//     The 8191 itself lives beside the chat window's table in llm, so there is one home
//     for "what a vendor publishes about a model" and no second copy.
//
//  5. A PROBE (llm.InputCapacityAsker.ProbeInputCapacity), asked about the RESTING WIDTH —
//     the widest limit the repository documents. This is the rung the whole change is for:
//     the endpoint is asked a question at construction instead of being handed a document
//     and refusing it. A backend that states its own context ends the probe at the first
//     refusal, exactly, with its own number; one that refuses without saying why is halved
//     from the resting width; one that takes the resting width gets it, which is the case
//     that was unreachable while the probe asked about a small constant.
//
//     What it is STILL for, now that rung 2 exists: the endpoints that never state a
//     limit at all. An acceptance is worth exactly what it says — this many bytes of
//     THIS text were taken — and rung 2 can only ever hold a number for an endpoint that
//     has refused something, which an endpoint wide enough for everything never will. So
//     the probe is not replaced; it is demoted below the endpoint's own words, which is
//     where an acceptance of one text's density always belonged. It is also, once rung 2
//     has an answer, no longer asked at all — which is the whole saving on a restart:
//     the requests it spends are spent on the endpoints that would not have refused.
//
//  6. The RESTING WIDTH itself, for an endpoint that answered nothing at all — and for an
//     embedder that is not an asker, which has no endpoint to refuse.
//
// # A wrong answer here is corrected, not fatal
//
// Rungs 4 and 6 can still overstate — a local runtime serving a model NAMED
// text-embedding-3, an endpoint that answers nothing and takes less than the resting
// width. What happens then is what happened before this existed and no worse: the file's
// chunks are embedded again as narrower windows at a width the refusal gives
// (embedNarrowed). Asking first removes the need for that in the common case; it does not
// remove the case, which is why the narrowing stays.
// stated is rung 2: a limit this endpoint stated in a refusal, remembered from before —
// 0 when nothing was remembered for THIS endpoint, which is the ordinary first answer.
func deriveInputBound(cfg *VectorIndexConfig, stated int) inputBound {
	if cfg.MaxInputTokens > 0 {
		b := bytesFor(cfg.MaxInputTokens)
		b.Source = llm.InputSourceConfig
		return b
	}

	if stated > 0 {
		b := bytesFor(stated)
		b.Source = llm.InputSourceRemembered
		return b
	}

	asker, _ := cfg.Embedder.(llm.InputCapacityAsker)
	ctx, cancel := context.WithTimeout(context.Background(), inputAskBudget)
	defer cancel()

	if asker != nil {
		if c := asker.StatedInputCapacity(ctx); c.Tokens > 0 {
			b := bytesFor(c.Tokens)
			b.Source = c.Source
			return b
		}
	}
	if isOfficialEndpoint(cfg) {
		if toks, ok := llm.ManagedEmbedderInput(cfg.Model); ok {
			b := bytesFor(toks)
			b.Source = llm.InputSourceTable
			return b
		}
	}

	blind := bytesFor(llm.RestingInputTokens())
	if asker != nil {
		switch c := asker.ProbeInputCapacity(ctx, blind.MaxBytes); {
		case c.Tokens > 0:
			b := bytesFor(c.Tokens)
			b.Source = c.Source
			return b
		case c.Bytes > 0:
			// A size the endpoint took. It is not a limit and is not converted into
			// one: what is known is that this many bytes were accepted.
			return inputBound{MaxBytes: c.Bytes, Source: c.Source}
		}
	}
	blind.Source = llm.InputSourceFallback
	return blind
}

// truncationProbeFiller is ordinary ASCII prose, the same shape probeText builds a probe
// from (pkg/librarian/llm/inputcapacity.go) — this package has its own copy because that
// one is unexported and the two probes serve different questions: that one asks how many
// bytes an endpoint will TAKE, this one asks whether an endpoint that already said it
// takes N bytes actually EMBEDS all N rather than silently stopping early.
const truncationProbeFiller = "the quick brown fox jumps over the lazy dog. "

// truncationProbeText builds ordinary prose of exactly n bytes.
func truncationProbeText(n int) string {
	if n <= 0 {
		return ""
	}
	var b strings.Builder
	b.Grow(n)
	for b.Len()+len(truncationProbeFiller) <= n {
		b.WriteString(truncationProbeFiller)
	}
	for b.Len() < n {
		b.WriteByte('.')
	}
	return b.String()
}

// truncationProbeMarker is content appended after the adopted bound. It shares no
// substring with truncationProbeFiller, so an endpoint that embeds even one byte of it
// cannot coincidentally reproduce the un-appended vector.
const truncationProbeMarker = " ZQXJVKPW-DISTINCT-MARKER-ZQXJVKPW"

// detectSilentTruncation asks the configured embedder to embed two texts identical up to
// bound.MaxBytes and differing only after it — a bare probe of exactly bound.MaxBytes
// bytes, and the same probe with truncationProbeMarker appended. An endpoint that embeds
// the whole of both must return two different vectors: the appended text changes what
// there is to embed. An endpoint that silently truncates AT OR BEFORE bound.MaxBytes
// returns the identical vector for both, because the truncation point never reaches what
// differs between them (open.md item AD).
//
// It is one extra probe pair, asked once per configuration (SetVectorConfig) — the same
// cadence deriveInputBound's own probe already runs at, and bounded by the same
// inputAskBudget: this is a second ask of the same endpoint deriveInputBound just asked,
// not a request a document's own caller is waiting on, and it must not be able to hang
// SetVectorConfig on an endpoint that never answers.
//
// A pair that cannot be evaluated (either embed erred — the appended text may simply be
// refused, which is itself evidence the endpoint is NOT silently truncating — or the
// budget expired) answers "not detected", not "truncating": an absence of evidence is not
// evidence of truncation, and only an identical pair of successful embeds is.
func detectSilentTruncation(ctx context.Context, cfg *VectorIndexConfig, bound inputBound) bool {
	if cfg == nil || cfg.Embedder == nil || bound.MaxBytes <= 0 {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, inputAskBudget)
	defer cancel()

	base := truncationProbeText(bound.MaxBytes)
	appended := base + truncationProbeMarker

	baseVec, err := cfg.Embedder.Embed(ctx, base)
	if err != nil || baseVec == nil {
		return false
	}
	appendedVec, err := cfg.Embedder.Embed(ctx, appended)
	if err != nil || appendedVec == nil {
		return false
	}
	bv, av := baseVec.Values(), appendedVec.Values()
	if len(bv) != len(av) {
		return false
	}
	for i := range bv {
		if bv[i] != av[i] {
			return false
		}
	}
	return true
}

// deriveMaxBytes is deriveInputBound's number alone, for the callers that want the bound
// and not the story of where it came from.
func deriveMaxBytes(cfg *VectorIndexConfig) int {
	return deriveInputBound(cfg, 0).MaxBytes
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

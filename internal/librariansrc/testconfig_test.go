package librariansrc_test

// The test configuration's reader.
//
// `manifest/never.md`'s *The model* section requires a test to take its endpoint and its
// model from the repository's own test configuration rather than from a name in its
// source, and forbids reading the deployment's file to get either. Until 2026-08-27 no
// such configuration existed — `34e5c42` deleted the names and wired the gates to
// `livecfg`, which reads the deployment's file — so this is the reader that closes it,
// against `testdata/embedder.yaml`.
//
// # Why it is not livecfg
//
// `livecfg`'s one input is `SHOKA_CONFIG`, which names the file the SERVER is started
// with; its package doc opens by saying so. A test that reads it is reading the live
// environment however the value arrives. This reader takes a path that is inside the
// repository and cannot be pointed anywhere else: there is no environment variable, no
// flag and no search path.
//
// # Why it cannot be reached from the server
//
// Two independent reasons, both structural rather than promised:
//
//   - This file is `_test.go`. No non-test build compiles it, so `cmd/shoka` cannot
//     contain the code that names the path — the compiler decides that, not a review.
//   - The file it reads is in `testdata/`, which the go tool excludes from package
//     resolution, and its shape is `libbench.LoadConfigs`'s (`configs:`), which the
//     server's strict decoder rejects outright as an unknown key.
//
// # Absent is a ladder failure
//
// A missing configuration is a precondition the run lacked, so it goes through
// `livegate` and says what it consequently did not check. A configuration that is
// PRESENT and unreadable is not that: the file is committed, so a parse failure or a
// missing embedding model is a defect in the repository, and the gate fails outright.
// Neither case has a default, a fallback or a guessed endpoint.

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/pkg/librarian/livecfg"
	"github.com/sopranoworks/shoka/pkg/librarian/livegate"
)

// testBackendConfigPath is the test configuration, relative to this package's directory —
// which is where `go test` runs a test binary, so the relative path is the whole
// resolution. It is deliberately not derived from an environment variable: a path that can
// be repointed is a path that can be pointed at the deployment's file.
const testBackendConfigPath = "testdata/embedder.yaml"

// testBackendConfig reads the test configuration and returns its single arm, with the path
// it came from so a log line can say where a value is from without the reader guessing.
//
// It returns a `libbench.Config` because that is what the file holds — the bench's own
// shape, read by the bench's own loader. Nothing is copied into a second struct on the
// way out.
func testBackendConfig(t *testing.T, unchecked string) (libbench.Config, string) {
	t.Helper()

	if _, err := os.Stat(testBackendConfigPath); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			livegate.Unmet(t, fmt.Sprintf(
				"no test configuration at %s — the repository names no backend for a gate to ask, "+
					"and the deployment's file is not read to fill the gap",
				testBackendConfigPath), unchecked)
		}
		livegate.Unmet(t, fmt.Sprintf("the test configuration %s could not be stat'd: %v",
			testBackendConfigPath, err), unchecked)
	}

	// Past this line the configuration is PRESENT, so what follows is the repository being
	// wrong rather than a run that could not happen.
	configs, err := libbench.LoadConfigs(testBackendConfigPath)
	if err != nil {
		t.Fatalf("TEST CONFIG INVALID: %s did not load: %v", testBackendConfigPath, err)
	}
	if len(configs) != 1 {
		t.Fatalf("TEST CONFIG INVALID: %s holds %d configs; this reader takes exactly one, so that "+
			"a file which grows a second arm cannot have its first silently chosen",
			testBackendConfigPath, len(configs))
	}
	return configs[0], testBackendConfigPath
}

// testBackendCredential settles the credential rung for a backend the test configuration
// names, and it is the one rung whose question changed on 2026-08-27.
//
// # What it used to ask, and why that was wrong
//
// It asked `livecfg.Backend.KeyPresent()` and nothing else: no credential in the
// environment, no run. That question is right for a HOSTED provider, where the token is
// what authorises the call and a missing one is a 401 the gate would report as the subject
// failing. It is the wrong question for a loopback endpoint. ollama and LM Studio ignore
// the bearer token entirely — the SDK requires only that one be present so the request is
// well-formed — so there is nothing to authorise and nothing a credential could establish.
// Asked of a loopback address, the rung made the gate unrunnable on exactly the
// configuration the repository names, for want of a value that means nothing there. (The
// address is not repeated here: it is the configuration's to hold, and a comment naming it
// is still a name in a source file.)
//
// # What it asks now
//
// An exported credential is always used and never overwritten. Absent one, a NON-loopback
// endpoint is still an unmet precondition — the call would go somewhere that can refuse it.
// A loopback endpoint gets the same inert placeholder `internal/storage`'s `diagKey` has
// supplied since `34e5c42`, for the same stated reason: "It is not a credential and grants
// nothing." Nothing is read from the environment except whether the variable is set, which
// is `KeyPresent`'s own question, and no value is ever printed.
//
// This is not the manifest's forbidden shape. That prohibition is on arranging the
// condition that permits a SKIP; this arranges nothing and permits nothing — it removes a
// precondition that was never about this endpoint, and the gate RUNS rather than skipping.
func testBackendCredential(t *testing.T, cfg libbench.Config, source, unchecked string) {
	t.Helper()

	present, names := (livecfg.Backend{Provider: cfg.Provider}).KeyPresent()
	if present {
		return
	}
	if len(names) == 0 {
		t.Fatalf("TEST CONFIG INVALID: %s names provider %q, for which no credential variable is "+
			"known", source, cfg.Provider)
	}
	if !loopbackEndpoint(cfg.BaseURL) {
		livegate.Unmet(t, fmt.Sprintf(
			"no credential in the environment for provider %q (the SDK reads %s; Shoka never "+
				"handles a key, so the environment IS the key's configuration) and %s names %s, "+
				"which is not a loopback address — a placeholder would be sent to a host that can "+
				"refuse it, so no request was issued",
			cfg.Provider, strings.Join(names, " or "), source, livecfg.Origin(cfg.BaseURL)), unchecked)
	}
	t.Setenv(names[0], "local-endpoint-placeholder")
	t.Logf("no %s exported, and %s names the loopback endpoint %s, which authorises nothing: an "+
		"inert placeholder is supplied for this test only, as internal/storage's diagKey does",
		names[0], source, livecfg.Origin(cfg.BaseURL))
}

// loopbackEndpoint reports whether a base URL addresses this machine. It is the whole of
// "local" this file needs, and it is the tightest available reading of it: the loopback
// prefixes and the reserved name for them. A private-network or LAN address is somebody
// else's machine and is treated exactly like a hosted provider.
//
// The reserved name below is a name for THIS machine, not the address of any backend —
// nothing here says where a model is, which is the configuration's to say.
//
// `net.IP.IsLoopback` is the standard library's answer to this question; `livecfg.HostPort`
// is the repository's answer to "what does this base URL dial". Neither is reimplemented
// here.
func loopbackEndpoint(baseURL string) bool {
	host, _, err := net.SplitHostPort(livecfg.HostPort(baseURL))
	if err != nil {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// testEmbedderBackend walks the ladder for the EMBEDDING backend the test configuration
// names, and returns it with the path it came from.
//
// It lives here as of 2026-08-28. It was `fusedReachEmbedderConfig`, inside
// `reach_fused_livegate_test.go`, when exactly one gate walked it; a second walks it now
// (`TestSearch_SemanticMatch_Integration`), and a ladder head that lives inside one gate's
// file is a ladder head the next gate copies. Nothing about it changed in the move.
//
// It is the embedder's ladder and not the chat model's, because a gate that contacts the
// embedding endpoint and never a chat model must not fail for a chat model that is not
// resident: applying that precondition would fail runs that have everything such a gate
// needs.
//
// What `livecfg` supplies here is the credential's variable name: `KeyPresent` derives from
// the provider which variable the SDK reads, and reads no file to do it. It used to supply a
// residency probe as well — that is gone as of 2026-09-03 (open.md item AO) and the sentence
// naming it is corrected here rather than left describing functions the package no longer
// has.
func testEmbedderBackend(t *testing.T, unchecked string) (libbench.Config, string) {
	t.Helper()
	livegate.RefuseInHermeticScope(t, "testEmbedderBackend") // before the configuration is read or anything dialled

	bcfg, source := testBackendConfig(t, unchecked)

	if bcfg.EmbedModel == "" {
		livegate.Unmet(t, fmt.Sprintf("%s names no embed_model", source), unchecked)
	}
	if strings.TrimSpace(bcfg.EmbedderBaseURL()) == "" {
		livegate.Unmet(t, fmt.Sprintf(
			"%s names no base_url for the embedder, so provider %q would be called at ITS OWN "+
				"hosted endpoint; this gate calls local endpoints only, and issued no request",
			source, bcfg.EmbedderProvider()), unchecked)
	}
	embedder := bcfg // the credential and loopback rungs are asked of the EMBEDDER's endpoint
	embedder.Provider, embedder.BaseURL = bcfg.EmbedderProvider(), bcfg.EmbedderBaseURL()
	testBackendCredential(t, embedder, source, unchecked)

	// The residency rung that stood here is REMOVED — 2026-09-03, open.md item AO.
	//
	// It read `GET {origin}/api/ps` and refused the run when the endpoint stated
	// residency and was not holding the model this head resolves, on the premise that a
	// gate causing a load evicts what the deployment is serving. **The premise does not
	// hold**: an endpoint that evicts in order to serve the model it is configured for is
	// doing what it was configured to do, and the side hosting the model is what logs it;
	// one that rejects the request instead states its reason, and the rung that got the
	// rejection fails carrying the endpoint's own words.
	//
	// The evidence step (`livegate.ResidencyUnchanged`) went with it, and with it the
	// claim these rows PRODUCED evidence that they evicted nothing. What remains true, and
	// is the whole of what was ever guaranteed: this head asks for the model the configuration names and
	// no other.
	return bcfg, source
}

// testConfiguredBackend is the CHAT ladder over the same configuration, and it returns a
// `livecfg.Backend` because that is the shape every gate in this package already consumes.
//
// # Why this exists
//
// `livegate.Backend` walks these rungs over `livecfg.Resolve()`, which reads the file the
// SERVER is started with. `manifest/never.md` forbids reading that file, so eleven of the
// twelve live gates could not run at all — they failed on the first rung, in every session,
// for a reason that had nothing to do with what they measure. This walks the same rungs, in
// the same order, over the repository's own configuration.
//
// # The rungs are livegate.Backend's, deliberately
//
// A configured model, an endpoint for it, a credential (or, at a loopback address that
// authorises nothing, the inert placeholder — see testBackendCredential), reachability, and
// — since 2026-09-03 — whether the backend will call a tool at all (`livegate.ToolsUsable`).
// Dropping or reordering one here would make a gate's failure mean something different from
// the same gate's failure a week ago, which is the thing a ladder is for.
//
// CORRECTED 2026-09-03, twice on the same day. This list used to end "and residency READ
// BEFORE any generation and never satisfied by one". Item AO deleted the residency rung, and
// item AQ added a rung that IS a generation — so both halves of that clause are now false and
// the sentence is rewritten rather than left standing.
//
// # Two fields are RESOLVED rather than read
//
//   - RequestTimeout: an omitted value becomes `livecfg.DefaultRequestTimeout`, which is the
//     resolution `internal/config.applyDefaults` performs for the server. A gate that graded
//     an unbounded generation would be grading something the deployment cannot deliver.
//   - Classifier: the embedding backend is the same arm — same provider, same endpoint —
//     because the configuration holds one arm and that arm names both models.
//
// # RerankURL and RerankModel come from the file, and the file leaves them empty
//
// They are read like every other field, as of 2026-08-28. Until then this reader dropped
// them and said so in a paragraph headed "what it CANNOT supply": `89756a5` had deleted
// `SHOKA_GATE_RERANK_URL` without giving the value anywhere else to live, so there was no
// key to read and `TestLibrarianGate_CrossEncoderOrderIsItsScoresOrder` failed on a rung
// nothing could satisfy. The configuration has the two keys now, and `rerank_url` HAS A
// VALUE — the operator's llama.cpp reranker.
//
// CORRECTED 2026-08-28. This paragraph said no address was chosen because none was
// recoverable: four candidates in the tree, none of them this deployment's, and the gate's
// own read from the environment and therefore never written down. The last part is true and
// the conclusion drawn from it was wrong. The address is recorded in this project's own
// report for `a10282e`, `reports/2026-08-07-reranking-end-to-end-complete.md`, three times —
// as a verbatim `POST` and `200 OK` from `Server: llama.cpp` (§1.3), as what adoption
// requires (§4.2), and among that session's live-environment confirmations (§5). It was
// never in the tree because the gate took it from the environment; it was in the REPORT,
// because that is where a call against a live endpoint gets written down. Four searches read
// git and none read the reports. `testdata/embedder.yaml` carries the value with the
// provenance beside it.
//
// `RerankModel` stays empty, and the same report decides that: §1.3's working request
// carried `query`, `documents` and `top_n` and no model field, and the server named its own
// in the response. `internal/config/config.go` — "A single-model rerank server needs no model
// and may reject one, so it is omitted when empty."
//
// A gate reading this file therefore installs a REAL cross-encoder now, not a nil judge, and
// what the rows that consume it measure has changed accordingly. Empty remains a shipped
// configuration (`cmd/shoka/main.go`, "Absent means absent") for a deployment that has no
// such endpoint.
//
// MaxSteps is zero for the same reason it is absent from the file: it is not a property of
// a backend, it was not one value in `34e5c42^`, and every gate here states its own.
func testConfiguredBackend(t *testing.T, unchecked string) livecfg.Backend {
	t.Helper()
	livegate.RefuseInHermeticScope(t, "testConfiguredBackend") // before the configuration is read or anything dialled

	bcfg, source := testBackendConfig(t, unchecked)

	if strings.TrimSpace(bcfg.Model) == "" {
		livegate.Unmet(t, fmt.Sprintf("%s names no model, so there is no chat backend to ask", source),
			unchecked)
	}
	if strings.TrimSpace(bcfg.BaseURL) == "" && !bcfg.HostedChat() {
		livegate.Unmet(t, fmt.Sprintf(
			"%s names no base_url, so provider %q would be called at ITS OWN hosted endpoint; "+
				"this gate calls local endpoints only, and issued no request",
			source, bcfg.Provider), unchecked)
	}
	testBackendCredential(t, bcfg, source, unchecked)

	host := livecfg.HostPort(bcfg.BaseURL)
	var conn net.Conn
	var derr error
	if !bcfg.HostedChat() { // a hosted vendor's endpoint is not dialled: the tool rung below is the first request
		// DERIVED. This is a TCP connect to the address the operator's own config names, and the
		// claim is only "something is listening there". A loopback connect completes in
		// microseconds and a LAN connect in under a millisecond; the slowest HTTP round trip
		// ever measured against a live Shoka server here, connect included, is 35.363ms. One
		// second is 28 times that whole round trip, so it can only be reached by an address that
		// is not answering — which is the finding. It is the same number, for the same reason,
		// as pkg/librarian/livegate's Reachable.
		conn, derr = net.DialTimeout("tcp", host, 1*time.Second)
	}
	if derr != nil {
		livegate.Unmet(t, fmt.Sprintf(
			"the backend %s names is unreachable at %s: %v — ask_the_librarian cannot work without it",
			source, host, derr), unchecked)
	} else if conn != nil {
		_ = conn.Close()
	}

	// The residency rung that stood here is REMOVED — 2026-09-03, open.md item AO.
	//
	// It read `GET {origin}/api/ps` and refused the run when the endpoint stated
	// residency and was not holding the model this head resolves, on the premise that a
	// gate causing a load evicts what the deployment is serving. **The premise does not
	// hold**: an endpoint that evicts in order to serve the model it is configured for is
	// doing what it was configured to do, and the side hosting the model is what logs it;
	// one that rejects the request instead states its reason, and the rung that got the
	// rejection fails carrying the endpoint's own words.
	//
	// The evidence step (`livegate.ResidencyUnchanged`) went with it, and with it the
	// claim these rows PRODUCED evidence that they evicted nothing. What remains true, and
	// is the whole of what was ever guaranteed: this head asks for the model the configuration names and
	// no other.

	timeout := bcfg.RequestTimeout
	if timeout <= 0 {
		timeout = livecfg.DefaultRequestTimeout
	}
	backend := livecfg.Backend{
		Source:         source,
		Provider:       bcfg.Provider,
		BaseURL:        bcfg.BaseURL,
		Model:          bcfg.Model,
		MaxSteps:       bcfg.MaxSteps,
		Window:         bcfg.Window,
		ContextTokens:  bcfg.ContextTokens,
		RerankURL:      bcfg.RerankURL,
		RerankModel:    bcfg.RerankModel,
		RerankProvider: bcfg.RerankProvider,
		RequestTimeout: timeout,
		Classifier: livecfg.Embeddings{
			Enabled:  bcfg.EmbedModel != "",
			Provider: bcfg.EmbedderProvider(),
			BaseURL:  bcfg.EmbedderBaseURL(),
			Model:    bcfg.EmbedModel,
		},
	}

	// The rung that follows the dial is `livegate.ToolsUsable` — ADDED 2026-09-03, open.md
	// item AQ. It asks the configured backend one question it cannot answer without the one
	// tool it is given, and fails when no tool is asked for: a backend whose tools cannot be
	// used is unusable for the librarian in the same way one that will not connect is, and
	// both are access facts rather than calibrations. **It is the first rung that is itself a
	// generation** — every rung before it reads or dials — and that is deliberate: the
	// question cannot be answered without asking it.
	//
	// It is applied HERE and not in `testEmbedderBackend`: a row that contacts the embedding
	// endpoint and never a chat model is not downstream of a tool call and must not fail for
	// one.
	if !livegate.ToolsUsable(t, backend, unchecked) {
		return livecfg.Backend{}
	}
	return backend
}

// # The residency evidence that stood here — GONE 2026-09-03 (open.md item AO)
//
// A three-line history, kept in one place so the next reader does not find two half-truths.
//
//  1. Until 2026-09-03 each of the three ladder heads carried its own verbatim copy of a
//     `residencyUnchanged`, reading what the endpoint held before a gate ran and again
//     after, and failing when the two differed.
//  2. Item M moved it into `livegate.ResidencyUnchanged` — one implementation — and fixed
//     the half that made it unable to fail: an endpoint answering no residency reading used
//     to arrive as an empty list on both sides, so the check compared two unanswered
//     questions.
//  3. Item AO deleted all of it, the same day: `ResidencyUnchanged`, `livecfg.Resident`,
//     `livecfg.ResidentNames`, the rungs in these heads, and the pin that they were called.
//
// **The claim that is withdrawn**: that these rows produce evidence that a run did not
// evict what the deployment is serving. It is withdrawn not because it was unprovable here
// — M had made it provable — but because **the harm it was evidence about is not harm**. An
// endpoint that evicts what it holds in order to serve the model it is configured for is
// doing what it was configured to do, and the side hosting the model is what logs it; one
// that rejects the request instead states its reason, and the failing rung carries the
// endpoint's own words.
//
// **What is still true, and is all that was ever guaranteed**: this head asks for the model
// the configuration names and no other.

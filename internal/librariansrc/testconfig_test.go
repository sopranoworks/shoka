package librariansrc_test

// The test configuration's reader.
//
// `manifest/never.md`'s *The model* section requires a test to take its endpoint and its
// model from the repository's own test configuration rather than from a name in its
// source, and forbids reading the deployment's file to get either. Until 2026-08-27 no
// such configuration existed — `0de797c` deleted the names and wired the gates to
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
// supplied since `0de797c`, for the same stated reason: "It is not a credential and grants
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

	// The reachability rung: something is listening at the embedder's address. It stood in the
	// chat ladder (testConfiguredBackend) that these three rows walked until 02ef6055 moved them
	// onto this head on 2026-10-24, and it was not carried over: an endpoint that refused the
	// connection then read as the SUBJECT failing ("LIVE GATE FAIL: ... did not answer a one-word
	// embedding: connection refused"), which an operator's declared opt-out does not cover. A
	// host with no backend is the case that declaration exists for (CI declares nothing: it runs
	// scripts/ci/go-test.sh --without-ladder-rows, so these rows are not in a runner's selection) - so the missing rung is an unmet precondition, and goes to
	// livegate.Unmet like every other: a failure unless the operator declared SHOKA_GATE_ALLOW_SKIP=1
	// in the invocation, a skip that says what it did not check if they did. (2026-12-01: the
	// first GitHub run of the ci workflow whose frontend step built failed on exactly these rows.)
	livegate.Reachable(t, livecfg.Backend{Source: source, Provider: embedder.Provider, BaseURL: embedder.BaseURL}, unchecked)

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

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
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"reflect"
	"sort"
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
// What `livecfg` supplies here is the RESIDENCY probe and the credential's variable name.
// Neither reads a file: `Resident` and `ResidentNames` take the endpoint as an argument and
// ask it, and `KeyPresent` derives from the provider which variable the SDK reads. Copying
// either into a second implementation to avoid the import would be copying, which is its
// own prohibition.
func testEmbedderBackend(t *testing.T, unchecked string) (libbench.Config, string) {
	t.Helper()

	bcfg, source := testBackendConfig(t, unchecked)

	if bcfg.EmbedModel == "" {
		livegate.Unmet(t, fmt.Sprintf("%s names no embed_model", source), unchecked)
	}
	if strings.TrimSpace(bcfg.BaseURL) == "" {
		livegate.Unmet(t, fmt.Sprintf(
			"%s names no base_url for the embedder, so provider %q would be called at ITS OWN "+
				"hosted endpoint; this gate calls local endpoints only, and issued no request",
			source, bcfg.Provider), unchecked)
	}
	testBackendCredential(t, bcfg, source, unchecked)

	ctx := context.Background()
	loaded, known, perr := livecfg.Resident(ctx, bcfg.BaseURL, bcfg.EmbedModel)
	if perr != nil {
		livegate.Unmet(t, fmt.Sprintf(
			"residency at %s could not be read: %v — so whether a run would LOAD the embedder %s "+
				"names is unknown, and a gate must not find that out by loading one",
			livecfg.Origin(bcfg.BaseURL), perr, source), unchecked)
	}
	if known && !loaded {
		livegate.Unmet(t, fmt.Sprintf(
			"the embedder %q that %s names is not resident at %s (it holds %v); a gate must not be "+
				"the thing that loads a model — a run of it must not evict what the deployment is "+
				"serving",
			bcfg.EmbedModel, source, livecfg.Origin(bcfg.BaseURL),
			livecfg.ResidentNames(ctx, bcfg.BaseURL)), unchecked)
	}
	residencyUnchanged(t, bcfg.BaseURL)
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
// residency READ BEFORE any generation and never satisfied by one. Dropping or reordering
// one here would make a gate's failure mean something different from the same gate's
// failure a week ago, which is the thing a ladder is for.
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

	bcfg, source := testBackendConfig(t, unchecked)

	if strings.TrimSpace(bcfg.Model) == "" {
		livegate.Unmet(t, fmt.Sprintf("%s names no model, so there is no chat backend to ask", source),
			unchecked)
	}
	if strings.TrimSpace(bcfg.BaseURL) == "" {
		livegate.Unmet(t, fmt.Sprintf(
			"%s names no base_url, so provider %q would be called at ITS OWN hosted endpoint; "+
				"this gate calls local endpoints only, and issued no request",
			source, bcfg.Provider), unchecked)
	}
	testBackendCredential(t, bcfg, source, unchecked)

	host := livecfg.HostPort(bcfg.BaseURL)
	conn, derr := net.DialTimeout("tcp", host, 1*time.Second)
	if derr != nil {
		livegate.Unmet(t, fmt.Sprintf(
			"the backend %s names is unreachable at %s: %v — ask_the_librarian cannot work without it",
			source, host, derr), unchecked)
	} else {
		_ = conn.Close()
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	loaded, known, perr := livecfg.Resident(ctx, bcfg.BaseURL, bcfg.Model)
	if perr != nil {
		livegate.Unmet(t, fmt.Sprintf(
			"residency at %s could not be read: %v — so whether a run would LOAD the model %s names "+
				"is unknown, and a gate must not find that out by loading one",
			livecfg.Origin(bcfg.BaseURL), perr, source), unchecked)
	}
	if known && !loaded {
		livegate.Unmet(t, fmt.Sprintf(
			"the model %q that %s names is not resident at %s (it holds %v); a gate must not be the "+
				"thing that loads a model — a run of it must not evict what the deployment is serving",
			bcfg.Model, source, livecfg.Origin(bcfg.BaseURL),
			livecfg.ResidentNames(ctx, bcfg.BaseURL)), unchecked)
	}

	residencyUnchanged(t, bcfg.BaseURL)

	timeout := bcfg.RequestTimeout
	if timeout <= 0 {
		timeout = livecfg.DefaultRequestTimeout
	}
	return livecfg.Backend{
		Source:         source,
		Provider:       bcfg.Provider,
		BaseURL:        bcfg.BaseURL,
		Model:          bcfg.Model,
		MaxSteps:       bcfg.MaxSteps,
		RerankURL:      bcfg.RerankURL,
		RerankModel:    bcfg.RerankModel,
		RequestTimeout: timeout,
		Classifier: livecfg.Embeddings{
			Enabled:  bcfg.EmbedModel != "",
			Provider: bcfg.Provider,
			BaseURL:  bcfg.BaseURL,
			Model:    bcfg.EmbedModel,
		},
	}
}

// residencyUnchanged reads what an endpoint holds BEFORE a gate asks it anything, and again
// on the way out, and FAILS when the two differ.
//
// The ladders above already refuse to run when the model a gate needs is not resident, so
// this is not the safety mechanism — it is the EVIDENCE. A gate whose stated premise is "a
// run of it must not evict what the deployment is serving" should be able to show that it
// did not, and until 2026-08-27 no gate here could: the claim rested on an argument, which
// is not a measurement.
//
// The after-reading is a CLEANUP and not a line at the end of a test, because the run that
// most needs it is the run that FAILED. A gate that dies at its probe has still issued
// whatever it issued, and "did this evict what the deployment was serving" is a question
// about the attempt, not about the verdict. Registered immediately after the before-reading,
// it runs on every exit path including t.Fatalf.
//
// It lives beside the ladder heads, and both call it, so that every gate reading this
// configuration produces the same evidence in the same form — 2026-08-28, when ten gates
// joined the one that had it.
func residencyUnchanged(t *testing.T, baseURL string) {
	t.Helper()

	before := livecfg.ResidentNames(context.Background(), baseURL)
	sort.Strings(before)
	t.Logf("RESIDENT BEFORE (%s): %v", livecfg.Origin(baseURL), before)

	t.Cleanup(func() {
		after := livecfg.ResidentNames(context.Background(), baseURL)
		sort.Strings(after)
		t.Logf("RESIDENT AFTER  (%s): %v", livecfg.Origin(baseURL), after)
		if !reflect.DeepEqual(before, after) {
			t.Errorf("the set of models resident at %s is not what it was before this gate ran "+
				"(before %v, after %v). Either this gate loaded one — which it must never do, "+
				"because a load evicts what the deployment is serving — or something else on the "+
				"machine changed it while the gate was running. Both readings are reportable and "+
				"neither is ignorable, so this fails rather than choosing between them.",
				livecfg.Origin(baseURL), before, after)
		}
	})
}

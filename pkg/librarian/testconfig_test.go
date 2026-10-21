package librarian

// The test configuration's reader, on this side of the module boundary (2026-08-28).
//
// # What was wrong
//
// `manifest/always-hold.md` §4 holds thirteen ladder rows. Eleven read the repository's own
// test configuration through `internal/librariansrc/testconfig_test.go`. TWO did not:
// `TestAsk_ConfiguredBackendEndToEnd` and `TestAsk_ConfiguredBackendWireCapture` resolved
// through `livecfg`, whose one input is `SHOKA_CONFIG` — the file the SERVER is started
// with, which `manifest/never.md` forbids reading. They failed on that rung in every
// session, which means the two things only a deployment can answer for them have never been
// answered in a session anyone could repeat.
//
// # Why the two escapes 7d18ec4 refused stay refused
//
// `7d18ec4` §3 named two and refused both, and neither refusal is disturbed here.
//
//   - A SECOND CONFIGURATION UNDER pkg/. That is a copy: two files holding one endpoint and
//     one model, drifting the first time one is edited. Nothing here creates a second file.
//     There is one configuration in the repository and these two rows read it — the same
//     path, the same bytes, the same arm the eleven read.
//   - MOVING THE CONFIGURATION INTO pkg/. That puts a test fixture inside a published
//     module, where a consumer of `github.com/sopranoworks/shoka/pkg` would ship it. The
//     file does not move. It stays at `internal/librariansrc/testdata/`.
//
// # The third route: read the same file, by path
//
// `internal/` is a restriction on IMPORTING, enforced by the compiler on package paths. It
// is not a restriction on the filesystem, and reading a file is not importing a package.
// So the two rows can have the one configuration without the root module becoming a
// dependency of `pkg` and without the direction of the two modules inverting.
//
// What crosses the boundary is a relative path in a `_test.go` file and a decode of four
// keys. No value is copied — the values stay in the file. No fixture moves. And nothing in a
// non-test build contains any of it: this file is `_test.go`, so the compiler, not a review,
// is what keeps the path out of `cmd/shoka` and out of anything a consumer of `pkg` builds.
// That is the same structural guarantee `9923e11` §3 established for the root module's
// reader, and it is the reason both readers are test files rather than helper packages.
//
// # One shape, described twice, and why that cannot drift silently
//
// `libbench.Config`'s struct tags describe `configs:` in the root module and this file
// describes the four keys it needs in `pkg`. That is a real cost and it is named rather
// than hidden. What it is NOT is a second value or a second configuration: the file is the
// contract, both readers read the same bytes, and neither can be pointed anywhere else —
// there is no environment variable, no flag and no search path on either side.
//
// Drift would have to be an edit to the FILE's keys, and that breaks both readers at once
// and loudly: every one of the eleven rows through `libbench.LoadConfigs`, and both of these
// two through the ladder below, which names the file and the missing key. A rename of a
// struct tag on either side breaks that side alone, immediately, in its own package's tests.
// There is no edit that leaves one reader working and the other silently wrong.
//
// # Absent is a ladder failure, with the file and the key named
//
// No default, no fallback, no skip. A missing file is a precondition the run lacked and goes
// through `livegate`; a file that is PRESENT and unreadable is a defect in the repository
// and fails outright. Neither has a guessed endpoint.

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"strings"
	"testing"

	yaml "go.yaml.in/yaml/v4"

	"github.com/sopranoworks/shoka/pkg/librarian/livecfg"
	"github.com/sopranoworks/shoka/pkg/librarian/livegate"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// testBackendConfigPath is the repository's test configuration, relative to this package's
// directory — which is where `go test` runs a test binary, so the relative path is the whole
// resolution. It is deliberately not derived from an environment variable: a path that can
// be repointed is a path that can be pointed at the deployment's file.
//
// It is the SAME file `internal/librariansrc/testconfig_test.go` names as
// `testdata/embedder.yaml`, reached from two package directories.
const testBackendConfigPath = "../../internal/librariansrc/testdata/embedder.yaml"

// testBackendArm is the four keys these two rows need out of `configs:`, and no more.
//
// It is not `libbench.Config`, which lives in the root module's `internal/` and cannot be
// imported here — that is the module direction `7d18ec4` §3 declined to invert, and it is
// still not inverted. The tags are the same strings the file holds because the FILE is the
// contract; see the note on drift above.
//
// `max_steps` is deliberately absent, here as in the file: it is not a property of a
// backend, it was not one value in `34e5c42^`, and each of these two rows states its own.
type testBackendArm struct {
	Name     string `yaml:"name"`
	Provider string `yaml:"provider"`
	BaseURL  string `yaml:"base_url"`
	Model    string `yaml:"model"`
	// EmbedBaseURL is the embedder's own address when the chat model is a vendor's hosted
	// endpoint (BaseURL empty); the rows here read only the chat model.
	EmbedBaseURL string `yaml:"embed_base_url"`
}

// HostedChat is the one shape in which an empty base_url is a statement: a vendor's own
// endpoint for chat beside an embedder the arm addresses itself.
func (a testBackendArm) HostedChat() bool {
	return strings.TrimSpace(a.BaseURL) == "" && strings.TrimSpace(a.EmbedBaseURL) != ""
}

type testBackendFile struct {
	Configs []testBackendArm `yaml:"configs"`
}

// testBackendConfig reads the test configuration and returns its single arm with the path it
// came from, so a log line can say where a value is from without the reader guessing.
func testBackendConfig(t *testing.T, unchecked string) (testBackendArm, string) {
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
	data, err := os.ReadFile(testBackendConfigPath)
	if err != nil {
		t.Fatalf("TEST CONFIG INVALID: %s could not be read: %v", testBackendConfigPath, err)
	}
	var doc testBackendFile
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatalf("TEST CONFIG INVALID: %s did not parse: %v", testBackendConfigPath, err)
	}
	if len(doc.Configs) != 1 {
		t.Fatalf("TEST CONFIG INVALID: %s holds %d configs; this reader takes exactly one, so that "+
			"a file which grows a second arm cannot have its first silently chosen",
			testBackendConfigPath, len(doc.Configs))
	}
	return doc.Configs[0], testBackendConfigPath
}

// testBackendCredential settles the credential rung for the backend the test configuration
// names.
//
// It is `internal/librariansrc/testconfig_test.go`'s rung, and it asks the same question for
// the same reason. `livegate.Backend`'s rung asks `KeyPresent()` and nothing else, which is
// right for a HOSTED provider — the token is what authorises the call, and a missing one is a
// 401 the gate would report as its subject failing. It is the wrong question for a loopback
// endpoint: ollama and LM Studio ignore the bearer token entirely, the SDK requires only that
// one be present so the request is well-formed, so there is nothing to authorise and nothing
// a credential could establish. Asked of a loopback address it makes the gate unrunnable on
// exactly the configuration the repository names, for want of a value that means nothing
// there. (The address is not repeated here: it is the configuration's to hold, and a comment
// naming it is still a name in a source file.)
//
// An exported credential is always used and never overwritten. Absent one, a NON-loopback
// endpoint is still an unmet precondition. Nothing is read from the environment except
// whether the variable is set — `KeyPresent`'s own question — and no value is ever printed.
//
// This is not the manifest's forbidden shape. That prohibition is on arranging the condition
// that permits a SKIP; this arranges nothing and permits nothing, and the gate RUNS rather
// than skipping.
func testBackendCredential(t *testing.T, arm testBackendArm, source, unchecked string) {
	t.Helper()

	present, names := (livecfg.Backend{Provider: arm.Provider}).KeyPresent()
	if present {
		return
	}
	if len(names) == 0 {
		t.Fatalf("TEST CONFIG INVALID: %s names provider %q, for which no credential variable is "+
			"known", source, arm.Provider)
	}
	if !loopbackEndpoint(arm.BaseURL) {
		livegate.Unmet(t, fmt.Sprintf(
			"no credential in the environment for provider %q (the SDK reads %s; Shoka never "+
				"handles a key, so the environment IS the key's configuration) and %s names %s, "+
				"which is not a loopback address — a placeholder would be sent to a host that can "+
				"refuse it, so no request was issued",
			arm.Provider, strings.Join(names, " or "), source, livecfg.Origin(arm.BaseURL)), unchecked)
	}
	t.Setenv(names[0], "local-endpoint-placeholder")
	t.Logf("no %s exported, and %s names the loopback endpoint %s, which authorises nothing: an "+
		"inert placeholder is supplied for this test only, as internal/storage's diagKey does",
		names[0], source, livecfg.Origin(arm.BaseURL))
}

// loopbackEndpoint reports whether a base URL addresses this machine. It is the whole of
// "local" this file needs, and the tightest available reading of it: the loopback prefixes
// and the reserved name for them. A private-network or LAN address is somebody else's
// machine and is treated exactly like a hosted provider.
//
// The reserved name below is a name for THIS machine, not the address of any backend —
// nothing here says where a model is, which is the configuration's to say.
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

// testConfiguredBackend is the CHAT ladder over the repository's own configuration, and it
// returns a `livecfg.Backend` because that is the shape both of these rows already consume.
//
// # The rungs are livegate.Backend's, and now literally so
//
// A configured model, an endpoint for it, a credential (or, at a loopback address that
// authorises nothing, the inert placeholder), reachability, and — since 2026-09-03 — whether
// the backend will call a tool at all. Dropping or reordering one would make a gate's
// failure mean something different from the same gate's failure a week ago, which is the
// thing a ladder is for.
//
// CORRECTED 2026-09-03, twice on the same day. This list used to end "and residency READ
// BEFORE any generation and never satisfied by one". Item AO deleted the residency rung, and
// item AQ added a rung that IS a generation — so both halves of that clause are now false and
// the sentence is rewritten rather than left standing. What replaced residency at the end of
// the ladder is `livegate.ToolsUsable`.
//
// The reachability rung is not re-implemented: `livegate.Reachable` is the declaration, extracted
// from `livegate.Backend` on 2026-08-28 for this, and `livegate.Backend` calls it too — so
// the deployment-configured path and this one cannot drift apart. The first three are the
// caller's because each depends on where THIS backend's values came from: which file names
// the missing key, and what a missing credential means at the address this arm holds.
//
// `MaxSteps` is zero for the reason it is absent from the file. `RequestTimeout` resolves to
// `livecfg.DefaultRequestTimeout`, which is what `internal/config.applyDefaults` does for the
// server, so a gate is bounded the way the deployment is.
func testConfiguredBackend(t *testing.T, unchecked string) livecfg.Backend {
	t.Helper()
	livegate.RefuseInHermeticScope(t, "testConfiguredBackend") // before the configuration is read or anything dialled

	arm, source := testBackendConfig(t, unchecked)

	if strings.TrimSpace(arm.Model) == "" {
		livegate.Unmet(t, fmt.Sprintf("%s names no model, so there is no chat backend to ask", source),
			unchecked)
	}
	if strings.TrimSpace(arm.BaseURL) == "" && !arm.HostedChat() {
		livegate.Unmet(t, fmt.Sprintf(
			"%s names no base_url, so provider %q would be called at ITS OWN hosted endpoint; "+
				"this gate calls local endpoints only, and issued no request",
			source, arm.Provider), unchecked)
	}
	testBackendCredential(t, arm, source, unchecked)

	backend := livecfg.Backend{
		Source:         source,
		Provider:       arm.Provider,
		BaseURL:        arm.BaseURL,
		Model:          arm.Model,
		RequestTimeout: livecfg.DefaultRequestTimeout,
	}
	if !livegate.Reachable(t, backend, unchecked) {
		return livecfg.Backend{}
	}
	// The rung that follows the dial is `livegate.ToolsUsable` — ADDED 2026-09-03, open.md
	// item AQ. It asks the configured backend one question it cannot answer without the one
	// tool it is given, and fails when no tool is asked for: a backend whose tools cannot be
	// used is unusable for the librarian in the same way one that will not connect is, and
	// both are access facts rather than calibrations. **It is the first rung that is itself a
	// generation** — every rung before it reads or dials — and that is deliberate: the
	// question cannot be answered without asking it.
	if !livegate.ToolsUsable(t, backend, unchecked) {
		return livecfg.Backend{}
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

// TestTheTestConfigurationIsReachableFromThisModule is the pin for the whole of the above,
// and it is OFFLINE: it reads the file and nothing else — no dial, no residency probe, no
// generation, no environment variable.
//
// What it establishes is the one thing `7d18ec4` §3 said could not be had without one of the
// two escapes it refused: that the `pkg` module's tests can reach the repository's single
// test configuration. If the relative path is wrong, if the file moves, or if `configs:`
// stops carrying an arm, this goes red HERE — in a test that costs nothing and needs no
// deployment — rather than in two live rows that a session without a backend never reaches.
//
// It asserts the three keys are PRESENT and does not assert their values. What the endpoint
// and the model are is the configuration's to say; a test that named them would be the
// defect `34e5c42` created and `manifest/never.md` forbids.
func TestTheTestConfigurationIsReachableFromThisModule(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheTestConfigurationIsReachableFromThisModule")()
	arm, source := testBackendConfig(t, "nothing — this is an offline pin, not a gate")

	if source != testBackendConfigPath {
		t.Errorf("the reader reported %q as its source; it reads exactly one path", source)
	}
	if strings.TrimSpace(arm.Provider) == "" {
		t.Errorf("%s: the arm names no provider", source)
	}
	if strings.TrimSpace(arm.BaseURL) == "" {
		t.Errorf("%s: the arm names no base_url", source)
	}
	if strings.TrimSpace(arm.Model) == "" {
		t.Errorf("%s: the arm names no model, so the two rows that read this have no chat "+
			"backend to ask", source)
	}
	t.Logf("the test configuration is reachable from this module at %s: arm %q names a "+
		"provider, a base_url and a model", source, arm.Name)
}

// TestNeitherRowReadsTheDeploymentsConfigFile greps the two rows' own sources for the
// resolution they used to perform, and for the environment variable behind it.
//
// A grep is a weak instrument and it is the right one here, because what must not come back
// is a CALL: `livecfg.Resolve()` reads `SHOKA_CONFIG` and there is no other way to reach it
// from this package. The prose of a comment may name either — the files say what they used to
// do and why that was wrong — so only code is looked at, by taking the line without its
// comment.
func TestNeitherRowReadsTheDeploymentsConfigFile(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNeitherRowReadsTheDeploymentsConfigFile")()
	for _, file := range []string{
		"librarian_configured_backend_test.go",
		"librarian_wirecapture_test.go",
	} {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		for n, line := range strings.Split(string(data), "\n") {
			code := line
			if i := strings.Index(code, "//"); i >= 0 {
				code = code[:i]
			}
			for _, forbidden := range []string{"livecfg.Resolve", livecfg.PathEnv, "livegate.Backend("} {
				if strings.Contains(code, forbidden) {
					t.Errorf("%s:%d reads the deployment's configuration (%q): %s",
						file, n+1, forbidden, strings.TrimSpace(line))
				}
			}
		}
	}
}

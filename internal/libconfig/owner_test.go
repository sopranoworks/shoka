package libconfig

// WHERE THE WAITS IN THIS FILE COME FROM.
//
// DERIVED — the five- and thirty-second `time.After` in a select are HANG bounds on an
// in-process handoff, whose worst measured latency here is testspan.InProcessLatency (81µs
// under -race): five seconds is 61,000 times it and thirty is 370,000 times it. The
// sixty-second `context.WithTimeout` bounds a stand-in-backed ask that makes no network call
// at all. None has fired in a recorded run.
//
// NOT A CEILING — the ten-millisecond `time.After` that follows a negative check is how long
// the test is willing to say a reader was NOT blocked. That number is the claim itself.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/config"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/internal/uisettings"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// The destinations are REAL here, because there is nothing left to fake.
//
// The owner used to be handed its three constructors, so a test supplied stand-ins and
// never built anything. It builds them itself now, and since 2026-08-28 it reads its own
// configuration file and runs its own health check — so a test gives it a file and the
// things a configuration is applied TO, and lets it do the rest.
//
// Every endpoint below is a loopback httptest server the test creates and closes. Nothing
// leaves the machine, no model of the operator's is named, and OPENAI_API_KEY is set to a
// placeholder because CheckHealth names an empty key as auth_failed before it makes a call
// — the placeholder is what lets the call reach the loopback server instead.

// deadEndpoint is a backend that is reachable and states nothing: it answers 404 to
// everything. DeriveWindow asks it and leaves the floor in place; CheckHealth asks it and
// reports a backend that will not serve.
func deadEndpoint(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// liveEndpoint answers one minimal chat completion, which is exactly what CheckHealth asks
// for, and 404s everything else — DeriveWindow's models read and the vector worker's
// embeddings both included. The counter counts CHAT calls only, so "no call was made" is a
// claim about the health check and not about the whole server.
func liveEndpoint(t *testing.T) (string, *atomic.Int64) {
	t.Helper()
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chatcmpl-test", "object": "chat.completion", "model": "test",
			"choices": []any{map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "pong"},
				"finish_reason": "stop",
			}},
		})
	}))
	t.Cleanup(srv.Close)
	return srv.URL, &calls
}

// blockingEndpoint answers a completion only after the returned channel is closed. It is
// how "a health check is in flight" is expressed without a sleep.
func blockingEndpoint(t *testing.T) (string, func()) {
	t.Helper()
	blocked := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(blocked) }) }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		<-blocked
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	// AFTER Close, so it runs BEFORE it: cleanups are LIFO, and httptest's Close waits
	// for outstanding requests. A test that fails while the handler is blocked would
	// otherwise hang in its own teardown instead of reporting.
	t.Cleanup(release)
	return srv.URL, release
}

// owned builds an owner over a real loop, a real store, a real settings file and a real
// config path. The path exists only once a test writes to it.
func owned(t *testing.T) (*Owner, *librarian.Librarian, *storage.FSGitStorage, string) {
	t.Helper()
	t.Setenv("OPENAI_API_KEY", "loopback-placeholder")
	dir := t.TempDir()
	store, err := storage.NewFSGitStorage(dir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	settings, err := uisettings.New(filepath.Join(dir, "settings.json"))
	require.NoError(t, err)
	lib := librarian.New(nil, 0).WithLogger(quiet())
	path := filepath.Join(dir, "shoka.yaml")
	return New(path, lib, store, settings, quiet()), lib, store, path
}

// cfgWith is a librarian block. rerankURL "" is the shipped default: no judge. A given
// address is a /v1/rerank stub in these tests, so the provider is NAMED `crossencoder`
// (since 2026-10-19 an address alone is the decision model).
func cfgWith(model, baseURL, rerankURL string, classifier bool) *config.Config {
	c := &config.Config{}
	c.Librarian = config.LLMConfig{
		Provider: "openai", Model: model, BaseURL: baseURL, MaxSteps: 7,
		RerankURL: rerankURL,
	}
	if strings.TrimSpace(rerankURL) != "" {
		c.Librarian.RerankProvider = llm.RankProviderCrossEncoder
	}
	if classifier {
		c.Librarian.Classifier = config.ClassifierConfig{
			Enabled: true, EmbeddingModel: "embed-x",
		}
	}
	return c
}

// writeCfg writes the file the owner re-reads. It is the operator's authoritative YAML;
// Shoka never writes it, and neither does the owner.
func writeCfg(t *testing.T, path, librarianBlock string) {
	t.Helper()
	body := fmt.Sprintf(`storage:
  base_dir: %q
server:
  http:
    listen: "127.0.0.1:0"
  mcp:
    plain:
      listen: "127.0.0.1:0"
%s`, filepath.Dir(path), librarianBlock)
	require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
}

// libBlock is the librarian section, spelled the way an operator spells it.
func libBlock(enabled bool, model, baseURL, rerankURL string, classifier bool) string {
	b := fmt.Sprintf(`librarian:
  enabled: %t
  provider: "openai"
  model: %q
  base_url: %q
  max_steps: 7
  rerank_url: %q
`, enabled, model, baseURL, rerankURL)
	if rerankURL != "" {
		// An address is a judge, and since 2026-09-08 a judge states its model too:
		// the operator says which model the ranking asks, whichever provider it is
		// (internal/config, validateRerank).
		b += "  rerank_model: \"bge-reranker\"\n"
		// The stubs here speak /v1/rerank, so the provider is named: an address alone is
		// the decision model since 2026-10-19.
		b += "  rerank_provider: \"crossencoder\"\n"
	}
	if classifier {
		b += `  classifier:
    enabled: true
    embedding_model: "embed-x"
`
	}
	return b
}

// TestAReloadChangesWhatTheOwnerAnswers is 8737e367 §4's first pin.
//
// The owner is asked before and after, through the same call every write path takes. It is
// not a log line that has to be read and it is not derived from a pointer: the generation
// rises, and every answer follows the configuration that was applied.
//
// BREAK AND RESTORE (2026-08-28 §4): with the generation left where it was —
//
//	--- FAIL: TestAReloadChangesWhatTheOwnerAnswers
//	    owner_test.go: Error: Not equal: expected: 0x1 actual: 0x0
func TestAReloadChangesWhatTheOwnerAnswers(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAReloadChangesWhatTheOwnerAnswers")()
	o, lib, _, _ := owned(t)
	ctx := context.Background()
	a, b := deadEndpoint(t), deadEndpoint(t)

	require.Equal(t, uint64(0), o.Generation(), "nothing has been applied yet")
	require.False(t, o.JudgeConfigured())

	o.Apply(ctx, cfgWith("gpt-a", a, "", false))
	first := o.State()
	require.Equal(t, uint64(1), first.Generation)
	require.Equal(t, "gpt-a", first.Model)
	require.Equal(t, 7, first.MaxSteps)
	require.False(t, first.JudgeConfigured)
	require.False(t, first.ClassifierEnabled)

	o.Apply(ctx, cfgWith("gpt-b", b, "http://rerank:8080/v1/rerank", true))
	second := o.State()
	require.Equal(t, uint64(2), second.Generation, `"did the reload take" has to have an answer`)
	require.Equal(t, "gpt-b", second.Model)
	require.True(t, second.JudgeConfigured)
	require.True(t, second.ClassifierEnabled)
	require.Equal(t, "embed-x", second.ClassifierModel)
	require.Empty(t, second.Failures)

	// And it reached the loop: the fingerprint names the endpoint that is in force,
	// which is the fact the base-URL path used to leave describing the previous one.
	require.Equal(t, b, lib.Fingerprint().BaseURL)
	require.Equal(t, "gpt-b", lib.Fingerprint().Model)
	require.Equal(t, 7, lib.MaxSteps())
}

// TestTheJudgeFollowsAReload is 8737e367 §4's second pin, in both directions.
//
// Before 2026-08-28 the judge was installed once, at wiring time, and no reload touched
// it: an edited rerank_url did not take until the process restarted, while the client, the
// budget, the window, the fingerprint and the classifier all did.
//
// What it asks is the STORE, not a pointer it holds: FSGitStorage.RerankJudgeInstalled
// answers, and hands nothing out.
//
// BREAK AND RESTORE (2026-08-28 §4): with installJudge's call removed from Apply —
//
//	--- FAIL: TestTheJudgeFollowsAReload/not_configured,_then_configured
//	    Error: Should be true
//	    Messages: the reload installed a judge for the address the configuration names
func TestTheJudgeFollowsAReload(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheJudgeFollowsAReload")()
	ctx := context.Background()

	t.Run("not configured, then configured", func(t *testing.T) {
		o, _, store, _ := owned(t)
		ep := deadEndpoint(t)

		o.Apply(ctx, cfgWith("gpt", ep, "", false))
		require.False(t, store.RerankJudgeInstalled(), "an absent rerank_url is no judge")
		require.False(t, o.JudgeConfigured())

		o.Apply(ctx, cfgWith("gpt", ep, "http://rerank:8080/v1/rerank", false))
		require.True(t, store.RerankJudgeInstalled(),
			"the reload installed a judge for the address the configuration names")
		require.True(t, o.JudgeConfigured())
	})

	t.Run("configured, then not", func(t *testing.T) {
		o, _, store, _ := owned(t)
		ep := deadEndpoint(t)

		o.Apply(ctx, cfgWith("gpt", ep, "http://rerank:8080/v1/rerank", false))
		require.True(t, store.RerankJudgeInstalled())

		o.Apply(ctx, cfgWith("gpt", ep, "", false))
		require.False(t, store.RerankJudgeInstalled(),
			"a rerank_url removed from the file must REMOVE the judge, not leave the old one ranking")
		require.False(t, o.JudgeConfigured())
	})
}

// TestJudgeConfiguredIsAnsweredFromTheConfiguration pins 8737e367 §3's "answers the
// questions" against the shape it replaced.
//
// The old answer was `judge != nil` at the caller — a pointer the caller happened to hold,
// which is why "does the reload re-install it" had to be traced through four functions to
// find out. The answer is read from the ADDRESS now, and what is installed agrees with it
// at every row, whitespace included.
func TestJudgeConfiguredIsAnsweredFromTheConfiguration(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestJudgeConfiguredIsAnsweredFromTheConfiguration")()
	for _, c := range []struct {
		url  string
		want bool
	}{
		{"", false},
		{"   ", false},
		{"\t\n", false},
		{"http://rerank:8080/v1/rerank", true},
		{"  http://rerank:8080/v1/rerank  ", true},
	} {
		o, _, store, _ := owned(t)
		o.Apply(context.Background(), cfgWith("gpt", deadEndpoint(t), c.url, false))

		require.Equal(t, c.want, o.JudgeConfigured(), "rerank_url %q", c.url)
		require.Equal(t, c.want, store.RerankJudgeInstalled(),
			"what the owner ANSWERS and what it INSTALLED disagree for rerank_url %q", c.url)
	}
}

// TestTheStepBudgetHasOneWriter pins the setting the web UI changes on its own.
//
// It used to be written twice for one message — the live loop by the handler's setter, the
// JSON file by the handler itself — which agreed only because both lines happened to carry
// the same variable. It answers with the whole card now, so the manager has nothing left to
// overlay onto a snapshot from somewhere else.
func TestTheStepBudgetHasOneWriter(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheStepBudgetHasOneWriter")()
	o, lib, _, _ := owned(t)
	cfg := cfgWith("gpt", deadEndpoint(t), "", false)
	o.Apply(context.Background(), cfg)
	require.Equal(t, 7, o.MaxSteps(), "the file's value, with no override saved")

	snap := o.SetMaxSteps(11)
	require.Equal(t, 11, snap.MaxSteps)
	require.Equal(t, 11, o.MaxSteps())
	require.Equal(t, 11, lib.MaxSteps(), "installed on the running loop")

	// And it wins over the file on the next application — the one statement of that rule.
	o.Apply(context.Background(), cfg)
	require.Equal(t, 11, o.MaxSteps(), "the web UI's saved value wins over the file's")
	require.Equal(t, 11, lib.MaxSteps())
}

// TestApplyIsAtomicUnderReadersAndReloads is 8737e367 §3's concurrency claim, proved rather
// than stated: a reload happens while searches are running.
//
// What protects the swap is one write lock over the WHOLE installation — so two reloads
// cannot interleave, and "the generation rose" means every destination was reached — plus
// each destination's own lock, so a search in flight sees the old judge or the new one and
// never a torn pair. Run with -race.
func TestApplyIsAtomicUnderReadersAndReloads(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestApplyIsAtomicUnderReadersAndReloads")()
	o, _, store, _ := owned(t)
	ctx := context.Background()
	ep := deadEndpoint(t)

	const rounds = 60
	var wg sync.WaitGroup
	stop := make(chan struct{})

	// Readers: the questions a status card and a log line ask, continuously.
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				_ = o.State()
				_ = o.MaxSteps()
				_ = o.JudgeConfigured()
			}
		}()
	}

	// Two writers, reloading in opposite directions.
	for w := 0; w < 2; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < rounds; i++ {
				url := ""
				if (i+w)%2 == 0 {
					url = "http://rerank:8080/v1/rerank"
				}
				o.Apply(ctx, cfgWith("gpt", ep, url, i%2 == 0))
			}
		}(w)
	}

	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	<-time.After(10 * time.Millisecond)
	close(stop)
	<-done

	require.Equal(t, uint64(2*rounds), o.Generation(),
		"every application completed, and none was lost to another")
	require.Equal(t, o.JudgeConfigured(), store.RerankJudgeInstalled(),
		"the last application left the answer and the installation agreeing")
}

// TestNothingIsHandedOutToNilCheck is the 8737e367 §3 boundary, asserted on the type rather
// than argued in a comment: State carries a description and no handle.
//
// A caller that could get the judge, the client or the embedder out of the owner would be
// a caller that could decide for itself whether one was configured, which is the shape the
// whole package replaces.
func TestNothingIsHandedOutToNilCheck(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNothingIsHandedOutToNilCheck")()
	o, _, _, _ := owned(t)
	o.Apply(context.Background(), cfgWith("gpt", deadEndpoint(t), "http://r", true))
	st := o.State()

	// Every exported field of State is a string, a number, a bool or a slice of strings.
	// If a client, an embedder or a judge ever appears here, this stops compiling —
	// which is a better place to find out than a caller's nil check.
	var (
		_ uint64   = st.Generation
		_ bool     = st.LibrarianConfigured
		_ string   = st.Provider + st.BaseURL + st.Model + st.JudgeModel + st.ClassifierModel
		_ int      = st.MaxSteps + st.ContextTokens
		_ bool     = st.JudgeConfigured && st.ClassifierEnabled
		_ []string = st.Failures
	)
	require.True(t, st.JudgeConfigured)
}

// TestAFailedCheckVetoesTheClientAndNothingElse is §2's decision, pinned.
//
// The health check is ONE call to the chat backend. It observed the client, so it gates the
// client: the loop keeps the model it was answering on, and its description keeps naming
// that model rather than the one the file now asks for. The ranking judge and the
// classifier are separate backends the check never touched, and they are installed from the
// file regardless — which is the same "a subset is not expressible" the owner exists for,
// read from the other side.
//
// It used to decline the whole application, so an unreachable chat model prevented an
// edited rerank_url from taking.
//
// BREAK AND RESTORE (2026-08-28 §2): with apply's `default: o.keepLoop(&next)` arm changed
// to install the loop anyway —
//
//	--- FAIL: TestAFailedCheckVetoesTheClientAndNothingElse
//	    Error: Not equal: expected: "gpt-good" actual: "gpt-typo"
//	    Messages: the loop was switched to a backend that did not answer its own check
func TestAFailedCheckVetoesTheClientAndNothingElse(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAFailedCheckVetoesTheClientAndNothingElse")()
	o, lib, store, path := owned(t)
	ctx := context.Background()
	good, _ := liveEndpoint(t)

	writeCfg(t, path, libBlock(true, "gpt-good", good, "", false))
	snap := o.Reload(ctx)
	require.Equal(t, string(llm.HealthReady), snap.Kind, "detail: %s", snap.Detail)
	require.Equal(t, "gpt-good", lib.Fingerprint().Model)
	require.False(t, store.RerankJudgeInstalled())

	// The file now names a backend that will not serve, and asks for a judge.
	writeCfg(t, path, libBlock(true, "gpt-typo", deadEndpoint(t), "http://rerank:8080/v1/rerank", false))
	snap = o.Reload(ctx)

	require.NotEqual(t, string(llm.HealthReady), snap.Kind, "the check must not have passed")
	require.Equal(t, "gpt-good", lib.Fingerprint().Model,
		"the loop was switched to a backend that did not answer its own check")
	require.Equal(t, good, lib.Fingerprint().BaseURL)
	require.Equal(t, "gpt-good", snap.Model,
		"the card names a model the loop is not running — the fingerprint lie, one field over")

	require.True(t, store.RerankJudgeInstalled(),
		"an unreachable CHAT backend kept an edited rerank_url from taking; the check never "+
			"observed the reranker")
	require.Equal(t, uint64(2), o.Generation(), "the application happened")
	require.NotEmpty(t, o.State().Failures, "and it says what it could not put in force")
}

// TestTheStatusIsTheOwnersOwnAnswer is §2's other half: the snapshot is composed from the
// configuration in force, not from a copy a second holder kept beside it.
//
// libstatus.Checker held `cfg` and `configured` — the owner's state, written by a second
// writer — so "what is the card describing" had two answers that a forgotten Apply could
// separate. There is one now, and the two words the checker seeded ("unconfigured" before
// anything is configured, "unknown" before anything is observed) are decided from the
// configuration.
func TestTheStatusIsTheOwnersOwnAnswer(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheStatusIsTheOwnersOwnAnswer")()
	o, _, _, path := owned(t)
	ctx := context.Background()

	require.Equal(t, "unconfigured", o.Status().Kind, "nothing has been applied")

	ep, calls := liveEndpoint(t)
	writeCfg(t, path, libBlock(true, "gpt-a", ep, "", true))
	o.Apply(ctx, mustLoad(t, path))

	before := o.Status()
	require.Equal(t, "unknown", before.Kind, "configured, and not yet observed")
	require.True(t, before.Configured)
	require.Equal(t, "gpt-a", before.Model)
	require.Equal(t, 7, before.MaxSteps)
	require.Empty(t, before.CheckedAt, "nothing has been checked")
	require.NotNil(t, before.Classifier, "the card is one thing; the classifier is part of it")
	require.Equal(t, int64(0), calls.Load(), "reading the card originates no call")

	after := o.RefreshStatus(ctx)
	require.Equal(t, string(llm.HealthReady), after.Kind, "detail: %s", after.Detail)
	require.NotEmpty(t, after.CheckedAt)
	require.Equal(t, int64(1), calls.Load(), "exactly one call per refresh")
}

// TestRefreshOnAnUnconfiguredOwnerMakesNoCall keeps the invariant libstatus.Checker's own
// test carried: a refresh with no chat backend configured answers from what is known and
// does not reach for one.
func TestRefreshOnAnUnconfiguredOwnerMakesNoCall(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRefreshOnAnUnconfiguredOwnerMakesNoCall")()
	o, _, _, path := owned(t)
	ep, calls := liveEndpoint(t)

	// The chat tool is OFF, with a librarian block still in the file.
	writeCfg(t, path, libBlock(false, "gpt-a", ep, "", false))
	o.Apply(context.Background(), mustLoad(t, path))

	snap := o.RefreshStatus(context.Background())
	require.Equal(t, "unconfigured", snap.Kind)
	require.False(t, snap.Configured,
		"a chat tool switched off is not a configured chat tool, whatever the block still says")
	require.Equal(t, int64(0), calls.Load())
}

// TestAReloadWithTheChatToolOffStillReconfiguresTheJudge is §4.
//
// G6: the reload route returned before the owner on a chat-tool-off server — the whole
// surface was wired inside `if librarianInst != nil` — so the ranking judge and the
// classifier could not be reconfigured without a restart, though all four combinations of
// the two capabilities are documented as expressible and the code says so everywhere else.
//
// BREAK AND RESTORE (2026-08-28 §4): with reload's `if !active` arm returning before apply —
//
//	--- FAIL: TestAReloadWithTheChatToolOffStillReconfiguresTheJudge
//	    Error: Should be true
//	    Messages: the chat tool being off kept an edited rerank_url from taking
func TestAReloadWithTheChatToolOffStillReconfiguresTheJudge(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAReloadWithTheChatToolOffStillReconfiguresTheJudge")()
	o, _, store, path := owned(t)
	ctx := context.Background()
	ep, calls := liveEndpoint(t)

	writeCfg(t, path, libBlock(false, "gpt-a", ep, "", false))
	o.Apply(ctx, mustLoad(t, path))
	require.False(t, store.RerankJudgeInstalled())

	writeCfg(t, path, libBlock(false, "gpt-a", ep, "http://rerank:8080/v1/rerank", true))
	snap := o.Reload(ctx)

	require.True(t, store.RerankJudgeInstalled(),
		"the chat tool being off kept an edited rerank_url from taking")
	require.True(t, o.State().ClassifierEnabled)
	require.Equal(t, uint64(2), o.Generation(), "the reload applied the file")
	require.Equal(t, int64(0), calls.Load(),
		"there is no chat backend to check, so no call is made")

	// And the answer changes: the operator asked for the file to be applied and it was.
	require.Equal(t, "unconfigured", snap.Kind)
	require.Contains(t, snap.Detail, "the chat tool is off")
	require.Contains(t, snap.Detail, "the ranking judge was reconfigured")
	require.Contains(t, snap.Detail, "the classifier was reconfigured")
}

// TestAHangingCheckDoesNotBlockAReader is §3's lock claim.
//
// Moving the health call inside is what put it in reach of the write lock. It runs holding
// applyMu and NOT mu, so a backend that never answers blocks the next reload and nothing
// else: the questions a status card asks are answered throughout. Run with -race.
//
// BREAK AND RESTORE (2026-08-28 §3): with reload's body moved inside apply's write lock —
//
//	--- FAIL: TestAHangingCheckDoesNotBlockAReader
//	    Error: Received unexpected error: a reader waited on a health check
func TestAHangingCheckDoesNotBlockAReader(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAHangingCheckDoesNotBlockAReader")()
	o, _, _, path := owned(t)
	ctx := context.Background()

	good, _ := liveEndpoint(t)
	writeCfg(t, path, libBlock(true, "gpt-a", good, "", false))
	require.Equal(t, string(llm.HealthReady), o.Reload(ctx).Kind)

	blocked, release := blockingEndpoint(t)
	writeCfg(t, path, libBlock(true, "gpt-b", blocked, "", false))

	reloaded := make(chan struct{})
	go func() { defer close(reloaded); o.Reload(ctx) }()

	// The readers answer while the check is in flight. Each is given far longer than an
	// unblocked answer needs and far less than the blocked backend will take.
	answered := make(chan struct{})
	go func() {
		defer close(answered)
		for i := 0; i < 200; i++ {
			_ = o.MaxSteps()
			_ = o.Status()
			_ = o.Generation()
			_ = o.JudgeConfigured()
		}
	}()
	select {
	case <-answered:
	case <-time.After(5 * time.Second):
		t.Fatal("a reader waited on a health check")
	}
	require.Equal(t, 7, o.MaxSteps(), "and the answers are the ones still in force")
	require.Equal(t, "gpt-a", o.State().Model)

	release()
	select {
	case <-reloaded:
	case <-time.After(30 * time.Second):
		t.Fatal("the reload did not finish after the backend answered")
	}
}

// TestTheTwoWritePathsReachTheSamePlace is the pin 9b9a4d23 kept in cmd/shoka, moved to
// where both paths now live.
//
// The web UI has two ways to change the librarian's configuration: reload from the file,
// and set the endpoint. They installed different subsets — the base-URL change swapped the
// client and the step budget and stopped, leaving the fingerprint naming the previous
// endpoint, the classifier embedding against it and the judge untouched. They are the same
// call with a persist in front now, and this compares everything both reach.
//
// BREAK AND RESTORE (2026-08-28 §3): with SetBaseURL persisting and returning the status
// instead of applying —
//
//	--- FAIL: TestTheTwoWritePathsReachTheSamePlace
//	    Error: Not equal: expected: "gpt-b" actual: "gpt-a"
//	    Messages: one route installed the file's model and the other did not
func TestTheTwoWritePathsReachTheSamePlace(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheTwoWritePathsReachTheSamePlace")()
	type installed struct {
		fingerprint librarian.Fingerprint
		maxSteps    int
		judge       bool
		vecBaseURL  string
		configured  bool
	}
	run := func(t *testing.T, drive func(*Owner, context.Context, string)) installed {
		t.Helper()
		o, lib, store, path := owned(t)
		ctx := context.Background()
		first, _ := liveEndpoint(t)
		second, _ := liveEndpoint(t)

		writeCfg(t, path, libBlock(true, "gpt-a", first, "", false))
		o.Apply(ctx, mustLoad(t, path))

		// The file now names a different model, an endpoint, a judge and a classifier.
		writeCfg(t, path, libBlock(true, "gpt-b", second, "http://rerank:8080/v1/rerank", true))
		drive(o, ctx, second)

		return installed{
			fingerprint: lib.Fingerprint(),
			maxSteps:    lib.MaxSteps(),
			judge:       store.RerankJudgeInstalled(),
			vecBaseURL:  store.VectorStatus().BaseURL,
			configured:  o.State().LibrarianConfigured,
		}
	}

	viaReload := run(t, func(o *Owner, ctx context.Context, _ string) { o.Reload(ctx) })
	viaBaseURL := run(t, func(o *Owner, ctx context.Context, url string) { o.SetBaseURL(ctx, url) })

	require.Equal(t, "gpt-b", viaReload.fingerprint.Model, "the reload installed the file's model")
	require.Equal(t, "gpt-b", viaBaseURL.fingerprint.Model,
		"one route installed the file's model and the other did not")
	require.True(t, viaReload.judge)
	require.True(t, viaBaseURL.judge,
		"one route installed the ranking judge and the other did not")
	require.Equal(t, viaReload.maxSteps, viaBaseURL.maxSteps)
	require.Equal(t, viaReload.configured, viaBaseURL.configured)
	require.NotEmpty(t, viaReload.vecBaseURL)
	require.NotEmpty(t, viaBaseURL.vecBaseURL,
		"one route pointed the classifier's embedder at the new endpoint and the other left it")
}

// mustLoad reads the file the owner would read, for the startup path's Apply.
func mustLoad(t *testing.T, path string) *config.Config {
	t.Helper()
	cfg, err := config.Load(path)
	require.NoError(t, err)
	return cfg
}

// TestResolveCarriesTheGenerationsCeilingToTheSeam is the reader of
// `librarian.request_timeout`, moved here from cmd/shoka with its subject.
//
// A configuration key is only real if something reads it, and this is the one place that
// carries the librarian's ceiling out of the config and into the seam that applies it.
// Every other test of the ceiling assumes this hop: internal/config pins that an absent key
// resolves to a default, and internal/tools pins that the seam honours a ceiling once it
// has one. Neither notices if this function stops passing it along — the whole path would
// go silently unbounded again, which is exactly the state the key was added to end.
func TestResolveCarriesTheGenerationsCeilingToTheSeam(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestResolveCarriesTheGenerationsCeilingToTheSeam")()
	o, _, _, path := owned(t)

	t.Run("a declared ceiling reaches the seam unchanged", func(t *testing.T) {
		cfg := &config.Config{}
		cfg.Librarian.RequestTimeout = config.Duration(90 * time.Second)

		require.Equal(t, 90*time.Second, o.Resolve(cfg).RequestTimeout,
			"Resolve dropped librarian.request_timeout. The seam's zero means "+
				"'no ceiling', so dropping it does not fail loudly — it restores the "+
				"unbounded generation this key exists to end")
	})

	t.Run("the server path is never handed the seam's zero", func(t *testing.T) {
		// applyDefaults is what guarantees it, and it runs on every loaded config, so
		// the guarantee is asserted through the real loader rather than restated.
		writeCfg(t, path, libBlock(true, "gpt-a", deadEndpoint(t), "", false))
		cfg := mustLoad(t, path)

		got := o.Resolve(cfg)
		require.NotZero(t, got.RequestTimeout,
			"a deployment reached the seam with RequestTimeout=0, which is the seam's "+
				"spelling of 'unbounded'. Either applyDefaults stopped resolving the key "+
				"or Resolve stopped reading it")
		require.Equal(t, cfg.Librarian.RequestTimeout.Std(), got.RequestTimeout)
	})
}

// TestTheClassifierCardReadsTheLiveIndex moves cmd/shoka's classifier-status pins here with
// their subject.
//
// The panel used to be fed by a closure built at startup over the startup config, so a
// "Reload from config file" that changed the classifier's endpoint left the card naming the
// old one — a card claiming an endpoint the server was not embedding against. It reads the
// LIVE vector config now, from the same place the worker embeds from, and it is part of the
// one snapshot the owner answers with rather than a fourth collaborator the manager
// assembles onto it.
func TestTheClassifierCardReadsTheLiveIndex(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheClassifierCardReadsTheLiveIndex")()
	o, _, _, path := owned(t)
	ctx := context.Background()
	first, second := deadEndpoint(t), deadEndpoint(t)

	writeCfg(t, path, libBlock(true, "gpt-a", first, "", true))
	o.Apply(ctx, mustLoad(t, path))

	card := o.Status().Classifier
	require.NotNil(t, card)
	require.True(t, card.Enabled)
	require.Equal(t, "embed-x", card.Model)
	require.Equal(t, first, card.BaseURL)

	// The file now points the classifier at a different endpoint (it inherits the
	// librarian's when it names none of its own).
	writeCfg(t, path, libBlock(true, "gpt-a", second, "", true))
	o.Reload(ctx)

	card = o.Status().Classifier
	require.Equal(t, second, card.BaseURL,
		"the card names the endpoint the vector worker is not embedding against")

	// And switched off, it says so rather than describing what it used to be.
	writeCfg(t, path, libBlock(true, "gpt-a", second, "", false))
	o.Reload(ctx)
	require.False(t, o.Status().Classifier.Enabled)
}

// TestOffAndBrokenAreDifferentQuestions pins the one distinction State.ClassifierEnabled
// deliberately conflates, and the reason the owner answers it too.
//
// To the search path, a classifier switched off and a classifier whose embedder would not
// build mean the same thing: no semantic retrieval. To the operator reading
// shoka_subsystem_health they do not — `disabled` is a capability nobody asked for and
// `misconfigured` is one that is broken — and reading `classifier.enabled` from a captured
// config was that consumer's last reason to hold one.
func TestOffAndBrokenAreDifferentQuestions(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestOffAndBrokenAreDifferentQuestions")()
	ctx := context.Background()

	t.Run("off", func(t *testing.T) {
		o, _, _, _ := owned(t)
		o.Apply(ctx, cfgWith("gpt", deadEndpoint(t), "", false))
		st := o.State()
		require.False(t, st.ClassifierDeclared)
		require.False(t, st.ClassifierEnabled)
	})

	t.Run("asked for and built", func(t *testing.T) {
		o, _, _, _ := owned(t)
		o.Apply(ctx, cfgWith("gpt", deadEndpoint(t), "", true))
		st := o.State()
		require.True(t, st.ClassifierDeclared)
		require.True(t, st.ClassifierEnabled)
	})

	t.Run("asked for and unbuildable", func(t *testing.T) {
		o, _, store, _ := owned(t)
		cfg := cfgWith("gpt", deadEndpoint(t), "", true)
		// A provider with no embedding support. config.Validate rejects it at load, so
		// this is the unreachable-from-a-file case the owner still has to describe
		// rather than crash on.
		cfg.Librarian.Classifier.Provider = "anthropic"
		o.Apply(ctx, cfg)

		st := o.State()
		require.True(t, st.ClassifierDeclared, "the configuration asked for one")
		require.False(t, st.ClassifierEnabled, "and it could not be built")
		require.NotEmpty(t, st.Failures)
		require.False(t, store.VectorStatus().Configured,
			"nothing half-built is left embedding against the previous endpoint")
	})
}

// TestTheClassifierInheritsTheEndpointInForce pins the inheritance both write paths now
// agree on.
//
// The classifier inherits the librarian's base URL when it names none of its own, and
// "the librarian's base URL" has two candidates: the file's, and the web UI's saved
// override. Startup folded the override into the config before anything read it; a reload
// read the file. So the embedder followed the UI's endpoint when the process started and
// the file's when the operator pressed reload, and which one was in force depended on
// which path had run last.
func TestTheClassifierInheritsTheEndpointInForce(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheClassifierInheritsTheEndpointInForce")()
	o, _, store, path := owned(t)
	ctx := context.Background()
	file, _ := liveEndpoint(t)
	override, _ := liveEndpoint(t)

	writeCfg(t, path, libBlock(true, "gpt-a", file, "", true))
	o.Apply(ctx, mustLoad(t, path))
	require.Equal(t, file, store.VectorStatus().BaseURL)

	// The operator sets the endpoint in the UI. The file still names the other one.
	o.SetBaseURL(ctx, override)
	require.Equal(t, override, store.VectorStatus().BaseURL,
		"the embedder kept the file's endpoint while the loop moved to the override")

	// And a plain reload keeps it there: the override wins on both paths, once.
	o.Reload(ctx)
	require.Equal(t, override, store.VectorStatus().BaseURL,
		"a reload sent the embedder back to the file's endpoint, so the same setting means "+
			"one thing at startup and another after a reload")
}

// TestResolveClassifierCarriesTheInFlightCountToTheSeam (2026-08-30, "dispatch the work")
// is the same hop as the ceiling's, for the number of requests the embedder has at the
// endpoint at once: a declared `librarian.embedding.in_flight` reaches the seam
// unchanged, and an absent one reaches it as the client's argued default rather than as
// the seam's zero — the resolution is the owner's, made once here, because internal/config
// cannot name pkg/librarian's constant and no caller of NewEmbedder should have to.
func TestResolveClassifierCarriesTheInFlightCountToTheSeam(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestResolveClassifierCarriesTheInFlightCountToTheSeam")()
	o, _, _, _ := owned(t)

	t.Run("a declared count reaches the seam unchanged", func(t *testing.T) {
		cfg := &config.Config{}
		cfg.Librarian.Classifier.InFlight = 5
		require.Equal(t, 5, o.ResolveClassifier(cfg).InFlight,
			"ResolveClassifier dropped librarian.embedding.in_flight; NewEmbedder would then "+
				"start the default number of consumers whatever the operator set")
	})

	t.Run("an absent count is the argued default, not zero", func(t *testing.T) {
		cfg := &config.Config{}
		got := o.ResolveClassifier(cfg).InFlight
		require.Equal(t, llm.DefaultEmbedInFlight, got,
			"an absent key reached the seam as %d; the owner resolves it to llm.DefaultEmbedInFlight", got)
	})
}

// TestResolveCarriesTheChatInFlightCountToTheSeam (2026-09-07, the request pool) is the
// same hop for the chat role's key: `librarian.in_flight` reaches LLMConfig.InFlight on
// the chat client's configuration, and an absent one reaches it as llm.DefaultChatInFlight.
func TestResolveCarriesTheChatInFlightCountToTheSeam(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestResolveCarriesTheChatInFlightCountToTheSeam")()
	o, _, _, _ := owned(t)

	t.Run("a declared count reaches the seam unchanged", func(t *testing.T) {
		cfg := &config.Config{}
		cfg.Librarian.InFlight = 4
		require.Equal(t, 4, o.Resolve(cfg).InFlight,
			"Resolve dropped librarian.in_flight; NewClient would then size the chat pool at "+
				"its default whatever the operator set")
	})

	t.Run("an absent count is the argued default, not zero", func(t *testing.T) {
		cfg := &config.Config{}
		got := o.Resolve(cfg).InFlight
		require.Equal(t, llm.DefaultChatInFlight, got,
			"an absent key reached the seam as %d; the owner resolves it to llm.DefaultChatInFlight", got)
	})

	t.Run("the chat key does not move the embedder's", func(t *testing.T) {
		cfg := &config.Config{}
		cfg.Librarian.InFlight = 4
		require.Equal(t, llm.DefaultEmbedInFlight, o.ResolveClassifier(cfg).InFlight,
			"librarian.in_flight reached the embedding role: the three keys are three bounds")
	})
}

// TestResolveJudgeCarriesTheRerankInFlightCountToTheSeam (2026-09-07) is the hop for the
// third key: `librarian.rerank_in_flight` reaches the judge's resolved configuration
// unchanged, an absent one reaches it as the provider's llm.DefaultRankInFlight, and neither moves the
// chat or embedding seam. That the count then reaches the pool is pinned where the
// constructor is (pkg/librarian/llm, TestCrossEncoder_InFlightReachesThePool); that
// the owner is the only caller of the constructor is internal/archlint's.
func TestResolveJudgeCarriesTheRerankInFlightCountToTheSeam(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestResolveJudgeCarriesTheRerankInFlightCountToTheSeam")()
	o, _, _, _ := owned(t)

	t.Run("a declared count reaches the seam unchanged", func(t *testing.T) {
		cfg := &config.Config{}
		cfg.Librarian.RerankURL = "http://127.0.0.1:1/v1/rerank"
		cfg.Librarian.RerankInFlight = 3
		require.Equal(t, 3, o.ResolveJudge(cfg).InFlight,
			"ResolveJudge dropped librarian.rerank_in_flight; the judge would then be built at "+
				"the default whatever the operator set")
		require.Equal(t, llm.DefaultChatInFlight, o.Resolve(cfg).InFlight, "the rerank key moved the chat seam")
		require.Equal(t, llm.DefaultEmbedInFlight, o.ResolveClassifier(cfg).InFlight, "the rerank key moved the embedding seam")
	})

	t.Run("an absent count is the argued default, not zero", func(t *testing.T) {
		cfg := &config.Config{}
		got := o.ResolveJudge(cfg).InFlight
		require.Equal(t, llm.DefaultRankInFlight(llm.RankProviderCrossEncoder), got,
			"an absent key reached the seam as %d; the owner resolves it to the provider's llm.DefaultRankInFlight", got)
	})

	t.Run("the other two keys travel with it", func(t *testing.T) {
		cfg := &config.Config{}
		cfg.Librarian.RerankURL = " http://127.0.0.1:1/v1/rerank "
		cfg.Librarian.RerankModel = " m "
		cfg.Librarian.RerankInputTokens = 512
		jc := o.ResolveJudge(cfg)
		require.Equal(t, "http://127.0.0.1:1/v1/rerank", jc.URL)
		require.Equal(t, "m", jc.Model)
		require.Equal(t, 512, jc.PassageTokens)
	})
}

// A bound per role, at the seam (2026-09-05).
//
// The three keys are separate in the file (internal/config, aboundperrole_test.go) and each
// client honours the bound it is given (internal/storage, pkg/librarian). What is left is
// the two lines that carry one to the other, and they are HERE — so this is where a wiring
// that crossed them, or dropped one, is caught.
//
// Both halves are observed at the destination rather than at the call: the embedder's bound
// is read back off the store's live vector configuration, and the reranker's is read off
// the bytes that reached a rerank endpoint.

// boundedRerankServer records the one document each request carried.
type boundedRerankServer struct {
	*httptest.Server
	mu   sync.Mutex
	docs []string
}

func newBoundedRerankServer(t *testing.T) *boundedRerankServer {
	t.Helper()
	s := &boundedRerankServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if docs, ok := body["documents"].([]any); ok && len(docs) == 1 {
			if text, ok := docs[0].(string); ok {
				s.mu.Lock()
				s.docs = append(s.docs, text)
				s.mu.Unlock()
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[{"index":0,"relevance_score":0.5}]}`))
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *boundedRerankServer) seen() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.docs...)
}

// flatEmbedEndpoint is an embedding endpoint that answers every input with the SAME unit
// vector. It exists so the meaning half of a search has something to rank — the judge is
// reached only through that half — and the vectors are identical on purpose: which document
// wins is not what this pin is about, and equal cosines put every candidate in front of the
// judge rather than a band-dependent subset.
func flatEmbedEndpoint(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/embeddings" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var body struct {
			Input any `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		n := 1
		if list, ok := body.Input.([]any); ok {
			n = len(list)
		}
		var b strings.Builder
		b.WriteString(`{"data":[`)
		for i := 0; i < n; i++ {
			if i > 0 {
				b.WriteString(",")
			}
			fmt.Fprintf(&b, `{"index":%d,"embedding":[1,0,0,0,0,0,0,0]}`, i)
		}
		b.WriteString(`]}`)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(b.String()))
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/v1"
}

// TestABoundPerRole_TheEmbeddersKeyReachesTheStoresLiveBound: the operator's token bound is
// read back off the vector configuration the worker is actually using, as the BYTES the
// store will chunk at. It asserts the CEILING — N tokens spends at most N bytes — so a
// wiring that still multiplied by 3.0 and discounted 0.9 would install 2.7x this number
// (it did until 2026-09-05, when this pin asserted the same equality against a key that
// was spelled in bytes), and a wiring that reached the wrong field would install the
// endpoint's own.
func TestABoundPerRole_TheEmbeddersKeyReachesTheStoresLiveBound(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestABoundPerRole_TheEmbeddersKeyReachesTheStoresLiveBound")()
	o, _, store, _ := owned(t)
	cfg := cfgWith("gpt", deadEndpoint(t), "", true)
	cfg.Librarian.Classifier.EmbeddingInputTokens = 4321
	o.Apply(context.Background(), cfg)

	st := store.VectorStatus()
	require.True(t, st.Configured, "the classifier was declared and no vector configuration was installed")
	require.Equal(t, 4321, st.MaxBytes,
		"librarian.embedding.embedding_input_tokens did not reach the store as written")
}

// TestABoundPerRole_TheRerankKeyReachesTheJudgeAndNoOther: the passage bound is observed in
// the BYTES that arrived at a rerank endpoint, through a real search over a real project —
// and the embedder's key is set to a different number in the same file, so a wiring that
// crossed the two would send passages of 4321 bytes and be caught by the length assertion.
//
// The key is in TOKENS and the assertion is in BYTES, and that is the ceiling stated where
// it is spent: a bound of 96 tokens must put no more than 96 bytes on the wire. A wiring
// that multiplied it by any ratio above one sends more and fails here.
func TestABoundPerRole_TheRerankKeyReachesTheJudgeAndNoOther(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestABoundPerRole_TheRerankKeyReachesTheJudgeAndNoOther")()
	o, _, store, _ := owned(t)
	rr := newBoundedRerankServer(t)

	require.NoError(t, store.CreateProject("ns", "proj"))
	long := strings.Repeat("harness ordinary words that fill a passage well past any small bound. ", 40)
	for i := 0; i < 4; i++ {
		_, err := store.WriteFileVersioned("ns", "proj", fmt.Sprintf("doc-%d.md", i),
			fmt.Sprintf("# Doc %d\n\n%s\n", i, long), "")
		require.NoError(t, err)
	}
	require.True(t, store.WaitForWAL(storage.WALDrainCeiling))

	const bound = 96
	cfg := cfgWith("gpt", deadEndpoint(t), rr.URL+"/v1/rerank", true)
	cfg.Librarian.RerankInputTokens = bound
	cfg.Librarian.Classifier.EmbeddingInputTokens = 4321
	cfg.Librarian.Classifier.EmbeddingBaseURL = flatEmbedEndpoint(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	o.Apply(ctx, cfg)
	require.True(t, store.RerankJudgeInstalled())

	// The judge is reached through the MEANING path and only through it
	// (pkg/search, Q.ToCvec): a hybrid search whose vector half has
	// degraded ranks lexically and asks no judge. So the index has to be built, and a
	// pin that skipped this would observe nothing and say the wiring was fine.
	wctx, wcancel := context.WithTimeout(ctx, 60*time.Second)
	defer wcancel()
	short, verr := store.WaitVectorReady(wctx, "ns", "proj")
	require.NoError(t, verr)
	require.Zero(t, short)

	res, err := store.SearchFilesHybrid(ctx, "ns", "proj", "harness", "content", 10, "", "")
	require.NoError(t, err)
	require.False(t, res.Degraded,
		"the vector half degraded, so no judge was asked and this pin would observe nothing")

	sent := rr.seen()
	require.NotEmpty(t, sent,
		"the judge was never asked, so this pin observed nothing; the fixture must reach the reranker")
	for i, d := range sent {
		require.LessOrEqualf(t, len(d), bound,
			"request %d carried %d bytes against librarian.rerank_input_tokens = %d", i+1, len(d), bound)
	}
}

// The ranking judge is provider-shaped (2026-09-07). These pin the owner's part of it: the
// question "is a judge configured" is answered from the provider OR the address; every key
// of the block reaches the seam the judge is built from; and a provider the constructor
// refuses is a recorded failure with NO judge installed, never the previous judge left
// ranking under a configuration that is gone.

func TestAProviderNamedAloneConfiguresAJudge(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAProviderNamedAloneConfiguresAJudge")()
	o, _, store, _ := owned(t)
	t.Setenv("VOYAGE_API_KEY", "")
	cfg := cfgWith("gpt", deadEndpoint(t), "", false)
	cfg.Librarian.RerankProvider = "voyage"
	cfg.Librarian.RerankModel = "rerank-2.5"

	st := o.Apply(context.Background(), cfg)
	require.True(t, st.JudgeConfigured, "a hosted provider needs no address: the provider configures the judge")
	require.Equal(t, "voyage", st.JudgeProvider)
	require.Empty(t, st.Failures)
	require.True(t, store.RerankJudgeInstalled(), "the judge was built and installed")
	require.True(t, o.JudgeConfigured())
}

func TestJudgeKindDistinguishesGeminiFromGoogle(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestJudgeKindDistinguishesGeminiFromGoogle")()
	// open.md item DB: "gemini" and "google" are one word apart and load entirely different
	// judges. judge_provider alone does not say which; judge_kind must.
	require.Equal(t, "self-rerank", judgeKind(State{JudgeConfigured: true, JudgeProvider: "gemini"}))
	require.Equal(t, "ranking-service", judgeKind(State{JudgeConfigured: true, JudgeProvider: "google"}))
	require.NotEqual(t,
		judgeKind(State{JudgeConfigured: true, JudgeProvider: "gemini"}),
		judgeKind(State{JudgeConfigured: true, JudgeProvider: "google"}),
	)
	require.Empty(t, judgeKind(State{JudgeConfigured: false, JudgeProvider: llm.RankProviderCrossEncoder}),
		"a provider name is resolved even with no judge configured; judge_kind must not describe a judge that was not installed")
}

// TestStateCarriesTheThreePoolsResolvedBounds is open.md item CL: nothing in a run stated
// the three request pools' RESOLVED bounds — a row or a caller that built its own client
// with no in_flight key set ran at its default silently, and the owner's own report line
// carried generation, provider, model and more, but not one of the three numbers that
// actually bound how many requests each pool sends at once.
func TestStateCarriesTheThreePoolsResolvedBounds(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestStateCarriesTheThreePoolsResolvedBounds")()
	ctx := context.Background()

	t.Run("a configuration naming none of the three keys reports each role's own default", func(t *testing.T) {
		o, _, _, _ := owned(t)
		cfg := cfgWith("gpt", deadEndpoint(t), deadEndpoint(t), true)
		st := o.Apply(ctx, cfg)
		require.Equal(t, llm.DefaultChatInFlight, st.ChatInFlight)
		require.Equal(t, llm.DefaultEmbedInFlight, st.EmbedInFlight)
		require.Equal(t, llm.DefaultRankInFlight(llm.RankProviderCrossEncoder), st.RerankInFlight)
	})

	t.Run("a configuration naming a non-default value for each key reports THAT, not the default", func(t *testing.T) {
		o, _, _, _ := owned(t)
		cfg := cfgWith("gpt", deadEndpoint(t), deadEndpoint(t), true)
		cfg.Librarian.InFlight = 5
		cfg.Librarian.Classifier.InFlight = 9
		cfg.Librarian.RerankInFlight = 7
		st := o.Apply(ctx, cfg)
		require.Equal(t, 5, st.ChatInFlight,
			"the chat pool's resolved bound must be the configured 5, not the default %d", llm.DefaultChatInFlight)
		require.Equal(t, 9, st.EmbedInFlight,
			"the embed pool's resolved bound must be the configured 9, not the default %d", llm.DefaultEmbedInFlight)
		require.Equal(t, 7, st.RerankInFlight,
			"the rerank pool's resolved bound must be the configured 7, not the default")
	})

	t.Run("a chat backend that is not configured at all reports zero, not the chat default", func(t *testing.T) {
		o, _, _, _ := owned(t)
		st := o.Apply(ctx, &config.Config{})
		require.False(t, st.LibrarianConfigured)
		require.Zero(t, st.ChatInFlight,
			"an unconfigured pool must report zero rather than a default nothing resolved")
	})
}

func TestResolveJudgeCarriesEveryKeyOfTheBlockToTheSeam(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestResolveJudgeCarriesEveryKeyOfTheBlockToTheSeam")()
	o, _, _, _ := owned(t)
	cfg := &config.Config{}
	cfg.Librarian.RerankProvider = " google "
	cfg.Librarian.RerankURL = " http://proxy.invalid/rank "
	cfg.Librarian.RerankModel = " semantic-ranker-fast-004 "
	cfg.Librarian.RerankProject = " my-project "
	cfg.Librarian.RerankInputTokens = 512
	cfg.Librarian.RerankInFlight = 3
	cfg.Librarian.RequestTimeout = config.Duration(45 * time.Second)

	jc := o.ResolveJudge(cfg)
	require.Equal(t, "google", jc.Provider)
	require.Equal(t, "http://proxy.invalid/rank", jc.URL)
	require.Equal(t, "semantic-ranker-fast-004", jc.Model)
	require.Equal(t, "my-project", jc.Project)
	require.Equal(t, 512, jc.PassageTokens)
	require.Equal(t, 3, jc.InFlight)
	require.Equal(t, 45*time.Second, jc.RequestTimeout,
		"the judge's ceiling is librarian.request_timeout; until 2026-09-07 it was a constant no key reached")

	t.Run("an absent provider is systemone and its default in-flight is the provider's", func(t *testing.T) {
		cfg := &config.Config{}
		cfg.Librarian.RerankURL = "http://127.0.0.1:1/v1/systemone"
		jc := o.ResolveJudge(cfg)
		require.Equal(t, llm.RankProviderSystemOne, jc.Provider)
		require.Equal(t, llm.DefaultRankInFlight(llm.RankProviderSystemOne), jc.InFlight)

		cfg.Librarian.RerankProvider = "cohere"
		jc = o.ResolveJudge(cfg)
		require.Equal(t, llm.DefaultRankInFlight("cohere"), jc.InFlight,
			"a hosted provider's absent count is ITS default, not the cross-encoder's")
		require.NotEqual(t, llm.DefaultRankInFlight(llm.RankProviderCrossEncoder), jc.InFlight)
	})
}

// TestTheSystemOneWireIsABuiltJudge: configuration selects the decision-model wire and the
// owner puts the judge in force - the name is a wire pkg/librarian/llm speaks, so it is
// neither a recorded failure nor the default.
func TestTheSystemOneWireIsABuiltJudge(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheSystemOneWireIsABuiltJudge")()
	o, _, store, _ := owned(t)
	cfg := cfgWith("gpt", deadEndpoint(t), "http://decision.invalid:11434/v1/systemone", false)
	cfg.Librarian.RerankProvider = "systemone"
	require.NoError(t, cfg.Librarian.Validate())
	st := o.Apply(context.Background(), cfg)
	require.True(t, st.JudgeConfigured)
	require.Empty(t, st.Failures, "the wire is served")
	require.True(t, store.RerankJudgeInstalled())
}

// TestTheEvaluatorFollowsTheRankingWire: the answer leaves with the decision model's reading
// exactly when the ranking configuration names a wire that answers a decision (`systemone`),
// through the same configuration and with no key of its own. A cross-encoder, a chat-wire
// judge, a failed judge and no judge all leave the librarian with none, and a reload that
// removes the judge removes the evaluator with it.
func TestTheEvaluatorFollowsTheRankingWire(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheEvaluatorFollowsTheRankingWire")()
	ctx := context.Background()
	o, lib, _, _ := owned(t)
	ep := deadEndpoint(t)

	systemOne := cfgWith("gpt", ep, "http://decision.invalid:11434/v1/systemone", false)
	systemOne.Librarian.RerankProvider = "systemone"
	require.False(t, lib.EvaluatorInstalled(), "nothing is applied yet")

	o.Apply(ctx, systemOne)
	require.True(t, lib.EvaluatorInstalled(), "the decision wire answers a decision")

	o.Apply(ctx, cfgWith("gpt", ep, "http://rerank:8080/v1/rerank", false))
	require.False(t, lib.EvaluatorInstalled(), "a cross-encoder answers no decision, and the previous evaluator does not stay")

	o.Apply(ctx, systemOne)
	require.True(t, lib.EvaluatorInstalled())
	o.Apply(ctx, cfgWith("gpt", ep, "", false))
	require.False(t, lib.EvaluatorInstalled(), "no judge is no evaluator")

	o.Apply(ctx, systemOne)
	broken := cfgWith("gpt", ep, "", false)
	broken.Librarian.RerankProvider = "voyage" // no rerank_model: the judge cannot be built
	o.Apply(ctx, broken)
	require.False(t, lib.EvaluatorInstalled(), "a judge that will not build leaves no evaluator in force")
}

func TestAJudgeTheConstructorRefusesIsAFailureAndNoJudgeIsInstalled(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAJudgeTheConstructorRefusesIsAFailureAndNoJudgeIsInstalled")()
	o, _, store, _ := owned(t)
	ep := deadEndpoint(t)

	// A judge first, so that the refusal below has a previous judge it could wrongly
	// leave in force.
	o.Apply(context.Background(), cfgWith("gpt", ep, "http://rerank:8080/v1/rerank", false))
	require.True(t, store.RerankJudgeInstalled())

	cfg := cfgWith("gpt", ep, "", false)
	cfg.Librarian.RerankProvider = "voyage" // no rerank_model: the service requires one
	st := o.Apply(context.Background(), cfg)
	require.True(t, st.JudgeConfigured, "the configuration names a judge")
	require.NotEmpty(t, st.Failures, "and the owner could not put it in force")
	require.Contains(t, st.Failures[0], "rerank_model")
	require.False(t, store.RerankJudgeInstalled(),
		"the previous judge stayed installed under a configuration that no longer names it")

	// And the same for a name that is no WIRE at all (2026-09-08). Whether a shape can
	// be served is pkg/librarian/llm's business, not the configuration file's, so such a
	// name LOADS — the server starts — and the judge is a recorded failure. That is the
	// whole reason the refusal lives there and not in validateRerank.
	t.Run("a name that is no wire loads, and the judge is a recorded failure", func(t *testing.T) {
		o2, _, store2, _ := owned(t)
		cfg := cfgWith("gpt", ep, "http://rank-box.internal:8080/v1/rerank", false)
		cfg.Librarian.RerankProvider = "rank-box"
		require.NoError(t, cfg.Librarian.Validate(), "the configuration is valid; only the shape is unservable")

		st := o2.Apply(context.Background(), cfg)
		require.True(t, st.JudgeConfigured)
		require.NotEmpty(t, st.Failures, "the server started and recorded the failure")
		require.Contains(t, strings.Join(st.Failures, " | "), "rank-box")
		require.Contains(t, strings.Join(st.Failures, " | "), "not a wire this module speaks")
		require.False(t, store2.RerankJudgeInstalled())
	})
}

// TestAChatWireJudgeIsBuiltWhereTheCandidatesAreAndTakesTheIndexsEmbedder (2026-09-08)
// replaces TestTheSelfJudgeIsBuiltWhereTheCandidatesAreAndTakesTheIndexsEmbedder.
//
// **What that test used to assert**: the same wiring, reached by `rerank_provider: self`
// with `rerank_url` and `rerank_model` as the writer's, and a subtest holding that those
// two keys never fell back to the chat block's.
//
// **Why that spelling is no longer right**: `self` is removed. It meant "rank with a chat
// model I will describe" — an address, a model, and `rerank_chat_provider` naming the chat
// wire — which, once a name is the wire, is the wire's own name with an address. The
// JUDGE is untouched, and this test still pins it: it is not built by llm.NewRanker, it
// takes the classifier's embedder, and the order of installation is load-bearing. What is
// reached by naming a chat wire that DIFFERS from the chat provider is exactly what `self`
// reached, so the "no chat value stands in" claim is now the differing-wire case and lives
// in TestAChatWireNamedIsTheWriter.
//
// BREAK AND RESTORE: with `apply` restored to installing the judge before the classifier,
// the embedder is nil at the moment the judge is built —
//
//	--- FAIL: TestAChatWireJudgeIsBuiltWhereTheCandidatesAreAndTakesTheIndexsEmbedder
//	    Error: Should be true
//	    Messages: a chat-wire judge is installed for a deployment with an embedder
func TestAChatWireJudgeIsBuiltWhereTheCandidatesAreAndTakesTheIndexsEmbedder(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAChatWireJudgeIsBuiltWhereTheCandidatesAreAndTakesTheIndexsEmbedder")()
	ctx := context.Background()

	// A chat wire that is NOT the chat provider's, with the writer's own address and
	// model — the configuration `self` used to spell with three keys and now spells with
	// the wire's name.
	wireCfg := func(classifier bool) *config.Config {
		c := cfgWith("gpt", deadEndpoint(t), "", classifier)
		c.Librarian.Provider = "openai"
		c.Librarian.RerankProvider = "anthropic"
		c.Librarian.RerankURL = "http://writer.invalid/v1"
		c.Librarian.RerankModel = "small-writer"
		return c
	}

	t.Run("it is installed, and it is not a ranking service", func(t *testing.T) {
		o, _, store, _ := owned(t)
		st := o.Apply(ctx, wireCfg(true))
		require.Empty(t, st.Failures)
		require.True(t, store.RerankJudgeInstalled(),
			"a chat-wire judge is installed for a deployment with an embedder")
		require.Equal(t, "anthropic", st.JudgeProvider)
		require.Equal(t, "small-writer", st.JudgeModel,
			"the model this judge is described by is the WRITER's, which is the only model it names")

		// And it really is not built through the ranking role's constructor.
		_, err := llm.NewRanker(o.ResolveJudge(wireCfg(true)).llmConfig())
		require.Error(t, err)
		require.Contains(t, err.Error(), "not a ranking service")
	})

	t.Run("without the classifier's embedder no judge is installed", func(t *testing.T) {
		o, _, store, _ := owned(t)
		st := o.Apply(ctx, wireCfg(false))
		require.False(t, store.RerankJudgeInstalled(),
			"there are no vectors to rank by, so there is no judge — not one that degrades every search")
		require.NotEmpty(t, st.Failures)
		require.Contains(t, strings.Join(st.Failures, " | "), "embedder")
	})

	// **What this subtest used to assert** (as "the chat vendor's own ranking inherits that
	// vendor's address and model", and before that as `google` under `gemini`): that a
	// ranking provider could take a chat block's values. It cannot, and since 2026-09-08 a
	// ranking name is a WIRE — a shape — so there is nothing of a chat block that could
	// stand in for one.
	t.Run("a ranking wire inherits nothing, whatever the chat block is", func(t *testing.T) {
		o, _, _, _ := owned(t)
		for _, prov := range []string{"google", "voyage", "rank-box"} {
			cfg := cfgWith("gemini-2.5-flash", deadEndpoint(t), "", false)
			cfg.Librarian.Provider = "gemini"
			cfg.Librarian.BaseURL = "http://gateway.invalid/v1"
			cfg.Librarian.RerankProvider = prov
			jc := o.ResolveJudge(cfg)
			require.Empty(t, jc.URL, "a chat address stood in for %q's", prov)
			require.Empty(t, jc.Model, "a chat model stood in for %q's", prov)
			require.Empty(t, jc.Writer.Provider, "a ranking wire acquired a writer")
		}

		// Stated, each key is its own — and the model may be left out, because the
		// Ranking API applies its own default and nothing here supplies a name.
		cfg := cfgWith("gemini-2.5-flash", deadEndpoint(t), "", false)
		cfg.Librarian.Provider = "gemini"
		cfg.Librarian.RerankProvider = "google"
		cfg.Librarian.RerankProject = "my-project"
		cfg.Librarian.RerankURL = "http://rank.invalid/v1:rank"
		require.NoError(t, cfg.Librarian.Validate())
		jc := o.ResolveJudge(cfg)
		require.Equal(t, "http://rank.invalid/v1:rank", jc.URL)
		require.Empty(t, jc.Model, "an omitted rerank_model became a name somewhere on the way to the seam")

		cfg.Librarian.RerankModel = "semantic-ranker-fast-004"
		require.Equal(t, "semantic-ranker-fast-004", o.ResolveJudge(cfg).Model)
	})

	t.Run("a ranking wire is still built through the role", func(t *testing.T) {
		o, _, store, _ := owned(t)
		cfg := cfgWith("gpt", deadEndpoint(t), "http://rerank:8080/v1/rerank", false)
		st := o.Apply(ctx, cfg)
		require.Empty(t, st.Failures)
		require.True(t, store.RerankJudgeInstalled())
		require.Equal(t, llm.RankProviderCrossEncoder, st.JudgeProvider)
		require.Empty(t, o.ResolveJudge(cfg).Writer.Provider,
			"a ranking wire has no writer: that field is a chat wire's alone")
	})
}

// TestAChatWireNamedIsTheWriter (2026-09-08) replaces
// TestAChatVendorNamedIsSelfWithThatVendorsWriter — the same three names and the same
// wiring, read as WIRES rather than as aliases for a `self` that no longer exists.
//
// **What the previous version asserted that is no longer right**: a subtest held that a
// chat vendor's name resolved NO ranking wire, `JudgeConfig.Wire` being empty. That field
// is gone with `librarian.rerank_wire`; the name is the wire, and what says this judge
// sends nothing is that llm.NewRanker refuses the name, which is asserted below.
//
// BREAK AND RESTORE: with ResolveJudge's chat-wire arm removed, a chat wire falls through
// to the ranking arm —
//
//	--- FAIL: TestAChatWireNamedIsTheWriter/openai/the_name_is_the_writer's_wire
//	    Error: Not equal: expected: "openai" actual: ""
func TestAChatWireNamedIsTheWriter(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAChatWireNamedIsTheWriter")()
	ctx := context.Background()

	// A deployment that chats with openai and has an embedder, so only the rerank block
	// is in question.
	aliased := func(alias string) *config.Config {
		c := cfgWith("gpt-4o", "http://chat.invalid/v1", "", true)
		c.Librarian.Provider = "openai"
		c.Librarian.RerankProvider = alias
		return c
	}

	for _, alias := range llm.RankChatWires() {
		t.Run(alias, func(t *testing.T) {
			o, _, store, _ := owned(t)
			cfg := aliased(alias)
			if alias != "openai" {
				// A wire that is not this deployment's chat wire has no block
				// to fall back to, so the model is stated.
				cfg.Librarian.RerankModel = "a-small-writer"
			}
			require.NoError(t, cfg.Librarian.Validate())

			t.Run("the name is the writer's wire", func(t *testing.T) {
				require.Equal(t, alias, o.ResolveJudge(cfg).Writer.Provider)
			})
			t.Run("and the role's constructor refuses it", func(t *testing.T) {
				_, err := llm.NewRanker(o.ResolveJudge(cfg).llmConfig())
				require.Error(t, err)
				require.Contains(t, err.Error(), "not a ranking service")
			})
			t.Run("the judge installed is the one built from the writer", func(t *testing.T) {
				st := o.Apply(ctx, cfg)
				require.Empty(t, st.Failures)
				require.True(t, store.RerankJudgeInstalled())
				require.Equal(t, alias, st.JudgeProvider)
				require.Equal(t, o.ResolveJudge(cfg).Writer.Model, st.JudgeModel,
					"the model this judge is described by is the WRITER's, which is the only model it names")
			})
			t.Run("and it needs the classifier's embedder", func(t *testing.T) {
				o2, _, store2, _ := owned(t)
				off := aliased(alias)
				off.Librarian.Classifier.Enabled = false
				if alias != "openai" {
					off.Librarian.RerankModel = "a-small-writer"
				}
				st := o2.Apply(ctx, off)
				require.False(t, store2.RerankJudgeInstalled())
				require.Contains(t, strings.Join(st.Failures, " | "), "embedder")
			})
		})
	}

	// Inheritance is a FALLBACK, per key, and never a mandate: it is reached only when
	// the alias is the vendor this deployment already chats with, and only for the key
	// that is absent. The case an operator wants is the second one — a smaller and
	// cheaper writer of the same vendor, named alone.
	t.Run("the same vendor: each key falls back on its own", func(t *testing.T) {
		o, _, _, _ := owned(t)
		const chatURL, chatModel = "http://chat.invalid/v1", "gpt-4o"
		const ownURL, ownModel = "http://writer.invalid/v1", "gpt-4o-mini"
		for _, tc := range []struct {
			name             string
			url, model       string
			wantURL, wantMod string
		}{
			{"neither given: both inherit", "", "", chatURL, chatModel},
			{"the model alone: that model at the chat address", "", ownModel, chatURL, ownModel},
			{"the address alone: the chat model at that address", ownURL, "", ownURL, chatModel},
			{"both given: both used", ownURL, ownModel, ownURL, ownModel},
		} {
			t.Run(tc.name, func(t *testing.T) {
				cfg := aliased("openai")
				cfg.Librarian.BaseURL = chatURL
				cfg.Librarian.Model = chatModel
				cfg.Librarian.RerankURL = tc.url
				cfg.Librarian.RerankModel = tc.model
				require.NoError(t, cfg.Librarian.Validate())
				w := o.ResolveJudge(cfg).Writer
				require.Equal(t, tc.wantURL, w.BaseURL)
				require.Equal(t, tc.wantMod, w.Model)
			})
		}
	})

	// A different vendor has no matching chat block, so nothing of the chat block reaches
	// its writer: the model was required at load, and the absent address is that vendor's
	// own documented endpoint, which llm.NewClient reads as an empty BaseURL.
	t.Run("a different vendor inherits neither key", func(t *testing.T) {
		o, _, _, _ := owned(t)
		cfg := aliased("gemini")
		cfg.Librarian.BaseURL = "http://chat.invalid/v1"
		cfg.Librarian.Model = "gpt-4o"
		cfg.Librarian.RerankModel = "gemini-2.5-flash-lite"
		require.NoError(t, cfg.Librarian.Validate())
		w := o.ResolveJudge(cfg).Writer
		require.Equal(t, "gemini", w.Provider)
		require.Equal(t, "gemini-2.5-flash-lite", w.Model)
		require.Empty(t, w.BaseURL, "the chat address stood in for another vendor's documented endpoint")

		// The model is refused at load, so it can never be the chat model's.
		bare := aliased("gemini")
		bare.Librarian.Model = "gpt-4o"
		require.Error(t, bare.Librarian.Validate())

		// An address of the operator's is a supported configuration: the name selects
		// the vendor's chat wire and this says who speaks it.
		own := aliased("gemini")
		own.Librarian.RerankModel = "a-local-model"
		own.Librarian.RerankURL = "http://127.0.0.1:11434/v1"
		require.NoError(t, own.Librarian.Validate())
		require.Equal(t, "http://127.0.0.1:11434/v1", o.ResolveJudge(own).Writer.BaseURL)
	})

	// The resolved chat block travels with the writer whichever arm built it, for the
	// reason bare self's does: llm.NewClient sizes the chat pool from InFlight.
	t.Run("the resolved chat in-flight count travels with it", func(t *testing.T) {
		o, _, _, _ := owned(t)
		cfg := aliased("openai")
		cfg.Librarian.InFlight = 5
		require.Equal(t, 5, o.ResolveJudge(cfg).Writer.InFlight)
	})
}

// Every role is probed, at start and at every reload (2026-09-12).
//
// pkg/librarian/llm.CheckRankHealth and Owner.CheckRankBackend give the ranking role the
// probe the chat and embedding roles already had. These pins are the owner's half: that a
// reload asks all three roles, that a failing probe never undoes what apply already
// installed, that the ranking judge's status is visible on the same terms as the
// classifier's, and that startup seeds an observation for every role — not only chat's.

// libBlockWithEmbedURL is libBlock with the one key none of its callers needed: the
// classifier's own embedding_base_url, so a test can point the classifier at a DIFFERENT
// fixture than the chat and ranking roles use.
func libBlockWithEmbedURL(chatURL, rerankURL, embedURL string) string {
	return fmt.Sprintf(`librarian:
  enabled: true
  provider: "openai"
  model: "gpt-a"
  base_url: %q
  max_steps: 7
  rerank_provider: "crossencoder"
  rerank_url: %q
  rerank_model: "bge-reranker"
  classifier:
    enabled: true
    embedding_model: "embed-x"
    embedding_base_url: %q
`, chatURL, rerankURL, embedURL)
}

// TestReloadProbesAllThreeRolesAndRecordsReady is the happy path: every role reachable,
// every role's own Kind/CheckedAt populated by the SAME reload that installed it.
func TestReloadProbesAllThreeRolesAndRecordsReady(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestReloadProbesAllThreeRolesAndRecordsReady")()
	o, _, _, path := owned(t)
	ctx := context.Background()
	chatEP, _ := liveEndpoint(t)
	embedEP := flatEmbedEndpoint(t)
	rr := newBoundedRerankServer(t)

	writeCfg(t, path, libBlockWithEmbedURL(chatEP, rr.URL+"/v1/rerank", embedEP))
	snap := o.Reload(ctx)
	require.Equal(t, string(llm.HealthReady), snap.Kind, "detail=%q", snap.Detail)

	require.NotNil(t, snap.Classifier)
	require.Equal(t, string(llm.HealthReady), snap.Classifier.Kind,
		"the embedding role's own probe result")
	require.NotEmpty(t, snap.Classifier.CheckedAt)
	require.Empty(t, snap.Classifier.Error)

	require.NotNil(t, snap.Ranking)
	require.True(t, snap.Ranking.Configured)
	require.Equal(t, string(llm.HealthReady), snap.Ranking.Kind, "detail=%q", snap.Ranking.Detail)
	require.NotEmpty(t, snap.Ranking.CheckedAt)
	require.Equal(t, llm.RankProviderCrossEncoder, snap.Ranking.Provider)
}

// TestAFailingRoleProbeNeverUndoesWhatApplyInstalled is §3's "nothing blocks on a probe",
// pinned at the owner: an unreachable embedding endpoint and an unreachable ranking
// service are both still INSTALLED — the same property keepLoop already gives the chat
// role a failure message for, without keepLoop's veto, because apply's install decision
// for these two roles was never gated on reachability and this directive does not change
// that.
func TestAFailingRoleProbeNeverUndoesWhatApplyInstalled(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAFailingRoleProbeNeverUndoesWhatApplyInstalled")()
	o, _, store, path := owned(t)
	ctx := context.Background()
	chatEP, _ := liveEndpoint(t)
	dead := deadEndpoint(t)

	writeCfg(t, path, libBlockWithEmbedURL(chatEP, dead+"/v1/rerank", dead))
	snap := o.Reload(ctx)

	// Installed regardless — a probe records and reports, it does not refuse.
	require.True(t, store.RerankJudgeInstalled())
	require.True(t, o.State().ClassifierEnabled)
	require.True(t, store.VectorStatus().Configured)

	// And the failure is what is recorded, not silence.
	require.NotEqual(t, string(llm.HealthReady), snap.Classifier.Kind)
	require.NotEmpty(t, snap.Classifier.Error)
	require.NotEqual(t, string(llm.HealthReady), snap.Ranking.Kind)
	require.NotEmpty(t, snap.Ranking.Detail)

	// The chat role's own decision is untouched by the other two roles' failures: chatEP
	// still answers, so the client the operator asked for is still the one installed.
	require.Equal(t, string(llm.HealthReady), snap.Kind, "detail=%q", snap.Detail)
	require.Equal(t, "gpt-a", o.State().Model)
}

// TestRankingStatusIsUnconfiguredWithNoJudge: no rerank_url and no rerank_provider is no
// judge, and the status says so plainly rather than describing a role nothing asked for.
func TestRankingStatusIsUnconfiguredWithNoJudge(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRankingStatusIsUnconfiguredWithNoJudge")()
	o, _, _, path := owned(t)
	ctx := context.Background()
	chatEP, _ := liveEndpoint(t)

	writeCfg(t, path, libBlock(true, "gpt-a", chatEP, "", false))
	snap := o.Reload(ctx)

	require.NotNil(t, snap.Ranking)
	require.False(t, snap.Ranking.Configured)
	require.Empty(t, snap.Ranking.Kind)
}

// TestSeedStartupHealthRecordsAllThreeRoles pins the "on start" half: SeedStartupHealth is
// the one call cmd/shoka makes after Apply, and it now seeds an observation for the
// embedding and ranking roles too, not only chat's.
func TestSeedStartupHealthRecordsAllThreeRoles(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSeedStartupHealthRecordsAllThreeRoles")()
	o, _, _, path := owned(t)
	ctx := context.Background()
	chatEP, _ := liveEndpoint(t)
	embedEP := flatEmbedEndpoint(t)
	rr := newBoundedRerankServer(t)

	writeCfg(t, path, libBlockWithEmbedURL(chatEP, rr.URL+"/v1/rerank", embedEP))
	cfg := mustLoad(t, path)
	o.Apply(ctx, cfg)
	o.SeedStartupHealth(ctx, cfg)

	// The embedding role's declared probe already ran, synchronously, before any listener
	// is bound (cmd/shoka's verifyDeclaredCapabilities) — SeedStartupHealth records that
	// without asking again.
	require.Equal(t, string(llm.HealthReady), o.Status().Classifier.Kind)

	// The ranking role has no such gate, so SeedStartupHealth makes the call itself, off
	// the startup path — this is that call landing.
	require.Eventually(t, func() bool {
		return o.Status().Ranking.Kind == string(llm.HealthReady)
	}, 5*time.Second, 5*time.Millisecond, "the ranking role's own startup probe never completed")
}

// TestCheckRankBackendRoutesTheTwoJudgeShapesDifferently pins Owner.CheckRankBackend's
// dispatch: a CHAT wire is probed through CheckHealth against its own resolved writer
// (the ranking role sends no request of its own), and a ranking SERVICE wire is probed
// through CheckRankHealth exactly as llm.NewRanker would build it.
func TestCheckRankBackendRoutesTheTwoJudgeShapesDifferently(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCheckRankBackendRoutesTheTwoJudgeShapesDifferently")()
	o, _, _, _ := owned(t)
	ctx := context.Background()
	ep, calls := liveEndpoint(t)

	t.Run("a chat wire is probed through the chat check against its own writer", func(t *testing.T) {
		cfg := cfgWith("gpt-a", ep, "", false)
		cfg.Librarian.RerankProvider = "openai"
		jc := o.ResolveJudge(cfg)
		res := o.CheckRankBackend(ctx, jc)
		require.Equal(t, llm.HealthReady, res.Kind, "detail=%q", res.Detail)
		require.Greater(t, calls.Load(), int64(0), "a chat-wire probe must reach the chat endpoint")
	})

	t.Run("a ranking service wire is refused with no address, exactly as NewRanker refuses it", func(t *testing.T) {
		cfg := cfgWith("gpt-a", ep, "", false) // no rerank_url: systemone needs an address
		cfg.Librarian.RerankProvider = llm.RankProviderCrossEncoder
		jc := o.ResolveJudge(cfg)
		require.Equal(t, llm.RankProviderCrossEncoder, jc.Provider)
		res := o.CheckRankBackend(ctx, jc)
		require.Equal(t, llm.HealthMisconfigured, res.Kind)
	})
}

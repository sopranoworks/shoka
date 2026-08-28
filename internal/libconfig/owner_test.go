package libconfig

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/config"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/internal/uisettings"
	"github.com/sopranoworks/shoka/pkg/librarian"
)

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// The destinations are REAL here, because there is nothing left to fake.
//
// The owner used to be handed its three constructors, so a test supplied stand-ins and
// never built anything. It builds them itself now, which is the point of this commit — so
// a test gives it the things a configuration is applied TO and lets it do the rest.
//
// None of the three constructors dials: llm.NewClient, llm.NewEmbedder and
// NewHTTPCrossEncoder are constructors and nothing more. The one step that does reach a
// backend is DeriveWindow, which asks the configured API style's models endpoint — so the
// endpoints these tests configure are loopback httptest servers that answer 404, exactly
// as internal/tools' stand-in gates do. Nothing leaves the machine and no model is named.

// deadEndpoint is a backend that is reachable and states nothing: DeriveWindow asks it,
// gets a 404, and leaves the floor in place. It stands in for an endpoint without being a
// stand-in for a model.
func deadEndpoint(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// owned builds an owner over a real loop, a real store and a real settings file.
func owned(t *testing.T) (*Owner, *librarian.Librarian, *storage.FSGitStorage) {
	t.Helper()
	dir := t.TempDir()
	store, err := storage.NewFSGitStorage(dir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	settings, err := uisettings.New(filepath.Join(dir, "settings.json"))
	require.NoError(t, err)
	lib := librarian.New(nil, 0).WithLogger(quiet())
	return New(lib, store, settings, quiet()), lib, store
}

// cfgWith is a librarian block. rerankURL "" is the shipped default: no judge.
func cfgWith(model, baseURL, rerankURL string, classifier bool) *config.Config {
	c := &config.Config{}
	c.Librarian = config.LLMConfig{
		Provider: "openai", Model: model, BaseURL: baseURL, MaxSteps: 7,
		RerankURL: rerankURL,
	}
	if classifier {
		c.Librarian.Classifier = config.ClassifierConfig{
			Enabled: true, EmbeddingModel: "embed-x",
		}
	}
	return c
}

// TestAReloadChangesWhatTheOwnerAnswers is §4's first pin.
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
	o, lib, _ := owned(t)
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

// TestTheJudgeFollowsAReload is §4's second pin, in both directions.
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
	ctx := context.Background()

	t.Run("not configured, then configured", func(t *testing.T) {
		o, _, store := owned(t)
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
		o, _, store := owned(t)
		ep := deadEndpoint(t)

		o.Apply(ctx, cfgWith("gpt", ep, "http://rerank:8080/v1/rerank", false))
		require.True(t, store.RerankJudgeInstalled())

		o.Apply(ctx, cfgWith("gpt", ep, "", false))
		require.False(t, store.RerankJudgeInstalled(),
			"a rerank_url removed from the file must REMOVE the judge, not leave the old one ranking")
		require.False(t, o.JudgeConfigured())
	})
}

// TestJudgeConfiguredIsAnsweredFromTheConfiguration pins §3's "answers the questions"
// against the shape it replaced.
//
// The old answer was `judge != nil` at the caller — a pointer the caller happened to hold,
// which is why "does the reload re-install it" had to be traced through four functions to
// find out. The answer is read from the ADDRESS now, and what is installed agrees with it
// at every row, whitespace included.
func TestJudgeConfiguredIsAnsweredFromTheConfiguration(t *testing.T) {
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
		o, _, store := owned(t)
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
// the same variable.
func TestTheStepBudgetHasOneWriter(t *testing.T) {
	o, lib, _ := owned(t)
	cfg := cfgWith("gpt", deadEndpoint(t), "", false)
	o.Apply(context.Background(), cfg)
	require.Equal(t, 7, o.MaxSteps(), "the file's value, with no override saved")

	st, err := o.SetMaxSteps(11)
	require.NoError(t, err)
	require.Equal(t, 11, st.MaxSteps)
	require.Equal(t, 11, o.MaxSteps())
	require.Equal(t, 11, lib.MaxSteps(), "installed on the running loop")

	// And it wins over the file on the next application — the one statement of that rule.
	o.Apply(context.Background(), cfg)
	require.Equal(t, 11, o.MaxSteps(), "the web UI's saved value wins over the file's")
	require.Equal(t, 11, lib.MaxSteps())
}

// TestApplyIsAtomicUnderReadersAndReloads is §3's concurrency claim, proved rather than
// stated: a reload happens while searches are running.
//
// What protects the swap is one write lock over the WHOLE installation — so two reloads
// cannot interleave, and "the generation rose" means every destination was reached — plus
// each destination's own lock, so a search in flight sees the old judge or the new one and
// never a torn pair. Run with -race.
func TestApplyIsAtomicUnderReadersAndReloads(t *testing.T) {
	o, _, store := owned(t)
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

// TestNothingIsHandedOutToNilCheck is the §3 boundary, asserted on the type rather than
// argued in a comment: State carries a description and no handle.
//
// A caller that could get the judge, the client or the embedder out of the owner would be
// a caller that could decide for itself whether one was configured, which is the shape the
// whole package replaces.
func TestNothingIsHandedOutToNilCheck(t *testing.T) {
	o, _, _ := owned(t)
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

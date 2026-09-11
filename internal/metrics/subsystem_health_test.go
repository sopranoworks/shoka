package metrics

import (
	"github.com/sopranoworks/shoka/pkg/testspan"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// scrape renders the exposition text for a source + extras.
func scrape(t *testing.T, src Source, extras ...any) string {
	t.Helper()
	rec := httptest.NewRecorder()
	Handler(src, extras...).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body, err := io.ReadAll(rec.Result().Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return string(body)
}

// vecSource lets a test drive the three "no embeds" cases: nothing to embed, every
// embed failing, and the worker not running because it is disabled.
type vecSource struct {
	fakeSource
	embedded, failedEmbed, sweepAborts, sweepRuns int64
	configured                                    bool
}

func (v vecSource) VectorCounters() (enqueued, dropped, embedded, failedEmbed, failedDelete, rebuilds int64) {
	return 0, 0, v.embedded, v.failedEmbed, 0, 0
}
func (v vecSource) VectorSweepRuns() int64        { return v.sweepRuns }
func (v vecSource) VectorSweepAborts() int64      { return v.sweepAborts }
func (v vecSource) VectorEmbedSkippedGone() int64 { return 0 }
func (v vecSource) VectorConfigured() bool        { return v.configured }

func mustContain(t *testing.T, body string, lines ...string) {
	t.Helper()
	for _, want := range lines {
		if !strings.Contains(body, want) {
			t.Fatalf("metrics output missing %q\n---\n%s", want, body)
		}
	}
}

// TestVectorNoEmbedCases_AreDistinguishable pins that an operator with ONLY the
// metrics must be able to tell the three no-embed states apart.
func TestVectorNoEmbedCases_AreDistinguishable(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestVectorNoEmbedCases_AreDistinguishable")()
	t.Run("nothing to embed (running, idle, no errors)", func(t *testing.T) {
		body := scrape(t, vecSource{configured: true, embedded: 12, sweepRuns: 5})
		mustContain(t, body,
			`shoka_vector_worker_state{state="running"} 1`,
			`shoka_vector_worker_state{state="disabled"} 0`,
			`shoka_vector_embeds_total 12`,
			`shoka_subsystem_errors_total{kind="embed_failed",subsystem="vector_worker"} 0`,
			`shoka_vector_sweep_runs_total 5`,
		)
	})

	t.Run("all embeds failing (running, errors climbing)", func(t *testing.T) {
		body := scrape(t, vecSource{configured: true, embedded: 0, failedEmbed: 9, sweepAborts: 3, sweepRuns: 5})
		mustContain(t, body,
			`shoka_vector_worker_state{state="running"} 1`,
			`shoka_vector_embeds_total 0`,
			`shoka_subsystem_errors_total{kind="embed_failed",subsystem="vector_worker"} 9`,
			`shoka_subsystem_errors_total{kind="sweep_abort",subsystem="vector_worker"} 3`,
		)
	})

	t.Run("not running because disabled", func(t *testing.T) {
		body := scrape(t, vecSource{configured: false})
		mustContain(t, body,
			`shoka_vector_worker_state{state="disabled"} 1`,
			`shoka_vector_worker_state{state="running"} 0`,
		)
	})
}

// TestSubsystemHealth_GeneralFamily proves the health family is subsystem-labelled
// (not librarian-specific), emits the full enum for each subsystem, and is absent
// entirely when no health source is wired.
func TestSubsystemHealth_GeneralFamily(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSubsystemHealth_GeneralFamily")()
	body := scrape(t, fakeSource{}, fakeSubsystemHealth{kinds: map[string]string{
		"librarian":  "unreachable",
		"classifier": "disabled",
	}})
	mustContain(t, body,
		`shoka_subsystem_health{kind="unreachable",subsystem="librarian"} 1`,
		`shoka_subsystem_health{kind="ready",subsystem="librarian"} 0`,
		`shoka_subsystem_health{kind="disabled",subsystem="classifier"} 1`,
		`shoka_subsystem_health{kind="ready",subsystem="classifier"} 0`,
	)

	// No health extra ⇒ the family is simply not emitted.
	if strings.Contains(scrape(t, fakeSource{}), "shoka_subsystem_health{") {
		t.Fatal("shoka_subsystem_health must not be emitted without a health source")
	}
}

// TestMetrics_NoSecretsInLabels: the exposition must never carry an endpoint, a
// token, or any other secret — labels are names and enum kinds only.
func TestMetrics_NoSecretsInLabels(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMetrics_NoSecretsInLabels")()
	body := scrape(t, vecSource{configured: true}, fakeSubsystemHealth{kinds: map[string]string{
		"librarian": "ready",
	}})
	for _, forbidden := range []string{"http://", "https://", "base_url", "api_key", "Bearer", "sk-"} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("metrics output must not contain %q\n---\n%s", forbidden, body)
		}
	}
}

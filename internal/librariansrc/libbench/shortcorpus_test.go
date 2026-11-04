package libbench

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// A short corpus must fail, immediately, naming what it got and what it expected (the
// 2026-08-21 "zero or one hundred" directive, § 2).
//
// The failure is simulated, not provoked: these tests stand up a local HTTP server that
// answers the dataset request the way a bad day answers it, and point the loader at it.
// Nothing here reaches HuggingFace and nothing here touches the cached rows on this
// machine — re-fetching to test a fetch failure would be the one experiment that could
// destroy the fixture it is about.

// tallyWriter is a CorpusWriter that counts and discards.
type tallyWriter struct{ n int }

func (d *tallyWriter) Write(_, _ string) error { d.n++; return nil }
func (d *tallyWriter) Count() int              { return d.n }

// rowsBody renders the datasets-server envelope with n rows of the given row value.
func rowsBody(t *testing.T, n int, row any) string {
	t.Helper()
	type wrapped struct {
		Row any `json:"row"`
	}
	out := struct {
		Rows []wrapped `json:"rows"`
	}{}
	for i := 0; i < n; i++ {
		out.Rows = append(out.Rows, wrapped{Row: row})
	}
	b, err := json.Marshal(out)
	require.NoError(t, err)
	return string(b)
}

// isolate points the dataset caches at an empty temp directory and the dataset fetch at
// the given local server, so a loader under test neither reads this machine's cached
// rows, nor writes into them, nor reaches the real datasets-server.
func isolate(t *testing.T, srv *httptest.Server) *http.Client {
	t.Helper()
	t.Setenv(DatasetRootEnv, t.TempDir())
	prev := datasetsBaseURL
	datasetsBaseURL = srv.URL
	t.Cleanup(func() { datasetsBaseURL = prev })
	return srv.Client()
}

func TestQualityShortResponseIsAHardFailure(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestQualityShortResponseIsAHardFailure")()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// Four rows where ten were asked for: the shape of a dataset that moved.
		_, _ = w.Write([]byte(rowsBody(t, 4, qualityRow{Article: "a", Question: "q", Options: []string{"x"}})))
	}))
	defer srv.Close()

	_, err := writeQuality(isolate(t, srv), &tallyWriter{}, 10)
	require.Error(t, err, "a four-row QuALITY response used to build a corpus and say nothing")
	require.ErrorIs(t, err, ErrShortCorpus)
	require.Contains(t, err.Error(), "produced 4 document(s)")
	require.Contains(t, err.Error(), "defined as 10")
}

func TestLegalShortResponseIsAHardFailure(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLegalShortResponseIsAHardFailure")()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(rowsBody(t, 0, legalRow{BillTitle: "t"})))
	}))
	defer srv.Close()

	_, err := writeLegal(isolate(t, srv), &tallyWriter{}, 10)
	require.Error(t, err, "an EMPTY legalbench response used to return (0, nil)")
	require.ErrorIs(t, err, ErrShortCorpus)
	require.Contains(t, err.Error(), "produced 0 document(s)")
}

// TestDownloadFailureIsAHardFailure covers the case the two writers were explicitly
// written to swallow: the request itself does not succeed.
func TestDownloadFailureIsAHardFailure(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDownloadFailureIsAHardFailure")()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	client := isolate(t, srv)

	for _, tc := range []struct {
		name string
		call func() (int, error)
	}{
		{"quality", func() (int, error) { return writeQuality(client, &tallyWriter{}, 10) }},
		{"legalbench", func() (int, error) { return writeLegal(client, &tallyWriter{}, 10) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, err := tc.call()
			require.Error(t, err, "a failed download used to return (0, nil) and let the corpus build short")
			require.Zero(t, n)
			require.Contains(t, err.Error(), "HTTP 503")
		})
	}
}

// TestShortCacheIsAMiss pins the second, network-free route to a short corpus: a cache
// file holding fewer rows than the corpus is defined to contain. It used to be accepted
// on the sole ground of being non-empty.
func TestShortCacheIsAMiss(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestShortCacheIsAMiss")()
	dir := t.TempDir()
	short, err := json.Marshal([]mmluRow{{Question: "q", Subject: "s", Choices: []string{"a"}}})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "anatomy.json"), short, 0o644))

	_, ok := loadCache[mmluRow](dir, "anatomy", mmluPerCategory)
	require.False(t, ok, "a 1-row cache was accepted where 20 rows are the fixture")

	full := make([]mmluRow, mmluPerCategory)
	data, err := json.Marshal(full)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "astronomy.json"), data, 0o644))
	rows, ok := loadCache[mmluRow](dir, "astronomy", mmluPerCategory)
	require.True(t, ok)
	require.Len(t, rows, mmluPerCategory)
}

// TestShortCorpusNamesBothNumbers is the readability half of the rule: an error that
// says only "download failed" leaves the reader to work out how much is missing.
func TestShortCorpusNamesBothNumbers(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestShortCorpusNamesBothNumbers")()
	err := shortCorpus("mmlu", 121, 141)
	require.ErrorIs(t, err, ErrShortCorpus)
	require.True(t, strings.Contains(err.Error(), "121") && strings.Contains(err.Error(), "141"),
		"the error must name what it got and what it expected: %v", err)
}

// TestVectorConfigWithoutEmbedModelFails covers the index half of § 2: a trial that asks
// for vectors and gets none used to run on the lexical half and be recorded as though it
// had the index its config named.
func TestVectorConfigWithoutEmbedModelFails(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestVectorConfigWithoutEmbedModelFails")()
	_, err := buildTrialEnv(context.Background(), Config{Vector: true}, Cases["smoke"], StandIn{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "names no embed model")
}

// TestMMLUShortCategoryIsAHardFailure covers the third dataset. MMLU already propagated
// a failed request, but a request that SUCCEEDED with fewer rows than a category holds
// was written straight into the cache and used.
func TestMMLUShortCategoryIsAHardFailure(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMMLUShortCategoryIsAHardFailure")()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(rowsBody(t, 3, mmluRow{Question: "q", Subject: "anatomy", Choices: []string{"a", "b", "c", "d"}})))
	}))
	defer srv.Close()

	n, err := writeMMLU(isolate(t, srv), &tallyWriter{}, []string{"anatomy"})
	require.Error(t, err)
	require.ErrorIs(t, err, ErrShortCorpus)
	require.Zero(t, n)
	require.Contains(t, err.Error(), "produced 3 document(s)")
	require.Contains(t, err.Error(), "defined as 20")
}

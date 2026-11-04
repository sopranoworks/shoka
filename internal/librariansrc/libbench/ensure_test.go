package libbench

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// datasetServer answers the datasets-server /rows request for the three datasets the
// downloaded haystack is built from with exactly as many rows as were asked for, and counts
// the requests it was sent.
func datasetServer(t *testing.T, status int) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var n atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		if status != http.StatusOK {
			http.Error(w, "refused", status)
			return
		}
		length, _ := strconv.Atoi(r.URL.Query().Get("length"))
		var row any
		switch ds := r.URL.Query().Get("dataset"); {
		case strings.Contains(ds, "mmlu"):
			row = mmluRow{}
		case strings.Contains(ds, "quality"):
			row = qualityRow{}
		default:
			row = legalRow{}
		}
		_, _ = w.Write([]byte(rowsBody(t, length, row)))
	}))
	t.Cleanup(srv.Close)
	return srv, &n
}

// TestEnsureDatasetsFetchesWhatIsMissingOnceAndThenAsksForNothing pins what the live row and
// the three diagnostics now rely on in place of "could not run": a cache that is not there
// is fetched, into the dataset root and not under TMPDIR, and a cache that is there costs no
// request.
func TestEnsureDatasetsFetchesWhatIsMissingOnceAndThenAsksForNothing(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEnsureDatasetsFetchesWhatIsMissingOnceAndThenAsksForNothing")()
	root, tmp := t.TempDir(), t.TempDir()
	t.Setenv(DatasetRootEnv, root)
	t.Setenv("TMPDIR", tmp)
	srv, requests := datasetServer(t, http.StatusOK)
	prev := datasetsBaseURL
	datasetsBaseURL = srv.URL
	t.Cleanup(func() { datasetsBaseURL = prev })

	cached, _ := DatasetCached()
	require.False(t, cached, "precondition: the isolated root starts empty")

	fetched, what, err := EnsureDatasets()
	require.NoError(t, err)
	require.True(t, fetched, "a missing cache is fetched")
	require.Contains(t, what, root, "the account of the haystack names where it is")
	require.EqualValues(t, len(mmluCategories6)+2, requests.Load(), "one request per dataset: the six categories, quality, legalbench")
	cached, _ = DatasetCached()
	require.True(t, cached)
	for _, dir := range DatasetCacheDirs() {
		require.Equal(t, root, filepath.Dir(dir), "every cache directory is under the dataset root")
		ents, rerr := os.ReadDir(dir)
		require.NoError(t, rerr)
		require.NotEmpty(t, ents)
	}
	left, _ := os.ReadDir(tmp)
	require.Empty(t, left, "nothing was written under TMPDIR")

	before := requests.Load()
	fetched, _, err = EnsureDatasets()
	require.NoError(t, err)
	require.False(t, fetched, "a whole cache is not fetched again")
	require.Equal(t, before, requests.Load(), "a whole cache costs no request")
}

// TestEnsureDatasetsFailsWithTheFetchsOwnWords pins that a fetch that does not arrive is an
// error carrying where it was going and what was said, and that the cache it leaves is not
// reported whole.
func TestEnsureDatasetsFailsWithTheFetchsOwnWords(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEnsureDatasetsFailsWithTheFetchsOwnWords")()
	root := t.TempDir()
	t.Setenv(DatasetRootEnv, root)
	srv, _ := datasetServer(t, http.StatusServiceUnavailable)
	prev := datasetsBaseURL
	datasetsBaseURL = srv.URL
	t.Cleanup(func() { datasetsBaseURL = prev })

	fetched, what, err := EnsureDatasets()
	require.Error(t, err)
	require.True(t, fetched)
	require.Contains(t, err.Error(), root)
	require.Contains(t, err.Error(), "HTTP 503")
	require.Contains(t, what, "not cached")
}

// TestTheDatasetRootIsTheHomesMeasurementsAndNotTmp pins where the caches are when nothing
// moves them: under the home directory, in shoka-measurements, and never under the
// temporary directory the system clears.
func TestTheDatasetRootIsTheHomesMeasurementsAndNotTmp(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheDatasetRootIsTheHomesMeasurementsAndNotTmp")()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv(DatasetRootEnv, "")
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "scratch"))
	want := filepath.Join(home, "shoka-measurements", "datasets")
	require.Equal(t, want, DatasetRoot())
	require.Equal(t, filepath.Join(want, "shoka-mmlu-cache"), mmluCacheDir())
	require.NotEqual(t, os.TempDir(), DatasetRoot())

	t.Setenv(DatasetRootEnv, "/elsewhere")
	require.Equal(t, "/elsewhere", DatasetRoot())
}

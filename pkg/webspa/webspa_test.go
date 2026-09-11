package webspa

import (
	"github.com/sopranoworks/shoka/pkg/testspan"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"testing/fstest"
)

// sampleFS is a small SPA bundle: an index document plus one real asset.
func sampleFS() fstest.MapFS {
	return fstest.MapFS{
		"index.html": {Data: []byte("<!doctype html><title>spa</title>")},
		"app.js":     {Data: []byte("console.log('app')")},
	}
}

func get(t *testing.T, h http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// A real asset path is served verbatim, not the fallback index.
func TestHandlerServesRealAsset(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestHandlerServesRealAsset")()
	rec := get(t, Handler(sampleFS()), "/app.js")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got := rec.Body.String(); got != "console.log('app')" {
		t.Fatalf("body = %q, want the app.js asset", got)
	}
}

// The root path serves the index document.
func TestHandlerServesIndexAtRoot(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestHandlerServesIndexAtRoot")()
	rec := get(t, Handler(sampleFS()), "/")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got := rec.Body.String(); got != "<!doctype html><title>spa</title>" {
		t.Fatalf("body = %q, want index.html", got)
	}
}

// An unknown path (a client-side SPA route) falls back to the index document
// instead of 404ing, so the browser can load the app and route client-side.
func TestHandlerFallsBackToIndex(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestHandlerFallsBackToIndex")()
	rec := get(t, Handler(sampleFS()), "/o/ns/proj/123")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (SPA fallback)", rec.Code)
	}
	if got := rec.Body.String(); got != "<!doctype html><title>spa</title>" {
		t.Fatalf("body = %q, want the fallback index.html", got)
	}
}

// countingFS wraps an fs.FS and tallies every successful Open against every
// Close on the files it hands out. It is how the leak test observes the probe:
// the original Shoka/GitCote form opened the probed file and never closed it,
// which this FS would surface as opens > closes.
type countingFS struct {
	fsys   fs.FS
	mu     sync.Mutex
	opens  int
	closes int
}

func (c *countingFS) Open(name string) (fs.File, error) {
	f, err := c.fsys.Open(name)
	if err != nil {
		// A failed Open yields no handle to leak — don't count it.
		return nil, err
	}
	c.mu.Lock()
	c.opens++
	c.mu.Unlock()
	return &countingFile{File: f, c: c}, nil
}

// countingFile forwards the optional capabilities http.FileServer relies on
// (Seek for regular files, ReadDir for directories) so wrapping does not break
// serving, while recording exactly one Close per file.
type countingFile struct {
	fs.File
	c    *countingFS
	once sync.Once
}

func (f *countingFile) Close() error {
	f.once.Do(func() {
		f.c.mu.Lock()
		f.c.closes++
		f.c.mu.Unlock()
	})
	return f.File.Close()
}

func (f *countingFile) Seek(offset int64, whence int) (int64, error) {
	if s, ok := f.File.(io.Seeker); ok {
		return s.Seek(offset, whence)
	}
	return 0, fs.ErrInvalid
}

func (f *countingFile) ReadDir(n int) ([]fs.DirEntry, error) {
	if d, ok := f.File.(fs.ReadDirFile); ok {
		return d.ReadDir(n)
	}
	return nil, fs.ErrInvalid
}

// A served request must not leak the file handle opened by the existence
// probe. Serving a real asset makes the probe Open succeed — the buggy form
// left that handle open (opens > closes); the fixed form closes it (balanced).
func TestHandlerDoesNotLeakProbedHandle(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestHandlerDoesNotLeakProbedHandle")()
	cfs := &countingFS{fsys: sampleFS()}
	h := Handler(cfs)

	// Exercise every branch: real asset (probe succeeds → must close),
	// unknown route (probe fails → nothing to close), and root (no probe).
	for _, path := range []string{"/app.js", "/o/ns/proj/123", "/"} {
		if rec := get(t, h, path); rec.Code != http.StatusOK {
			t.Fatalf("GET %s: status = %d, want 200", path, rec.Code)
		}
	}

	cfs.mu.Lock()
	opens, closes := cfs.opens, cfs.closes
	cfs.mu.Unlock()

	if opens == 0 {
		t.Fatal("no files were opened; the probe never ran — test is not exercising the code")
	}
	if opens != closes {
		t.Fatalf("file-handle leak: opens = %d, closes = %d (every opened handle, including the probe, must be closed)", opens, closes)
	}
}

package ui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// anotherComesFirst lets another writer create the file when this one is about to make its
// write: after whatever the caller looked at, and before what it asks of the store is done.
type anotherComesFirst struct {
	storage.StorageService
}

func (s anotherComesFirst) first(ns, proj, path string) {
	_, _ = s.StorageService.Write(context.Background(), "other", ns, proj, path, "the other's\n", nil)
}

func (s anotherComesFirst) Write(ctx context.Context, sessionID, ns, proj, path, content string, ifMatch *string) (string, error) {
	s.first(ns, proj, path)
	return s.StorageService.Write(ctx, sessionID, ns, proj, path, content, ifMatch)
}

func (s anotherComesFirst) Create(ctx context.Context, sessionID, ns, proj, path, content string) (string, error) {
	s.first(ns, proj, path)
	return s.StorageService.Create(ctx, sessionID, ns, proj, path, content)
}

// An upload that may not overwrite does not overwrite a file that appeared while it was on its
// way: that there is none is decided where it is written.
func TestUpload_AFileThatAppearsMeanwhileIsNotOverwritten(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestUpload_AFileThatAppearsMeanwhileIsNotOverwritten")()
	_, s, dir, _ := versioningFixture(t)
	m := NewManager(anotherComesFirst{s}, mustDrafts(t, dir), nil)
	mux := http.NewServeMux()
	mux.HandleFunc(UploadRoutePrefix, m.ServeUpload)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	code, rep := put(t, srv.URL+"/upload/ns/proj/new.md", []byte("mine\n"), nil)
	got, etag, err := s.ReadFileWithETag("ns", "proj", "new.md")
	require.NoError(t, err)
	require.Equal(t, "the other's\n", got, "the file the other made was overwritten; the upload answered %d", code)
	require.Equal(t, http.StatusConflict, code)
	require.Equal(t, etag, rep.CurrentETag)
}

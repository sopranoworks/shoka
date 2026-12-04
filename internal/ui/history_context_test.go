package ui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gorilla/websocket"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

type historyContexts struct {
	storage.StorageService
	mu  sync.Mutex
	got map[string]context.Context
}

func (s *historyContexts) keep(op string, ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.got[op] = ctx
}

func (s *historyContexts) GetHistory(ctx context.Context, ns, proj, path string, limit int) ([]storage.CommitInfo, error) {
	s.keep("GetHistory", ctx)
	return s.StorageService.GetHistory(ctx, ns, proj, path, limit)
}

func (s *historyContexts) DiffVersions(ctx context.Context, ns, proj, path, from, to string) (storage.FileDiff, error) {
	s.keep("DiffVersions", ctx)
	return s.StorageService.DiffVersions(ctx, ns, proj, path, from, to)
}

type requestMark struct{}

// The history reads run under the context of the connection's request, so what ends or marks
// the request ends or marks them.
func TestWSUI_HistoryReadsRunUnderTheRequestsContext(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWSUI_HistoryReadsRunUnderTheRequestsContext")()
	_, s, dir, _ := versioningFixture(t)
	spy := &historyContexts{StorageService: s, got: map[string]context.Context{}}
	m := NewManager(spy, mustDrafts(t, dir), nil)
	ending, end := context.WithCancel(context.Background())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithCancel(context.WithValue(r.Context(), requestMark{}, "this request"))
		context.AfterFunc(ending, cancel)
		m.ServeHTTP(w, r.WithContext(ctx))
	}))
	defer server.Close()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	require.NoError(t, err)
	defer conn.Close()

	for op, ask := range map[string]struct {
		msg     MessageType
		payload string
	}{
		"GetHistory":   {MsgGetHistory, `{"namespace":"ns","projectName":"proj","path":"doc.md"}`},
		"DiffVersions": {MsgGetDiff, `{"namespace":"ns","projectName":"proj","path":"doc.md","fromHash":"0000000","toHash":"0000000"}`},
	} {
		require.NoError(t, conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"`+string(ask.msg)+`","payload":`+ask.payload+`}`)))
		_, _, err := conn.ReadMessage()
		require.NoError(t, err)
		spy.mu.Lock()
		got := spy.got[op]
		spy.mu.Unlock()
		require.NotNil(t, got, "%s was not asked", op)
		require.Equal(t, "this request", got.Value(requestMark{}), "%s runs under another context", op)
		require.NoError(t, got.Err())
	}
	end()
	spy.mu.Lock()
	defer spy.mu.Unlock()
	for op, ctx := range spy.got {
		<-ctx.Done()
		require.ErrorIs(t, ctx.Err(), context.Canceled, op)
	}
}

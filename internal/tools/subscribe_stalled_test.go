package tools

// An MCP session that subscribed and takes nothing it is sent: its handler never returns.
// Another session's writes are answered and another subscriber is told of them.

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

func TestMCPNotifications_ASubscriberThatTakesNothingHoldsUpNothingElse(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMCPNotifications_ASubscriberThatTakesNothingHoldsUpNothingElse")()
	ts := newNotifTestServer(t)
	release := make(chan struct{})
	c := mcp.NewClient(&mcp.Implementation{Name: "stalled", Version: "0"}, &mcp.ClientOptions{
		LoggingMessageHandler: func(context.Context, *mcp.LoggingMessageRequest) { <-release },
	})
	stalled, err := c.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: ts.url}, nil)
	require.NoError(t, err)
	require.NoError(t, stalled.SetLoggingLevel(context.Background(), &mcp.SetLoggingLevelParams{Level: "debug"}))
	res, err := stalled.CallTool(context.Background(), &mcp.CallToolParams{Name: "subscribe", Arguments: map[string]any{"pattern": "ns/proj/watched/"}})
	require.NoError(t, err)
	require.False(t, res.IsError)
	t.Cleanup(func() { close(release); _ = stalled.Close() })

	writer, witness := ts.connect(t, "writer"), ts.connect(t, "witness")
	witness.setLevel()
	witness.subscribe("ns/proj/watched/")
	// DERIVED: ends a run in which a write never answers.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	for i := 0; i < 200; i++ { // more than the 64 events held for a subscriber
		path := fmt.Sprintf("watched/%03d.md", i)
		res, err := writer.cs.CallTool(ctx, &mcp.CallToolParams{Name: "write_file", Arguments: map[string]any{"namespace": "ns", "project_name": "proj", "path": path, "content": "x\n"}})
		require.NoError(t, err, "write %d had no answer", i)
		require.False(t, res.IsError)
		select {
		case p := <-witness.msgs:
			require.Equal(t, path, p.Path, "the witness is told of each write")
		case <-ctx.Done():
			b, _ := json.Marshal(path)
			t.Fatalf("the witness was not told of %s", b)
		}
	}
}

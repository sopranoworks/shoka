package mcpserve

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// WatchSessionEnds makes the end of every MCP session observable: when a session's connection
// ends (the idle reap of Options.SessionTimeout, a client's DELETE, a transport failure) one
// INFO line, "mcp session ended", is written with the session id and how long it had been
// since the session's last request.
//
// It exists because the idle reap announced nothing: the SDK closes a session from a timer
// and writes no line, so a server that reaped (or failed to reap) sessions left no trace and
// the only way to see it was to wait out the timeout and ask for the id again. Call it once
// per server, before the handlers are built from it.
//
// waits: own, the one session each of its goroutines watches.
func WatchSessionEnds(server *mcp.Server, logger *slog.Logger) {
	if logger == nil {
		return
	}
	// lock-scope: store, memory
	var mu sync.Mutex
	last := map[*mcp.ServerSession]time.Time{}
	server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if ss, ok := req.GetSession().(*mcp.ServerSession); ok && ss != nil {
				mu.Lock()
				_, seen := last[ss]
				last[ss] = time.Now()
				mu.Unlock()
				if !seen {
					// pass: none, waits for one session to end
					go func() {
						_ = ss.Wait()
						mu.Lock()
						at := last[ss]
						delete(last, ss)
						mu.Unlock()
						logger.Info("mcp session ended", "session", ss.ID(), "idle", time.Since(at).Round(time.Millisecond).String())
					}()
				}
				res, err := next(ctx, method, req)
				mu.Lock()
				if _, still := last[ss]; still {
					last[ss] = time.Now() // the request has ended: the idle clock runs from here
				}
				mu.Unlock()
				return res, err
			}
			return next(ctx, method, req)
		}
	})
}

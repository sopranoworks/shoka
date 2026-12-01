//go:build devtool

// Command driver is what runs INSIDE the throwaway network of tests/docker_path_test.go, where
// the host cannot reach the server (no port is published). It does the three things the test
// cannot do from outside:
//
//	driver seed <dir>              create the projects the CLI will work in, in a volume
//	driver mint <web-url> <scope>  what the Settings page's "Generate token" does: one
//	                               OAUTH_ISSUE_SELF message on /ws/ui; prints the token, or
//	                               prints the server's refusal and exits 1
//	driver wait <host:port>        exit 0 when something accepts a connection there
//
// WHERE THE WAITS COME FROM.
//
// DERIVED — the dial in wait is one probe of a port on the run's own Docker network, a local
// bridge hop that completes in well under a millisecond or is refused at once; two seconds is a
// bound on one probe, and the caller (tests/docker_path_test.go) repeats it up to its own
// derived start deadline.
//
// DERIVED — the read bound in mint is one round trip of OAUTH_ISSUE_SELF on that network; the
// slowest round trip measured on this machine is 35.363ms (2026-09-11, 51 trips,
// tests/cli_connect_test.go), so thirty seconds is a hang bound a slow server cannot reach.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/gorilla/websocket"

	"github.com/sopranoworks/shoka/internal/identity"
	"github.com/sopranoworks/shoka/internal/storage"
)

func main() {
	if len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, "usage: driver seed <dir> | mint <web-url> <scope> | wait <host:port>")
		os.Exit(2)
	}
	switch os.Args[1] {
	case "seed":
		s, err := storage.NewFSGitStorageWithOptions(os.Args[2], storage.Options{
			Identity: identity.Defaults{UserName: "Test Operator", UserEmail: "op@example.test", AgentName: "shoka-agent"},
		})
		must(err)
		must(s.CreateProject("docs", "notes"))
		must(s.CreateProject("other", "vault"))
		must(s.Close())
	case "wait":
		c, err := net.DialTimeout("tcp", os.Args[2], 2*time.Second)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		c.Close()
	case "mint":
		if len(os.Args) != 4 {
			os.Exit(2)
		}
		mint(os.Args[2], os.Args[3])
	default:
		os.Exit(2)
	}
}

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func mint(webURL, scope string) {
	u := "ws://" + strings.TrimPrefix(webURL, "http://") + "/ws/ui"
	if tok := os.Getenv("SHOKA_WEB_TOKEN"); tok != "" {
		u += "?token=" + tok
	}
	conn, resp, err := websocket.DefaultDialer.Dial(u, http.Header{"Origin": {"http://" + strings.TrimPrefix(webURL, "http://")}})
	if err != nil && resp != nil {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		err = fmt.Errorf("%w: HTTP %d: %s", err, resp.StatusCode, strings.TrimSpace(string(b)))
	}
	must(err)
	defer conn.Close()
	msg, _ := json.Marshal(map[string]any{"type": "OAUTH_ISSUE_SELF", "payload": map[string]any{"validity_seconds": 3600, "scope": scope}})
	must(conn.WriteMessage(websocket.TextMessage, msg))
	_ = conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	for {
		_, raw, err := conn.ReadMessage()
		must(err)
		var f struct {
			Type    string `json:"type"`
			Payload struct {
				AccessToken string `json:"access_token"`
				Message     string `json:"message"`
			} `json:"payload"`
		}
		if json.Unmarshal(raw, &f) != nil {
			continue
		}
		switch f.Type {
		case "OAUTH_ISSUE_SELF":
			fmt.Println(f.Payload.AccessToken)
			return
		case "OAUTH_DENIED", "ERROR":
			fmt.Println(f.Payload.Message)
			os.Exit(1)
		}
	}
}

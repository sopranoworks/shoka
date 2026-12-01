// Command shoka-cli is the Shoka maintenance CLI for humans and agents (B-46b
// foundation). It is a SEPARATE binary from the server (cmd/shoka) — deliberately
// so: a same-named/different-behaviour binary risks accidentally starting the
// server, so the maintenance tool is kept distinct. Building or running shoka-cli
// never starts a server.
//
// shoka-cli is a THIN MCP client: it connects to a Shoka MCP endpoint with a
// Bearer token from the local client config and calls tools. It carries NO
// Shoka-specific judgement — all ingest/format/catalog logic lives in the
// server-side tools; the client only invokes them.
//
// Subcommands:
//
//	shoka-cli auth      Store the display-once access token into the client config.
//	shoka-cli projects  Connect with the stored token and list projects (a
//	                    read-only credential check / smoke test).
//	shoka-cli file      Byte-faithful upload of local files and directories (file add).
//	shoka-cli skill     apt-model skill distribution: update/install/upgrade/
//	                    outdated. git + filesystem only; no connection, no data
//	                    path.
//	shoka-cli workspace set  Write the per-working-dir workspace JSON (the agent
//	                    assignment: namespace/project) — the single write point.
//	shoka-cli init      Orchestrator: run config-setup + skill install + workspace
//	                    set by composing the per-phase subcommands (git init-like).
//
// The subcommand surface is small, so it stays on the repo's stdlib `flag`
// convention (cmd/shoka uses it too) with hand-rolled dispatch — no
// subcommand-library dependency until the tree is deep enough to actually need
// one.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/sopranoworks/shoka/internal/version"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(stderr, "shoka-cli: "+err.Error())
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		usage(stderr)
		return errors.New("a subcommand is required")
	}
	switch args[0] {
	case "auth":
		return cmdAuth(args[1:])
	case "projects":
		return cmdProjects(args[1:])
	case "file":
		return cmdFile(args[1:])
	case "skill":
		return cmdSkill(args[1:])
	case "workspace":
		return cmdWorkspace(args[1:])
	case "init":
		return cmdInit(args[1:])
	case "version", "-v", "--version":
		fmt.Fprintln(stdout, "shoka-cli "+version.Version)
		return nil
	case "help", "-h", "--help":
		return helpCmd(args[1:])
	default:
		usage(stderr)
		return fmt.Errorf("unknown subcommand %q", args[0])
	}
}

// usage prints the overview: the commands and the text they share. Each command's own
// usage, with examples, is usage.go's.
func usage(w io.Writer) {
	fmt.Fprint(w, overviewText())
}

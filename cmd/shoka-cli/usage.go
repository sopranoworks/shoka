package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/sopranoworks/shoka/internal/version"
)

// THE USAGE TEXT IS A CONTRACT, AND A TEST RUNS IT (directives/2026-12-01-cli-prints-text-not-json.md §1a).
//
// Each command has one usage text, here, written so a reader who has seen nothing else can run
// the command: what each argument is and the form it takes, how the namespace and project are
// decided (stated once, in the order the code applies it, under `shoka-cli help`), what a
// conflict does, and examples. An example is a line `  $ shoka-cli …` followed by what it
// printed, copied from a run. usage_examples_test.go starts a Shoka server, runs every example
// of every command in the order they are listed in commandOrder, and fails if one does not
// print what the text says - so an example cannot describe what the code no longer does.
//
// Where the text names a value that differs per machine (the server's address, the user's
// config directory) it uses the placeholder the test substitutes: http://localhost:8081/mcp
// and /home/me/.config.

// commandOrder is the order `help` lists the commands and the example test runs them in. An
// example may depend on the ones before it (auth first; file add after it).
var commandOrder = []string{
	"auth", "projects", "file add",
	"skill update", "skill install", "skill list", "skill outdated", "skill upgrade", "skill make-current", "skill prune",
	"workspace set", "init", "version",
}

// commandSummary is the one line `help` gives each command.
var commandSummary = map[string]string{
	"auth":               "store the access token and the server's address for an environment",
	"projects":           "list the projects the stored token can see",
	"file add":           "upload local files or directories into a project, byte for byte",
	"skill update":       "fetch the skills repository into the local cache (the one network step)",
	"skill install":      "copy cached skills into this directory's agent convention directory",
	"skill list":         "list the cached skills and whether each is installed",
	"skill outdated":     "list installed skills whose content differs from the cache",
	"skill upgrade":      "re-copy installed skills whose cached content differs",
	"skill make-current": "update the cache, upgrade installed skills and prune removed ones, in one step",
	"skill prune":        "remove installed skills that were deleted upstream",
	"workspace set":      "write which namespace/project this working directory is responsible for",
	"init":               "run auth, skill update + install and workspace set in one go",
	"version":            "print the shoka-cli version",
}

// commonText is stated once and every command that needs it points here.
const commonText = `HOW A COMMAND FINDS ITS SERVER
  --env NAME selects an environment (default: "default"): the file
  <user-config-dir>/shoka/NAME/config.yaml, mode 0600, which "shoka-cli auth" writes. It holds
  the server's endpoint, the access token and, optionally, a default namespace and project.
  A command that talks to the server (projects, file add) reads it; a missing token is an
  error that says to run "shoka-cli auth". The endpoint is a complete URL:
  http://host:port/mcp for a listener reached directly, https://host/mcp behind a TLS proxy.
  "host:port" alone is refused.

HOW THE TARGET NAMESPACE AND PROJECT ARE DECIDED (file add)
  The code applies these in this order, per destination:
    1. A destination that begins with "/" is /NAMESPACE/PROJECT/PATH and names both itself.
       --namespace and --project are not needed; if given they must equal what it names, or
       the command fails with "conflicting namespace/project" before anything is sent.
    2. Otherwise the destination is a path inside a project. The namespace is --namespace if
       given, else the config's default namespace; the project is --project if given, else the
       config's default project. Each is decided separately.
    3. If either is still unknown the command fails and says so. There is no built-in default.
  The config's defaults are set with "shoka-cli auth --default-namespace NS --default-project PROJ".

OUTPUT
  Plain text on stdout: a list is one item per line, a record is "label value" lines, a
  section with nothing in it prints nothing. Errors go to stderr as "shoka-cli: MESSAGE" and
  the exit status is 1. There is no JSON mode.
`

// usageTexts holds each command's text. %VERSION% is replaced with the running version.
var usageTexts = map[string]string{
	"auth": `shoka-cli auth — store the access token and the server's address for an environment

Usage:
  shoka-cli auth [--env NAME] [--endpoint URL] [--token-file PATH]
                 [--default-namespace NS] [--default-project PROJ]

  --env NAME               the environment to write (default "default").
  --endpoint URL           the server's MCP endpoint, a complete URL such as
                           http://localhost:8081/mcp. Kept from the existing config if omitted;
                           required the first time.
  --token-file PATH        read the token from this file. Without it the token is read from
                           stdin (never from the command line, which would put it in your shell
                           history). The token is the one the server's web UI shows once.
  --default-namespace NS   the namespace a relative file add destination falls back to.
  --default-project PROJ   the project it falls back to. Both are kept from the existing
                           config if omitted, so "auth --env NAME" alone refreshes just the token.

Writes <user-config-dir>/shoka/NAME/config.yaml (file 0600, directory 0700) and prints one
line saying where. It does not contact the server.

Examples:
  $ shoka-cli auth --endpoint http://localhost:8081/mcp --default-namespace acme --default-project handbook --token-file token.txt
  stored token for environment "default" at /home/me/.config/shoka/default/config.yaml
  $ shoka-cli auth --endpoint localhost:8081 --token-file token.txt
  shoka-cli: the endpoint "localhost:8081" has no http:// or https:// in front of it; write it as http://host:port/mcp (or https://...)
`,

	"projects": `shoka-cli projects — list the projects the stored token can see

Usage:
  shoka-cli projects [--env NAME]

  --env NAME   the environment whose endpoint and token to use (default "default").

Connects with the stored token and prints one namespace/project per line, in the server's
order; nothing when the token sees none. It is also the quickest check that the token works.

Examples:
  $ shoka-cli projects
  acme/handbook
  acme/runbooks
  labs/notes
`,

	"file add": `shoka-cli file add — upload local files or directories into a project, byte for byte

Usage:
  shoka-cli file add [--env NAME] [--namespace NS] [--project PROJ] [--overwrite] LOCAL-FILE DEST
  shoka-cli file add [--env NAME] [--namespace NS] [--project PROJ] [--overwrite] LOCAL-DIR DEST-DIR
  shoka-cli file add [--env NAME] [--namespace NS] [--project PROJ] [--overwrite] LOCAL... DEST-DIR

  LOCAL-FILE   a file on this machine. The server accepts .md, .markdown, .json, .yaml and .yml
               and refuses anything else (the file is then not added and the exit status is 1).
  DEST         where that one file goes. Either an absolute /NAMESPACE/PROJECT/PATH, or a PATH
               inside a project (notes/a.md) whose namespace and project are decided as described
               under "shoka-cli help": --namespace/--project, else the config's defaults.
  LOCAL-DIR    a directory: every regular file in its tree is added at the same relative path under
               DEST-DIR (symbolic links to files are followed; other special files are skipped).
  DEST-DIR     a directory in a project: /NAMESPACE/PROJECT[/DIR], or a relative DIR inside a
               project, "." being the project's root. It is created if it does not exist. A plain
               file is added at DEST-DIR/<its name>.
  LOCAL...     with more than two arguments the last is DEST-DIR and every other argument is a file
               or a directory, added as above.
  --overwrite  replace a file that already exists at the destination. Without it an existing file is
               refused ("a file already exists at that path; pass --overwrite to replace it") and
               nothing is changed. A directory destination does not remove anything: files already
               in DEST-DIR that you are not adding stay.
  --env, --namespace, --project   see "shoka-cli help".

Files are sent one at a time, one commit each, over the server's upload route (not the MCP request,
so the 4 MiB MCP limit does not apply). A file that fails does not stop the rest; each failure is
reported on stderr and the exit status is 1 if any file was not added. Each file that went in prints
one line: "added" or, when --overwrite replaced one, "replaced", then NAMESPACE/PROJECT/PATH and its
size.

Examples:
  $ shoka-cli file add notes.md /acme/handbook/inbox/notes.md
  added acme/handbook/inbox/notes.md (1,204 bytes)
  $ shoka-cli file add notes.md /acme/handbook/inbox/notes.md
  not added: notes.md -> acme/handbook/inbox/notes.md: a file already exists at that path; pass --overwrite to replace it
  shoka-cli: the file was not added
  $ shoka-cli file add --overwrite notes.md /acme/handbook/inbox/notes.md
  replaced acme/handbook/inbox/notes.md (1,204 bytes)
  $ shoka-cli file add notes.md reference/notes.md
  added acme/handbook/reference/notes.md (1,204 bytes)
  $ shoka-cli file add --project runbooks notes.md reference/notes.md
  added acme/runbooks/reference/notes.md (1,204 bytes)
  $ shoka-cli file add drafts weekly
  added acme/handbook/weekly/a.md (3 bytes)
  added acme/handbook/weekly/sub/b.md (4 bytes)
  $ shoka-cli file add notes.md drafts/a.md /labs/notes/inbox
  added labs/notes/inbox/notes.md (1,204 bytes)
  added labs/notes/inbox/a.md (3 bytes)
  $ shoka-cli file add --namespace labs notes.md /acme/handbook/x.md
  shoka-cli: conflicting namespace: absolute destination names "acme" but --namespace is "labs"
`,

	"skill update": `shoka-cli skill update — fetch the skills repository into the local cache

Usage:
  shoka-cli skill update [--repo URL-OR-PATH] [--ref REF]

  --repo URL-OR-PATH   the git repository whose skills/ directory is the skill set: a URL or a local
                       path. Default: Shoka's own public repository.
  --ref REF            the branch or tag to fetch. Default: the repository's default branch.

The one network step of the skill commands; the others work from the cache this fills
(<user-cache-dir>/shoka/skills, one directory per source repository). Prints one line per skill
that changed, "added NAME", "updated NAME" or "removed NAME"; when nothing changed, one line saying
so.

Examples:
  $ shoka-cli skill update --repo ./skills-repo
  added demo-skill
  $ shoka-cli skill update --repo ./skills-repo
  skills up to date (1 cached)
`,

	"skill install": `shoka-cli skill install — copy cached skills into this directory's agent convention directory

Usage:
  shoka-cli skill install [--repo URL-OR-PATH] [--runtime claude|gemini] [--global] [NAME...]

  NAME...             the skills to install. With none, every skill in the cache is installed.
  --repo URL-OR-PATH  which source's cache to install from (default: Shoka's own repository's).
  --runtime RUNTIME   claude (default) installs under .claude/skills, gemini under .gemini/skills.
  --global            install under the user's home (~/.claude/skills) instead of this directory.

Works offline, from the cache; run "skill update" first. Installing never writes the workspace
assignment. Prints one "installed NAME -> DIRECTORY" line per skill.

Examples:
  $ shoka-cli skill install --repo ./skills-repo
  installed demo-skill -> .claude/skills/demo-skill
`,

	"skill list": `shoka-cli skill list — list the cached skills and whether each is installed

Usage:
  shoka-cli skill list [--repo URL-OR-PATH] [--runtime claude|gemini] [--global]

Flags are as for "skill install". Prints one "NAME installed" or "NAME not installed" line per
cached skill. With an empty cache it prints nothing on stdout and says on stderr to run "skill update".

Examples:
  $ shoka-cli skill list --repo ./skills-repo
  demo-skill installed
`,

	"skill outdated": `shoka-cli skill outdated — list installed skills whose content differs from the cache

Usage:
  shoka-cli skill outdated [--repo URL-OR-PATH] [--runtime claude|gemini] [--global]

Flags are as for "skill install". Prints the name of each installed skill that differs from the
cache, one per line; prints nothing when none does. It changes nothing.

Examples:
  $ shoka-cli skill outdated --repo ./skills-repo
`,

	"skill upgrade": `shoka-cli skill upgrade — re-copy installed skills whose cached content differs

Usage:
  shoka-cli skill upgrade [--repo URL-OR-PATH] [--runtime claude|gemini] [--global]

Flags are as for "skill install". Offline. Prints one "upgraded NAME -> DIRECTORY" line per skill it
re-copied; nothing when every installed skill already matches the cache.

Examples:
  $ shoka-cli skill upgrade --repo ./skills-repo
`,

	"skill make-current": `shoka-cli skill make-current — update the cache, upgrade and prune in one step

Usage:
  shoka-cli skill make-current [--repo URL-OR-PATH] [--ref REF] [--force] [--runtime claude|gemini] [--global]

  --force   fetch even if the cached commit already matches the remote. Without it a remote that has
            not moved is not fetched again.

Runs "skill update", "skill upgrade" and "skill prune" in that order. Prints one line per change
("added", "updated", "removed" for the cache; "upgraded", "pruned" for the installed skills) or, when
there was none, "skills already current".

Examples:
  $ shoka-cli skill make-current --repo ./skills-repo
  skills already current
`,

	"skill prune": `shoka-cli skill prune — remove installed skills that were deleted upstream

Usage:
  shoka-cli skill prune [--repo URL-OR-PATH] [--runtime claude|gemini] [--global]

Removes an installed skill that is no longer in the cache and that Shoka itself installed (it carries
Shoka's signature); a skill you wrote yourself is never touched. Run "skill update" first so the
cache reflects the source. Prints one "pruned NAME" line each; nothing when there is nothing to prune.

Examples:
  $ shoka-cli skill prune --repo ./skills-repo
`,

	"workspace set": `shoka-cli workspace set — write which namespace/project this working directory is responsible for

Usage:
  shoka-cli workspace set --namespace NS --project PROJ [--environment E]
                          [--runtime claude|gemini] [--global] [--force]

  --namespace NS     the namespace this directory is responsible for (required).
  --project PROJ     the project (required).
  --environment E    the connection environment (an --env name) this assignment uses. Optional.
  --runtime RUNTIME  claude (default) writes .claude/shoka-workspace.json, gemini .gemini/….
  --global           write under the user's home instead of this directory.
  --force            replace an existing assignment. Without it an existing one is an error and is
                     left as it is.

It writes only the assignment, never the connection or skill files. Prints "wrote PATH" (or "updated
PATH" with --force over an existing one), then the assignment as "namespace", "project" and, if set,
"environment" lines; an update adds the same lines prefixed "was " for what it replaced.

Examples:
  $ shoka-cli workspace set --namespace acme --project handbook
  wrote .claude/shoka-workspace.json
  namespace acme
  project handbook
  $ shoka-cli workspace set --namespace acme --project runbooks
  shoka-cli: workspace JSON already exists at .claude/shoka-workspace.json; pass --force to overwrite it
  $ shoka-cli workspace set --force --namespace acme --project runbooks
  updated .claude/shoka-workspace.json
  namespace acme
  project runbooks
  was namespace acme
  was project handbook
`,

	"init": `shoka-cli init — run auth, skill update + install and workspace set in one go

Usage:
  shoka-cli init [--no-setup-config] [--no-install-skill] [--reconfigure]
                 [--env NAME] [--endpoint URL] [--token-file PATH]
                 [--repo URL-OR-PATH] [--ref REF] [--skill NAME ...]
                 --namespace NS --project PROJ [--environment E]
                 [--runtime claude|gemini] [--global]

Three phases, each the same as the command of that name and taking the same flags: "auth" (--env,
--endpoint, --token-file), "skill update" + "skill install" (--repo, --ref, --skill NAME for just those
skills, default every skill), and "workspace set" (--namespace, --project, --environment, --runtime,
--global). A phase whose result already exists is left alone and one line says so; --reconfigure
redoes it. --no-setup-config and --no-install-skill leave a phase out. Each phase prints what its own
command prints.

Examples:
  $ shoka-cli init --no-install-skill --runtime gemini --namespace acme --project handbook
  connection already configured for environment "default"; kept (--reconfigure to redo)
  wrote .gemini/shoka-workspace.json
  namespace acme
  project handbook
`,

	"version": `shoka-cli version — print the shoka-cli version

Usage:
  shoka-cli version

Prints "shoka-cli VERSION". "-v" and "--version" do the same.

Examples:
  $ shoka-cli version
  shoka-cli %VERSION%
`,
}

// usageFor is the text for one command, with the running version substituted.
func usageFor(cmd string) (string, bool) {
	t, ok := usageTexts[cmd]
	if !ok {
		return "", false
	}
	return strings.ReplaceAll(t, "%VERSION%", version.Version), true
}

// overviewText is `shoka-cli help` with no argument: the commands, then the text every command
// shares.
func overviewText() string {
	var b strings.Builder
	b.WriteString("shoka-cli — Shoka maintenance CLI (a thin MCP client)\n\nCommands (\"shoka-cli help COMMAND\" or \"shoka-cli COMMAND -h\" for one's full usage and examples):\n")
	width := 0
	for _, c := range commandOrder {
		if len(c) > width {
			width = len(c)
		}
	}
	for _, c := range commandOrder {
		fmt.Fprintf(&b, "  shoka-cli %-*s  %s\n", width, c, commandSummary[c])
	}
	b.WriteString("\n" + commonText)
	return b.String()
}

// helpCmd is `shoka-cli help [COMMAND...]`.
func helpCmd(args []string) error {
	if len(args) == 0 {
		fmt.Fprint(stdout, overviewText())
		return nil
	}
	name := strings.Join(args, " ")
	if t, ok := usageFor(name); ok {
		fmt.Fprint(stdout, t)
		return nil
	}
	// "skill" or "file" alone: list its members.
	var members []string
	for _, c := range commandOrder {
		if strings.HasPrefix(c, name+" ") {
			members = append(members, c)
		}
	}
	if len(members) > 0 {
		sort.Strings(members)
		for _, m := range members {
			fmt.Fprintf(stdout, "shoka-cli %s\n", m)
		}
		return nil
	}
	return fmt.Errorf("no such command %q; \"shoka-cli help\" lists them", name)
}

// flagSetFor makes a command's FlagSet whose -h/--help prints that command's usage text (on
// stdout, exit 0) instead of the flag package's default dump.
func flagSetFor(cmd string) *flag.FlagSet {
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {
		if t, ok := usageFor(cmd); ok {
			fmt.Fprint(stdout, t)
		}
	}
	return fs
}

// isHelp reports whether a Parse error is a request for the usage text (already printed).
func isHelp(err error) bool { return errors.Is(err, flag.ErrHelp) }

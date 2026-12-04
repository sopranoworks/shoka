# Shoka Operations

How to run, configure, and maintain Shoka. For the design see
[`docs/ARCHITECTURE.md`](ARCHITECTURE.md); for the wire interface see
[`docs/contracts/mcp-v1.md`](contracts/mcp-v1.md).

## Installation

Shoka ships in three channels. For a Linux server the `.deb` is the recommended
path; `fuigo` builds the server from source anywhere a Go toolchain does, and
`go install` installs `shoka-cli`; Homebrew is a planned
convenience for macOS. Building from source is covered under [*Running*](#running)
below and in the README *Quick start*.

### Supported platforms

The `.deb` targets the **currently-supported (in-standard-support) Debian and
Ubuntu releases**, on **amd64** and **arm64**:

| Distro | Release | Standard support until |
|--------|---------|------------------------|
| Ubuntu | 24.04 LTS (noble) | 2029-04 |
| Ubuntu | 22.04 LTS (jammy) | 2027-04 |
| Debian | 13 (trixie) — current stable | ~2028 (then LTS) |
| Debian | 12 (bookworm) — oldstable | 2026-07-11 (then LTS-only) |

Each row above was verified by installing the rc1 `.deb` in a clean container of
that release (`apt install ./shoka_*.deb` → clean install, the `shoka` account
created, the binary runs, and `systemd-analyze verify` of the unit passes).
Debian/Ubuntu **derivatives** (Linux Mint, Raspberry Pi OS on arm64, etc.) that
track these bases are expected to work but are not individually tested.

Requirements and notes:

- **systemd** is required — the package ships a unit to
  `/lib/systemd/system/shoka.service` and its maintainer scripts drive the service
  with `systemctl`.
- **`adduser`** is required and is **declared as a package dependency**, so
  `sudo apt install ./shoka_*.deb` pulls it in automatically. (Minimal bases such
  as the Ubuntu 24.04 cloud/container image omit `adduser`; installing via `apt`
  resolves it. A bare `sudo dpkg -i` does **not** resolve dependencies — use `apt`,
  or follow it with `sudo apt-get -f install`.)
- The binaries are **statically linked** (`CGO_ENABLED=0`, no libc dependency), so
  the **build host / CI runner OS does not constrain where they run** — a `.deb`
  built on Ubuntu does not require Ubuntu, and "built on ubuntu-24.04 ⇒ needs
  ubuntu-24.04" is a misconception.
- **Current releases only.** End-of-standard-support releases — e.g. **Ubuntu
  20.04** (focal, standard support ended 2025-04, now ESM-only) and **Debian 11**
  (bullseye, LTS-only since 2024-08) — are **outside the supported matrix**, even
  though a static binary may still run there.
- **macOS** is not served by the `.deb`; it is a separate, manual install using the
  launchd plist template (see [*Running as a
  service*](#running-as-a-service-systemd--launchd)).

### Debian / Ubuntu package (`.deb`) — recommended for Linux servers

Each tagged release publishes a `.deb` per architecture (`amd64`, `arm64`) on the
[GitHub Releases](https://github.com/sopranoworks/shoka/releases) page. Download the
one for your architecture and install it:

```sh
sudo apt install ./shoka_<version>_<arch>.deb
# or: sudo dpkg -i ./shoka_<version>_<arch>.deb && sudo apt-get -f install
```

`<version>`/`<arch>` are placeholders — substitute the actual release, e.g.
`shoka_1.2.3_amd64.deb`.

The package installs:

| Path | What |
|------|------|
| `/usr/bin/shoka` | the server binary |
| `/usr/bin/shoka-cli` | the maintenance CLI |
| `/etc/shoka/shoka.yaml` | config **conffile** — your edits survive package upgrades |
| `/lib/systemd/system/shoka.service` | the systemd unit (`ExecStart=/usr/bin/shoka`, `TimeoutStopSec=45`) |
| `/var/lib/shoka` | data dir (project repos), owned `shoka:shoka`, mode `0750` |

Installation creates a dedicated `shoka` system user/group (owning
`/var/lib/shoka`) and does **not** start the service. Edit the config, then enable
and start it:

```sh
sudoedit /etc/shoka/shoka.yaml       # set listen ports, base_dir, etc.
sudo systemctl enable --now shoka    # start now + on boot
systemctl status shoka
journalctl -u shoka -f               # logs: Shoka -> stderr -> journald
```

The shipped config defaults to the web UI on `:8080`, the plain MCP transport on
`:8081`, logs to journald (`output: stderr`), and `base_dir: /var/lib/shoka`. Tune
it like any other `shoka.yaml` — see the
[*Configuration reference*](#configuration-reference) — and validate edits before
restart with `shoka --config-check --config /etc/shoka/shoka.yaml`.

**Removing.** `sudo apt remove shoka` stops and disables the service but **keeps**
`/var/lib/shoka` (your repositories) and the `shoka` account. `sudo apt purge shoka`
additionally deletes `/var/lib/shoka` and removes the account — irreversible, so
back up `base_dir` first if you mean to keep the repos.

> **Package path vs manual path.** The `.deb` places the binary at `/usr/bin/shoka`
> (Debian policy for package-managed binaries) and its unit's `ExecStart` points
> there. The manual-install templates under
> [*Running as a service*](#running-as-a-service-systemd--launchd) instead use
> `/usr/local/bin/shoka`. Use one or the other — don't pair a package-installed
> binary with a hand-placed unit (or vice versa) whose `ExecStart` names the other
> path.

### `fuigo` and `go install` — any platform with a Go toolchain

The server embeds a compiled web frontend that the published module does not
carry, so plain `go install` of `cmd/shoka` fails (`pattern dist: no matching
files found`). Install it with `fuigo`, which builds the frontend first, and the
`shoka-cli` maintenance CLI, which embeds nothing, with `go install`:

```sh
go install github.com/sopranoworks/fuigo/cmd/fuigo@latest
fuigo github.com/sopranoworks/shoka/cmd/shoka@latest
go install github.com/sopranoworks/shoka/cmd/shoka-cli@latest
```

The binaries land in `~/go/bin` (more precisely `$(go env GOBIN)`, default
`~/go/bin`; ensure it is on your `PATH`). `@latest` resolves to the newest tagged
release; pin an exact release with `@vX.Y.Z` for reproducibility.

A Shoka installed this way is **user-scoped**: there is no system service, config, or
data dir unless you create them. Run it with an explicit config —
`shoka --config /path/to/shoka.yaml` — and point `storage.base_dir` wherever you
want the repos. To run it as a managed service, either use the `.deb` (above) or
follow the manual [*Running as a service*](#running-as-a-service-systemd--launchd)
templates (which expect the binary at `/usr/local/bin/shoka`).

### Homebrew (macOS) — planned

A Homebrew source formula (`brew install shoka` plus a `brew services` block for
launchd) is **planned** as a convenience for macOS, which is a weak host for a
long-running server. **No formula is published yet.** On macOS today, install with
`fuigo` (above) or build from source, and manage the process with the launchd
template in [*Running as a service*](#running-as-a-service-systemd--launchd).

### Agent skills (`shoka-cli skill`)

Shoka's agent skills are required tooling for an agent using Shoka and are
installed as a **set** (not by name); they are **not** shipped in the `.deb` —
they are fetched at runtime from the project's own public repo with the
maintenance CLI, in **one step**:

```sh
shoka-cli skill update     # sync the skill set (default source: the project repo)
shoka-cli skill install     # install the WHOLE set -> .claude/skills/<name>/ (or --runtime gemini, --global)
```

Output is one line per change: `added <name>` / `updated <name>` / `removed <name>` from `update`,
`installed <name> -> .claude/skills/<name>` from `install`.

(`shoka-cli init` does the same skill step as part of first-time setup.) No skill
names are needed — `skill install` with no name installs every skill in the synced
set; `skill install <name>` and `skill list` exist for targeted/visibility use.
`skill update` defaults to `github.com/sopranoworks/shoka` (its `skills/` subtree)
— pass `--repo <url-or-path>` to override; it fetches only the `skills/` subtree,
not the whole repository. See [`docs/agents/README.md`](agents/README.md) for the
agent-facing detail.

### Pointing `shoka-cli` at a listener (`shoka-cli auth`)

`shoka-cli auth --endpoint URL` stores, per environment, the URL of one MCP listener and the
token that listener accepts (read from `--token-file` or stdin, never the command line). The
endpoint is a complete URL: **`http://` or `https://`, then host and port, then `/mcp`**
(`http://192.168.1.35:8081/mcp`, `https://shoka.example.org/mcp`). `192.168.1.35:8081` with no
scheme is refused by `auth`, and by every command that reads a config that already holds one;
before 2026-12-01 it was handed to the MCP client as it was and surfaced as
`connection closed: calling "initialize": client is closing: EOF` (or `: parse ...`). The
scheme is the one the listener is reached with: Shoka terminates no TLS, so a listener behind a
TLS-terminating proxy is reached at the proxy's `https://` address, and one reached directly is
`http://`.

| Listener | Endpoint | Token |
|---|---|---|
| plain, `bearer_auth: true` | `http://<host>:<plain port>/mcp` | a token listed in `server.auth.tokens` |
| plain, `bearer_auth: false` | the same | any value (the listener ignores it; `auth` still wants one) |
| OAuth, reached directly | `http://<host>:<oauth port>/mcp` | an access token minted in the Web UI (token-to-self), unexpired and unrevoked |
| OAuth, behind a TLS proxy | the proxy's `https://<public host>/mcp` | the same kind of token |

An OAuth access token is a finite credential: the CLI stores the one access token it was given
and does not refresh it, so when it expires `shoka-cli` says the server answered HTTP 401 and
rejected the token, and a new one is minted and stored with `shoka-cli auth`. A rejected token,
a wrong path and a wrong scheme each come back as a message that says which, with the server's
HTTP status and `WWW-Authenticate` challenge when it sent one. `tests/cli_connect_test.go` runs
the built CLI against a built server on a plain-bearer listener, an OAuth listener reached
directly, and an OAuth listener behind a forwarding proxy.

### Uploading files (`shoka-cli file add`)

`shoka-cli file add` puts local files into a project, byte for byte:

```sh
shoka-cli file add notes.md /acme/handbook/inbox/notes.md              # one file; the destination is its full address
shoka-cli file add notes.md /acme/handbook/inbox/                      # a destination ending in "/" is a directory: the file keeps its name
shoka-cli file add ./docs /acme/handbook/imported                      # a directory: its tree, same relative paths under the destination
shoka-cli file add a.md b.yaml /acme/handbook/inbox                    # several files, each under its own name in the destination directory
shoka-cli file add --overwrite notes.md /acme/handbook/inbox/notes.md  # replace a file that is already there
```

The destination is always `/<namespace>/<project>/<path>`; `shoka-cli projects` lists the
`namespace/project` pairs a token can see. What `<path>` is depends on what is added, by one
rule: for one local file it is the file's path in the project (ending in `/` it is a directory
and the file goes in it under its own name); for a directory, or for more than one local
argument, it is a destination directory (`/<namespace>/<project>` alone is the project's root).
A directory is not looked up on the server first; it exists once files are in it. A destination
that does not start with `/` is refused before anything is sent, and the error shows the form
with your own arguments filled in.

**Upgrade note (2026-12-03).** `file add` no longer has `--namespace` or `--project`, and a
relative destination (`notes/a.md`) is an error; scripts that used either must write the full
`/<namespace>/<project>/<path>`. The client config's `default_namespace` / `default_project`
keys, and the `shoka-cli auth --default-namespace` / `--default-project` flags that set them, are
gone: nothing read them once `file add` stopped. A config file that still holds the keys loads, and
every command that reads the config prints one line on stderr naming them as no longer read, so
you can delete them (the next `shoka-cli auth` writes the file without them). `auth` with either
old flag is refused like any unknown flag (`flag provided but not defined: -default-namespace`).

Each file that went in prints one line, `added` (or `replaced` under `--overwrite`), where it
landed and its size; a refusal goes to stderr as `not added: <local> -> <ns>/<proj>/<path>: <why>`:

```
$ shoka-cli file add notes.md /acme/handbook/inbox/notes.md
added acme/handbook/inbox/notes.md (1,204 bytes)
$ shoka-cli file add --overwrite notes.md /acme/handbook/inbox/notes.md
replaced acme/handbook/inbox/notes.md (1,204 bytes)
```

Every command prints plain text, never JSON (a list is one item per line, a record is
`label value` lines, nothing is printed for an empty result): `shoka-cli projects` prints
`acme/handbook` one per line. `shoka-cli help` states the destination form once; `shoka-cli help <command>` or `<command> -h` gives each command's usage
with examples, and `cmd/shoka-cli/usage_examples_test.go` runs every one of those examples.

The server accepts `.md`,
`.markdown`, `.json`, `.yaml` and `.yml` files; the server refuses anything else, and
refuses an existing name unless `--overwrite` is given (the Web UI asks before replacing,
and this is the same check). Files go one at a time, one commit each; a refused file does
not stop the rest, and the exit status is non-zero if any was not added.

It does **not** go through the MCP endpoint. Each MCP listener also serves
`PUT /upload/<namespace>/<project>/<path>` (the Web UI's drag-and-drop add over plain
HTTP, behind the listener's own authentication), and the CLI streams the file to it as the
body. So a file is not held to the MCP request size limit (4 MiB), and nothing in Shoka
limits it; the bounds are the server's memory and any reverse proxy in front of the listener
(for nginx, `client_max_body_size`). The memory is the one to plan for: the file is written in
one piece and indexed for search, so the server holds several copies of it at once (the
request body, the bytes written to the working tree and to the write-ahead log, the log
entry read back for the commit, and the text the index is built from), and the index adds to
that in proportion to the number of **distinct** terms the text has, not its length. Ordinary
prose indexes in a small multiple of its size; a text that is nearly all distinct terms
(random characters, a long table of identifiers) costs far more, and so does a single
unbroken stretch of Japanese, Chinese or Thai with no space, punctuation or line break in it,
which the word analyser reads as one piece. A file of hundreds of megabytes got a test server
killed by the kernel (out of memory) while the index build still allocated for every position
of the text; it no longer does, and what remains is the copies above and the distinct terms.
The Web UI's drag-and-drop does the same write. The CLI
finds the route from the endpoint `shoka-cli auth` stored. (Contract:
[`mcp-v1.md` § 2](contracts/mcp-v1.md).)

## Running

```sh
go build -o shoka ./cmd/shoka
./shoka --config shoka.yaml
```

The `--config` flag defaults to `shoka.yaml`. On startup Shoka creates
`storage.base_dir` if absent and starts up to three listeners (web, MCP-plain,
MCP-OAuth — see *Connecting clients*). (Source:
`cmd/shoka/main.go:30-35`; `internal/storage/fs_git.go:64-76`.)

### Devcontainer

A devcontainer is provided at `.devcontainer/` (base image
`mcr.microsoft.com/devcontainers/go:1-bookworm`; Go's toolchain management fetches
the exact patch from `go.mod` at build time). `go build ./...`, `go vet ./...`,
and `go test ./...` are expected to pass inside it; the suite is currently
verified on the host, while the devcontainer test leg has not yet been run on a
Docker-capable environment (maintenance backlog B-12 remains open). (Source:
`.devcontainer/Dockerfile`.)

The development and measurement commands (`tools/shoka-test`, `tools/agent-trial`,
`tools/bench-datasets`) and the two test fixtures (`tests/e2e-oauth-proxy/client`,
`web/tests/e2e/seed-oauth`) carry the build tag `devtool` on every file, so a plain
`go build ./...`, `go vet ./...` or `go install ./...` does not see them and installs only
`shoka` and `shoka-cli`. Compile and vet them with `go build -tags devtool ./...` and
`go vet -tags devtool ./...`; run one with `go run -tags devtool ./tools/<name>`.

### Commit hygiene (no agent attribution)

A commit message carries no agent attribution (`Co-Authored-By:`, `Claude-Session:`, a
`Generated with` line, links to the coding session, an agent's no-reply address, the robot emoji).
There is **one judge**: the operator's global `commit-msg` hook, `~/.config/git/hooks/commit-msg`,
which git runs for every repository because `~/.gitconfig` sets `core.hooksPath` to that directory
(no repository sets its own). It is a shell script of `grep` patterns that prints the offending
line and refuses the commit; a message that merely names a provider in prose is accepted. Nothing
in this repository carries a second judge or a copy of its patterns. Two pieces stop it being
skipped (`scripts/githooks/install.sh` installs them):

- **a `git` wrapper** (`scripts/githooks/git-wrapper`, installed first on the coder's PATH as
  `~/.local/bin/git`) refuses `commit --no-verify`, `commit -n`, `--no-verify` on merge, am,
  cherry-pick, revert and rebase, and `-c core.hooksPath=` / `--config-env=core.hooksPath`.
- **a harness hook**: a `PreToolUse` hook on `Bash` (`scripts/githooks/claude-no-attribution.sh`,
  installed as `~/.claude/hooks/no-attribution.sh`, named in the user-level `settings.json`)
  extracts the message of a `git commit`, `commit-tree`, `merge`, `tag`, `notes` or
  `rebase --exec` command and runs the hook git would run on it, blocking with exit code 2 and the
  reason on stderr; it also blocks the bypasses above, a write to `core.hooksPath`, and
  `GIT_CONFIG*` / `GIT_EXEC_PATH` in the environment. The harness is also told to append
  nothing: `"includeCoAuthoredBy": false` and `"attribution": {"commit": "", "pr": "",
  "sessionUrl": false}`.

`tests/githooks_test.go` runs the global hook through `git commit`, the wrapper, and the harness
hook; where a machine has no global hook the hook tests report NOT RUN.

### Running as a service (systemd / launchd)

Shoka runs in the **foreground** and has no `--daemon`/fork mode — by design. It
handles `SIGTERM`/`SIGINT` with a full graceful shutdown (HTTP in-flight drain →
leftover-relocation wait → WAL worker-pool drain → store/index close → webhook
drain), which is exactly what a service manager needs. So you run Shoka *as a
managed foreground process* under **systemd** (Linux) or **launchd** (macOS), and
let it own backgrounding, restart, and log capture. Two ready-to-edit templates
ship in [`docs/operations/`](operations/): `shoka.service` (systemd) and
`com.shoka.server.plist` (launchd). Every host/path/user value in them is a
placeholder to fill in.

> **The load-bearing setting — `TimeoutStopSec`.** Shoka's graceful stop can take
> up to ~31s (the WAL worker pool alone drains for up to **30s** —
> `FSGitStorage.Close` in `internal/storage/fs_git.go` — on top of the HTTP drain,
> `server.shutdown_grace`, 1s by default). The systemd
> unit sets **`TimeoutStopSec=45`** so systemd does not `SIGKILL` Shoka mid-drain
> and leave a half-flushed WAL. **Do not lower it below ~40s.** (macOS launchd has
> no exact equivalent — see the caveat below.)

**systemd (Linux):**

```sh
# Edit the placeholders (binary path, --config path, User/Group, WorkingDirectory):
sudo install -m 0644 docs/operations/shoka.service /etc/systemd/system/shoka.service
sudo systemctl daemon-reload
sudo systemctl enable --now shoka     # start now + on boot
systemctl status shoka
journalctl -u shoka -f                # logs (Shoka -> stderr -> journald)
sudo systemctl stop shoka            # graceful stop within TimeoutStopSec
```

The unit is `Type=simple` (foreground), `Restart=on-failure`, and relies on
systemd's default `SIGTERM` stop signal — the one Shoka handles.

**launchd (macOS):**

```sh
# Edit the placeholders (ProgramArguments, log paths, WorkingDirectory):
cp docs/operations/com.shoka.server.plist ~/Library/LaunchAgents/
launchctl load   ~/Library/LaunchAgents/com.shoka.server.plist   # start
launchctl unload ~/Library/LaunchAgents/com.shoka.server.plist   # stop
```

`RunAtLoad` + `KeepAlive` start and restart Shoka; `StandardErrorPath` captures
its stderr to a log file.

> **macOS caveat (no systemd parity).** launchd `SIGTERM`s then `SIGKILL`s after a
> fixed grace (~20s by default), which is **shorter** than the up-to-30s WAL pool
> drain. A large WAL backlog could be cut short on macOS. The plist sets
> `ExitTimeOut=45` to request more, but launchd may cap it. This is fine for a dev
> or secondary host; the fully-graceful deployment is Linux/systemd.

**Logs.** Under either manager Shoka logs to **stderr**, captured by journald
(systemd) or `StandardErrorPath` (launchd). Alternatively, have Shoka write a
**self-rotating log file** itself by setting `server.log.output: file` in
`shoka.yaml` — see [*Logging*](#logging) (B-66). Either path works under a service
manager; pick one.

## Connecting clients

Shoka serves MCP over **Streamable HTTP** at the `/mcp` path of an MCP transport's
listen address (the plain transport's `server.mcp.plain.listen`, or the external
`server.mcp.oauth.listen`). How a client registers depends on whether it speaks
Streamable HTTP directly:

- **Claude Code** (CLI) registers Shoka directly:

  ```sh
  claude mcp add --transport http shoka http://localhost:8081/mcp
  ```

- **A non-CLI client such as Claude Desktop**, which cannot add a Streamable-HTTP
  server directly, connects through the **`mcp-remote`** bridge. Add an
  `mcpServers` entry to the client's config (`claude_desktop_config.json`) that
  runs `npx mcp-remote http://localhost:8081/mcp` — a direct
  `{"type": "http", "url": ...}` entry is rejected by such clients, but routing
  through `mcp-remote` works.

The `http://localhost:8081/mcp` shown is a **placeholder** matching
`shoka.example.yaml`'s default `server.mcp.plain.listen` (`:8081`); substitute your own
address. (Source: maintenance backlog B-01; `shoka.example.yaml`.)

### Connecting claude.ai behind a CDN / WAF / bot-defense (Cloudflare etc.) — allowlist Anthropic's egress

If you put Shoka behind Cloudflare (or any other CDN / WAF / bot-defense / firewall)
and the **claude.ai** connector fails *after* OAuth appears to succeed, the cause is
almost certainly the edge, **not** Shoka's OAuth code. This is worth recognising
immediately because the error wording sends you in the wrong direction.

**Symptom signature.** The OAuth flow completes normally — discovery, authorize,
`POST /token` returns **200** with a token issued (PKCE matches, everything in the
logs looks healthy). Then claude.ai reports:

> Authorization with the MCP server failed. You can check your credentials and
> permissions. … ofid_…

…and crucially **no authenticated `/mcp` request appears in the server logs at all —
not even at the reverse proxy.** That combination — the last response succeeded, the
very next request never arrived — points at the **edge (CDN/WAF/bot-defense) in front
of the server**, not at Shoka. The "credentials/permissions" wording is misleading:
the token is fine; the request that would have used it was dropped before it reached
anything Shoka or the proxy could log.

**Cause.** After `/token`, Anthropic's broker makes the authenticated MCP request as a
**server-to-server `POST /mcp` with `Authorization: Bearer …` and no browser cookies
or browser fingerprint.** That profile is exactly what a bot-defense product is built
to drop — e.g. Cloudflare **Bot Fight Mode** kills it at the edge, upstream of your
reverse proxy and Shoka.

**Fix — allowlist Anthropic's egress at the edge.** Permit Anthropic's published
egress IP range, which was **`160.79.104.0/21`** as of 2026-06:

- **Cloudflare:** add an **IP Access Rule = Allow** for that range, **and** exempt it
  from **Bot Fight Mode**, the WAF, and any managed/bot challenge.
- **Any other CDN / WAF / firewall:** the equivalent allow rule for that range.

Anthropic publishes (and may update) its current egress ranges — treat their
connector/IP-address documentation as the authoritative source and confirm the
current published range rather than hard-trusting `160.79.104.0/21` forever. The
Cloudflare specifics above are just the concrete instance of the general rule:
**allowlist Anthropic's egress at whatever edge defense sits in front of Shoka.**

(This is an operator/edge-side configuration note; Shoka itself needs no change.)

### claude.ai stops connecting after months of working — `400` at `/register`

A connector that has worked for months can fail **the first time it re-registers**, which
may be long after it was set up. The signature in the server log is a complete, healthy
discovery followed by a single rejected registration:

```
mcp initialize received … auth rejected reason=missing-bearer … status=401   ← normal probe
oauth discovery served document=protected_resource_metadata                  ← normal
oauth discovery served document=authorization_server_metadata registration_mode=dcr
oauth register rejected error=invalid_client_metadata reason=non-public-auth-method
```

There is **no `/authorize` after it** — the client never gets a `client_id`, so there is
nothing to sign in with, and claude.ai reports a generic sign-in failure that names
neither the endpoint nor the reason.

**Cause (fixed in the server; upgrade is the remedy).** Between 2026-06-20 and this fix,
the AS metadata advertised `client_secret_basic` / `client_secret_post` — correctly, since
the token endpoint accepts them from **confidential pre-issued clients** — while
`/register` still accepted only `token_endpoint_auth_method: "none"` and refused anything
else with `400 invalid_client_metadata`. A conformant client that picked an advertised
method was turned away. Existing connectors were unaffected because a registered client
**never re-reads the AS metadata**: the contradiction only fires on a *fresh* registration.
`/register` now downgrades such a request to a public client (contract § 3.1), so the
registration succeeds and the flow continues.

**Why it surfaces so long afterwards.** DCR runs only when the client has no usable
`client_id` — the connector is newly added, re-added, or its stored registration was
rejected. Ordinary re-authorization (`/authorize` + `/token` with the stored `client_id`)
never touches `/register`. A connector can therefore rotate refresh tokens for months
across restarts and reboots without once exercising the registration path.

**What ends a long-lived session** is usually the refresh chain, not the access token:
refresh handles are single-use and rotate, so a rotation whose *response* never reaches
the client (a dropped connection, an edge 5xx, a restart mid-request) leaves the client
holding a handle the server has already rotated past. Every later refresh is then
`invalid_grant` — look for `oauth token rejected … reason=refresh-unknown-or-rotated` — and the
client falls back to a full re-authorization, which is what lands on `/register`.

**After the upgrade**, the old token series is orphaned (the client will never present a
valid handle for it again); revoke it from the web UI (Settings → OAuth) whenever
convenient. The connector's fresh registration replaces it.

## Configuration reference

Configuration is a YAML file (Source: `internal/config/config.go`). A fully
annotated example is `shoka.example.yaml`: **every key the loader reads is written in it,
live, with its default**, and it loads as written. The schema has **eleven top-level
sections**: `server`, `identity`, `storage`, `filelock`, `wal`, `wal_worker`, `notify`,
`metrics`, `catalog`, `webhooks`, and `librarian`. The required keys are
`server.http.listen`, `storage.base_dir`, and **at least one MCP transport**
(`server.mcp.plain.listen` and/or `server.mcp.oauth.listen` — neither set is a startup
error); every other section is optional and falls back to a built-in default.

**These documents are held to the loader by a test** (`internal/config/documents_test.go`):
the keys it reads are learned from the type's `yaml` tags (no list is kept beside it),
`shoka.example.yaml` and the packaged `packaging/shoka.yaml` must load as written and name
every one of them — a key added to the loader without being written there fails, and so
does a key kept there after it was removed — and every key below must be named in a table
in this section or in *Logging*. The two exceptions are the deprecated
`consent_credential` and `trusted_client_metadata_domains`, kept here and deliberately
dropped from the example. What no test can say is whether a sentence about a key is still
true; the tables are prose and the code is the authority (`internal/config/config.go`,
`validateRerank` and `applyDefaults` above all).

Upgrading an rc3 configuration? See *Upgrading an rc3 configuration* under *Removed keys*.

### `server` — listeners, auth, logging

| Key | Type | Required | Default | Meaning |
|-----|------|----------|---------|---------|
| `server.shutdown_grace` | duration | no | `1s` | How long a listener waits, after the stop signal, for the requests **already running** to finish before ending them. A connection that has not begun a request is closed at once; this is not a wait for clients to go away. Absent, `0` or negative resolves to `1s`. A ranking call in flight when you stop the server is cut by this grace; raise it if you would rather wait. |
| `server.http.listen` | string | **yes** | — | Address for the web UI + WebSocket endpoints (`/`, `/ws/ui`, `/drafts/...`). |
| `server.http.external_url` | string | no | "" | Public URL of the web listener, reported by `get_server_info`. |
| `server.http.tls.enabled` / `.cert_file` / `.key_file` | bool / string / string | no | `false` / "" / "" | The web UI listener serves TLS from `cert_file` and `key_file` when `enabled`; off, it is plain HTTP. The only listener with TLS fields — see *TLS*. |
| `server.mcp.session_timeout` | duration | no | `72h` | Idle-session reap: an MCP session with no client request for this long is closed and its handler-map entry freed. Every request resets it, so an active session is never cut; it only bounds abandoned connections. Absent, `0` or negative resolves to `72h`. Shared by both transports. Clients do not ping, so keep it generous. |
| `server.mcp.plain.listen` | string | one MCP transport required† | — | Address for the **plain** (internal) MCP transport; clients connect at the `/mcp` path. |
| `server.mcp.plain.bearer_auth` | bool | no | `false` | Off → the plain transport is **unauthenticated** (loopback/internal use only): it judges no credential, so a client that presents a token (`shoka-cli` always does) is served on `/mcp` and on the upload route alike, with no principal. On → it requires `Authorization: Bearer <token>` validated against `server.auth.tokens` (an API-Token; **must** be behind TLS — see *TLS*). |
| `server.mcp.oauth.listen` | string | one MCP transport required† | — | Address for the **OAuth** (external) MCP transport. Its presence enables OAuth — there is no separate flag. Purely OAuth; static bearer is not accepted here. See *Enabling OAuth*. |
| `server.mcp.plain.external_url` / `server.mcp.oauth.external_url` | string | no | "" | Public URL for self-references; `server.mcp.oauth.external_url` is the OAuth public origin (see *Enabling OAuth*). `get_server_info` reports the plain transport's listen address. |
| `server.auth.enabled` | bool | no | `false` | Enable static Bearer-token auth for the **Web UI / non-MCP** endpoints (and the API-Token set the plain transport validates against). No longer a global MCP gate — MCP auth is decided per transport above. When false, those endpoints need no token and all WS origins are accepted. |
| `server.auth.tokens` | list of strings | no | [] | Accepted bearer tokens (constant-time compared); also the API-Token set for `server.mcp.plain.bearer_auth`. |
| `server.auth.allowed_origins` | list of strings | no | [] | When auth is on, permitted WebSocket `Origin` values for `/ws/ui` and `/drafts` (empty Origin rejected). |
| `server.mcp.oauth.registration_mode` | string | no | `cimd` | Which client-registration posture the AS metadata advertises: `cimd` (Client ID Metadata Documents; no `registration_endpoint`) or `dcr` (RFC 7591 Dynamic Client Registration; withholds the CIMD signal, because Claude skips DCR while the signal is present). Any other value fails the load. |
| `server.mcp.oauth.{access_token_ttl, refresh_token_ttl, authorization_code_ttl}` | block | no | `1h` / `2160h` / `1m` | Built-in OAuth 2.1 authorization server, active when `server.mcp.oauth.listen` is set. These are the global default token lifetimes; per-domain trust/consent/TTL are managed in the web UI (Settings → OAuth). See *Enabling OAuth* below. |
| `server.mcp.oauth.{consent_credential, trusted_client_metadata_domains}` | — | **DEPRECATED** | — | Retired as config (B-71 Stage 2e): trusted domains and per-domain consent are managed in the web UI and held in the dynamic domain store. Still parse, but are consumed only ONCE to migrate a not-yet-seeded deployment, then ignored (a startup warning flags them). Remove them after the domains appear in the UI. See *Enabling OAuth*. |
| `server.auth.users.allow_first_run_admin` | bool | no | `true` | With no users yet, the Web UI shows a zero-config setup wizard; the first person to complete it becomes the wildcard admin (`*:admin`). Set `false` on a public deployment to close the open-registration window. |
| `server.auth.users.totp_encryption_key` | string | no | "" | Pin the key used to encrypt TOTP secrets at rest (any string, hashed to 32 bytes). Default: a random key is generated once and persisted at `<base_dir>/userstore.key`. |
| `server.auth.users.session_ttl` | duration | no | `720h` | Login session lifetime (30 days). Sessions slide on activity. |
| `server.auth.webauthn.rp_id` | string | no | "" | WebAuthn Relying Party ID (a registrable domain, e.g. `docs.example.com` or `localhost`). Empty disables passkeys; password+TOTP still works. |
| `server.auth.webauthn.rp_display_name` | string | no | `"Shoka"` | Display name shown in the authenticator prompt. |
| `server.auth.webauthn.rp_origins` | list of strings | no | [] | Permitted fully-qualified origins for WebAuthn ceremonies (e.g. `https://docs.example.com`). |

| `server.log.level` / `server.log.format` | string | no | `info` / `text` | Structured logging — see *Logging* below. |
| `server.log.output` (+ `server.log.file.*`) | string | no | `stderr` | Where log output goes: `stderr` (default) or a bounded `file`. See *Logging* below. |
| `server.debug.dump_http` | bool | no | `false` | Operator-only verbatim HTTP request/response dump for connect/debug sessions. See *Verbatim HTTP dump* below. |

† **At least one** of `server.mcp.plain.listen` / `server.mcp.oauth.listen` must be
set (both is valid; neither is a startup error). There are **no `tls` fields** on
either MCP transport — Shoka terminates no TLS (see *TLS*).

### `identity` — commit author (single-user, provisional)

| Key | Type | Required | Default | Meaning |
|-----|------|----------|---------|---------|
| `identity.user.name` / `.email` | string | no | `Shoka Operator` / `operator@shoka.local` | The one operator recorded as git Committer and `Shoka-User` trailer on every commit. |
| `identity.agent_default.name` / `.worker` | string | no | `shoka-agent` / "" | Fallback author identity for MCP clients that declare no `clientInfo` name / worker id. |

Provisional single-user mode (maintenance backlog B-28); there is no
authentication here. (Source: `internal/config/config.go:193-210`.)

### `storage` — data root + background workers

| Key | Type | Required | Default | Meaning |
|-----|------|----------|---------|---------|
| `storage.base_dir` | string | **yes** | — | Directory holding project repos (`<base_dir>/<namespace>/<project>`). Relative paths resolve to the working dir; created on startup. |
| `storage.drift_scan.on_startup` | bool | no | `true` | Run a working-tree-vs-git drift scan once at startup (marks projects healthy/corrupted/dangerous). |
| `storage.drift_scan.interval` | duration | no | `0` | Periodic re-scan cadence; `0` disables periodic re-scan. |
| `storage.lost_found.enabled` / `.interval` | bool / duration | no | `true` / `5m` | Lost+found worker: per healthy project, deletes untracked `shoka.disposable` files and moves the rest to a per-project lost+found area, restoring the tracked-only invariant. |
| `storage.index.enabled` / `.interval` | bool / duration | no | `true` / `5m` | Derivative-index repair worker: reconciles each project's `index.db` with HEAD, one document at a time (a document whose content, ordering key and statistics already match is not touched), recreating the store when it is missing/corrupt. Also makes the link repairs that moves owe (`fix_links`): each is kept in `namespaces.db` until made, so one put off by an edit of the referrer or a restart is tried again at the next pass. With the worker disabled none is made and they stay owed. |
| `storage.deleted_log.enabled` / `.repair_depth` / `.max_entries` | bool / int / int | no | `true` / `50` / `1000` | The per-project deleted-file log (the admin "deleted files" view, `list_deleted`, `revive_file`). There is no background sweep: it repairs lazily, from a walk of at most `repair_depth` recent commits, when it is absent or a revival finds its recorded commit gone. `max_entries` is the FIFO cap (`0` = unbounded). |
| `storage.backup.enabled` | bool | no | `false` | Periodic snapshot backups (B-70). **Off by default**; archives are written to disk so it runs only when explicitly enabled. |
| `storage.backup.interval` | duration | no | `24h` | Snapshot cadence; `0` disables the scheduler even when enabled. Snapshots run on the tick (not at boot). |
| `storage.backup.output_dir` | string | when enabled | — | Destination root. Archives land at `<output_dir>/<namespace>/<project>/<ts>.tar.gz` (each a lock-free archive of the project's immutable HEAD tree). **Required when `enabled`.** |
| `storage.backup.scope` | string | no | `all` | Which projects to snapshot: `all` \| `namespace:<ns>` \| `project:<ns>/<proj>`. |
| `storage.backup.retention_count` | int | no | `7` | Keep the N newest snapshots per project; explicit `0` disables count-based pruning. |
| `storage.backup.retention_days` | int | no | `0` | Also prune snapshots older than N days; `0` disables age-based pruning. |
| `storage.oauth_cleaner.enabled` / `.interval` | bool / duration | no | `true` / `1h` | OAuth dead-series cleaner: deletes token series that are **fully dead** (both access and refresh tokens expired) as soon as they are past their refresh-expiry — there is **no grace** (B-71 Stage 5: expiry ⇒ immediately swept). The OAuth store has no other GC, so dead series otherwise accumulate forever. Only runs when `server.mcp.oauth` is configured; sweeps at boot and then on the interval. Set `enabled:false` to keep dead series visible on the admin page. **Breaking change:** the former `.grace` key was removed; a config still carrying `oauth_cleaner.grace` fails to load (strict key checking). |

On-demand: `shoka snapshot [--scope …]` triggers a snapshot cycle on the **running** server via the admin API (it never opens a second storage instance on the live data dir).

### `filelock`, `wal`, `wal_worker`, `notify` — write pipeline tunables

| Key | Type | Required | Default | Meaning |
|-----|------|----------|---------|---------|
| `filelock.max_lease_duration` / `.reaper_interval` | duration | no | `5m` / `1s` | Per-file write-lock lease length and the stale-lease reaper cadence (reads take no lock). |
| `wal.max_entries` | int | no | `1000` | Write-ahead-log depth threshold, per project; once a project's waiting changes reach it, that project's writes are refused (write-disabled mode) until they land. |
| `wal_worker.min_workers` / `.max_workers` | int | no | `1` / `8` | Bounds of the background git-commit worker pool that drains the WAL (per-project order preserved). |
| `wal_worker.idle_timeout` / `.scan_interval` | duration | no | `30s` / `100ms` | Worker idle-shutdown timeout and WAL poll cadence. |
| `wal_worker.backoff_initial` / `.backoff_max` | duration | no | `100ms` / `30s` | Commit-retry backoff bounds. A failing commit is retried without limit; `namespace_health` reports its project `uncommitted` until the fault is cleared. |
| `notify.max_entries` | int | no | `1000` | Ring-buffer size of the in-process notification center (recent storage-activity events). |

### `metrics`, `catalog`

| Key | Type | Required | Default | Meaning |
|-----|------|----------|---------|---------|
| `metrics.addr` | string | no | "" | Prometheus `/metrics` endpoint address; empty = off, non-empty is forced to a loopback host. See *Scraping `/metrics`* below. |
| `catalog` | block | no | `{}` | Per-project bbolt catalog cache; currently no tunable fields (the section reserves space for future knobs). |

### `webhooks` — outbound subscriptions

| Key | Type | Required | Default | Meaning |
|-----|------|----------|---------|---------|
| `webhooks[].name` / `.url` / `.events` / `.secret` | strings / list | no | — | Outbound webhook subscriptions. `events` ⊆ {`file_written`,`file_deleted`,`project_created`}. `secret` enables the `X-Shoka-Signature` HMAC header. |

### `librarian` — ask_the_librarian (optional)

When enabled, Shoka registers the `ask_the_librarian` MCP tool: **semantic search over a
project's documents**. It takes a natural-language question and returns the ranked passages
that bear on it, as the search found them, and nothing else. No chat model reads the
documents or writes an answer, so enabling it names no provider and no model. The tool rides
the authorization middleware at **read** level — the caller still needs read access to the
target namespace/project.

**Passages are cited by marker (2026-10-21).** Every document in the result — a passage the
search ranked — carries a marker `[[ref:N]]`, its path, whether its text is a read of the
document (`read`) or only the snippet the row matched with (`listed`), and the text. The
markers number the rows in rank order. (Contract § 4.33.) The search the tool runs is the
one `search_files` runs in `hybrid` mode: retrieval (full text, plus meaning when the
`embedding` sub-block is enabled), the ranking judge's bonus when one is configured
(`rerank_provider` / `rerank_url`), and the read cut that decides which of the top rows carry
the document's text.

**The API key goes in the environment, not the config.** Shoka never reads or
stores the key; the SDK reads it from the environment:

- `provider: anthropic` → set **`ANTHROPIC_API_KEY`** in the server's environment.
- `provider: openai` → set **`OPENAI_API_KEY`** in the server's environment.
- `provider: gemini` → set **`GEMINI_API_KEY`** (or `GOOGLE_API_KEY`) in the server's environment. The genai SDK reads either; if both are set, `GOOGLE_API_KEY` wins.

There is deliberately **no `api_key` config key** — putting one in the config is
a hard load error (the guardrail against committing a secret).

| Key | Type | Required | Default | Meaning |
|-----|------|----------|---------|---------|
| `librarian.enabled` | bool | no (but **declare it**) | inferred | **Declares** the capability: `true` registers `ask_the_librarian`; `false` is off. It names no model and needs none. Omitted = legacy inference from `provider`+`model`, with a deprecation warning; a future release will require the key. Startup verifies the `embedding` sub-block when that is declared enabled (see *Declared enablement and fail-fast*). |
| `librarian.provider` | string | no | — | `anthropic`, `openai`, or `gemini`. **No longer required to enable the tool.** It names the wire of the chat endpoint, which is read now only by a chat-wire ranking judge (`rerank_provider: anthropic\|openai\|gemini`) — the model that writes the hypothetical answer — and by the embedding sub-block as its default provider. |
| `librarian.model` | string | only for a chat-wire judge | — | The chat model the **writer of a chat-wire ranking judge** uses when `rerank_model` is not set and the judge's wire is the one named by `provider`. Not required for anything else. The provider has no model environment variable, so it is named here. |
| `librarian.base_url` | string | no | `""` | Omit for production (the SDK's default endpoint). Set only for a proxy or a local server of the chat wire. Read only by the chat-wire judge's writer. |
| `librarian.temperature` | float | no | `0` | Sampling temperature sent on every chat request, which today means the chat-wire judge's hypothetical-answer request. The default pins sampling to greedy. Absent, Shoka would send no temperature and inherit each backend's own default. **A model can refuse the parameter**: where the `anthropic` provider is refused with a `400` naming `temperature`, it sends the request again without it and omits it from then on for that client. No model name is written in Shoka. |
| `librarian.startup_probe_timeout` | duration | no | `90s` | How long a **declared** capability whose backend is merely *unreachable* is retried before startup aborts. A one-shot startup wait, never a recurring health poll. It covers a backend that is **present but slow to become ready** (a model server still loading); it is **not** the remedy for a backend that starts *after* Shoka — that is unit ordering, see *Starting Shoka after a local backend*. |
| `librarian.request_timeout` | duration | no | `90s` | **Ceiling on one chat round-trip** — the generation itself (today, the chat-wire judge's hypothetical answer). A caller whose own deadline is sooner keeps it: this can only cut a call short, never extend one. An absent, zero or negative value resolves to `90s`; there is deliberately no way to spell *unbounded*. `90s` is Claude Code's 60-second first-byte timer for an MCP tool call plus a margin, so Shoka is never the first of the two to give up; **if you raise your client's timeout** (a per-server `timeout` in `.mcp.json`, or `MCP_TOOL_TIMEOUT`), raise this with it. |
| `librarian.in_flight` | int | no | `2` | **How many CHAT requests this process has at the chat endpoint at once** — the consumer count of the chat role's pool (`pkg/librarian/llm`, `pool.go`, `chat.go`); today those are a chat-wire judge's writes. A property of the endpoint, which you know and Shoka cannot: a one-slot server queues the second request itself, a served model behind a balancer takes more. Absent or `0` is the default `2`; negative is rejected at load. A request over the bound waits in arrival order, and that wait is not under `request_timeout`. The pool is the **process's**: a reload builds a new client onto the same pool and at no instant is more than this many at the endpoint. |
| `librarian.rerank_provider` | string | no | `systemone` | **Which judge the ranking has, named by the WIRE it speaks** — the API shape the request is made in, never the vendor it came from. Eight names, in two kinds. **Ranking wires**, which take a query and a list of passages and score each one: `crossencoder` (the plain `/v1/rerank` shape that llama.cpp `--reranking`, text-embeddings-inference and vLLM serve), `voyage`, `cohere`, `google` (the Cloud Ranking API's, under `rerank_project`), `systemone` (a decision-model server's `/v1/systemone` shape: the query is the state, the candidates are the options of one choice, the probabilities are the scores). **Chat wires**, which rank with the models you already have and send no ranking request at all: `anthropic`, `openai`, `gemini`, spelled exactly as the chat `provider` is — a chat model writes the answer the question would have (the only place a chat model is asked for text) and the candidates are ordered by the cosine against the vectors the index already holds. None of those three publishes a ranking service under the credential Shoka holds for it, so there is nothing else such a name could mean; `google` is not one of them and never becomes one, because this tree spells that vendor's chat style `gemini`. **A name is a shape, so a server of your own needs no word of its own**: with `rerank_url` given, the address is not a vendor's endpoint but yours, served with your key and your model, and the name is carrying the shape and nothing else — see *A server of your own* below for a worked configuration of each. **A shape none of the eight speak cannot be expressed**: a ranking name outside the five is refused by the layer that cannot serve it, so the file still loads and the judge is a recorded failure rather than a server that will not start. **Absent means `systemone`**, the decision model (since 2026-10-19; before it the default was `crossencoder`, which a deployment running a `/v1/rerank` server now names: `rerank_provider: crossencoder`). **A judge is configured by this key or by `rerank_url`**; neither is no reranker, which is the shipped default and a supported configuration — the ranking is its fusion's own order. **Nothing is ever inferred**: a deployment that has a chat model and an embedder does not thereby acquire a judge it never asked for. |
| `librarian.rerank_url` | string | **yes for a ranking wire** | `""` | **Where the request goes**, and setting it alone, with no `rerank_provider`, is the `systemone` wire (until 2026-10-19 it was `crossencoder`; name that provider to keep it). **Required for a ranking wire**: you say where the ranking goes. **Optional for a chat wire**, where absent means that vendor's own documented endpoint, or `librarian.base_url` when it is the wire you already chat with. **Given, it is not a vendor's endpoint**: it is yours, and what is used is that address, the stated model and your own key — nothing about the vendor is in play, which is exactly what makes all eight wires self-hostable with no second key. Each wire's documented endpoint is still the default inside `pkg/librarian/llm` for a Go caller of that module. For a ranking wire the address is also what decides the credential (see *Ranking wires*). Nothing reads the address to decide anything else: no localhost check, no hostname match, no scheme test. **Despite living under `librarian:`, the judge applies to every search** — `search_files` in `hybrid` mode and `ask_the_librarian` rank the same corpus through the same judge. A judge that does not answer degrades to the unreranked order rather than failing the query, and the server logs that it degraded. |
| `librarian.rerank_model` | string | **only where nothing can stand in** | `""` | **The model the judge is asked for** — the ranking service's model, or for a chat wire the model that **writes the hypothetical answer**. Required in exactly three places and nowhere else: a **chat wire that differs** from your chat `provider` (a matching one falls back to `librarian.model`, which is the case this key is for — name a smaller, cheaper model of the same vendor and the address comes with it); **`voyage`**; and **`cohere`** — those two take a model in every request and publish no default. It may be **omitted** for `systemone` (the endpoint decides) and for `crossencoder`, where a single-model server ranks with what it loaded and may reject a model it was not built for, and for `google`, where the Ranking API applies its own current default. **Shoka never chooses a model**: an absent key means the `model` field is left out of the request body and the service decides. There is no model name in this repository standing in for one, because such a name is a measured value in code that goes stale on a vendor's schedule. |
| `librarian.rerank_project` | string | `google` only | `""` | **The Google Cloud project the Ranking API is called under**, and billed to (`X-Goog-User-Project`). Asked of `rerank_provider: google` — the wire, which since a name *is* a wire is the same thing as the name — **whatever the address**, because it is a header and a path segment of that request; refused for every other. It is configuration, not a secret, but it appears in no log or error the judge produces. The credential is **not** a key: see *Ranking wires*. |
| `librarian.rerank_input_tokens` | int | no | `0` (passages sent whole) | **The largest passage Shoka sends the judge in one request, in TOKENS**, whichever provider it is. A longer passage is cut at a rune boundary before it is sent — at that many BYTES, which satisfies that many tokens exactly, since a token spans at least one byte (the same ceiling `embedding_input_tokens` uses; no ratio, no margin). **Absent is the normal case and absent means absent** — passages go whole. The hosted providers truncate a long document themselves at the limit their documentation states (Voyage: `truncation` on by default; Cohere: `max_tokens_per_doc`, 4096; Google: 512 or 1024 tokens per record by model); a self-hosted server may refuse instead, and a refusal there costs the **whole ranking**, because any error from the judge means "keep the order you had", so a bounded passage scored slightly worse is the better of the two outcomes. **What a passage is** matters here: it is a chunk's own text (`pkg/search/rerank.go`), and a chunk was cut at the bound derived from the **embedding** endpoint — so until this key existed, one model's limit set another model's request size by accident. Nothing stored depends on it, so **no index is rebuilt**; negative is rejected at load; no effect without a judge. |
| `librarian.rerank_in_flight` | int | no | the provider's: `1` for `crossencoder` and `systemone`, `2` for `voyage`, `cohere` and `google` | **How many RANKINGS this process has at the judge at once** — the consumer count of the ranking role's pool (`pkg/librarian/llm`, `pool.go`, `ranking.go`). A ranking is **one job**: for `crossencoder`, every pair of one search, sent one pair per request, and the verification re-read, issued by one worker as one uninterrupted run; for a hosted provider, one request carrying the list. **The default is the provider's, because the argument for it is about what the endpoint does with two rankings at once.** `crossencoder`: one, from what a cross-encoder endpoint is on the server family measured — it fills one decode from every slot that is processing, so two rankings in flight are two sequences in one batch and each score is then a function of the other's presence (four rankings issued at once gave four distinct score vectors; the same four in turn gave one). **Raise it only for a server you know isolates its slots**; if you are wrong the verification re-read says so — a ranking whose first pair does not reproduce is refused and the search keeps the order it had — so the cost of being wrong is a search's **ranking, never its results**, and the server logs the refusal. `systemone`: one, because nothing has been measured of two rankings at the endpoint together. Hosted providers (`voyage`, `cohere`, `google`): two, by the chat role's argument — a second caller's search beside a running one — and above two is a claim about the service's quota only you can make. Absent or `0` is the default; negative is rejected at load; no effect without a judge. **Refused at load for a CHAT-wire `rerank_provider`** (`anthropic`/`openai`/`gemini`, open.md items DE/ES): that judge ranks by the cosine between a hypothetical answer and a vector the index already holds, sending no ranking request at all, so this key would bound a pool nothing opens a door onto — set `librarian.in_flight` instead, which is what actually bounds the writer that answers. |

**Reranking is configured by `rerank_provider` or `rerank_url`.** There is no on/off
switch: a provider named, or an address for the default one (`systemone`), means a
reranker; neither means none.

**The judge adds; it does not replace.** A candidate the judge places higher than
retrieval did gains a bonus of one mean step per place raised (the mean step being
`(A(0) − A(P−1)) / (P−1)` over the pool of P, with `A(p) = 1/(60 + p + 1)`); a candidate
it places lower loses nothing. With the factor at one, no raised candidate can pass the
one retrieval put first, for any P — so the judge reorders what follows place 1 and never
unseats it. The proof is the comment on `byBonus` in `pkg/search/rerank.go`. A judge that
refuses or fails leaves retrieval's order untouched. A `librarian.rerank` key existed until 2026-08-22 and was removed — see
*Removed keys* below if an existing config still carries it.

**A judge's scores are its server's, and a server's numerics can differ between two
identical requests.** A decision-model server run with a CPU numeric library such as oneDNN
enabled was measured returning slightly different probabilities for the same `systemone`
request (`reports/2026-10-17-does-d1s-scatter-matter.md`, maintenance project); that
reorders candidates below the first place in some rankings, so two identical searches can
differ there. This is a property of the **server**, fixed in the server's own configuration
(for a llama.cpp-family build, whether oneDNN is used) — Shoka has no key for it, adds no
tolerance of its own, and ranks by the scores it is given. If your results must repeat,
check the server before looking in Shoka.

#### Ranking wires — what each one takes, and what it costs you

The ranking judge is **wire-shaped**: the role is a query and a list of passages in, a
score per passage out, and `rerank_provider` names **the API shape the request is made
in** — never the vendor it came from. Eight names, in two kinds:

- **A ranking wire** — `crossencoder`, `voyage`, `cohere`, `google`, `systemone` — takes your query and
  a list of passages and scores each one. It has an address, sometimes a model, and a
  credential that follows its address.
- **A chat wire** — `anthropic`, `openai`, `gemini`, spelled exactly as the chat `provider`
  is — **ranks with the models you already have**. A chat model writes the answer the
  question would have, the candidates are ordered by the cosine against the vectors the
  index already holds, and no ranking request is sent at all. Shoka reads no ranking
  credential for one.

**The name is the wire, so a server of your own needs no word of its own.** Consider what
an address does:

- **`rerank_url` absent** — the request goes to that wire's documented endpoint, with that
  vendor's credential. The name is the wire.
- **`rerank_url` given** — the address is **not a vendor's endpoint**. It is yours, and
  what is used is your address, your model and your key. **Nothing about the vendor is in
  play**, so the name is carrying the API shape and nothing else. The name is the wire.

So there is no third thing to say and no second key to say it with. (`librarian.rerank_wire`
existed for one commit to say which shape a "freely named" provider spoke; the premise was
wrong — the name was already the shape — and both it and `rerank_chat_provider` are gone.
See *Troubleshooting* if a config still carries either.)

**A shape none of the eight speak cannot be expressed.** If your server speaks something
else, Shoka cannot address it — there is no name to give and no key to describe it with.
A ranking name outside the five is refused by the layer that cannot serve it, so the file
loads and the judge is recorded as failed rather than the server refusing to start.

**Two rules hold across the ranking wires**, so read them once rather than four times:

1. **You say where the ranking goes.** `rerank_url` is required of every ranking wire.
   None of them inherits anything from the chat block: a ranking wire is nobody's chat
   block. `rerank_model` is required only where the service applies no default of its own
   — `voyage` and `cohere` — and may be omitted for `crossencoder` and `google`.
2. **The credential follows the address, and never the name.** At the **vendor's own
   documented endpoint** (no `rerank_url`, which a Shoka config file never leaves unset —
   it is the arm a Go caller of `pkg/librarian/llm` reaches) the vendor's own credential is
   read and **required**. At **an address you gave**, Shoka reads **`SHOKA_RERANK_API_KEY`**
   and nothing else: set, it is sent as `Authorization: Bearer`; unset, **no
   `Authorization` header is sent and the request is made anyway**, because a service you
   run may need no credential.

   So: *"this one needs no key"* — give the address, leave the variable unset. *"this one
   needs a different key"* — give both. A vendor's variable is **never** read for an
   address the vendor does not own, which is what stops a Voyage key leaving for your own
   Voyage-shaped server. Nothing infers anything from the address itself: there is no
   localhost check, no hostname match and no scheme test — the question is only whether you
   gave one.

| `rerank_provider` | What the wire is | Keys | Credential (environment) | What it costs you to set up |
|---|---|---|---|---|
| `crossencoder` | The plain `/v1/rerank` shape: `{query, documents, top_n, model?}` → `{results:[{index, relevance_score}]}`. llama.cpp with `--reranking`, text-embeddings-inference and vLLM serve it. **One pair per request**, plus a verification re-read. | `rerank_url` **required**. `rerank_model` **optional** — omitted from the request when empty, which is what a single-model server wants and may in fact require. | **`SHOKA_RERANK_API_KEY`, optional.** This wire has no documented vendor endpoint, so it is always at an address you gave: sent as `Authorization: Bearer` when set (llama.cpp `--api-key`, vLLM `--api-key`), no header at all when unset, which is what every existing deployment does. | A host with the model resident: a cross-encoder such as `bge-reranker-v2-m3` at ~0.6 GB, and a process you keep up. No account, no per-request charge. A search of thirty candidates is thirty-one requests to your server. |
| `voyage` | `POST {rerank_url}` with `{query, documents, model}` → `data:[{index, relevance_score}]`. Voyage AI's own address is `https://api.voyageai.com/v1/rerank`; Anthropic's own documentation delegates reranking here. | `rerank_url` and `rerank_model` **required** (`rerank-2.5`, `rerank-2.5-lite`, `rerank-2`, `rerank-2-lite`, `rerank-1`, `rerank-lite-1`) — this service takes a model in every request and publishes no default. | **`SHOKA_RERANK_API_KEY`, optional** — because your `rerank_url` is an address you gave, even when you gave Voyage's own. `VOYAGE_API_KEY` is read only at Voyage's documented endpoint, which a Shoka configuration no longer leaves unaddressed; a Go caller of `pkg/librarian/llm` that omits the address gets that arm, where the variable is **required**. | A Voyage AI account and a key; billed per token by Voyage. No host of your own. One request per search carries every candidate (up to 1000). |
| `cohere` | `POST {rerank_url}` with `{model, query, documents}` → `results:[{index, relevance_score}]`. Cohere's own address is `https://api.cohere.com/v2/rerank`. | `rerank_url` and `rerank_model` **required** (`rerank-v3.5`, `rerank-v4.0-pro`) — as for `voyage`, no default to fall back to. | **`SHOKA_RERANK_API_KEY`, optional**, exactly as for `voyage`. `CO_API_KEY` — the name Cohere's own SDKs read — is the credential at Cohere's documented endpoint and is required there. | A Cohere account and a key; billed per search by Cohere. No host of your own. One request per search. |
| `google` | Google Cloud's **Ranking API** (Discovery Engine). `POST {rerank_url}` with `{query, records:[{id, content}], topN}` → `records:[{id, score}]`, plus `X-Goog-User-Project`. Google's own address is `https://discoveryengine.googleapis.com/v1/projects/<project>/locations/global/rankingConfigs/default_ranking_config:rank`. **Not** the Gemini Developer API: the Gemini API key ranks nothing. | `rerank_url` **required**, `rerank_project` **required whatever the address**. `rerank_model` **optional** — omitted when empty, and the service applies its own current default. | **Both arms exist, and from a Shoka config file only the second is reachable.** With no `rerank_url` (a Go caller of `pkg/librarian/llm`): **Application Default Credentials**, an OAuth credential with the `cloud-platform` scope — the JSON file **`GOOGLE_APPLICATION_CREDENTIALS`** names, else the file `gcloud auth application-default login` writes, else the attached service account of a Google Cloud host — and **required**. With a `rerank_url`: `SHOKA_RERANK_API_KEY`, optional, and **the ADC lookup does not run at all**. | A Google Cloud project with the Discovery Engine API enabled, a principal permitted to call `rankingConfigs.rank`, and one of the three credential forms; billed by Google Cloud to `rerank_project`. No host of your own. One request per search (up to 1000 records, 512 or 1024 tokens each by model; longer records are truncated by the service). |
| `systemone` (the default) | A **decision-model** server's `/v1/systemone` shape: `{state, questions:{q:{type:"choice", instructions, criteria:{id: description}}}, model?}` → `{answers:{q:{probabilities:{id: p}}}}`. The query is the state; the candidates, **in the order the search hands them over (the fused order)**, are the options under opaque ids `c01…`, their text the descriptions; the probabilities are the scores. The instruction is fixed: "Choose the document that best answers the question in the state." Named after the wire, not after any model: another decision model on the same wire is a different `rerank_model` and `rerank_url`. | `rerank_url` **required**. `rerank_model` **optional** — omitted when empty and the endpoint decides (an unrouted name is refused by the endpoint). | **`SHOKA_RERANK_API_KEY`, optional**, as for `crossencoder`: no documented vendor endpoint, so always the address you gave. | A decision-model server you run. **One request per search** carries every candidate, **no re-read** (nothing to compare). Limits are the endpoint's: a ranking it refuses (too many options, a candidate too long) is a refused ranking and the search keeps the fused order. `rerank_in_flight` defaults to **one**: nothing has been measured of two rankings at the endpoint together. |
| `anthropic` / `openai` / `gemini` | **Not a ranking service — a CHAT wire.** The chat model writes the passage that would answer the question, and the candidates are ordered by the cosine between that answer's embedding and the vector the index already measured for each of them. None of the three publishes a ranking service under the key Shoka holds for it, so there is nothing else the name could mean. With a `rerank_url` of your own the name selects that vendor's chat *shape* spoken by whoever answers there — a gateway, a third party, your own server — which is supported and is still chat-based ranking. | `embedding.enabled: true` **required** (that is where the vectors come from). `rerank_model` **required** unless the wire is your chat `provider`, where it falls back to `librarian.model`. `rerank_url` **optional**: absent is that vendor's own documented endpoint, or `base_url` when it is your chat wire. | **None of its own.** The writer is a chat client and reads that vendor's key by its SDK as always: `ANTHROPIC_API_KEY`, `OPENAI_API_KEY`, `GEMINI_API_KEY`/`GOOGLE_API_KEY`. When it is the wire you already chat with, that key is already set; when it is not, set that vendor's key as you would to chat with it, and **an absent one does exactly what an absent chat key does** — Shoka adds no load-time check of its own. At a server of your own the key may legitimately be absent. `SHOKA_RERANK_API_KEY` has no part in it. | No account beyond the vendor's, no host, no new **kind** of credential. What it costs is **one chat generation per ranking, on the writer's endpoint**, plus one embedding of that answer. Nothing else is embedded: the candidates' vectors are the index's. A document the vector index does not yet hold is not scored — it keeps its fused place — and a set in which nothing is indexed degrades to the fused order. |

##### How far the five ranking wires actually differ

Read off the request bodies and reply structs (`pkg/librarian/llm/rank_*.go`), because it
decides which name to write for a server of your own:

| | Request body | Reply | Cardinality | Headers |
|---|---|---|---|---|
| `crossencoder` | `{query, documents, top_n, model?}` | `{results:[{index, relevance_score}]}` | **one document per request**, then a re-read | — |
| `cohere` | `{model, query, documents}` | `{results:[{index, relevance_score}]}` | the whole list, once | — |
| `voyage` | `{query, documents, model}` | `{data:[{index, relevance_score}]}` | the whole list, once | — |
| `google` | `{query, records:[{id, content}], topN, …}` | `{records:[{id, score}]}` | the whole list, once | `X-Goog-User-Project` |
| `systemone` | `{state, questions:{q:{type:"choice", instructions, criteria}}, model?}` | `{answers:{q:{probabilities}}}` | the whole list, once, as one choice | — |

All five `POST` to `rerank_url` exactly as given — no path is appended — with
`Content-Type: application/json`, `Accept: application/json` and the credential in
`Authorization: Bearer`.

Three of them are **one family**. `cohere`'s request body and `voyage`'s carry the same
three fields under the same names; they differ only in **which key the reply array sits
under**, `results` against `data`. `crossencoder` sends that same body (plus `top_n`) and
reads `cohere`'s reply exactly. So for **your own `/v1/rerank` server** the choice between
`crossencoder` and `cohere` is not about the shape at all — it is about **cardinality**:
`crossencoder` sends one pair per request and verifies its own first reading (which is what
a llama.cpp-family server needs, see below), `cohere` sends the whole list in one request
and requires a model. `google` is the one genuinely different shape.

#### A server of your own — two worked configurations

Nothing here is special-cased and no name is blessed. **The name you write is the wire your
server speaks, not the vendor the wire came from.**

**A ranking server you run.** Say it serves `bge-reranker-v2-m3` behind llama.cpp
`--reranking` on your own host:

```yaml
librarian:
  rerank_provider: "crossencoder"   # the wire: the plain /v1/rerank shape your server speaks
  rerank_url: "http://rank-box.internal:8080/v1/rerank"   # the whole address, as-is
  # rerank_model: omitted — a single-model server ranks with what it loaded, and the
  # `model` field is left out of the request entirely. State one only if your server
  # serves several and wants to be told which.
# SHOKA_RERANK_API_KEY in the environment ONLY if your server wants one (llama.cpp
# --api-key, vLLM --api-key). Unset means no Authorization header is sent at all.
```

If your server instead scores a whole list in one request and requires a model, write
`rerank_provider: "cohere"` (same body and reply) or `"voyage"` (same body, reply under
`data`) with your address and `rerank_model` set to whatever your server calls its model.
The vendor's key is never read for your address.

**A chat server you run, as the writer.** The model that answers your users and the model
that writes a hypothetical answer per search need not be the same, and the second may be a
small local one:

```yaml
librarian:
  provider: anthropic                # your users' model
  model: claude-sonnet-4-6
  rerank_provider: "openai"          # the wire: your local server speaks the OpenAI chat shape
  rerank_url: "http://127.0.0.1:11434/v1"
  rerank_model: "a-small-local-model"   # what YOUR server calls it, not a vendor's catalogue name
  embedding:
    enabled: true                    # the vectors it ranks by
    embedding_model: text-embedding-3-small
# OPENAI_API_KEY only if your server checks one — many local servers do not. No ranking
# key is read for a chat wire, ever.
```

**At an address the vendor does not own, `rerank_model` is just a string your server
understands.** Shoka sends it and reads nothing into it; it is not checked against any
vendor's catalogue, and where a wire allows it to be omitted the field is left out of the
request entirely rather than filled in with a name of Shoka's choosing.

**What is common to every ranking WIRE**, because it is the role's and not a wire's: a ranking
is one job on the ranking pool (`rerank_in_flight`); each request is bounded by
`request_timeout`, the same ceiling the chat-wire judge's writer gets; a passage is cut to
`rerank_input_tokens` before any wire sees it; a refusal from the service is read by
its **status** (a `401` is `auth_failed`, a `503` is `unreachable`) rather than as text;
a missing credential refuses the ranking **before any request is made**, naming the
variable and never a value; **the three that score a whole list in one request share one
implementation** of it, so an index a service names that it was never sent, a position it
names twice, and a reply that scores fewer documents than were sent are refused the same
way for all three; and **nothing is retried** — one attempt per request, so a refusal is
seen once. **No key, token or project reaches a log, an error or the status
card**: a credential is read from the environment and put in a request header, and the
errors the judge produces name the wire and the host.

**What is a CHAT wire's alone**: it sends no request of its own to anything that ranks. Its
chat request goes through the chat role's pool and its one embedding through the
embedding role's, so `librarian.in_flight` and `embedding.in_flight` bound them; the
ranking pool still admits one ranking at a time per slot as it does for every provider.
Its embedder is **the one the vector index was built with** and cannot be configured
separately — a cosine between two models' vectors is not a number. It scores only the
candidates the index has measured: an unindexed document gets no score rather than a zero,
and keeps the place the fusion gave it.

**What is the `crossencoder` wire's alone**: one pair per
request (two byte-identical pairs in one request were measured scoring differently by
position on llama-server); the verification re-read that refuses a ranking whose first
pair does not reproduce (the server packs every processing slot's pairs into one batch,
so another client's traffic moves your scores); and the pool default of one (`systemone`
shares the default, for its own reason: it is one request per ranking with nothing to
re-read, and two at once have not been measured). A hosted service scores a list in one
call and inherits none of those.

**Which ranking option a deployment on each chat provider has:**

| Chat `provider` | Its own ranking service under that key? | Ranking options |
|---|---|---|
| `anthropic` | none — Anthropic offers no ranking or embedding API; its documentation names Voyage AI | `rerank_provider: anthropic` — **rank with your own Claude model**, or a smaller one named in `rerank_model`, with no new credential; or `voyage` (hosted, no host of yours); or `crossencoder` on a server you run |
| `openai` | none — the OpenAI API has no rerank endpoint | `rerank_provider: openai` — rank with your own GPT model, or a cheaper one named in `rerank_model`; or `voyage`/`cohere` (hosted); or `crossencoder` on a server you run (an OpenAI-compatible local server such as llama.cpp often serves both the chat model and `/v1/rerank`) |
| `gemini` | none under the Gemini API key — Google's ranking service is a Cloud service under OAuth and a project | `rerank_provider: gemini` — rank with your own Gemini model, or a Flash-Lite named in `rerank_model`; or `google`, the **Cloud Ranking API** under your project (a different word on purpose, and a different credential); or `voyage`/`cohere`; or `crossencoder` |

**Every deployment can rank**, and the cheapest way in is the chat vendor you already have:
name it in `rerank_provider`, enable embedding, and there is no new account, no new
host and no new credential.

A minimal hosted configuration, for a deployment with no server of its own:

```yaml
librarian:
  rerank_provider: voyage
  rerank_url: "https://api.voyageai.com/v1/rerank"
  rerank_model: rerank-2.5
# SHOKA_RERANK_API_KEY in the environment, never in this file
```

The same deployment with **no new service at all**, ranking with a cheaper model of the
chat wire it already uses:

```yaml
librarian:
  provider: openai
  model: gpt-4o
  rerank_provider: openai          # a chat wire; no ranking request is sent
  rerank_model: gpt-4o-mini        # the writer; the address comes from base_url
  embedding:
    enabled: true                  # the vectors it ranks by
    embedding_model: text-embedding-3-small
# OPENAI_API_KEY only — Shoka reads no ranking key here
```

For a chat or ranking server of **your own**, see *A server of your own* above.

A minimal production config:

```yaml
librarian:
  enabled: true              # declare it: verified at startup, refuses to start if unusable
  provider: anthropic        # or: openai, gemini
  model: claude-3-5-haiku-latest   # use a current model id; openai e.g. gpt-4o; gemini e.g. gemini-2.5-flash
# the API key is an environment variable (ANTHROPIC_API_KEY / OPENAI_API_KEY / GEMINI_API_KEY), NOT a config key
```

#### Declared enablement and fail-fast

`librarian.enabled` and `librarian.embedding.enabled` are **independent**, so all
four combinations are valid. The tool needs no chat model: `librarian.enabled: true` alone
registers it (its search is then full-text only), and the `embedding` sub-block adds meaning
to it. With `librarian.enabled: false` and `embedding.enabled: true` the vectors still serve
`search_files` in `hybrid` mode.

What startup verifies is the **embedding** backend, when it is declared enabled: Shoka
checks it **before binding any port** and refuses to start if it is unusable — so the
server never accepts a few calls and then aborts. A chat endpoint is never probed at start
(none is needed), and the ranking judge's probe never gates a start.

| Health kind | Startup action |
|-------------|----------------|
| `ready` (incl. a `429` rate-limit, which proves key+model are valid) | start |
| `model_not_found`, `auth_failed`, `misconfigured` | **abort immediately** — these never self-heal |
| `unreachable` | retry for `startup_probe_timeout`, then abort — a backend that is present but not yet answering is waited for |

The wait is not silent: startup logs `verifying declared capabilities before
opening any port … ports_open=false`, then one line per retry with the capability,
kind, attempt and remaining budget. An abort prints `fatal: <capability> declared
enabled but not usable: <kind> (provider=… model=… endpoint=…): <detail>` to
stderr and exits non-zero.

##### Starting Shoka after a local backend (ordering)

If Shoka runs on the same host as its backend (a local ollama or LM Studio), a
declared capability makes Shoka's start depend on that backend being up. **This is
a service-ordering concern — express it in the unit, not by lengthening the
timeout.** Shoka is an ordinary application service and may legitimately start
late; systemd can *guarantee* the order, whereas a longer timeout only *guesses*
that the backend will win the race.

Put the ordering in a drop-in (never edit the shipped unit — see below):

```shell
sudo systemctl edit shoka.service   # opens/creates the drop-in override
# add:
#   [Unit]
#   After=ollama.service
#   Wants=ollama.service
sudo systemctl daemon-reload        # systemctl edit already does this; harmless to repeat
```

Choosing the right pair — the semantics are exact, so pick deliberately
(systemd.unit(5)):

- **`After=`** is *ordering only* and is orthogonal to whether the other unit runs
  at all: "If unit foo.service contains the setting `Before=bar.service` **and both
  units are being started**, bar.service's start-up is delayed until foo.service
  has finished starting up. `After=` is the inverse." So `After=ollama.service`
  delays Shoka only when ollama is also being started in the same transaction; on a
  host that has no such unit it is **inert** — it neither starts anything nor fails.
  It also does **not** pull ollama in on its own.
- **`Wants=`** additionally pulls the unit in, weakly: "Units listed in this option
  will be started if the configuring unit is. However, if the listed units fail to
  start **or cannot be added to the transaction**, this has no impact on the
  validity of the transaction as a whole, and this unit will still be started."
  Use it if you want starting Shoka to also start ollama; Shoka still starts if
  ollama is absent or fails. Because requirement dependencies "do not influence the
  order in which services are started", `Wants=` must be paired with `After=` —
  systemd's own docs call listing a unit in both "a common pattern".
- **`Requires=`** is the strong form: if the required unit fails to activate *and*
  an `After=` on it is set, Shoka will not start; and Shoka is stopped or restarted
  whenever ollama is. The man page's own advice applies here: "Often, it is a better
  choice to use `Wants=` instead of `Requires=` in order to achieve a system that is
  more robust when dealing with failing services." Reach for it only if Shoka
  genuinely must not run without that backend.

**Ordering is not readiness.** For a service unit, systemd considers start-up
complete "when all its configured start-up commands have been invoked and they
either failed or reported start-up success" — for a `Type=simple`/`Type=exec`
backend that is the moment the process was launched, not the moment it accepts
requests. `After=` therefore closes the *ordering* gap; the short *readiness* lag
that can remain (a model server still loading weights) is exactly what
`startup_probe_timeout` is for. Use each for its own job: ordering in the unit, the
timeout for a backend that is present but slow to answer.

**Remote or hosted backends need none of this.** With OpenAI/Anthropic/Gemini, or a
runtime on another host, there is no local unit to order against; the shipped unit
already waits for `network-online.target`.

**Why the shipped unit declares no backend dependency.** `docs/operations/shoka.service`
deliberately contains no `After=ollama.service` (or any other backend). No
particular backend is a required component of Shoka: a deployment may use a hosted
provider, may reach a runtime elsewhere on the network, or may run no librarian at
all — a hardcoded dependency would be wrong for every one of those, and on hosts
without the unit it would be noise. Backend ordering is deployment-specific, so it
belongs in the operator's own drop-in as shown above. Its absence is a decision, not
an oversight.

**macOS/launchd has no equivalent.** `docs/operations/com.shoka.server.plist` cannot
express "start after another job" — launchd has no `After=`. There, the practical
answer is the template's existing `KeepAlive`: if Shoka aborts because a declared
backend was not yet up, launchd restarts it and the start succeeds once the backend
is answering. If you prefer to avoid the abort/restart cycle entirely on macOS,
either raise `startup_probe_timeout` (a legitimate use there, since no ordering
primitive exists) or leave the capability undeclared.

**Migration.** An existing config with a `librarian` block but no `enabled` key
still works exactly as before (inferred active, **no** fail-fast, no startup
delay) and logs a deprecation warning naming what to add. Add
`librarian.enabled: true` (or `false`) at your convenience; a future release will
require it.

Whether the embedding endpoint answers, and whether the ranking judge does, is shown in
the Web UI under **Settings → Librarian** (super-user): the tool's On/Off state, the
embedding role's and the ranking judge's last observed health, and a **Refresh** button that
re-probes them on demand (e.g. after fixing a key or when an endpoint was down). The page
holds no setting to edit — there is no chat model, step budget or base URL to change there.
A health result reveals only validity (provider/model/kind), never the key.

**Changing the embedding or ranking configuration without a restart.** Edit the config file
on the server, then go to **Settings → Librarian** and click **Reload from config file**
(super-user). Shoka **re-reads the file**, re-validates all of it, and applies the
embedding role and the judge it names; a file that fails to load changes nothing and the typed
reason is shown. Shoka **never writes the config file** — persistence is your own edit. The
reload is manual (there is no file-watching), and it can only swap an **already-enabled**
librarian — enabling the tool on a server that started without it still needs a restart
(the MCP tool is registered at startup).

#### Embedding (semantic vector search)

The optional `librarian.embedding` sub-block enables **vector similarity search**
within `ask_the_librarian`. When enabled, every file write triggers asynchronous
embedding (via an LLM embedding API), and queries run both fulltext bigram search
and vector cosine-similarity search in parallel, merging results. This finds
semantically related documents even when the query uses different terminology.

| Key | Type | Required | Default | Meaning |
|-----|------|----------|---------|---------|
| `librarian.embedding.enabled` | bool | no | `false` | Enable/disable embedding. |
| `librarian.embedding.provider` | string | no | parent `librarian.provider` | `openai` or `gemini` (Anthropic does not support embeddings). |
| `librarian.embedding.embedding_model` | string | yes (when enabled) | — | Embedding model id (e.g. `text-embedding-nomic-embed-text-v1.5`, `text-embedding-3-small`). |
| `librarian.embedding.embedding_base_url` | string | no | parent `librarian.base_url` | Custom endpoint for the embedding API (e.g. `http://localhost:1234/v1` for LM Studio). |
| `librarian.embedding.in_flight` | int | no | `2` | How many embedding requests Shoka has at this endpoint at once — the consumer count of the embedding role's pool (`pkg/librarian/llm`, `pool.go`), which is the **process's**: every embedder built — the embedding block's, the startup probe's — is a door onto the one pool, so a reload does not double what is at the endpoint. The chat and rerank roles have their own keys (`librarian.in_flight`, `librarian.rerank_in_flight`). A property of the endpoint: one local runner with one parallel slot answers two requests no faster than one; a served model behind a balancer answers more. The default is the smallest count under which the endpoint is never idle between two of Shoka's requests and a question can be in flight beside an index build; it is argued, not measured (`pkg/librarian/llm`, `DefaultEmbedInFlight`). Absent or `0` means the default; negative is rejected at load. |
| `librarian.embedding.embedding_input_tokens` | int | no | derived — see below | **The largest text Shoka sends the embedding endpoint in one request, in TOKENS** — the request width (`internal/storage/vectorbuild.go`, `deriveInputBound`). It is **not** a chunk bound: a chunk is a document's section, or a paragraph where the document has no sections, whatever its length, and a chunk wider than a request is embedded as several overlapping indexes of its text, each cut at a sentence. It is the **first rung** of that derivation, so when it is set nothing below it is asked: no metadata read, no probe — and it reaches bytes by the **ceiling** every rung below it uses, with no bytes-per-token ratio and no safety margin: a token spans at least one byte, so `N` tokens is satisfied by chunking at `N` bytes. **Absent is the normal case** — Shoka asks the endpoint what it will take. Set it only for the two shapes an endpoint cannot be asked about (below). **Changing it rebuilds every index**: the derived bound is a build condition (`BuildConditions.MaxBytes`), so a project's vector index is discarded and rebuilt from scratch when this key changes. Negative is rejected at load. It replaces `max_input_tokens`, removed 2026-09-05 — same unit, different derivation; see *Removed keys*. |
| `librarian.embedding.endpoint_kind` | string | no | auto-classified | **Asserts what kind of endpoint this is** instead of letting Shoka classify it: `official` (a managed API where a published model name is a stable identifier), `local` (an ollama-style endpoint whose weights digest is readable at `/api/tags`), or `unknown` (neither — a same-name weight change cannot be detected). Absent, Shoka classifies by host and by whether a digest can be read (`internal/storage/vectorbuild.go`, `deriveModelIdentity`, `isOfficialEndpoint`). It has two effects: it decides the identity recorded in the index, and it decides whether the published-name rung of the input-bound ladder is eligible at all. **It is yours to set** — only an operator can know that an unrecognised host is in fact a managed API, or that a local runner's digest is not to be trusted — but it feeds the recorded model identity, which is a build condition, so **changing it discards and rebuilds every project's index**. |
| `librarian.embedding.model_identity` | string | no | derived | **Replaces the whole derived identity string** the index records for the vectors it holds (`deriveModelIdentity`, first branch: an explicit value wins over every classification). Set it where Shoka has warned that identity cannot be guaranteed — `vector index: embedder identity cannot be guaranteed for this endpoint` — and you need a weight change to be noticed: change this string and every index is rebuilt against the new weights. That is what it is for, and it is why it is **yours to set** rather than internal: the code cannot know that the bytes behind a name changed, and a rebuild is the correct answer when they did. Any change is a build-condition change, so **it discards and rebuilds every project's index**. |

##### `embedding_input_tokens` — what it is for, and how you know you need it

Shoka does not guess the embedder's input limit: at configuration time it **asks** —
the endpoint's own metadata first, then a published-name table for a managed API, then a
probe at the **resting width** — the widest input limit Shoka documents, the published
table's own largest figure — and only when nothing answered, that resting width itself.
Which rung answered is logged once per configuration:

```
level=INFO msg="vector index: the embedder's input bound" max_bytes=… source=… stated_tokens=…
```

`source` names the rung (`config`, `api`, `table`, `refusal`, `accepted`, `fallback`), and
`config` is this key. **So in the normal case you set nothing.** Two shapes are the
exception, because in both of them the endpoint cannot be asked:

- **A refusal that states a batch size rather than a context.** A llama.cpp-style backend
  can answer `500 … input (N tokens) is too large to process. increase the physical batch
  size (current batch size: M)`. That `M` is the server's batching, not the model's context,
  so Shoka **derives nothing from it** — a width taken from it would be a width taken from a
  number about something else. The document is not indexed, and setting this key below the
  server's batch size is the only thing that indexes it.
- **An endpoint that truncates silently and answers `200`.** It states no limit and refuses
  nothing, so every rung of the ladder is answered by an acceptance, the index builds, and
  every vector past the truncation point is a vector of a prefix. This key is the only bound
  available for such an endpoint.

**How you know you need it.** Two signals, and neither requires reading the code:

- **A search says the index is short.** `search_files` in `hybrid` mode carries
  `unindexed: <n>` when a project's completed index is missing documents the corpus holds
  (`docs/contracts/mcp-v1.md`, *unindexed*). The field is absent when the index is whole.
- **The log names the file and quotes the endpoint.** `vector embed failed` (write path) or
  `vector sweep embed failed` (periodic sweep) carries the `path` and the endpoint's own
  refusal text as `err`. A refusal does not stop the sweep: the endpoint answered, and the
  pass goes on to the next document. What stops a pass is the endpoint having **stopped
  serving** — logged as `vector sweep: the endpoint has stopped serving; this project's pass
  ends here`, carrying `cause`, `failing_since` and `never_reached`, the number of the
  project's documents that pass never looked at.

**What to set it to is not in this document, deliberately.** The number belongs to the
backend you run — its context, its batching, its truncation point — and no number written
here could be right for another one. Shoka's own derivation is what to use whenever the
backend can answer at all; this key is for when it cannot.

**It is in tokens, like every bound at this boundary, and Shoka converts at the ceiling.**
A model's input limit is a number of tokens, a backend states it in tokens, and an operator
who knows their endpoint knows a token count; bytes are Shoka's own business, since the
splitter cuts bytes and the embedder is handed a string. The conversion between them needs
no estimate: **a token spans at least one byte**, so a text of `N` bytes is at most `N`
tokens, and chunking at `N` bytes satisfies a bound of `N` tokens exactly — for every
tokeniser and every script.

That is why there is no bytes-per-token ratio and no safety margin anywhere in this
derivation. There used to be both, `3.0` and `0.9`, applied to every rung; the ratio is a
property of your **material** rather than of your endpoint (Shoka has measured between 1.206
and 4.299 bytes per token on documents it actually holds, a factor of 3.6), and a percentage
discount on an exact bound insures against nothing while costing every chunk. What the
ceiling does **not** cover, said plainly: a tokeniser's special tokens (`BOS`/`CLS`/`SEP`)
span no input bytes, so `N` bytes can present as `N + 2` or so. Nothing is subtracted for
that — the refusal-and-retry path already covers a miss of that size.

The other two roles' bounds read the same way and are reached the same way:
`librarian.rerank_input_tokens` cuts a passage at `N` bytes. Each sits
beside its own role's model key — this one by `embedding_model`, the reranker's by
`rerank_model` — which is why the embedder's limit is in the `embedding`
block: that block is where the embedding endpoint's address, model, kind, identity and
concurrency all live, and you cannot have configured the endpoint without having been there.

Per-project vector indices are stored as `<base_dir>/<namespace>/<project>.vector.db`
(a derivative sibling like the catalog and search index). They are disposable: a model
or dimension change discards the index and rebuilds from scratch.

**Performance**: vectorization is async and non-blocking — the write path enqueues
files to a background worker. A failed embedding (network error, rate limit) is
skipped and retried by the periodic sweep (every 5 minutes). Vector search failure
at query time falls back silently to fulltext-only results.

**Live reload**: embedding follows the librarian's live config reload. Changing
the embedding model in the config and clicking "Reload" discards stale vector indices
and starts rebuilding with the new model. Enabling/disabling embedding on reload
also works without a restart.

Validation: the server refuses to start without `storage.base_dir`,
`server.http.listen`, or at least one MCP transport (`server.mcp.plain.listen` /
`server.mcp.oauth.listen`), and rejects an invalid `server.log.level`/`format` or
a `wal_worker` min/max inversion. (Source: `internal/config/config.go`.)

### Strict config decoding (unknown / misplaced keys fail loudly)

The config is decoded **strictly**: an **unknown key** (a typo like `storagee:`) or a
**known key in the wrong block** (e.g. `dump_http:` placed directly under `server:`
instead of under `server.debug:`) is a **hard load error** that names the offending key
and its line — the server does **not** start. Before this, such keys were silently
dropped and took effect nowhere, with no error, discoverable only by restarting and
trial-connecting. Every valid config (including `shoka.example.yaml`) is unaffected.

### Checking a config before restart (`--config-check`)

To confirm a config **without** starting the server or binding any port — the
equivalent of `apachectl configtest` — run:

```sh
shoka --config-check --config /path/to/shoka.yaml
```

It runs the same strict decode + validation the server does at startup and then exits:

- **valid** → exit `0`, prints `config OK` and a terse, address-free summary (which
  transport surfaces would open, their auth posture, and whether the HTTP dump is on —
  category names and booleans only, never an address or secret);
- **invalid** → exit non-zero, prints the exact error to **stderr** (the unknown/misplaced
  key with its line, a bad value, or a failed validation such as the neither-MCP-port
  rule).

Run it before every restart so a misplaced or typo'd key is caught up front instead of
after a failed connect.

<!-- legacy-classifier-note -->

### Upgrading an rc3 configuration — what to rename, delete and add

An rc3 `librarian` block looked like `provider`, `model`, `base_url`, `max_steps` and a
`classifier` sub-block. Run `shoka --config-check --config shoka.yaml` after each step.

| | What to do | Why |
|---|---|---|
| **Delete** | `librarian.max_steps` | Removed with the composed answer. A file that still has it **fails to load**, naming the line. (`context_tokens` and `return_passages` existed only on development builds and fail the same way.) |
| **Rename** (optional) | `librarian.classifier:` → `librarian.embedding:` | The old spelling is still read, silently, at every key under it. |
| **Add** | `librarian.enabled: true` (or `false`) | Declares the tool. Without it a block that names a `provider` and a `model` still registers `ask_the_librarian` by inference but **logs a deprecation warning**; a block that names neither does not register it at all. |
| **Decide** | `librarian.provider`, `.model`, `.base_url` | No longer needed to enable the tool: `ask_the_librarian` returns the ranked passages and no chat model writes anything. They are read only for a chat-wire ranking judge (`rerank_provider` of `anthropic`, `openai` or `gemini`) and, for `provider` and `base_url`, as the embedding block's fallback. Keep `provider` if your `embedding` block does not name its own; otherwise they may go. |
| **New, all optional** | `librarian.rerank_provider`, `.rerank_url`, `.rerank_model`, `.rerank_project`, `.rerank_input_tokens`, `.rerank_in_flight` | The ranking judge. Neither `rerank_provider` nor `rerank_url` set means no judge (the fusion's own order). |
| | `librarian.request_timeout`, `.in_flight`, `.temperature`, `.startup_probe_timeout` | Ceiling and pool size for requests behind the block; the chat writer's sampling temperature; the startup wait for an unreachable declared backend. |
| | `librarian.embedding.in_flight`, `.embedding_input_tokens`, `.endpoint_kind`, `.model_identity` | The embedding role's pool and the three index build conditions. Ordinarily unset. |
| | `server.shutdown_grace`, `server.mcp.session_timeout` | Graceful shutdown and idle-session reap. Defaults suit. |

What changes for a **client**: `ask_the_librarian` returns the ranked passages, each with
a `[[ref:N]]` marker and its path, and nothing composed over them (contract § 4.33).

### Removed keys — what an upgrading config file must change

Strict decoding has a consequence for upgrades: a key that was **valid in an older
release and no longer exists** is an unknown key, and an unknown key is a hard load
error. The server does not start, and it names the key and its line. Run
`--config-check` before the restart, not after.

**`librarian.max_steps`, `librarian.context_tokens`, `librarian.return_passages` (removed
2026-10-24).** `ask_the_librarian` is semantic search and returns the ranked passages; no chat
model composes an answer over them. `max_steps` was the composing loop's step budget,
`context_tokens` the window that loop budgeted against, and `return_passages` the switch that
made the tool return passages instead of an answer — which is now the only behaviour. A file
that still sets one fails to load, naming the key and its line; delete the line. Nothing
replaces them. `librarian.provider` and `librarian.model` are no longer required to enable the
tool (they remain for the writer of a chat-wire ranking judge). The Web UI's
`SET_LIBRARIAN_MAX_STEPS` and `SET_LIBRARIAN_BASE_URL` controls went with them.

**`librarian.classifier` renamed to `librarian.embedding` (2026-09-12, open.md item
BT).** Nothing under it is a classifier: the store's own type is `VectorIndexConfig`,
retrieval is `projectCorpus.Meanings`, and "classifier" survived only in this one
block's name. **This is the one exception to the rule above** — the old spelling is
still accepted, silently, at every key under it (`enabled`, `provider`,
`embedding_model`, `embedding_base_url`, `in_flight`, `embedding_input_tokens`,
`endpoint_kind`, `model_identity`); a config file spelled either way loads the same
values, and one spelling both ways at once (`classifier:` and `embedding:` in the
same file) is rejected as an unknown `classifier` key, naming its line. There is no
value conversion and no rebuild: renaming the block changes nothing about what it
configures.

**The role is called `embedding` everywhere it is read (2026-12-03).** The key had been renamed
but the role was still named `classifier` in the startup log (`capability=classifier`), the
Web UI's Librarian status page (a *Classifier* section), the `/ws/ui` status message and the
subsystem-health metric. Every one now says `embedding`. Three of these are names a program
reads, and renaming them is a **break for anything outside Shoka that reads them**:

| What | Was | Is now | Breaks |
|---|---|---|---|
| Metric label | `shoka_subsystem_health{subsystem="classifier",kind}` | `subsystem="embedding"` | a dashboard or alert selecting `subsystem="classifier"` shows nothing until it is edited |
| `/ws/ui` librarian status message | field `classifier` (`provider`, `model`, `baseUrl`, `projectCount`, `error`, `checkedAt`) | field `embedding`, same members | a client of `/ws/ui` other than Shoka's own Web UI (there is none in this tree) |
| Startup log | `capability=classifier` / `capabilities=classifier` | `capability=embedding` / `capabilities=embedding` | a log search or alert on the old text |

The legacy `librarian.classifier:` key is still read, as described above, and is the only
place the old word is accepted.

**`librarian.classifier.max_input_tokens` (removed 2026-09-05).** It overrode the
embedder's input limit **in tokens** — which is the right unit and is the unit of the key
that replaces it. What was wrong with it was the **name** and the **arithmetic**.

The name said neither which model it governs nor how it differs from the chat window: a
backend field of exactly that spelling (`max_input_tokens` on Anthropic's models endpoint)
is a **chat context window**, so one word meant two models' limits.

The arithmetic multiplied your token count by an assumed **3.0 bytes per token** and a
**0.9 safety margin** to reach the byte bound Shoka actually chunks at. That ratio is a
property of your *material*, not of your endpoint — Shoka has measured between 1.206 and
4.299 bytes per token on documents it holds — so the bound it produced could exceed the
limit you stated by more than a factor of two. It is the **ceiling** now: a token spans at
least one byte, so `N` tokens is satisfied by `N` bytes, exactly.

```
config check failed: parse config YAML: yaml: unmarshal errors:
  line 47: field max_input_tokens not found in type config.EmbeddingConfig
```

**Rename it to `embedding_input_tokens` and keep your number.** There is no value
conversion: the unit did not change.

**What does change is the bound Shoka derives from it**, and it is a build condition, so
**every project's vector index is discarded and rebuilt** on the first start after the
rename. `2048` chunked at `5529` bytes and now chunks at `2048`; `512` chunked at `1382`
and now chunks at `512`; `4096` chunked at `11059` and now chunks at `4096`. Expect roughly
2.7× as many chunks, and the same factor in index size and in embedding requests during the
rebuild. If you want the old bound back, state the number the old key *produced* —
`round(old × 3.0 × 0.9)` — but only if you know your endpoint really takes that many tokens;
what the old arithmetic did was assume it.

**A deployment that never set the key is not exempt.** Every rung of the derivation used the
same ratio, so an endpoint that answered `2048` tokens was chunked at 5529 bytes and is now
chunked at 2048. The rebuild happens there too, and nothing needs to be edited for it.

**The chunking decisions (2026-09-06) — one rebuild, `chunker_version` 3 → 4 and
`schema_version` 4 → 5.** What a chunk *is* changed, how a wide one is embedded changed,
and the chunk record gained a word, so every project's vector index is discarded and
rebuilt on the first start after the upgrade. The `WARN vector index rebuild: build
condition changed` line names it (`schema_version` if the store is opened first,
`chunker_version` otherwise); hybrid search serves its term half until the sweep
finishes, as for every rebuild. What changed:

- **A chunk is not sized to a request any more.** A section is one chunk however long it
  is; a document whose sections yield one chunk (a title and a body, or no heading at all)
  is divided at its paragraphs instead. The bound this key derives is the **request
  width** only.
- **A chunk wider than a request is embedded as several indexes**, cut at sentence ends
  with one sentence repeated at each join, instead of at a half-width stride. Expect
  fewer rows than at `3` (sub-split pieces go away) and about the same number of
  requests; a section wider than the request width costs one extra request per index.
- **The resting width is 8191 tokens.** A deployment whose endpoint states nothing and
  whose key is unset was bounded at an assumed `2048`; it is now asked at 8191 and takes
  what the endpoint accepts. Set the key only where the endpoint cannot be asked.
- **A chunk record carries whether the chunk is closed** — its ends are its author's own
  marks (a JSON member, a YAML element), so an excerpt of it never grows past them. A
  Markdown chunk is never closed. Nothing to configure.
- **The excerpt a row carries grows from the passage that scored it**, one index at a
  time toward whichever neighbouring index scored higher against the query, across
  chunk boundaries for Markdown and never past a closed chunk's ends, to the same cap as
  before. A reader is handed the winning passage and what the document says around it,
  rather than the chunk's head. Nothing stored changes for this and nothing to configure.

**`librarian.classifier.min_similarity` (removed 2026-09-04).** It was a query-time
cosine floor: a file whose best-matching chunk sat below it was discarded by the vector
half before the ranking saw it, and the built-in default was a number tuned by symptom
on one corpus with one embedder. The product holds no cosine threshold any more. Vector
search gathers candidates and the judge orders them; the seats already bound what
reaches the judge, so a floor in front of them removed material the reranker could have
used and cost it nothing; and a precise floor is unobtainable in principle — the
borderline falls one way or the other according to the dataset, and knowing the right
value is knowing the answer. What survives is the **caller's** coarse choice, on the
request: `ask_the_librarian`'s `band`, one of `strong` / `normal` (the default) /
`loose` (`docs/contracts/mcp-v1.md`, clause-ask-band). There is no numeric override
and no per-deployment table, by decision.

**It is on `ask_the_librarian` and not on `search_files`** (corrected 2026-09-04, the
same day: the sentence above first named `search_files`, which carried the parameter for
part of that day). `search_files` returns rows — its caller sees every score and every
provenance and decides for itself what to open — so a floor there only removes rows that
caller could have judged. `ask_the_librarian`'s reader never sees a row, so a floor there
decides something nobody downstream can see. `search_files` takes no `band`, and a
request naming one is refused.

```
config check failed: parse config YAML: yaml: unmarshal errors:
  line 31: field min_similarity not found in type config.EmbeddingConfig
```

**Delete the line.** Nothing stored depended on it, so no index is rebuilt; a request
that names no band searches at `normal`, which is the floor the built-in default carried,
so a deployment that never set the key sees the same answers it always did — through
either tool. A deployment that had raised or lowered it gets `normal` everywhere, and a
caller of `ask_the_librarian` that wants the narrower or the wider gathering asks for it
per request.

**`librarian.rerank` (removed 2026-08-22).** It switched on a reranker the librarian
ran over results the ranking had already produced. That stage is gone: reranking is
now the last stage of the search ranking itself, reached by every tool that searches,
and it is configured by `librarian.rerank_provider` or `librarian.rerank_url` (see the
`librarian` table above).

```
$ shoka --config /etc/shoka/shoka.yaml --config-check
config check failed: parse config YAML: yaml: unmarshal errors:
  line 14: field rerank not found in type config.LLMConfig
```

**Delete the line.** What that costs you depends on what was beside it:

- **`rerank: true` with a `rerank_url`** — the key was already redundant; the address
  alone armed reranking. Deleting it changes nothing about *whether* there is a
  reranker, but **since 2026-10-19 an address alone is the `systemone` wire**, not the
  `/v1/rerank` shape it was then: if that address is a cross-encoder server, add
  `rerank_provider: "crossencoder"` beside it.
- **`rerank: true` with no `rerank_url`** — this one loses a working feature. That
  combination armed a *different* reranker: the chat model itself, asked to pick by
  prompt, with no separate endpoint needed. **That reranker no longer exists.** What
  replaces it is `rerank_provider: anthropic|openai|gemini` (a chat wire, which needs
  the embedding block), or an address for a ranking wire; if you have neither, the
  ranking is its fusion's own order.
- **`rerank: false`, or the key absent** — nothing to do beyond deleting the line if it
  is present, since it was off either way.

<!-- /legacy-classifier-note -->

## Logging

All subsystems share **one** structured log sink, and `server.log.output`
selects **where that output goes**. The default is **stderr** (unchanged); a
**bounded file** is the other built-in destination. Logs go to stderr — not
stdout — so that under a service manager the journal captures them cleanly; the
MCP transport is Streamable HTTP, so nothing rides stdout.

Under a service manager this is usually all you need: leave `output: stderr` and
let **journald** (systemd) or the launchd `StandardErrorPath` capture and rotate
the stream. The **file** destination is for deployments **not** fronted by a
service manager — it bounds its own on-disk footprint so you don't need an
external rotator (logrotate etc.).

### Configuration

Add a `server.log` block to `shoka.yaml`:

```yaml
server:
  log:
    level: info       # error | warn | info | debug  (default: info)
    format: text      # text | json                  (default: text)
    output: stderr    # stderr (default) | file      — where output goes
    # When output: file, the file is BOUNDED (it never grows forever):
    # file:
    #   path: /var/log/shoka/shoka.log  # required; parent dirs created
    #   max_size_mb: 100   # rotate the active file past this size (0 => 100)
    #   max_backups: 7     # rotated backups kept (0 => 7)
    #   max_age_days: 30   # days rotated backups kept (0 => 30)
    #   compress: false    # gzip rotated backups
    #   rotate_daily: true # also rotate at least once a day (default true)
```

An absent `server.log` block is fully backward-compatible: the server starts at
`info`/`text` on **stderr** without any config change.

| Key | Values | Default | Effect |
|-----|--------|---------|--------|
| `server.log.level` | `error` `warn` `info` `debug` | `info` | Minimum severity to emit. |
| `server.log.format` | `text` `json` | `text` | Human-readable key=value (`text`) or machine-parseable JSON (`json`). Use `json` when shipping logs to a structured collector. |
| `server.log.output` | `stderr` `file` | `stderr` | Where log output goes. `stderr` is the historical default (one shared sink); `file` selects the bounded file destination below. |
| `server.log.file.path` | path | — | Required when `output: file`. Parent directories are created; an unopenable path **fails startup loud** (no silent fall-back to stderr). |
| `server.log.file.max_size_mb` | int ≥ 0 | `100` | Rotate the active file once it exceeds this size. `0` means "use the default", not "unlimited". |
| `server.log.file.max_backups` | int ≥ 0 | `7` | Rotated backups retained (`0` ⇒ default). |
| `server.log.file.max_age_days` | int ≥ 0 | `30` | Days rotated backups are retained (`0` ⇒ default). |
| `server.log.file.compress` | bool | `false` | gzip rotated backups. |
| `server.log.file.rotate_daily` | bool | `true` | Rotate at least once per day even with no size pressure. Rotation by size alone would let a low-traffic log span weeks in one file; the default cycles it daily. Set `false` for size-only. |

The file destination is bounded by [lumberjack](https://github.com/natefinch/lumberjack)
(MIT). lumberjack rotates on **size**; the **daily** trigger is a Shoka addition,
so by default the active file never spans more than a day or `max_size_mb`,
whichever comes first.

### What is logged

| Level | Events |
|-------|--------|
| `error` | The `tools/call`-during-initialization rejection (from the SDK — the session-init fault), tool handler errors/panics, storage commit failures. |
| `warn` | Requests rejected with HTTP status ≥ 400 (unknown/expired session, auth failure), webhook delivery failures. |
| `info` (default) | Server start/stop and listener addresses; server→client stream open/close and session termination; MCP session lifecycle (session connected/disconnected, via the SDK); tool-call received/completed with outcome; git commits (hash + path); webhook delivery success. |
| `debug` | Everything at `info`, **plus** the per-message JSON-RPC method + session ID for each POST to the MCP endpoint, and finer SDK protocol detail. |

**Logs never contain file content or auth tokens** — only metadata (paths,
method names, session IDs, outcome labels). This is enforced by design: the
logging layer never receives content or credential values.

#### Protocol-level output at `debug`

At `server.log.level: debug` the MCP endpoint additionally emits redacted,
protocol-level traces to stderr to make wire-level faults diagnosable:

- `mcp message received` — each inbound JSON-RPC request (POST): `rpc_method`,
  `rpc_id`, `conn_id`, `session_id`, and `rpc_params` (the full params as JSON).
  The `write_file` `content` argument is replaced with `<redacted N bytes>`;
  everything else is verbatim.
- `mcp response sent` — each outbound JSON-RPC response (the POST response, whether
  the SDK answers with `application/json` or a `text/event-stream` frame): `rpc_id`
  and the full response `event_data`. A result is text only, and it is redacted by the
  text form of the tool that made it: the body of `read_file` (after its `etag` line and
  blank line), the whole text of `read_file_at_version`, the `excerpt` of `read_summary`,
  each run of snippet/passage lines of `search_files` and `ask_the_librarian`, and each run
  of diff lines of `get_diff` are replaced with `<redacted N bytes>`; a result of a tool
  the logger does not know is redacted whole. Everything else (etags, paths, commit hashes,
  error messages) is verbatim.
- `mcp session established` — logged when the `initialize` response assigns a
  Streamable HTTP `Mcp-Session-Id`; carries that `session_id` for correlation.
- `mcp stream opened` / `mcp stream closed` — the optional standalone server→client
  SSE stream (GET) opening and closing.
- `mcp session terminated` — a client `DELETE` ending its session.
- `mcp event sent` — any other server→client stream frame (a notification, ping,
  etc.): only its `event_name` and `data_bytes` size are logged, never raw payload.
- Session lifecycle (`server session connected`, `session initialized`,
  `server session disconnected`) is emitted by the MCP SDK itself via the
  configured logger.

This output is best-effort diagnostic instrumentation only; it never changes the
wire protocol, and file contents and bearer tokens are never logged. It is
verbose — enable `debug` for diagnosis, not for steady-state operation.

### Diagnosing MCP session faults

If the MCP client fails to complete its handshake, run the server with
`level: debug`. The debug stream will show:

1. `mcp message received` — the inbound `initialize` POST and every later request.
2. `mcp response sent` — the matching responses.
3. `mcp session established` — the `Mcp-Session-Id` the server assigned at
   `initialize`.
4. SDK session lifecycle events (session started, capability negotiation, etc.).
5. Tool-call received/completed entries for any tool invocations that succeed.

A `request rejected ... status=404` with a `session_id` is the **stale-session**
signal: the client presented a session id this process does not know (typically
because Shoka restarted). The client should re-initialize automatically; see § 2
of `docs/contracts/mcp-v1.md`. Comparing these events against the Streamable HTTP
flow in that section pinpoints where a session diverges.

### Verbatim HTTP dump (`server.debug.dump_http`)

When the redacted protocol traces above are not enough — e.g. a connect fails
*after* the OAuth `/token` step and you need the exact bytes a client sent and
received — enable the verbatim HTTP dump. It is an operator-only diagnostic, **off by
default**, set under `server.debug`:

```yaml
server:
  debug:
    dump_http: true   # default false
```

Restart the server. At startup it prints a one-line state indicator so you can confirm
the running build has it on without a trial connect:

```
INFO startup http dump enabled=true
```

With it on, **every** request and **every** response on **all three** surfaces
(`web`, `mcp-plain`, `mcp-oauth`) is logged in full, at INFO, correlated to the rest
of the trace by `request_id`, as a **guaranteed pair** — no request or response is ever
dropped (boring, secret-bearing, unparseable, error, SSE — all of it):

- `http request dump` — `surface`, `http_method`, `url` (path + full query), all
  `headers`, and the full request `body`.
- `http response dump` — `surface`, `status`, all `headers`, and the full response
  `body`.

**The dump is RAW and UNREDACTED** (B-59). Tokens, authorization codes,
`code_verifier`/`code_challenge`, the consent credential, a `?token=` query value, and
the `Authorization` header value are all dumped **verbatim**, like every other byte —
no masking, no `«redacted»` marker, no fingerprint substitution. The earlier redaction
was removed deliberately: it was dropping the `/token` request dump (the single most
important request in an OAuth connect debug), and for a local, default-OFF switch the
secret values have no protection value that outweighs being able to debug. **Because the
log then contains live secrets, treat it as sensitive: this is a local debug switch you
own — enable it for a debug session, read the log, then turn it back off, and do not
ship the log.**

The request body is buffered and restored before any downstream reader consumes it, so
a request is **never** missing its dump because its body was read by the MCP message
path or the OAuth form parser. SSE/streaming responses are **captured too** (teed as
they flush, so the client's stream is unaffected) — there is no body omission.

Confirm it is working by the `startup http dump enabled=true` line and by an
`http request dump` / `http response dump` pair appearing for your connect.

### A call, a write transaction or a file lock held too long (`held longer than the request timeout`)

Shoka watches three things that should never be held for long: a tool call in flight, a write
transaction on a project's search index, and a file lock. When one has been held longer than the
request timeout the server applies to a call (`librarian.request_timeout`, which has a default
whether or not any model feature is on), it logs **one** line at `WARN`, once for that holder:

- `kind` — `tool_call`, `index_write` or `file_lock`; `project`, `holder` (the tool, the
  operation, or the path), `request_id`, `session_id`, `started`, `held_for` and `bound`;
- `in_flight` — every tool call in flight at that moment, with its tool, project, request id,
  session id and age;
- `goroutines` — the stacks of every goroutine, the same text `kill -QUIT` prints.

Nothing is cancelled or released: the process keeps running and the line is evidence, not a
remedy. A tool call that outlasts the ceiling legitimately (a slow `ask_the_librarian`) is
reported the same way; read `holder` and the stacks before concluding it is stuck.

**What to send:** that log line, and, if the server is still stuck, the output of
`kill -QUIT <pid>` (the stacks go to the process's console, i.e. the journal under systemd; the
process exits after printing them, which is what `SIGQUIT` does in a Go program, so use it last).

**What a long hold on an index means for a write.** The index is derived data the repair sweep
re-derives. A write that does not get its turn at an index's write transaction within that same
request timeout answers anyway and logs `index update failed for write` (counted in
`shoka_index_update_failed_total{operation="write"}`); the file is written and committed, and the
sweep brings the index to it. The sweep itself writes a project's index one document at a time
and logs `index reconcile: start` and `index reconcile: done` (documents, how many were
re-derived, duration) for every project whose marker lags HEAD.

## TLS

**Shoka's MCP transports terminate no TLS — by design.** They speak plain HTTP and
delegate TLS to an external **TLS-terminating reverse proxy** (nginx, etc.) in front of
them. This is deliberate: it keeps the certificate lifecycle — issuance, renewal,
renewal↔reload synchronisation, revocation — in a component built for it, rather than in
Shoka. There are **no `tls` fields on the MCP transports** (`server.mcp.plain` /
`server.mcp.oauth`).

**The web UI listener is the one exception, and it is off by default.** `server.http.tls`
(`enabled`, `cert_file`, `key_file`; `internal/config/config.go`, `TLSConfig`) makes that
listener serve TLS from the two files you name (`cmd/shoka/main.go`, `serveListener`);
with `enabled: false`, the default, it speaks plain HTTP like the others. Shoka does
nothing about the certificate's lifecycle — renewal means replacing the files and
restarting.

Operational consequences, by transport:

- **OAuth transport** (`server.mcp.oauth`) — OAuth requires HTTPS, so it is always
  reached through the TLS proxy. This is the external entry point.
- **Plain transport with `bearer_auth: true`** (an API-Token) — the token rides in
  the `Authorization` header, so this transport **MUST** sit behind the TLS proxy;
  a cleartext path leaks the token. Treat TLS as a hard requirement here.
- **Plain transport with `bearer_auth: false`** (unauthenticated) — for
  **loopback / internal use only**. Do not expose it beyond the host or a trusted
  network; it has no authentication.

(The proxy, public origin, and addresses are deployment-specific and live only in
the operator's configuration — never in this repository.)

## Enabling OAuth

Shoka includes a built-in **OAuth 2.1 authorization server** (maintenance backlog
B-39), surfaced as the **OAuth MCP transport** (`server.mcp.oauth`). It is
**code-complete but not stood up in this deployment**. The OAuth transport is
**active when `server.mcp.oauth.listen` is set** — there is no separate enable
flag (its presence is the switch). Standing it up is an operator task with
prerequisites, named here by **config field and role only** — no endpoint,
domain, or address is given:

- A **TLS-terminating reverse proxy** in front of Shoka (OAuth requires HTTPS;
  Shoka terminates no TLS — see *TLS*).
- **`server.mcp.oauth.listen`** set — its presence opens the OAuth transport.
- **`server.mcp.oauth.external_url`** set to the public origin — the field; the
  URL value lives only in your config, never in the docs.
- **At least one trusted domain added in the web UI** (Settings → OAuth) with its
  **consent secret set** (B-71 Stage 2e). Trust is **default-deny**: with no domain
  entries no client can connect, and a domain with no per-domain consent cannot grant
  `/authorize` consent — there is no global consent fallback. Per-domain token-TTL
  overrides are set there too. These settings live in the dynamic domain store, the
  sole runtime source of trust/consent/TTL; they are **no longer config fields**.
  - *Migration:* the former `server.mcp.oauth.trusted_client_metadata_domains` and
    `consent_credential` keys are **deprecated** but still parse. On the first start of a
    not-yet-seeded deployment they are consumed **once** to seed the store (so an upgrade is
    never stranded); afterwards they are ignored and a startup warning flags them. Remove
    them once the domains appear in the UI.

The OAuth transport speaks **purely OAuth** — static `Authorization: Bearer`
tokens are not accepted on it (mixing a bearer path onto the external port is
forbidden by design). It enforces OAuth access tokens on its `/mcp` path and
identifies clients by one of three registration paths, selected by
`server.mcp.oauth.registration_mode`: **CIMD** (default — the `client_id` is an
https metadata-document URL), **DCR** (RFC 7591 dynamic registration, B-63), or a
**confidential pre-issued client** (Client ID + Secret, B-71 Stage 3 — see below).
The separate plain transport carries the static-bearer / unauthenticated path. For
the protocol detail — discovery, `/authorize`, `/token`, PKCE — see
[`docs/contracts/mcp-v1.md`](contracts/mcp-v1.md) § 3.1. Standing up OAuth means
configuring these fields; it does not point at a running, reachable service.
(Source: `internal/config/config.go`, `internal/oauth/`.)

**Issuing a confidential client (Client ID + Secret), in the UI.** For a Claude.ai
custom connector that authenticates with a Client ID + Secret, the operator
(super-user) issues the credential from the web UI (Settings → OAuth, the
confidential-mode section): choose a **scope** (e.g. `namespace:docs:rw`, or `*`
for all-access) and a **finite expiry** (no indefinite option). The **secret is
shown once** and stored **hashed** — copy it then; it cannot be retrieved again.
Paste the Client ID + Secret into Claude.ai's connector advanced settings. The
client authenticates at `/token` with the secret **in addition to** the mandatory
PKCE, and its token carries the chosen scope (enforced by the tools/call gate).
Revoking the client in the UI cuts the tokens it issued.

**Generating a CLI token (self-issued), in the UI.** The operator's "Generate CLI
token" control (Settings → OAuth) mints a token for the CLI with the **scope** typed in
the form (empty means all access) and a **per-issuance finite expiry** (B-71 Stage 4) —
shown once, copied into the CLI config. No path offers an indefinite token.

**Scope strings: one grammar, read in one place.** A scope is `<grant>[,<grant>...]`; a
grant is a target and a level, `<target>:<level>`, where the level is `admin`, `rw` or `r`
and the target is `*` (every namespace and project) or `namespace:<ns>[/<project>]`
(shorthand `<ns>:<level>` and `<ns>:<project>:<level>`), optionally prefixed by a zone
(`git/`). `*:rw` is all projects, read-write, not admin; `*:r` is read-only;
`namespace:docs:rw` is the one namespace; a bare `*` and an empty scope are wildcard admin;
`none` grants nothing. A level-less `namespace:<ns>` is read-write. **`:rw` is not a scope**
— it has a level and no target. Exactly one function reads a scope string, `authz.Parse`
(`pkg/authz`); the middleware that enforces a token, the `/ws/ui` gate, the upload route,
every form and API that stores a scope, and the Web UI (which asks the server, with
`SCOPE_ANALYZE` and `SCOPE_COMPLETE`, instead of keeping a grammar of its own) all go through
it, and `internal/archlint/scope_grammar_test.go` fails if a second reading appears. A scope
outside the grammar is refused when it is **stored** (the token form, a confidential client, a
trusted domain, a user, an invite) with the error `scope ":rw" is not valid: ...`, naming the
grant that is wrong, and nothing is issued. One that is already stored, from before, is refused
**when used** with the same error and is listed with it (`scope_error`); it is never reread as
something else. A call refused on scope says which: `the token's scope "*:r" does not permit
write access to docs (the call needs write)`.

**Authorization model (live).** Every issued token carries a **scope** that says
what it may access. All MCP `tools/call`s flow through a **single authorization
choke point** (a server middleware) so authorization lives in one place rather than
scattered across handlers. Tokens minted by the OAuth flow (CIMD/DCR) are **all-access**
(`scope: "*"`), so they reach every namespace/project, and the operator's self-issued CLI
token carries the scope typed into its form (all-access when empty). A **confidential pre-issued client** (above) can instead
carry a **namespace scope** (e.g. `namespace:docs:rw`), and the choke point
**enforces it** — that token is allowed in its granted namespace and **denied**
elsewhere. This gate is live (not dormant): a scoped confidential token is the
supported way to limit a client; a token minted before the scope field existed (or
with an empty scope) is read as all-access and ages out as it expires. (Source:
`internal/auth/auth.go`, `internal/tools/authz.go`,
`internal/storage/oauthstore/`.)

## Web UI user authentication

The Web UI has its own user-authentication system, **separate from MCP OAuth**.
A login session is an opaque cookie, never an OAuth token. The user database lives at
`<base_dir>/users.db` (a bbolt store, a sibling of `oauth.db`).

**First run.** With no users in the database and `allow_first_run_admin: true`
(the default), the Web UI shows a zero-config setup wizard. The first person to
complete it becomes the wildcard admin (`*:admin`). On a public deployment, set
`allow_first_run_admin: false` to close the open-registration window.

**Authentication factors.** Two factors are available:

1. **Passkeys (WebAuthn)** — the primary, passwordless factor. Requires a
   secure context (HTTPS or `localhost`) and a registrable-domain RP ID
   configured in `server.auth.webauthn`. Users enroll from their account
   settings. A bare internal IP cannot be a WebAuthn RP ID — use
   password+TOTP there.
2. **Password + optional TOTP** — the universal floor that always works.
   Users set a password at account creation. TOTP two-factor authentication
   can be enrolled from **Account Settings** in the Web UI (scan the QR code
   with any authenticator app, then verify with a code). TOTP can also be
   disabled from the same page.

**Operator recovery.** If a user is locked out of their 2FA, the operator can
clear it from the command line (with the server stopped):

```sh
shoka --clear-2fa user@example.com --config shoka.yaml
```

This drops the user's TOTP enrollment and invalidates their sessions. A
password reset is also available:

```sh
shoka --reset-password user@example.com --config shoka.yaml
```

Both are offline operations (the server must not be running) that open the
`users.db` directly. (Source: `cmd/shoka/userreset.go`.)

**Session lifetime.** Login sessions default to 30 days (`server.auth.users.session_ttl:
720h`). Sessions slide on activity — active use extends the expiry. On session
expiry, the AuthGate redirects to the login page (not a blank screen).

## Scraping `/metrics`

Shoka can expose a Prometheus **`/metrics`** endpoint. It is **off by default**
and binds **loopback-only**:

- Enable it by setting **`metrics.addr`** (empty = off). A non-empty address is
  forced to a loopback host, mirroring the pprof endpoint.
- It exposes metric families across six groups — storage/WAL, derivative index,
  lost+found, OAuth, notify, and the general subsystem health/error surface.
  **No metric label carries a secret, token, id, path, or domain**: labels are
  bounded enums and per-project `namespace`/`project` dimensions only. For the
  family-by-family detail, see
  [`docs/contracts/mcp-v1.md`](contracts/mcp-v1.md) § 7.1 — this guide does not
  re-enumerate it.
- **Subsystem health and errors (general).** These are the route for *any*
  subsystem's health and anomalies, not one capability's counter:
  - `shoka_subsystem_health{subsystem,kind}` — 1 for a subsystem's current kind
    (`ready`, `model_not_found`, `auth_failed`, `unreachable`, `misconfigured`,
    `disabled`, `unknown`), 0 for the others. Read from the **cached** status, so
    a scrape never originates an LLM or embedding call.
  - `shoka_subsystem_errors_total{subsystem,kind}` — anomalies by subsystem and
    kind (e.g. `subsystem="vector_worker"` with `embed_failed`, `sweep_abort`,
    `delete_failed`, `enqueue_dropped`, `embed_skipped_gone`).
  - `shoka_vector_worker_state{state}` (`running`|`disabled`),
    `shoka_vector_embeds_total`, `shoka_vector_sweep_runs_total` — together these
    distinguish *nothing to embed* (running, embeds flat, errors flat) from *every
    embed failing* (running, embeds flat, errors climbing) from *not running
    because embedding is disabled*.
  Note metrics only reach an operator who scrapes them; the startup fail-fast
  above and the `WARN`/`ERROR` logs are the always-on signals.
- Posture: opt-in, **loopback-only** — scrape locally, or via your own collector
  reaching the loopback bind. "Loopback-only" is a posture, not an address.

(Source: `internal/metrics/`, `cmd/shoka/main.go:259-274,524-543`.)

## Backup

A project is an ordinary Git repository under `base_dir`. Back up `base_dir` as you
would any set of Git repositories (filesystem snapshot, or `git clone`/`git bundle`
per project). No database to dump. (Source: `internal/storage/fs_git.go:91-118`.)

## Upgrading

Shoka's MCP interface is versioned (see `docs/contracts/mcp-v1.md` § 1). Adding a
new optional argument, response field, or tool is **non-breaking**. Removing or
renaming a tool/field, or making an optional argument required, is **breaking** and
requires a new contract version. Treat the contract's stability rules as the
upgrade compatibility policy.

**Upgrade note (2026-12-03): MCP results are text only.** Every MCP tool now returns
one text block and nothing else. A program that parses MCP results (not an agent reading
them) must change:

- There is no `structuredContent` and no `outputSchema` on any tool; `tools/list` carries
  no output schema. The form of each tool's text is stated in `docs/contracts/mcp-v1.md`
  (*Result forms*) and in the tool's description.
- `list_files` prints one row per entry, `NAME  MODIFIED`, the time UTC to the second
  (it was a `modified_at` map with fractional seconds). With `include_summaries` a
  summary's heading and frontmatter follow its row, indented; a summary row no longer
  carries an etag.
- `get_history` prints one commit per line, `HASH12 DATE OP AUTHOR | SUBJECT`; DATE keeps
  the offset the commit was authored in.
- A commit hash prints as 12 characters everywhere. Every argument that takes one
  (`read_file_at_version.commit_hash`, `get_diff.from_hash` / `to_hash`,
  `restore_file_at_version.commit_hash`, `revive_file.from_commit`, `get_history.since`,
  `list_files_since.since`) accepts a full hash or a unique prefix of at least 12
  characters; a shorter, ambiguous or unknown prefix is an error asking for more
  characters.
- A write conflict (a stale `if_match`) is an error whose text carries the current etag
  (`etag conflict: file is now at <etag> (you sent if_match <etag>); …`); there is no
  `conflict` or `current_etag` field any more. An error is one line and names no server
  filesystem path.
- `write_file` answers `replaced PATH` when it overwrote an existing file and `written
  PATH` when it created one, then `etag HASH`. The other writers answer `appended`,
  `patched`, `moved A -> B`, `copied A -> B`; `restore_file_at_version` answers `restored
  PATH to HASH12` or, when nothing needed writing, `unchanged PATH: already matches
  HASH12` (it was `restored` / `no_change`).
- `read_file` answers `etag HASH`, a blank line, then the file's text unchanged.
- A result says what happened (2026-12-03, same note). `delete_file` of a path that is not
  there is an error (`failed to delete file: file not found: NS/PROJECT/PATH …`) and no
  longer commits or writes a deleted-log record; `delete_project` and `delete_namespace` of
  something that is not there are errors; `recover_project` answers `recovered`, `nothing to
  recover` (plain) or `could not recover …` (an error); `unsubscribe` with no pattern lists
  what it removed, or says `no subscriptions`; `write_file` / `patch_file` that change
  nothing answer `unchanged PATH`; `create_project` / `create_namespace` of what exists
  answer `… already exists`; `namespace_recover` says `nothing to drop` / `clean` / `adopt`
  when there was nothing; `list_files` of a path that holds nothing is an error, and an empty
  list is one word (`no files`, `no commits`, `no changes`, `no deleted files`, `no projects`),
  never an empty text.
- Deletes, moves and renames of projects and namespaces now exclude one another. Earlier
  builds let a `delete_project` run beside a rename or move of the same project, answer
  `deleted`, and remove the grants of a project that survived under its new name.
- A write or a move whose record cannot be appended (a full disk under `.shoka/wal`, for
  one) now puts the disk back and is an error. Earlier builds left the new content or the
  moved file on disk, unrecorded; a project this happened to is `corrupted`, or after a move
  shows the files in `git status --porcelain`.
- A delete is recorded after the file is removed, not before. Earlier builds appended the
  record first, so a removal the filesystem refused answered with an error and was committed
  anyway, leaving the file untracked on disk (repair as in the next item). Now such a call
  records nothing. A server killed between the removal and the record starts with the project
  `corrupted` and the path listed as deleted; accept the removal or restore the file.
- `delete_file` takes a file. A directory is refused (`… is a directory (delete_file takes
  a file)`), and so is a path that runs through a file (`file not found`). Earlier builds
  answered such a call with an error, or with `deleted` for an empty directory, and for a
  non-empty directory or a path under a file **committed the removal of the files from the
  repository while leaving them on disk**. A project this happened to shows them as
  untracked in `git status --porcelain` in its directory, and `list_deleted` lists the path
  that was asked for. To put a file back under version control, write it again with its
  current content (`read_file`, then `write_file` with the same text): the answer is
  `unchanged PATH`, because the file on disk does not change, and the commit is made. The
  earlier history of the file is intact.

The debug log redacts a result by the text form of the tool that made it (see *Protocol-level
output at `debug`*).

## Troubleshooting

| Symptom | Likely cause / fix |
|---------|--------------------|
| Server exits immediately with `... is required` | Missing `storage.base_dir` or `server.http.listen`. (`internal/config/config.go`.) |
| Server exits with `field rerank not found in type config.LLMConfig` | The config still carries `librarian.rerank`, removed 2026-08-22. Delete the line — and if it had no `rerank_url` beside it, see *Removed keys* for what that combination did. |
| Server exits with `field rerank_wire not found in type config.LLMConfig` | `librarian.rerank_wire` existed on one unmerged branch and is gone: `rerank_provider` **is** the wire. Delete the line and put the wire's name in `rerank_provider` — if you had `rerank_provider: rank-box` with `rerank_wire: crossencoder`, write `rerank_provider: crossencoder` and keep your `rerank_url`. (No *Removed keys* entry: it never shipped.) |
| Server exits with `field rerank_chat_provider not found in type config.LLMConfig` | `librarian.rerank_chat_provider` existed on one unmerged branch and is gone: it named the chat wire a `self` writer spoke, and `rerank_provider` names that wire directly now. Delete the line and write its value in `rerank_provider` — `rerank_chat_provider: openai` beside `rerank_provider: self` becomes `rerank_provider: openai`, with the same `rerank_url` and `rerank_model`. (No *Removed keys* entry: it never shipped.) |
| Server exits with `librarian.rerank_provider "self" is not a name` | `self` existed on one unmerged branch and is gone. It meant "rank with a chat model I will describe"; a name **is** the wire, so write the chat wire your writer speaks — `openai` for a server speaking the OpenAI chat shape, which is what `self` addressed — and keep `rerank_url`, `rerank_model` and `embedding.enabled: true`. |
| Server exits with `field min_similarity not found in type config.EmbeddingConfig` | The config still carries `librarian.classifier.min_similarity`, removed 2026-09-04. Delete the line; see *Removed keys*. The cosine floor is `ask_the_librarian`'s caller's `band` now. |
| Server exits with `at least one MCP transport must be configured` | Neither `server.mcp.plain.listen` nor `server.mcp.oauth.listen` is set; set at least one. (`internal/config/config.go`.) |
| HTTP **401** on the MCP endpoint | Auth enabled; request lacks a valid `Authorization: Bearer`. Note `?token=` is **not** accepted on the MCP endpoint — header only. |
| HTTP **404** on the MCP endpoint (`request rejected ... status=404` with a `session_id`) | The client presented an `Mcp-Session-Id` this process does not know (normal after a Shoka restart). Expected and self-healing: the client re-initializes. (Contract § 2.) |
| HTTP **403** `invalid Host header` on the MCP endpoint | DNS-rebinding protection: a non-loopback `Host` reached a loopback-bound Shoka (often a reverse proxy forwarding the original `Host`). Fix the proxy `Host`, or start with `MCPGODEBUG=disablelocalhostprotection=1`. (Contract § 2.) |
| WebSocket upgrade **401** | Auth on, no token. Pass the token via `?token=` (allowed on `/ws/ui`, `/drafts/`) or the header. |
| WebSocket upgrade **403** | Auth on and the request `Origin` is not in `allowed_origins` (empty Origin is rejected). |
| `write_file`/`delete_file` returns a conflict | Another writer changed the file since you read it. Re-read to get the current `etag` (the content-SHA-256 token), pass it as `if_match`, then retry (contract § 5). |
| Webhook never arrives | Check the hook's `events` includes the event, the `url` is reachable, and server logs (delivery is best-effort: 2 attempts, then logged failure). |
| Port already in use on startup | Another process holds `server.http.listen` or an `server.mcp.*.listen`; change the port or stop the other process. |
| A long-working claude.ai connector stops connecting; log shows `oauth register rejected … reason=non-public-auth-method` and no `/authorize` after it | A pre-fix build refused a confidential `token_endpoint_auth_method` that the AS metadata itself advertises, so the client could not register. Upgrade: `/register` now downgrades such a request to a public client. (See "Connecting clients"; contract § 3.1.) |

## Sources

- Source: `internal/config/config.go:11-69` (schema + validation),
  `cmd/shoka/main.go:29-116,200-216` (startup, listeners, conditional translate,
  auth wiring), `internal/storage/fs_git.go:64-118` (base_dir creation, project
  repos), `.devcontainer/Dockerfile`.
- Documents: `shoka.example.yaml` (annotated config), `docs/contracts/mcp-v1.md`
  (§ 1 versioning, § 3 auth, § 6 webhooks).

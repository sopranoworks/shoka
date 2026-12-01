# Shoka

[![version](https://img.shields.io/badge/version-1.0.0--rc3-blue)](#)
[![license](https://img.shields.io/badge/license-MIT-green)](LICENSE)

Shoka is a backend server that stores project documentation (milestones, specs,
instructions) as plain Markdown files, versions every change with Git, and exposes
it to coding agents over the **Model Context Protocol (MCP)** while letting humans
edit the same documents through a web UI. It is the authoritative, version-
controlled knowledge base that lets agents operate with high-fidelity instructions
and a full audit trail.

Projects are isolated on the filesystem as `<base_dir>/<namespace>/<project>` —
each its own Git repository. There is no database and there are no UUIDs.

## Features

Beyond basic file CRUD, Shoka provides — see the linked docs for the detail:

- **Rich editing tools** — partial edits (`append_to_file`, `patch_file`),
  `move_file`, and cross-project `copy_file` alongside read/write/delete.
  (Contract [§ 4](docs/contracts/mcp-v1.md).)
- **Indexed search & link tracking** — full-text bigram search (`search_files`)
  over a project's documents, plus an internal reverse-link index that keeps
  inter-document Markdown links consistent. `search_files` takes a `mode`:
  `exact` (the default — case-insensitive substring) or `hybrid`, which also
  ranks by term overlap and **by meaning**, so a query reaches related documents
  whose wording differs. Documents are vectorized on write; hybrid needs the
  embedding role configured, and works whether or not `ask_the_librarian` is on. Both modes
  accept a `from`/`to` date range and set `truncated` when more documents matched
  than the answer holds; a hybrid answer also reports how alike its own rows are
  (`resembles` on a row, `spread` for the answer). (Contract § 4.12;
  [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md).)
- **Semantic search over a project's documents** — `ask_the_librarian` takes a
  natural-language question and returns the ranked passages that bear on it, as the
  search found them: each carries a marker `[[ref:N]]`, its path, whether the text is a
  read of the document or only the snippet the row matched with, and the text. Nothing is
  composed over them and no chat model writes anything; the agent reads the passages and
  draws its own conclusion. (Contract [§ 4.33](docs/contracts/mcp-v1.md).)
- **OAuth 2.1 authorization server** — a built-in AS (discovery, `/authorize`,
  `/token`) an operator can enable so remote MCP clients connect securely; **off
  by default**. (Contract [§ 3.1](docs/contracts/mcp-v1.md);
  [`docs/OPERATIONS.md`](docs/OPERATIONS.md).)
- **Prometheus `/metrics`** — an opt-in, loopback-only observability endpoint.
  (Contract § 7.1; [`docs/OPERATIONS.md`](docs/OPERATIONS.md).)
- **Self-healing storage** — a lost+found worker restores a tracked-only working
  tree (`shoka.disposable` marks files safe to delete).
  ([`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md).)
- **Durable writes** — every change is appended to a write-ahead log and
  committed to Git asynchronously by a background worker pool.
  ([`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md).)

## Install

The `shoka` server embeds a compiled web frontend, so installs come in two
kinds: **prebuilt** (the `.deb` — no toolchain needed) and **from source**
(which must run the frontend build before installing — plain `go install`
cannot, which is what `fuigo` is for). In order of preference for a server:

- **Debian/Ubuntu `.deb` — recommended for Linux servers.** Download the package
  for your architecture (`amd64` or `arm64`) from the
  [GitHub Releases](https://github.com/sopranoworks/shoka/releases) page and install it:

  ```sh
  sudo apt install ./shoka_<version>_<arch>.deb
  ```

  This installs the `shoka` server and `shoka-cli` to `/usr/bin`, an
  `/etc/shoka/shoka.yaml` config, a systemd unit, and a `/var/lib/shoka` data
  directory owned by a dedicated `shoka` user (it does **not** auto-start). Then
  edit the config and `sudo systemctl enable --now shoka`. Full walkthrough:
  [`docs/OPERATIONS.md`](docs/OPERATIONS.md) (*Installation*). The `.deb` is the
  only prebuilt artifact; there are no standalone binary downloads.

- **`fuigo` — build from source, any platform with a Go toolchain.** The `shoka`
  server embeds a compiled frontend, so it needs a pre-build step that plain
  `go install` cannot run. `fuigo` is a `go install` wrapper that runs Shoka's
  declared pre-build steps (the frontend bundle) first, then installs:

  ```sh
  go install github.com/sopranoworks/fuigo/cmd/fuigo@latest
  fuigo github.com/sopranoworks/shoka/cmd/shoka@latest
  ```

  `fuigo` reads the project's [`fuigo.yaml`](fuigo.yaml), shows the steps for
  confirmation, then builds and installs in one shot; the binaries land in
  `~/go/bin` (`$(go env GOBIN)` — put it on your `PATH`). Pass `--dry-run` to
  build (frontend + `go build`) without installing, or `--list` to inspect the
  steps. This is the supported from-source install for the server.

  With no package named, `fuigo .` builds every command under `cmd/`, and `cmd/`
  holds only what Shoka ships (`shoka`, `shoka-cli`). The development and
  measurement commands (`shoka-test`, `agent-trial`, `bench-datasets`) live under
  `tools/`, where `fuigo` does not look, and every file of each carries the build
  tag `devtool`, so `go install ./...` and `go build ./...` produce `shoka` and
  `shoka-cli` only. Run one with `go run -tags devtool ./tools/<name>`.
  `internal/archlint/products_test.go` fails if a `main` package that is not a
  product is visible to an untagged build, wherever it lives.

  The frontend step (`build/frontend`) resolves every npm package from
  `package-lock.json` and from nothing else: the registry packages it caches
  (`~/.cache/npmgo`, keyed by the lock's integrity hashes) and the one local
  tarball the lock names, `web/vendor/shoka-web-core-*.tgz` (npmgo indexes it from the lock, after its integrity matches; the shared web UI
  core, **built from the web-core repository's own commit with `npm pack` and
  never edited here**). It does not read `node_modules/`: a build whose bundle
  took a package from there fails, naming it, so no `npm install` is needed
  before building and a stale one cannot change what is served. The built page
  carries the id of the tree it was built from
  (`<meta name="shoka-frontend-build">`; `go run ./build/frontend -id` prints the
  tree's own), and `internal/e2e/cleanclone_test.go` builds from a clean copy in
  a container and compares the two.

- **`go install` — for `shoka-cli` only.** The CLI has no embedded frontend, so
  it installs directly:

  ```sh
  go install github.com/sopranoworks/shoka/cmd/shoka-cli@latest
  ```

  Plain `go install` of the **server** (`cmd/shoka`) does **not** work: the
  published module does not carry the compiled frontend the server embeds, so
  the build fails — use the `.deb` or `fuigo` above instead. `@latest` takes the
  newest tagged release; pin an exact one with `@vX.Y.Z`. See
  [`docs/OPERATIONS.md`](docs/OPERATIONS.md) (*Installation*).

- **Homebrew (macOS) — planned.** A source formula for `brew install` /
  `brew services` is planned; none is published yet. On macOS today, use `fuigo`
  (server) or `go install` (CLI), or build from source (*Quick start* below).

**Supported platforms.** The `.deb` targets currently-supported Debian/Ubuntu
releases (Ubuntu 22.04 + 24.04 LTS, Debian 12 + 13) and their derivatives, on
amd64 and arm64; systemd is required and `adduser` is pulled in automatically by
`apt`. The binaries are statically linked (`CGO_ENABLED=0`), so the build/CI host
OS does not constrain where they run. End-of-support releases (e.g. Ubuntu 20.04,
Debian 11) are outside the supported matrix, and macOS is a separate manual
install. Details: [`docs/OPERATIONS.md`](docs/OPERATIONS.md) (*Supported
platforms*).

To build and run from source for development, see *Quick start* below.

## Quick start

Shoka is a Go program. Build it and run it against a config file:

```sh
go build -o shoka ./cmd/shoka
cp shoka.example.yaml shoka.yaml      # then edit as needed
./shoka --config shoka.yaml
```

Minimal config (required fields only):

```yaml
storage:
  base_dir: "./data"      # project repos are created here
server:
  http:
    listen: ":8080"       # web UI + WebSocket endpoints
  mcp:
    plain:                # the plain (internal) MCP transport — served at /mcp
      listen: ":8081"     # MCP (Streamable HTTP) endpoint for agents
```

The MCP surface is configured as up to two transports selected by presence — a
**plain** (internal) one and an **OAuth** (external) one; at least one
`listen` must be set. See *Connecting clients* and the configuration reference in
[`docs/OPERATIONS.md`](docs/OPERATIONS.md).

Point an MCP client at the `/mcp` path on the MCP listener, e.g.:

```sh
claude mcp add --transport http shoka http://localhost:8081/mcp
```

A non-CLI client that cannot register a Streamable-HTTP server directly (e.g.
Claude Desktop) connects through the `mcp-remote` bridge — add an `mcpServers`
entry that runs `npx mcp-remote http://localhost:8081/mcp`. See
[`docs/OPERATIONS.md`](docs/OPERATIONS.md) (*Connecting clients*) for the detail.

**Behind Cloudflare or another CDN/WAF?** If the claude.ai connector fails *after*
OAuth succeeds (`/token` 200, then "Authorization … failed … ofid_…", and no `/mcp`
request reaches the server), the edge bot-defense is dropping Anthropic's cookie-less
server-to-server request — allowlist Anthropic's egress range. See
[`docs/OPERATIONS.md`](docs/OPERATIONS.md) (*Connecting claude.ai behind a CDN / WAF /
bot-defense*).

Authentication is **off** by default (single-operator local mode). See
`shoka.example.yaml` for the full annotated configuration: **every key the loader reads is
written in it, live, with its default**, and a test (`internal/config/documents_test.go`)
fails when the example, the packaged `/etc/shoka/shoka.yaml` or the configuration
reference in [`docs/OPERATIONS.md`](docs/OPERATIONS.md) drifts from the code. The
example's `librarian` section points at a local embedding server and a local ranking
server; without them Shoka refuses to start, so set `librarian.enabled` and
`librarian.embedding.enabled` to `false` (as the packaged file does) to run without.

**The librarian section.** `ask_the_librarian` is semantic search: it returns the ranked
passages, and no chat model writes an answer, so enabling it names no provider and no
model. Its settings are `librarian.enabled`; the embedding role (`librarian.embedding.*`);
and the ranking judge (`librarian.rerank_provider` — the wire the judge speaks,
`systemone` when absent — with `rerank_url`, `rerank_model` and the keys beside them;
neither `rerank_provider` nor `rerank_url` means no judge). The chat endpoint's keys
(`provider`, `base_url`, `model`, `temperature`, `in_flight`) are read only for a
chat-wire ranking judge. The judge adds a bonus to retrieval's order and never replaces
it. Details: [`docs/OPERATIONS.md`](docs/OPERATIONS.md) (the `librarian` table, *Ranking
wires*).

**Check a config before restarting.** The config is decoded strictly — an unknown or
misplaced key fails startup loudly, naming the key, instead of being silently ignored.
Run `shoka --config-check --config shoka.yaml` to load + validate it without starting
the server or binding a port: exit `0` and `config OK`, or non-zero with the exact
error.

**Upgrading from rc3?** Delete `librarian.max_steps` (removed with the composed answer; a
file that still has it fails startup), add `librarian.enabled: true`, and see
[`docs/OPERATIONS.md`](docs/OPERATIONS.md) (*Upgrading an rc3 configuration* and
*Removed keys*) for the rest: `librarian.classifier` is now `librarian.embedding` (the old
spelling is still read), and the ranking judge and several tunables are new.

**Debugging a connect?** Set `server.debug.dump_http: true` (default off) and
restart — every HTTP request and response on all three surfaces is then logged
**verbatim and unredacted** (method, headers, full body, status — including tokens and
codes in clear), correlated by `request_id`, as a guaranteed `http request dump` /
`http response dump` pair with no exception. The startup line `startup http dump
enabled=true` confirms it is on. The log then contains live secrets — it is a local
debug switch you own: enable it, read it, turn it off, don't ship the log. See
[`docs/OPERATIONS.md`](docs/OPERATIONS.md) (*Verbatim HTTP dump*).

**TLS is outsourced — by design.** Shoka terminates no TLS (it avoids the
certificate lifecycle: issuance, renewal, reload synchronisation, revocation).
Run it behind an external TLS-terminating reverse proxy (nginx, etc.). The plain
transport with `bearer_auth: true` (an API-Token) **must** sit behind that proxy
or the token travels in cleartext; the unauthenticated plain transport is for
loopback/internal use only; the OAuth transport requires HTTPS and so is reached
through the proxy too. See [`docs/OPERATIONS.md`](docs/OPERATIONS.md) (*TLS*).

## Documentation

| Audience | Document |
|----------|----------|
| **MCP client integrators** (the contract) | [`docs/contracts/mcp-v1.md`](docs/contracts/mcp-v1.md) |
| Understanding the design | [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md) |
| Running & configuring | [`docs/OPERATIONS.md`](docs/OPERATIONS.md) |
| **Agents** integrating with Shoka | [`docs/agents/README.md`](docs/agents/README.md) |
| Document conventions | [`docs/conventions/frontmatter.md`](docs/conventions/frontmatter.md), [`document-lifecycle.md`](docs/conventions/document-lifecycle.md), [`failure-records.md`](docs/conventions/failure-records.md) |
| Removing secrets from history | [`docs/operations/sensitive-data-removal.md`](docs/operations/sensitive-data-removal.md) |

The single source of truth for the wire interface is
[`docs/contracts/mcp-v1.md`](docs/contracts/mcp-v1.md). External clients build
against that document.

## Tech stack

Go · [mcp-go-sdk](https://github.com/modelcontextprotocol/go-sdk) (MCP over
Streamable HTTP) · [go-git](https://github.com/go-git/go-git) (versioning) ·
[gorilla/websocket](https://github.com/gorilla/websocket) (drafts + UI) ·
Google Cloud Translation v3 (optional). See `docs/ARCHITECTURE.md` for why.

## Sources

- `docs/contracts/mcp-v1.md` (interface), `docs/ARCHITECTURE.md` (design),
  `docs/OPERATIONS.md` (config). Quick-start config mirrors `shoka.example.yaml`
  and the `Config` struct in `internal/config/config.go` (required fields).

## What's new in v1.0.0-rc3

Since rc2:

- **Embedding (semantic vector search)** — `ask_the_librarian` now runs vector
  cosine-similarity search alongside fulltext when the optional
  `librarian.embedding` sub-block is enabled (`librarian.classifier` in rc3;
  the old spelling is still read). Documents are vectorized
  asynchronously on write; queries find semantically related documents even when
  the terminology differs. Per-project vector indices are stored as disposable
  `.vector.db` siblings. Live-reload follows the librarian's config reload.
  ([`docs/OPERATIONS.md`](docs/OPERATIONS.md), *Embedding*.)
- **Embedding status in Settings → Librarian** — the web UI shows whether the
  embedding role is enabled, the embedding model in use, and per-project index status.
- **`copy_file` MCP tool** — copy a file from one namespace/project to another
  (or within the same project). Does not overwrite — fails if the destination
  exists. Closes a TOCTOU race in the destination existence check via
  `ifMatch=etagAbsent`. (Contract [§ 4.18](docs/contracts/mcp-v1.md).)
- **Session expiry fixes** — AuthGate now redirects to login on session expiry
  instead of showing a blank page; sliding session extension prevents premature
  logout during active use.
- **TOTP two-factor authentication** — users can enroll, verify, and disable
  TOTP from their account settings in the web UI. The operator can clear a
  user's 2FA with `shoka --clear-2fa <email>`.
- **CSV/TXT upload with Markdown conversion** — the web UI upload dialog
  accepts `.csv` and `.txt` files and converts them to Markdown (CSV → table,
  TXT → fenced block) with a confirmation preview before saving.
- **Search navigation fixes** — Escape, browser back button, and breadcrumb
  navigation now work correctly on the search results screen.
- **Filename copy button fix** — `execCommand('copy')` fallback for browsers
  without Clipboard API support.
- **`.deb` service hardening** — the systemd unit and package scripts now apply
  tighter permissions and systemd security directives (ProtectSystem, etc.).

## Version

This is **1.0.0-rc3**. The running binary reports it via `shoka --version` (and
`shoka-cli --version`), and the MCP server advertises it in `get_server_info`.

## License

Shoka is licensed under the **MIT License** — see [`LICENSE`](LICENSE) for the
full text. Its dependencies are MIT/Apache-2.0 (permissive, MIT-compatible).

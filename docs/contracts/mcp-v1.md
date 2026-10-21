---
title: Shoka MCP Interface Contract v1
summary: "Authoritative wire-level contract for Shoka's MCP tools, authentication, webhooks, and error semantics. Quote this; do not re-derive."
status: active
tags: [contract, mcp, interface, shoka]
related:
  - docs/conventions/frontmatter.md
  - docs/conventions/document-lifecycle.md
  - docs/operations/sensitive-data-removal.md
---

# Shoka MCP Interface Contract v1

This is the single source of truth for Shoka's MCP interface. A client can build
against Shoka using only this document.

**How claims are sourced.** Every claim is sourced to code by **file and symbol** —
`internal/storage/storage.go` (`CommitInfo`) — and never by line number. A line
number into a maintained file stops resolving the moment the file is maintained:
of the eighteen line-number citations audited on 2026-08-19, one still resolved.
A symbol moves with the code it names. In the other direction, code cites this
document by **clause anchor** (`docs/contracts/mcp-v1.md#clause-search-limit`),
never by line number, because inserting a clause renumbers every clause below it.
Both directions are enforced by `internal/archlint`
(`TestContractCitationsResolve`), which fails on a citation naming a file, a
symbol or an anchor that does not exist, and on either line-number form
reappearing.

Where code and an older directive disagreed, **the code wins**; such cases are
flagged inline.

---

## 1. Versioning and stability

> **Contract status: pre-1.0, may change without notice.** Shoka is in
> dogfooding; backward-compatibility constraints have **not** yet been adopted.
> The file is labelled "v1" for continuity, but the protocol is not yet frozen
> and breaking changes may land between directives. The 2026-05-30 storage
> redesign, for example, renamed `version`→`etag` and `expected_version`→`if_match`
> outright (no alias). Treat the "Stable" list below as the *intent* once 1.0 is
> declared, not a current guarantee.

- This document describes **Shoka MCP v1**, derived from the codebase reachable
  from `main` (the repository's default branch; there is no `master` ref),
  updated for the 2026-05-30 storage redesign (file system as
  ground truth, git as a background audit log; `etag`/`if_match` replace
  `version`/`expected_version`).
<a id="clause-stability"></a>

- **Stable** (changing them is a breaking change requiring a v2 contract):
  - tool names,
  - argument field names and their required/optional status,
  - response field names,
  - webhook event type strings.
- **Non-breaking**: adding a new optional argument field, a new response field, or
  a new tool.
- **Breaking**: removing or renaming any of the stable items, or making an
  optional argument required.

> Note (code vs. history): the post-remediation verification found that all
> "optional" tool fields were in fact *required* at the wire schema (finding F2).
> This was fixed — optional fields now carry `,omitempty` and are genuinely
> optional. This contract describes the **fixed** behavior.

---

## 2. Transport

- **Protocol:** MCP over **Streamable HTTP**, spec `2025-03-26` (refined
  `2025-06-18`). SSE (the older `2024-11-05` HTTP+SSE transport) has been
  **removed**; there is no SSE endpoint. (Source: `pkg/mcpserve/mcpserve.go`
  (`NewHandler`), which calls `mcp.NewStreamableHTTPHandler` and is the only
  MCP handler Shoka constructs; SDK `go-sdk@v1.6.0/mcp/streamable.go`.)
- **Endpoint:** Shoka opens up to **two** MCP listeners, selected by config
  presence: the **plain** transport `server.mcp.plain.listen` and the **OAuth**
  transport `server.mcp.oauth.listen` (at least one must be set; see § 3). Each
  serves the same MCP server over its own handler. The handler is the listener's
  root handler and is **path-agnostic**, but the canonical, documented endpoint
  path on either port is **`/mcp`**. (Source: `cmd/shoka/main.go` MCP transport
  wiring; `internal/config/config.go` (`MCPConfig`).) A client registers it with:

  ```
  claude mcp add --transport http shoka http://localhost:<port>/mcp
  ```

- **Single endpoint, three methods** ([spec][st]): the one `/mcp` URL serves
  - **`POST`** — the client sends a JSON-RPC message; the server answers on the
    same response, either as a single `application/json` body or as a
    `text/event-stream` (the SDK default) carrying the response (and, if any, the
    server→client messages tied to that request). The `POST` MUST send
    `Accept: application/json, text/event-stream`.
  - **`GET`** — opens the optional standalone server→client SSE stream
    (`Accept: text/event-stream` required). Shoka pushes no unsolicited
    server→client traffic in normal tool use, so this stream is informational.
  - **`DELETE`** — terminates the session (the SDK client sends this on
    `Close()`).
- **Session identity (`Mcp-Session-Id`):** on the `initialize` response the
  server assigns a session id in the **`Mcp-Session-Id`** response header. The
  client MUST echo that header on **every** subsequent request. (Spec: [§
  Transports][st]; SDK `go-sdk@v1.6.0/mcp/streamable.go:289`, `:1257`. Line numbers
  into the SDK are into a **pinned** version and do not drift with this repository's
  maintenance; they are the one place this document uses them.)
- **Stale-session recovery — `404 Not Found`:** if a request presents an
  `Mcp-Session-Id` the server does not recognise — most importantly **after the
  Shoka process restarts**, since sessions are in-memory — the server responds
  **`404 Not Found`** ("session not found"). The SDK client surfaces this as
  `ErrSessionMissing`; the client then re-initializes (a fresh `initialize` with
  no session id) and continues. This is the spec-mandated behaviour and is what
  makes a client survive a server restart. (Spec: *"The server MAY terminate the
  session at any time, after which it MUST respond to requests containing that
  session ID with HTTP 404 Not Found."* — [§ Transports][st]; SDK
  `streamable.go:295-301`, `transport.go:35-37`.)
- **Resumption (`Last-Event-ID`):** the transport supports resuming a dropped
  SSE stream by replaying events after the `Last-Event-ID` the client last saw
  ([spec][st]; SDK `streamable.go:920-934`). Replay requires a server-side
  `EventStore`; Shoka configures **none**, so events are not retained for replay —
  a client that drops its stream simply reconnects (and, if its session is gone,
  re-initializes per the 404 path above).
- **DNS-rebinding protection (Host header):** the SDK's Streamable HTTP handler
  enforces DNS-rebinding protection. When Shoka is reached on a loopback local
  address (`127.0.0.1` / `::1` / `localhost`) but the request's `Host` header is
  **not** a loopback name, the handler returns **`403 Forbidden: invalid Host
  header`** *before* dispatching. The normal registration
  `http://localhost:<port>/mcp` / `http://127.0.0.1:<port>/mcp` never triggers it
  (`localhost` and `127.0.0.1` both count as loopback). It can bite only if a
  non-loopback `Host` (a public hostname, or a reverse proxy's forwarded `Host`)
  reaches a loopback-bound Shoka; in a reverse-proxy deployment, terminate so the
  upstream `Host` is a loopback name, or disable the check by starting Shoka with
  the SDK env var `MCPGODEBUG=disablelocalhostprotection=1`. (Source: SDK
  `go-sdk@v1.6.0/mcp/streamable.go:252-258`.)

[st]: https://modelcontextprotocol.io/specification/2025-03-26/basic/transports

(Source: `pkg/mcpserve/mcpserve.go` (`NewHandler`); SDK
`go-sdk@v1.6.0/mcp/streamable.go`.)

---

## 3. Authentication

**MCP authentication is decided per transport — by which port a request arrives
on**, not by a single global switch. The two MCP transports (§ 2) have distinct,
non-mixable auth models (Source: `internal/config/config.go` (`MCPConfig`);
`cmd/shoka/main.go` per-port authenticator construction; `pkg/auth/auth.go`
(`Authenticator`) — note the package lives in the `pkg` module, not `internal/`):

- **Plain transport (`server.mcp.plain`)** — the normal/internal port:
  - **`bearer_auth: false` (default):** no authentication; every request reaches
    the MCP handler. Intended for loopback/internal use behind the network
    boundary. (Source: `internal/config/config.go` (`PlainTransportConfig`);
    `pkg/auth/auth.go`
    disabled authenticator.)
  - **`bearer_auth: true`:** the port requires `Authorization: Bearer <token>` on
    every request, validated in **constant time** against the **`server.auth.tokens`**
    set. The `?token=` query parameter is **NOT** accepted on the MCP endpoint —
    only on the WebSocket paths `/ws/ui` and `/drafts/`. Failure is HTTP **401**
    with `WWW-Authenticate: Bearer` and body `unauthorized`. The credential must
    be present on **every** request of the session (each POST to `/mcp`, the
    optional GET stream, and the DELETE that ends it). (Source:
    `pkg/auth/auth.go` header-only `Middleware` vs. query-allowing
    `MiddlewareAllowQueryToken`; this was finding **F1**, fixed.)
  - The plain port is **never** OAuth: no discovery/AS surface, no token-store
    enforcement.
- **OAuth transport (`server.mcp.oauth`)** — the external port: **pure OAuth**
  (§ 3.1). It requires a valid OAuth access token on every MCP request and never
  accepts a static `server.auth.tokens` bearer.

`server.auth` is therefore **no longer a global MCP gate**: `server.auth.tokens`
is the static-bearer source the plain port validates against when its `bearer_auth`
is on, and `server.auth.{enabled,allowed_origins}` govern the Web UI / non-MCP
endpoints (`/ws/ui`, `/drafts`, `/api`) — token + WebSocket-origin policy.
(Source: `internal/config/config.go` (`AuthConfig`).)

### 3.1 OAuth 2.1 authorization server (the OAuth transport)

> **Active when the OAuth transport is configured.** OAuth is in force exactly
> when `server.mcp.oauth.listen` is set (there is no separate enable flag); it
> applies to the **OAuth port only**. This subsection describes what that port
> does and the configuration an operator must supply — it names config fields and
> protocol roles only, never an address, endpoint URL, token, or secret. When no
> OAuth transport is configured, only the plain-port rules of § 3 apply.

When enabled, Shoka acts as **its own built-in OAuth 2.1 authorization server**
protecting the MCP resource, so a client can obtain a bearer access token instead
of being handed a static one.

- **Flow:** OAuth 2.1 **authorization-code** with **PKCE (`S256`) mandatory**;
  the `/token` exchange returns an access token and a **rotating** refresh token,
  and binds the audience to this server's MCP resource per RFC 8707. (Source:
  `pkg/oauth/server.go` (`AuthServer`, `NewAuthServer`).)
- **Discovery — by role, not by address:** the server publishes an RFC 9728
  **Protected Resource Metadata** document and an RFC 8414 **Authorization Server
  Metadata** document; the latter advertises the authorization and token endpoints
  and declares `response_types_supported: ["code"]`,
  `code_challenge_methods_supported: ["S256"]`, and
  `client_id_metadata_document_supported: true`. When a request is unauthorized,
  the `401`'s `WWW-Authenticate: Bearer` challenge carries the **`resource_metadata`**
  parameter (RFC 9728 § 5.1) pointing the client at the metadata document. A client
  discovers every endpoint from these documents — **the contract names the documents
  by role and never a literal URL.** (Source: `pkg/oauth/discovery.go`
  (`ProtectedResourceMetadataHandler`, `AuthorizationServerMetadataHandler`);
  `pkg/auth/auth.go` (`Authenticator`).)
- **Client identity — three registration paths, selected by `registration_mode`:**
  **CIMD** (default) — the client's `client_id` **is an https URL to its own
  client-metadata document**, which the server fetches and trusts only when the
  document's domain is trusted; **DCR** (B-63, RFC 7591) — the AS advertises a
  `registration_endpoint` and the client POSTs its metadata to `/register` for an
  opaque public `client_id` (the two postures cannot coexist — `registration_mode`
  picks which the metadata advertises); and **confidential** (B-71 Stage 3, below) —
  a UI-issued Client ID + Secret. For CIMD/DCR a domain is trusted only when it is a
  **"domain" entry in the dynamic domain store**, managed by the operator in the
  **web UI** (Settings → OAuth) — **default-deny** (no entries ⇒ no CIMD/DCR client
  may connect). Trust is no longer a config field (B-71 Stage 2e); the store is the
  sole runtime source. (Source: `pkg/oauth/cimd.go` (`Verifier`),
  `pkg/oauth/discovery.go` (`DiscoveryConfig`); `pkg/oauthstore`
  `TrustedDomain`; `internal/ui/manager.go` domain ops.)
- **A DCR registration is always PUBLIC — a confidential request is downgraded, never
  refused.** `/register` issues **no `client_secret`** and answers
  `token_endpoint_auth_method: "none"`. A client that POSTs `client_secret_basic` or
  `client_secret_post` is **registered as a public client and told so in the response**;
  RFC 7591 § 3.2.1 makes the registration response authoritative, so the client uses the
  returned metadata. It is downgraded rather than rejected **because the AS legitimately
  advertises those methods** for confidential pre-issued clients (below), and a conformant
  client may pick one from that list — refusing it leaves the client with nowhere to go
  and no way to connect. Confidential status is **operator-issued only** (it carries a
  scope grant); it can never be obtained by asking for it at `/register`. (Source:
  `pkg/oauth/register.go` `handleRegister`; `pkg/oauth/server.go`
  `resolveAuthorizeClient` — `Confidential` is set only from a UI-issued entry.)
- **Consent:** approval at `/authorize` is **per-domain**: the submitted credential is
  verified (hashed, constant-time) against the connecting client's domain's own stored
  consent, set by the operator in the web UI. A domain with **no per-domain consent**,
  or a client with **no domain entry** (and not a confidential client, below),
  **cannot be approved** — there is **no global consent fallback** (B-71 Stage 2e retired
  the `consent_credential` config key). The consent value is stored hashed and never
  returned. (Source: `pkg/oauth/server.go` (`AuthServer`);
  `pkg/oauthstore` (`Store`).)
- **Confidential pre-issued clients (Client ID + Secret) — B-71 Stage 3:** the operator
  may **pre-issue a Client ID + Secret** from the web UI (super-user only) for a Claude.ai
  custom connector. The secret is **shown once** and stored **hashed** (never retrievable);
  the credential carries a **scope** (enforced by the tools/call namespace gate) and a
  **finite expiry** (no indefinite). Such a client is **pre-authorized by issuance**, so
  `/authorize` grants consent on approval **without a consent credential** — the gate is the
  **secret at `/token`**, verified (`client_secret_basic` / `client_secret_post`,
  constant-time) **in addition to the mandatory PKCE**. `token_endpoint_auth_methods_supported`
  advertises these methods alongside `none`. Confidential auth is **additive** — the public
  CIMD/DCR/self (PKCE-only) path is unchanged. (Source: `pkg/oauth/server.go`
  (`AuthServer`); `pkg/oauthstore` (`Store`) confidential entry;
  `internal/ui/manager.go` `CLIENT_*` ops.)
- **Enablement prerequisites (operator-supplied, names only):** the OAuth
  transport activates by **setting `server.mcp.oauth.listen`** (there is no
  separate enable flag — presence is the switch). A production deployment also
  requires a **TLS-terminating reverse proxy** in front of Shoka (Shoka
  terminates no TLS itself), **`server.mcp.oauth.external_url`** set to the public
  URL (the field name — the URL value lives only in config), and **at least one
  trusted domain added in the web UI with its consent secret set** (Settings → OAuth) —
  these live in the dynamic domain store, not config. Global default token lifetimes are
  `server.mcp.oauth.access_token_ttl` / `refresh_token_ttl` / `authorization_code_ttl`
  (per-domain TTL overrides are set in the UI). The former
  `trusted_client_metadata_domains` / `consent_credential` keys are **deprecated**: they
  parse but are consumed once to migrate a not-yet-seeded deployment, then ignored.
  (Source: `internal/config/config.go`; `cmd/shoka/main.go` OAuth wiring.)
- **What an MCP client does (by port):**
  - **On the OAuth port** — discover the AS from the metadata documents (above), run
    the standard authorization-code + PKCE-`S256` handshake to obtain an access token,
    then present it as `Authorization: Bearer <access token>` on every MCP request.
    A request without a valid OAuth access token — including one carrying a static
    `server.auth.tokens` bearer — is refused with `401` and the `resource_metadata`
    challenge. (Source: `pkg/auth/auth.go` (`Authenticator`); per-port authenticators in
    `cmd/shoka/main.go`.)
  - **On the plain port** — no OAuth: `bearer_auth: false` ⇒ no auth;
    `bearer_auth: true` ⇒ `Authorization: Bearer <static token>` (validated against
    `server.auth.tokens`) on every request, per § 3. The OAuth token check is never
    installed on this port. (Source: `pkg/auth/auth.go` (`Authenticator`);
    `internal/config/config.go` (`PlainTransportConfig`).)

---

## 4. Tool catalog

v1 exposes **32 tools**: 31 always registered, plus `ask_the_librarian`, which is
registered **only when the LLM is configured** (§ 4.33). (Source:
`cmd/shoka/main.go`.)

```
get_server_info  list_projects  create_project  list_files  read_file
read_file_at_version  write_file  delete_file  append_to_file  patch_file
move_file  copy_file  restore_file_at_version  get_history  get_diff
read_summary  list_files_since  search_files  ask_the_librarian
list_deleted  revive_file  subscribe  unsubscribe  recover_project
delete_project  move_project  rename_project
create_namespace  delete_namespace  rename_namespace
namespace_health  namespace_recover
```

This catalog is **exhaustive**: a drift test (`cmd/shoka/tool_catalog_drift_test.go`)
parses the registered tool names from `main.go` and the `### 4.N` headings below and
fails if any registered tool lacks an entry — so the catalog cannot silently fall
behind registration again. The former conditional `translate_file` tool was
**retired** (see §4.17).

`subscribe` / `unsubscribe` register scoped file-change notifications delivered as
`notifications/message` (the B-45b subscription tools; § 4.23–4.24).

### 4.0 Common argument conventions

Apply to every tool unless noted:

- **`namespace`** — optional on every tool; defaults to `"default"` when absent or
  empty. (Source: every handler applies it, e.g. `internal/tools/file.go`
  (`ReadFileHandler`); storage resolves the path at
  `internal/storage/fs_git.go` (`getProjectPath`).)
- **`namespace` / `project_name` validation** — must match `^[A-Za-z0-9_-]+$`
  (alphanumeric, hyphen, underscore). Invalid names return a tool error. (Source:
  `internal/utils` (`IsValidName`), called by every handler.)
- **`if_match`** (`write_file`/`delete_file`/`append_to_file`/`patch_file`/
  `move_file`) — optional; when omitted, the optimistic-concurrency check is
  skipped. When present, the file's current `etag` must equal it or the call is
  rejected with a conflict. See § 5. It is the **only** integrity argument: there
  is deliberately no `sha256` argument on the partial-edit tools (see § 4.14/4.15).
- **`path`** — project-relative. Absolute paths and `..` traversal are rejected.
  (Source: `internal/storage/fs_git.go` `relWithin` and parallel checks.)
- **Errors** surface as a **tool-level result with `isError: true`** and a
  human-readable `content[0].text`; they are not JSON-RPC protocol errors. The
  structured errors are the etag conflict (§ 5) and the project-state refusals
  (`reason: "corrupted" | "dangerous" | "write_disabled"`; see § 7). (Source:
  handlers in `internal/tools/*.go`.)

> **ETag values are opaque to clients.** Use an `etag` only as `if_match` on the
> immediately-following `write_file`/`delete_file`. It is the SHA-256 of the
> file's content in the current implementation, but the protocol does not promise
> that and clients must not assume it. It is **not** a git commit hash and is
> **not** valid input to `read_file_at_version` (which takes a `commit_hash` from
> `get_history`).
- **Side effects:** read-only tools produce no commit and no webhook. Mutating
  tools commit and emit a webhook (§ 6). Listed per tool below.

### 4.1 `get_server_info`
- **Purpose:** report the server's configured public URLs and storage location.
- **Input:** none. (Source: `internal/tools/info.go` (`GetServerInfoInput`).)
- **Output:** `external_url`, `http_listen`, `mcp_listen`, `storage_base_dir`
  (all strings), plus the write-ahead-log status: `wal_pending` (int — entries
  awaiting a background git commit), `wal_write_disabled` (bool — true when the
  WAL has backed up past its threshold and writes are refused), and
  `wal_oldest_entry_age_seconds` (number). These mirror the metrics endpoint
  (§ 7) so operators without Prometheus can observe write-path health over MCP.
  (Source: `internal/tools/info.go`.)
- **Errors:** none expected. **Side effects:** none.

### 4.2 `list_projects`
- **Purpose:** list projects, across all namespaces or scoped to one.
- **Input:** `namespace` (string, **optional**). When omitted, projects from
  **all** namespaces are returned; when given, only that namespace's projects.
- **Output:** `projects` (array of strings; empty array if there are no matching
  projects). Each entry is a `"<namespace>/<name>"` string — the namespace prefix
  is present in **both** modes. Sorted ascending (namespace, then name).
  - `list_projects()` → e.g. `["rohrpost/rohrpost-dev", "shoka/maintenance"]`
  - `list_projects(namespace="shoka")` → e.g. `["shoka/maintenance"]`
- **Filtered to the caller's read scope.** A project the caller has no `LevelRead`
  grant for is not listed. An empty array therefore means "no project you may read",
  which is not the same as "no project exists" — see § 8 on per-namespace ACLs.
  (Source: `internal/tools/project.go` (`ListProjectsHandler`).)
- **Side effects:** none. Read-only: no lock, no git access.

  > **Shape note (2026-05-30, B-22 / B-13):** entries are the prefixed
  > `"<namespace>/<name>"` form in both the unscoped and scoped cases — one shape,
  > merely filtered when a namespace is given. This restores the shape B-13
  > originally documented. An omitted `namespace` means **all namespaces**, not
  > the `"default"` namespace. (Source: `internal/tools/project.go`;
  > `internal/storage/namespace.go`.)

### 4.3 `create_project`
- **Purpose:** create a project and initialize its Git repository.
- **Input:** `namespace` (optional, default `"default"`), `project_name` (string,
  **required**).
- **Output:** `message` (string).
- **Side effects:** `git init` the project directory (no commit is produced);
  emits a **`project_created`** webhook (no `commit_hash`). Creating an existing
  project is a no-op success. (Source: `internal/tools/project.go`
  (`CreateProjectHandler`); `internal/storage/fs_git.go` (`CreateProject`).)

### 4.4 `list_files`
- **Purpose:** list files (non-recursive) in a project path, optionally with
  summaries.
- **Input:** `namespace` (opt), `project_name` (**required**), `path` (opt,
  default project root), `include_summaries` (bool, opt, default `false`).
- **Output:** `files` (array; directories carry a trailing `/`); `modified_at`
  (object: entry → RFC3339 timestamp; **always present**, keyed by every entry in
  `files`, directories included); `summaries` (object: file →
  `{frontmatter, heading, etag, modified_at}`) present only when
  `include_summaries`. `.git`, `.drafts` and `.shoka` are never listed — **not**
  by a name filter, but because the listing is served from the **catalog** of
  managed files, so nothing outside the managed set can appear at all. **No status
  filtering** — every file is returned regardless of frontmatter `status`.
  (Source: `internal/tools/project.go` (`ListFilesHandler`);
  `internal/storage/fs_git.go` (`ListFiles`).)
  > `modified_at` is the **file-system mtime** (`os.Stat().ModTime()`) in RFC3339
  > **nanosecond** precision, UTC. It reflects the **working tree**, not the git
  > audit log, so it is available immediately after a write. It shares its source,
  > format, and timing with `read_summary`'s `modified_at` **by design** — for any
  > path that exists, `read_summary.modified_at`, `list_files.modified_at[<path>]`,
  > and (when `include_summaries` is set) `summaries[<path>].modified_at` return the
  > **same string** at the same moment. (`get_history` still returns git commit
  > times, which is the correct semantic for a history listing.) Directory mtimes
  > are included for consistency but typically change only when entries are added or
  > removed, not when a child's contents change.
  > Removed in the storage redesign: the `include_versions` argument and the
  > `versions` output map. Callers that want an etag pass `include_summaries`
  > (each summary carries `etag`) or call `read_file`.
- **Side effects:** none.

### 4.5 `read_file`
- **Purpose:** read a file's full content plus its current etag.
- **Input:** `namespace` (opt), `project_name` (**required**), `path`
  (**required**).
- **Output:** `content` (string), `etag` (string — opaque; SHA-256 of the
  content). Pass `etag` as `if_match` on a later write/delete. (Source:
  `internal/tools/file.go`; `internal/storage/fs_git.go` `ReadFileWithETag`.)
- **Errors:** missing file, or project in `dangerous` state → `isError: true`.
  **Side effects:** none.

### 4.6 `read_file_at_version`
- **Purpose:** read a file's content as of a specific commit (e.g. to recover a
  deleted or superseded version). This is the "past access" API and is git-backed.
- **Input:** `namespace` (opt), `project_name` (**required**), `path`
  (**required**), `commit_hash` (string, **required** — a **git commit hash** from
  `get_history`; *not* an `etag`).
- **Output:** `content` (string).
- **Errors:** unknown hash or path-not-in-that-commit → `isError: true`.
  **Side effects:** none. (Source: `internal/tools/file.go`;
  `internal/storage/fs_git.go` `ReadFileAtVersion`.)

### 4.7 `write_file`
- **Purpose:** create a new file **or overwrite an existing one** — writing to a
  path that already exists replaces its whole content (no separate `delete_file`
  is needed). The overwrite is safe because git is the backstop: every write is an
  atomic commit, so the prior content stays recoverable via `get_history` /
  `read_file_at_version`. `if_match` is the **optional** optimistic-concurrency
  guard, not an existing-path gate — omit it and the overwrite always proceeds;
  supply the file's current etag and the write is rejected with a conflict if the
  file changed since (§ 5). The file system is updated synchronously; the git
  commit is performed in the background (§ 7).
- **Input:** `namespace` (opt), `project_name` (**required**), `path`
  (**required**), `content` (string, **required**), `if_match` (string, optional
  — the etag the file is expected to be at; omit to skip the check; see § 5),
  `content_encoding` (string, optional — `"utf8"` (default, or omitted) treats
  `content` as literal text; `"base64"` decodes `content` from standard base64 to
  raw bytes before writing, for byte-faithful ingest of an existing file whose
  bytes may not be valid UTF-8). The decode happens server-side, before the
  ordinary guarded write path — there is no separate ingest path.
- **Output (success):** `message` (string), `etag` (string — the new content
  etag).
- **Output (conflict):** `isError: true`; structured `conflict: true`,
  `current_etag: <etag>` (see § 5).
- **Output (project-state refusal):** `isError: true`; structured
  `reason: "corrupted" | "dangerous" | "write_disabled"` (no etag; see § 7).
- **Output (ingest refusal, `content_encoding: "base64"` only):** `isError: true`;
  structured `reason: "format_rejected"` when `path` is outside the ingest
  allowlist — the closed set `.md`/`.markdown`/`.json`/`.yaml`/`.yml`
  (case-insensitive; an extensionless path is rejected) — or
  `reason: "invalid_encoding"` when `content_encoding` is unrecognised or
  `content` is not valid base64. The allowlist is enforced **only** on the base64
  ingest path; a plain (`utf8`) write is unrestricted.
- **Side effects:** synchronous atomic file write + WAL append; a background
  git commit (`Update <path>`) and a **`file_written`** webhook with `commit_hash`
  follow asynchronously. (Source: `internal/tools/file.go`;
  `internal/storage/fs_git.go` write path + `commit.go`.)

### 4.8 `delete_file`
- **Purpose:** remove a file from the current tree; the deletion is committed in
  the background. History is preserved — content remains recoverable (§ 7).
- **Input:** `namespace` (opt), `project_name` (**required**), `path`
  (**required**), `if_match` (string, optional — omit to skip the check).
- **Output (success):** `message` (no etag — the file is gone).
- **Output (conflict):** `isError: true`; `conflict: true`, `current_etag`
  (see § 5).
- **Output (project-state refusal):** `isError: true`; `reason` (see § 7).
- **Side effects:** synchronous file removal + WAL append; a background commit
  (`Delete <path>`) and a **`file_deleted`** webhook with `commit_hash` follow.
  (Source: `internal/tools/file.go`; `internal/storage/fs_git.go`.)

### 4.9 `get_history`
- **Purpose:** commit history for a project or a single file.
- **Input:** `namespace` (opt), `project_name` (**required**), `path` (opt — empty
  = whole-project history), `limit` (int, opt, default `10`), `since` (string,
  opt — an RFC3339 timestamp or a commit hash; **exclusive**).
- **Output:** `history` — array of
  `{hash, author, date, message, committer, commitDate}` (`date` and `commitDate`
  are RFC3339). `author`/`date` are the authorship pair and `committer`/`commitDate`
  the commit pair; for a commit Shoka itself made they are the same, and they differ
  for history written by any other means. When `since` is set, results are filtered
  to commits after that point then truncated to `limit`.
  > **Key style:** `commitDate` is camelCase where most of the MCP surface is
  > snake_case (`current_etag`, `links_rewritten`, `modified_at`); `get_diff`'s
  > `fromHash`/`toHash`/`oldStart` share the camelCase style. It is documented as
  > it is emitted, not as it ought to be spelled — renaming it is a breaking change
  > under § 1 and is not made here.
  (Source: `internal/storage/storage.go` (`CommitInfo`) — the emitted struct;
  `internal/tools/file.go` (`GetHistoryHandler`).)
- **Side effects:** none.

### 4.10 `read_summary`
- **Purpose:** context-efficient view of a Markdown file — **never returns the
  full body**.
- **Input:** `namespace` (opt), `project_name` (**required**), `path`
  (**required**).
- **Output:** `frontmatter` (object; empty if absent/malformed), `heading`
  (first heading), `excerpt` (first paragraph, capped at **200 runes**), `size`
  (int, bytes), `etag` (opaque content SHA-256), `modified_at` (working-tree
  filesystem mtime, `os.Stat().ModTime()`, RFC3339 **nanosecond** precision, UTC).
  `modified_at` shares its semantics with `list_files.modified_at` **by design** —
  the same path returns the **same string** in both (and in `list_files`
  summaries) at the same moment, available immediately after a write without
  waiting for the background git commit. (Source: `internal/tools/summary.go`;
  `docs/conventions/frontmatter.md`.)
- **Side effects:** none.

### 4.11 `list_files_since`
- **Purpose:** list files changed after a point in time/history, with the kind of
  change.
- **Input:** `namespace` (opt), `project_name` (**required**), `since` (string,
  **required** — RFC3339 timestamp or commit hash, exclusive).
- **Output:** `changes` — array of `{path, hash, kind}` where `kind` is one of
  `added`, `modified`, `deleted`. (Source: `internal/tools/discovery.go`
  (`ListFilesSinceHandler`); `internal/storage/discovery.go` (`FileChange`).)
- **Side effects:** none.

### 4.12 `search_files`
- **Purpose:** find files by filename and/or content. Two modes: `exact`
  (default) is case-insensitive **substring** search; `hybrid` additionally ranks
  by term overlap and by meaning. Reaches retired/`failed` documents (no status
  filtering) — see `docs/conventions/failure-records.md`.
<a id="clause-search-limit"></a>

- **Input:** `namespace` (opt), `project_name` (**required**), `query` (string,
  **required**), `search_in` (string, opt — `filename` | `content` | `both`;
  default `both`), `mode` (string, opt — `exact` (default) | `hybrid`), `limit`
  (int, opt — hybrid only; default 10; bounds the non-substring **additions**,
  never the substring matches), `from` / `to` (string, opt — `YYYY-MM-DD`).
  **There is no `band`** — a request naming one is refused, and the reason is under
  [`ask_the_librarian`](#clause-ask-band), which is the tool that carries it.

- **`from` / `to` — the date range.** They narrow the search to the documents whose
  **time** falls in `[from, to]`, inclusive, and a document's time is resolved in two
  steps:
  1. **the date in its filename**, when the name carries one (a leading `YYYY-MM-DD`,
     `YYYY_MM_DD`, `YYYY.MM.DD` or `YYYYMMDD`, or the first bounded hyphenated date later
     in the basename) — what the document says it is about;
  2. **the day its last commit landed** (UTC), when the name carries no date.

  So `2026-08-19-note.md` is in a 2026-08-19 range whenever it was committed, and
  `notes.md` is in the range its last commit landed in. Either end may be omitted, which
  leaves that end open; omitting both searches the whole project. Both modes accept them,
  and every part of a `hybrid` answer is narrowed alike — substring, term and semantic.
  - **A document with neither is outside every range** — no date in its name and no
    landed commit, which in practice is a file written milliseconds ago whose commit has
    not landed yet. With no range given it is searched as it always was, and it is
    retrieved FIRST, because a document that has just arrived is the newest thing in the
    project.
  - Where results are ordered by recency and two documents cannot be separated by step 1
    — the same day in both names, or no date in either — the **landed instant** breaks
    the tie, to the second.
  - A malformed date (not `YYYY-MM-DD`, an impossible month/day, a year outside
    0001–9999) or a `from` later than `to` is an **error**, never silently ignored.
  - The range bounds what is **walked**, not what is returned: documents outside it are
    never read (`exact`) and their postings are never decoded (`hybrid`).
<a id="clause-search-exact-output"></a>

- **Output (`mode: "exact"`):** `matches` — array of `{path, snippet, offset}`:
  - `path` — always present.
  - `snippet` — omitted for a **filename-only** match: the query's words are in the
    name and not in the text, so there is no excerpt and no position. Content
    snippets are bounded, ≤100 runes/side.
  - `offset` — the 0-based line the snippet starts at, omitted when `0` (which is
    also what a filename-only match carries).

  The response may additionally carry `truncated` (when the answer stopped short —
  see below) and `notice` (when the answer is **empty** and an embedding backend is
  configured, hinting at `mode:"hybrid"`). **This mode still makes no embedding
  call**, `notice` included: whether a backend is configured is a configuration
  check, not a network call.

  **What is unchanged since v1** is the substring **semantics** and the **walk
  order** — the same walk, bounded by the same ceiling, in both modes. The wire
  bytes are not. This mode has gained `offset` (2026-06-21), `notice` (2026-07-26)
  and `truncated` (2026-08-19) since this contract was written, so `truncated` is
  the **third** field added to it, not the first, and a complete answer does not
  serialize exactly as it did at v1.

  **`match` is omitted in this mode, and only in this mode.** The derivation's rows
  carry provenance; `internal/storage/discovery.go` (`ExactRows`) drops it at the
  boundary, and `internal/tools/exact_json_test.go`
  (`TestExactModeJSONIsUnchanged`) compares the bytes.
  > **Standing of this clause (recorded 2026-08-20).** Nothing reads the absence.
  > The one client that parses the shape ignores unknown properties; `ExactRows`
  > exists only to keep this clause and has no other caller; its guard exists only
  > to guard it. The clause's only dependants are its own mechanism and its own
  > test. The guard's golden was authored on **2026-08-19** from the behaviour of
  > that day: it detects change from that date forward and is **not** a record of
  > the v1 wire bytes. The clause is kept and stated with its standing rather than
  > removed, and the guard stands.
- **Output (`mode: "hybrid"`):** the same `matches` rows, each additionally
  carrying provenance (`match`), up to two orthogonal scores (`similarity`,
  `lexical`), a second position (`chunk_offset`) and where within that part the
  passage that scored it begins (`window_offset`), plus the answer-level
  `degraded` and `notice` — and, when the semantic index does not hold every
  document of the project, `unindexed`:
  - `match` — provenance: `"exact"` (contained the query as a substring),
    `"semantic"` (surfaced by vector similarity), `"lexical"` (surfaced by term
    overlap alone), or `"both"` (substring **and** a top semantic hit).
  - <a id="clause-search-similarity"></a>
    `similarity` — the file's real cosine to the query, in ~0..1, computed for
    **every** result including substring matches. Never a fake `1.0`. Absent
    (null) when the file has no stored vector, which is not the same as `0.0`.
  - `chunk_offset` — the 0-based start line of the file's **best part** against the
    query: the same part whose cosine is reported in `similarity`. For a `semantic`
    or `lexical` hit it equals `offset`; only an `exact` hit makes the two differ,
    because there `offset` is the literal substring's own line and the best part was
    never consulted. Absent when no part position was determined (nothing embedded,
    or the store was unreadable) — which is **not** the same as line `0`, an
    ordinary and common part start.
  - <a id="clause-search-window-offset"></a>
    `window_offset` — where, **within the best part**, the passage that produced
    `similarity` begins: a 0-based **byte** offset from the part's own start. A part
    the embedder takes whole is embedded as one window and carries `0`. A part the
    embedder would not take whole is embedded as **overlapping windows** of its text
    — the chunk stays one row, one `chunk_offset`, one `similarity` — and its
    `similarity` is the **best** of its windows; this names the window that won. It
    is decided where the question meets the chunk and carried, never re-derived by a
    consumer. **Present exactly when `chunk_offset` is**, and absent — not `0` —
    when no part was measured. Its scale is bytes of the document's own text, the
    same unit `read_file` returns. **The `snippet` of a `semantic` or `lexical` row
    begins here** (since 2026-09-06): it is the passage that scored, grown one
    index at a time toward whichever neighbouring index scored higher against the
    query — across chunk boundaries for Markdown, never past the ends of a chunk
    the document's own structure closes (a JSON member, a YAML element), never
    into text the query was not measured against — to the same rune cap as before.
    An `exact` row's `snippet` is still the substring's own context.
    (Source: `pkg/document/chunk.go` (`Meets`, `WindowOffset`);
    `pkg/document/excerpt.go` (`Excerpt`);
    `pkg/search/answer.go` (`rows`).)
  - <a id="clause-search-lexical"></a>
    `lexical` — the file's BM25 score for the query's **terms**. Unbounded, so
    comparable only against other `lexical` values for the same query. Absent when
    no query term occurs in the file. This is what makes a multi-word query work:
    substring search asks whether the file contains the query as one literal
    phrase, which for a multi-word query is almost always false.
  - <a id="clause-search-resembles"></a>
    `resembles` — how alike this row is to an **earlier row of the same answer**:
    `{path, similarity}`, where `similarity` is the largest cosine between this
    row's best passage and the best passage of any row **above** it, and `path`
    names the row that cosine was measured against. The passages compared are the
    ones whose cosines the rows already report in `similarity`, so the value is a
    statement about what a reader would actually be shown — and about **this
    answer's rows only**, never about the corpus. Twenty rows that are twenty
    restatements of one document all point backward at it; twenty distinct rows
    carry only the answer's topical background.
    - It is a **fact, not a judgement**: no threshold makes a row "redundant",
      nothing is dropped, reordered or retried because of it. Its scale is the
      **embedder's**, not comparable across embedders or deployments, and this
      contract deliberately states no floor, bar or typical value for it. Read
      it as contrast **within** one answer — this row's value and pointer
      against the same answer's other rows — never against an absolute bar.
      What survives a change of embedder is exactly that reading: which rows
      restate which. The named `path` is scale-free.
    - **Absent** when no earlier row could be measured against this one: the
      **first row** of every answer, **every row of a degraded answer** (that
      route computes no cosines), and any row whose document has **no stored
      vector**. Absence means "not measured", which is **not** a resemblance of
      `0.0` — that would be a measurement.
    - `mode:"exact"` never carries it (that mode never embeds, so nothing is
      measurable), which keeps the exact-mode output shape unchanged.
    - The web UI's search (the `SEARCH_RESULT` frame) carries the same rows;
      today that frame is `mode:"exact"`-only, so the field is absent there, and
      the web client does **not** render it — stated plainly rather than left as
      a wired field nobody shows.
    (Source: `pkg/search/spread.go` (`resemblance`);
    `pkg/search/answer.go` (`MakeResult`).)
  - **Ordering** has **three tiers**, in this order:
    1. **ranked** — the rows reciprocal-rank fusion of the similarity ranking and
       the lexical ranking placed, in RRF order. Two signals agreeing outranks one
       signal alone, and a raw BM25 score never dominates a cosine merely by being
       a larger number: they are combined by rank, not by value.
    2. **scored but unranked** — rows carrying a score that neither retrieval
       ranked (a substring match's cosine, typically), ordered **by path**.
    3. **unscored** — rows with neither signal, last, in walk order.

    When **no row carries a lexical signal at all** there is nothing to fuse, and
    the scored rows are ordered by **similarity alone** rather than by RRF.
    (Source: `pkg/search/answer.go` (`orderByRanking`).)
  - <a id="clause-search-superset"></a>
    **Substring matches are never dropped by `limit`**, so hybrid recall is a strict
    superset of exact recall: `limit` bounds the non-substring additions only, and the
    substring half of a `hybrid` answer is the same walk with the same ceiling
    `mode: "exact"` has. What both modes now have is that ceiling — see `truncated`.
    > **This is a promise, not merely a consequence.** Half of it is architecture:
    > both modes raise the same substring derivation with the same single exported
    > ceiling (`pkg/search/field.go` (`PhraseSeats`)), so there are not
    > two numbers that could drift apart. The other half is one conditional:
    > `pkg/search/candidates.go` (`arranged`) counts a row against
    > `limit` only when the row is not `exempt`, and a row the substring walk found
    > is exempt — nothing structural stops that condition being deleted. A statement
    > a client may rely on, half of which is held by a single condition, is a
    > promise and is worded as one; the guard is
    > `TestTheLimitDoesNotBoundTheSubstringHalf`.
  - `degraded: true` + `notice`. There are **four** causes, each with its own
    notice text:

    | cause | `notice` |
    |---|---|
    | the semantic index could not be read | `Semantic search index could not be read; returning exact and term matches only.` |
    | no embedding backend is configured | `Semantic search is not configured; returning exact and term matches only.` |
    | the backend is unreachable | `Semantic search backend is unavailable; returning exact and term matches only.` |
    | the index is still building | `Semantic index is still building; results are partial.` |

    **Term scoring still runs** — a degraded hybrid search returns substring and
    term matches, ranked, rather than failing or falling back to substring alone.
    The first three degrade *instead of* the meaning retrieval, so their rows carry
    no `similarity`; the fourth is set **after** a successful meaning retrieval, so
    a still-building answer's rows **do** carry `similarity`.
    (Source: `internal/storage/hybrid_search.go` (`SearchFilesHybrid`).)
<a id="clause-search-empty-hybrid"></a>

  - `notice` is also present when `matches` is **empty** and the answer is not
    `degraded`, stating that no document contains any of the query's words and none
    resembled it — `degraded` stays `false`, because both derivations ran.

    | cause | `notice` |
    |---|---|
    | both derivations ran and neither returned a row | `No document contains any of the query's words, and none resembled the query closely enough to return.` |

    It is not a verdict: not *searched and not found*, and no statement about what the
    project contains. `mode:"exact"` has carried its own empty-answer notice since
    2026-07-26 and is untouched by this clause.
    (Source: `internal/storage/hybrid_search.go` (`SearchFilesHybrid`,
    `emptyHybridNotice`).)
<a id="clause-search-unindexed"></a>

- **`unindexed` (hybrid only).** How many of the project's documents the **semantic
  index does not hold**, as of the index build that last finished. It is a fact about
  the CORPUS the search ran over, not about the answer: the rows are what they always
  were, ranked over the documents the index has.
  - **Absent** means one of two things, and they are distinguishable: the index holds
    every document of the project, or **its first build has not finished** — and that
    second case is already `degraded: true` with the *still building* notice. A client
    reading `unindexed` absent together with `degraded` absent is being told the index
    is whole.
  - **It is not `degraded`, deliberately.** `degraded` means a **derivation did not
    run**, and the notices say so — every one of them ends *"returning exact and term
    matches only"*, which is false of an answer whose term and meaning halves both ran
    and fused over an index that is merely short. So a short index is reported beside
    `degraded` and never inside it; an answer can carry both (the backend was
    unreachable **and** the index is short) or either alone.
  - **What a client can do with it.** A document the index does not hold can still be
    found by `mode:"exact"` and by the term half — it is absent from the **meaning**
    half alone, so a query whose answer depends on meaning is answering over fewer
    documents than the project has. Whether that matters is the client's judgement:
    this clause states the count and stops. There is **no threshold** here, and no
    statement about which documents they are.
  - **Why a document is missing** is not in the answer, because a search is not where
    that is known. It is the embedding backend refusing a document's text, and it is
    reported where an operator reads it (a `WARN` naming the path and the endpoint's
    own words).
  (Source: `internal/storage/vector_worker.go` (`reconcileProjectVectors`,
  `unindexedIn`); `internal/storage/vector_store.go` (`VectorUnindexed`,
  `concludeVectorPass`); `internal/storage/hybrid_search.go` (`HybridSearchResult`);
  `internal/tools/discovery.go` (`SearchFilesHandler`).)
<a id="clause-search-spread"></a>

- **`spread` (hybrid only).** One figure for the whole answer: the **standard
  deviation of the `resembles` values its rows carry**, over this one answer.
  Standard deviation rather than variance, deliberately: it reads on the values'
  own scale — the same scale `similarity` and `resembles.similarity` report —
  where a variance reads in that scale's square, and only one of the pair is
  carried because each is a monotone function of the other.
  - **Why a client is given it.** A corpus cannot be held at once or scored in
    full: the ranked halves keep a bounded number of seats, and everything
    below the cut is unseen. An answer is therefore the best of what was
    **kept** — which can be the best of the wrong **neighbourhood**. That local
    optimum is what the seats buy, and the rows cannot show whether it
    happened: an answer drawn from one cluster and an answer drawn from across
    the corpus are each a list of paths and values, and read alike. The spread
    of the carried values is the fact that says which this answer is — values
    that do not spread mean the selection did not leave one neighbourhood;
    values that spread mean it did. What a client does with that — put a
    different question, other words, another range, another angle — is the
    client's, and the bar for deciding is the client's too: this clause states
    the fact and stops.
  - It is a **fact, not a judgement**: nothing is dropped, reordered or retried
    because of it, and this contract states **no floor, no bar and no typical
    value** for it. Its scale is the **embedder's**, like the values it
    summarizes, so it is not comparable across embedders or deployments; a
    caller reads it beside the same answer's rows and against its own
    deployment's answers, which is where a calibration can be honest.
  - **Absent** when the answer carries no `resembles` values at all — a
    **one-row answer**, **every degraded answer**, an answer whose rows have
    **no stored vectors**. Absence means "not measured", with exactly the
    meaning `resembles` absence has — it is **not** a spread of `0.0`, which
    would be a measurement (of an answer whose carried values are all alike).
  - `mode:"exact"` never carries it (that mode never embeds, so no row carries
    a value to measure), which keeps the exact-mode output shape unchanged.
  - The web UI's `SEARCH_RESULT` frame carries the field structurally; that
    frame's route is `mode:"exact"`-only today, so it is absent there, and the
    web client does **not** render it — stated plainly rather than left as a
    wired field nobody shows.
  (Source: `pkg/search/spread.go` (`spreadOf`);
  `pkg/search/answer.go` (`MakeResult`);
  `internal/tools/discovery.go` (`SearchFilesHandler`).)
<a id="clause-search-truncated"></a>

- **`truncated` (both modes).** A boolean, **absent when false**. `true` means a
  candidate **ranked outside** and did not get a seat: the search **stopped** rather
  than **ended**, there was more out of reach of this answer, and narrowing the
  question brings it within reach.
  - **Where the seats are.** A corpus cannot be held at once or scored in full, so
    every derivation ranks and seats. The substring walk carries at most 200 matches
    in either mode; past that the walk stops. In `hybrid` the two ranked derivations
    — the meaning ranking and the term ranking — each hold a bounded number of seats
    set from the caller's `limit`, and what falls outside those is the same fact under
    another name. The mark reports **all** of them, and does not say which: a client
    acts on it the same way whichever seats overflowed.
  - **Filling is not overflowing.** Seats that are exactly full refused nobody, and
    that is not the mark. The mark is written where a candidate arrives and finds them
    taken.
  - It is deliberately a boolean and not a count. Counting what was passed over means
    walking exactly what the ceiling exists to avoid walking, so the field carries the
    one fact that costs nothing to know.
  - Absent/`false` is the strong statement: nothing ranked outside anything, so the
    answer holds **every** match there is.
  - Read it beside `spread`. Rows that are alike **and** an overflow means the seats
    may have gone to restatements of one thing and what was wanted never got near
    them; rows alike with no overflow means the corpus holds no more; rows that
    spread means the question landed.
  - The two moves that shrink an answer are **adding a query term** (`hybrid` ranks by
    BM25, so a document carrying every term outranks documents carrying one) and
    **narrowing `from`/`to`**.
  (Source: `internal/tools/discovery.go` (`SearchFilesHandler`);
  `internal/storage/discovery.go` (`SearchFiles`);
  `internal/storage/hybrid_search.go` (`SearchFilesHybrid`);
  `pkg/search/candidates.go` (`C.admit`, `C.Then`);
  `pkg/search/rrf.go` (`C.RRF`).)
- **Side effects:** none. `hybrid` embeds the query **once**; `exact` never
  embeds.

### 4.13 `move_file`
- **Purpose:** rename or move a file **within one project** as a single atomic,
  history-preserving git commit — a **pure path change**. Same-namespace,
  same-project only; cross-project move is not supported.
  > **Inbound-link rewriting is currently DISABLED** (2026-06-03). A move no longer
  > updates internal Markdown links that point at the moved file; `links_rewritten`
  > is **always `0`**. The field is retained in the response shape so re-enabling
  > link auto-update later (once a reverse-link index exists) is additive, not a
  > breaking change. See backlog B-33.
- **Input:** `namespace` (opt), `project_name` (**required**), `source_path`
  (**required**), `target_path` (**required**), `if_match` (string, optional —
  dual semantic: validates the **target's** etag when the target already exists
  (explicit overwrite), otherwise the **source's** etag).
- **Output (success):** `new_etag` (string — the destination's content etag),
  `links_rewritten` (int — **always `0`**: link auto-update on move is disabled,
  see Purpose; field retained for forward compatibility), `message`.
- **Output (conflict):** `isError: true`; structured `conflict: true`,
  `current_etag: <etag>`. A target that already exists with **no** `if_match` is
  refused (a move never silently overwrites); the conflict carries the target's
  etag. A stale `if_match` carries the relevant file's current etag (see § 5).
- **Output (project-state refusal):** `isError: true`; structured
  `reason: "corrupted" | "dangerous" | "write_disabled"` (see § 7).
- **Side effects:** one synchronous atomic operation (write destination, remove
  source) + a single WAL `move` entry; one background git commit
  (`Move <source> -> <target>`, history-preserving via blob identity) and a
  **`file_moved`** webhook with `commit_hash` follow asynchronously. A
  `file.move` NOTIFY (carrying `source_path` and `path`) is dispatched to other
  `/ws/ui` connections. **No other file's content changes** — a move is a pure
  rename; inbound-link rewriting is disabled (see Purpose). The goldmark-based
  rewriter is retained dormant for future re-enablement.
  (Source: `internal/tools/file.go`; `internal/storage/move.go`,
  `linkrewrite.go`, `commit.go`.)

### 4.14 `append_to_file`
- **Purpose:** insert text into a file **without resending the whole file** — the
  partial-edit complement to `write_file` for large append-mostly source-of-truth
  (`backlog.md`, `journal.md`). The splice is computed **server-side on the file's
  current faithful bytes under the per-file lock**; only the inserted fragment (and
  the anchor, if any) is LLM-mediated. (Backlog B-36.)
- **Input:** `namespace` (opt), `project_name` (**required**), `path`
  (**required**), `content` (string, **required** — inserted **verbatim**; the
  server adds **no** newline, so the caller owns all newline placement),
  `position` (string, opt — `end` (default) | `before` | `after`), `anchor`
  (string — **required** when `position` is `before`/`after`, and **rejected**
  when `position` is `end`), `if_match` (string, opt — see § 5).
- **Anchor uniqueness (structural):** for `before`/`after`, `anchor` must occur in
  the file **exactly once**. **Zero matches → error** (`anchor not found in file`);
  **two or more → error** (`anchor is ambiguous: N matches; include more
  surrounding context to make it unique`). The server **never guesses** which
  match was meant — pass enough surrounding context to be unique.
- **Newline semantics:** `content` is inserted byte-for-byte at the chosen point —
  end-append concatenates it at EOF; `before`/`after` insert it immediately
  before/after the anchor occurrence. No separator is injected; if you want a
  trailing newline, include it in `content`.
- **Output (success):** `message` (string), `etag` (string — the new content etag
  of the **whole** file).
- **Output (anchor/argument error):** `isError: true`; human-readable `text`
  (anchor not-found / ambiguous; missing-anchor-for-before/after;
  anchor-with-end). These are **not** conflicts and carry no `current_etag`.
- **Output (conflict):** `isError: true`; structured `conflict: true`,
  `current_etag: <etag>` (stale `if_match`; see § 5).
- **Output (project-state refusal):** `isError: true`; structured
  `reason: "corrupted" | "dangerous" | "write_disabled"` (see § 7).
- **Side effects:** identical to `write_file` — synchronous atomic file write +
  WAL append; a background git commit (`Update <path>`) and a **`file_written`**
  webhook with `commit_hash` follow; a `file.write` NOTIFY is dispatched to other
  `/ws/ui` connections. An append/patch is, to every observer, **just a file
  write** (no new commit kind, no new NOTIFY kind). (Source:
  `internal/tools/partialedit.go`; `internal/storage/partialedit.go`,
  `fs_git.go` `writeTransformed`.)

### 4.15 `patch_file`
- **Purpose:** replace **one unique occurrence** of `old_string` with `new_string`
  (`str_replace`-style) — the partial-edit complement to `write_file` for flipping
  a `status:` line or updating a single paragraph without resending the whole file.
  The replace is computed **server-side on the file's current faithful bytes under
  the per-file lock**; only `old_string` and `new_string` are LLM-mediated.
  (Backlog B-36.)
- **Input:** `namespace` (opt), `project_name` (**required**), `path`
  (**required**), `old_string` (string, **required** — must be non-empty and occur
  **exactly once**), `new_string` (string, **required** — **may be empty** to
  delete the matched span), `if_match` (string, opt — see § 5).
- **Uniqueness (structural):** `old_string` must occur **exactly once**. **Zero
  matches → error** (`old_string not found in file`); **two or more → error**
  (`old_string is ambiguous: N matches; include more surrounding context to make
  it unique`). The server **never guesses**. The required exact match of
  `old_string` is itself a positional integrity check — the patch applies only if
  the expected text is actually there.
- **Output (success):** `message` (string), `etag` (string — the new content etag
  of the **whole** file).
- **Output (match/argument error):** `isError: true`; human-readable `text`
  (`old_string` not-found / ambiguous / empty). Not a conflict; no `current_etag`.
- **Output (conflict):** `isError: true`; structured `conflict: true`,
  `current_etag: <etag>` (stale `if_match`; see § 5).
- **Output (project-state refusal):** `isError: true`; structured
  `reason: "corrupted" | "dangerous" | "write_disabled"` (see § 7).
- **Side effects:** identical to `write_file` (see § 4.14 side effects — same WAL
  entry, background `Update <path>` commit, `file_written` webhook, `file.write`
  NOTIFY). (Source: `internal/tools/partialedit.go`;
  `internal/storage/partialedit.go`, `fs_git.go` `writeTransformed`.)

> **Byte-fidelity (B-16) note for `append_to_file`/`patch_file`.** These tools
> **reduce** but do not eliminate the LLM byte-fidelity risk. Homoglyph /
> Unicode-normalization substitution happens *inside the model* before the tool
> call, so no server-side check can detect a substitution the model already made
> in the fragment it sends — and there is deliberately **no `sha256` argument** (a
> whole-file hash would require the caller to have built the whole file, defeating
> the purpose; a fragment hash would cover the same already-corrupted bytes and
> catch nothing — see backlog B-16/B-36). What these tools *do* deliver is **range
> reduction**: the bytes the model must re-utter shrink from the whole document to
> the changed span, cutting the exposed surface by orders of magnitude. `if_match`
> and the exact `old_string`/`anchor` match are the integrity guarantees; both are
> stronger than a fragment hash and free.

### 4.16 `recover_project`
- **Purpose:** recover a project stuck in `corrupted` (uncommitted working-tree
  drift) by **re-syncing its write-path baseline to the actual on-disk git HEAD** and
  clearing a **false** corrupted flag. The recovery for a project that an external
  HEAD move (a host `git reset`, an out-of-band `git add` landing/revert) stranded as
  unwritable even though the working tree is clean. **Non-destructive:** it neither
  commits nor discards working-tree content.
- **Input:** `namespace` (opt), `project_name` (**required**).
- **Output:** `namespace`, `project`, `state` (`healthy` | `corrupted` |
  `dangerous`), `recovered` (bool — true iff now healthy/writable), `message`.
- **Behaviour:** a clean-on-disk project is restored to `healthy` and writes are
  re-enabled. A project with **genuine** uncommitted drift stays `corrupted`
  (`recovered:false`) and the message directs the operator to the Web UI recover
  action's destructive modes (`accept-working-tree` to adopt, `accept-head` to
  discard). A `dangerous` project (unreadable `.git`) is not recoverable over MCP.
- **Side effects:** no commit and no webhook; it may rebuild the project's disposable
  catalog from HEAD. (Source: `internal/tools/recover.go`;
  `internal/storage/recovery.go` `ResyncToHead`; `internal/storage/drift.go`
  `DetectDrift`.)

### 4.17 `translate_file` — RETIRED
- **Status:** **removed** (2026-06-17, B-28). The tool registration and handler
  were deleted, along with the `services.google_cloud` config item.
- **Why:** it was translate-to-WRITE only (it committed a `<base>.<lang><ext>`
  sibling into the repo). Once external file drag-and-drop ADD landed
  (`8495ecc`), on-Shoka editing became the emergency-only path, so authoring —
  including any translation — happens externally and the dropped file is added
  directly. An on-server translate-to-write tool is therefore vestigial. No
  translate-to-read replacement was added (the browser's own translation
  suffices). The `internal/translation/` package code is retained on disk but
  un-wired (dormant), pending a possible future revisit.

### 4.18 `copy_file`
- **Purpose:** copy a file from one namespace/project to another (or within the
  same project). Useful for templates or correcting misplaced writes. This is
  copy, **not** move — the source file is left unchanged.
- **Input:**
  - `source_namespace` (**required**) — the source namespace.
  - `source_project_name` (**required**) — the source project.
  - `source_path` (**required**) — the source file path (project-relative).
  - `namespace` (**required**) — the destination namespace.
  - `project_name` (**required**) — the destination project.
  - `path` (opt) — the destination file path; defaults to the source filename
    at the destination project root. Can include directory path (e.g.
    `reports/copied.md`).
- **Output:** `message`, `etag` (the destination file's etag after the write).
- **Behaviour:** reads the source file, then writes it to the destination. The
  write uses an `ifMatch=etagAbsent` guard (the SHA-256 of nil bytes) inside
  the per-file lock, so the copy **fails** if the destination path already
  exists — no overwrite, no TOCTOU window between the check and the write. The
  authorization middleware checks the caller's write access on the destination
  (namespace/project_name); the handler additionally verifies read access on
  the source.
- **Side effects:** identical to `write_file` — WAL entry, git commit,
  webhook. (Source: `internal/tools/copy.go`; `cmd/shoka/main.go`.)

### 4.19 `restore_file_at_version`
- **Purpose:** restore a file's content to its state at a given commit, as an
  **ordinary new commit** written forward. This is **not** `git revert` and not a
  history rewrite — nothing in history is removed, reordered, or rewritten; the old
  versions and every intervening change remain, and the restore is simply a new
  commit whose content happens to equal an older version. Works on a **live** file
  (rolling back a bad edit) or a **currently-deleted** one (restoring the commit
  where it last existed un-deletes it forward-only).
- **Input:** `namespace` (opt), `project_name` (**required**), `path`
  (**required**), `commit_hash` (string, **required** — a **git commit hash** from
  `get_history`, the same convention as `read_file_at_version`; *not* an `etag`),
  `if_match` (string, **optional** — an **etag** from `read_file` asserting the
  file's current state; when set and stale the restore is rejected with a conflict
  instead of overwriting; omit for a blind restore, last-write-wins; see § 5).
- **Output (restored):** `restored: true`, `no_change: false`, `etag` (the new
  content etag), `path`, `message`.
- **Output (idempotent no-op):** when the requested version's content **already
  equals the current content**, nothing is written and **no commit is created**;
  the call still succeeds with `no_change: true`, `restored: false`, `etag` (the
  unchanged current etag), `path`, `message`. Callers distinguish the two outcomes
  by `restored` vs `no_change` (exactly one is true on success). **`if_match` is
  ignored on this no-op path:** if the content already equals the requested version
  the call succeeds as a no-op even when `if_match` is stale — `if_match` guards the
  *overwrite*, and no overwrite occurs (a deliberate decision — the file is already
  at the requested state).
- **Output (conflict):** when `if_match` is supplied, is stale, **and** a write
  would occur (content differs), the restore is rejected: `isError: true`,
  structured `conflict: true`, `current_etag: <etag>`, and **no commit is made** —
  identical shape to `write_file` (§ 5).
- **Errors:** `isError: true` with a human-readable message — **commit not found**
  (`commit not found: <hash>`) when `commit_hash` is not in the repository, and
  **path absent at that commit** (`"<path>" did not exist at commit <hash>; nothing
  to restore`) when the path was not a file at that commit. A write refusal
  (`reason: "corrupted" | "dangerous" | "write_disabled"`, § 7) surfaces as for
  `write_file`.
- **Permission:** **write** (`LevelWrite`) — a forward write, not deleted-file
  recovery (contrast `revive_file`, § 4.20, which is admin).
- **Side effects:** on a real restore, identical to `write_file` — WAL entry,
  background git commit, `file_written` webhook — except the commit subject is
  **`Restore <path> to content at <shortHash>`** (12-char hash) so the restore is
  recognizable in history. The no-op writes nothing (no WAL entry, no commit, no
  webhook). It rides the ordinary write path, so full-text and semantic indexes
  update exactly as for any write. (Source: `internal/tools/restore.go`;
  `internal/storage/restore.go`; `cmd/shoka/main.go`.)

### 4.20 `revive_file`
- **Purpose:** recover a file removed by `delete_file`, re-creating it **forward-only**
  as a new commit (history preserved, never a rewrite). It restores the content that
  existed **just before** the deletion — the blob at the **parent** of the deletion
  commit.
- **Input:** `namespace` (opt), `project_name` (**required**), `path`
  (**required** — the within-project path of the deleted file, from `list_deleted`),
  `from_commit` (string, opt — **the deletion commit** to use; when omitted, the
  recorded deletion commit from the deleted-log is used, falling back to a
  name-specified history lookup). Note `from_commit` names the *deletion* commit,
  **not** the version to restore — this is the key contrast with
  `restore_file_at_version` (§ 4.19). `if_match` (string, **optional**) makes the
  re-create conditional: since the target is a deleted file, its current etag is the
  **empty-content etag** (the SHA-256 of no bytes), so pass **that** to assert the
  file is *still deleted*; a concurrent re-creation then yields a conflict instead of
  a silent overwrite. Omit for a blind revive (today's behavior).
- **Output:** `revived: true`, `path`.
- **Output (conflict):** when `if_match` is supplied and stale: `isError: true`,
  `conflict: true`, `current_etag: <etag>`, no commit — same shape as `write_file`
  (§ 5).
- **Errors:** `isError: true` when the deletion can no longer be resolved — git no
  longer has the deletion commit (FIFO cap eviction of the deleted-log entry, or an
  external history rewrite). The message is explicit that the deletion record is out
  of sync with git.
- **Permission:** **admin** (`LevelAdmin`) on the target namespace — it is a
  privileged recovery op and is structurally tied to the per-project deleted-file
  log.
- **Side effects:** the forward re-create is an ordinary `write_file`-equivalent
  commit (WAL entry, background commit, `file_written` webhook); additionally the
  path is dropped from the currently-deleted set so `list_deleted` is immediately
  correct. (Source: `internal/tools/deleted.go`;
  `internal/storage/deletedlog_revive.go`; `cmd/shoka/main.go`.)

> **`restore_file_at_version` vs `revive_file` — do not confuse them.** They are
> complementary, and neither supersedes the other.
>
> | | `restore_file_at_version` (§ 4.19) | `revive_file` (§ 4.20) |
> |---|---|---|
> | commit argument | `commit_hash` = **the commit whose content you want** | `from_commit` = **the deletion commit** |
> | content restored | the blob **at** that commit | the blob at that commit's **parent** (last content before deletion) |
> | applies to | live **or** deleted files | deleted files only (needs a deletion commit + the deleted-log) |
> | permission | write | admin |
> | idempotent no-op | yes (`no_change:true` when already matching) | n/a |
>
> **Reach for `revive_file`** to bring back a file someone deleted (you do not need
> to know any commit — `list_deleted` gives you the path). **Reach for
> `restore_file_at_version`** to roll a live file back to a known-good commit, or to
> restore a specific older version when you know the exact commit.

### 4.21 `list_deleted`
- **Purpose:** list a project's **currently-deleted** files — a cheap read of the
  per-project deleted-file log (no git walk). Pair it with `revive_file` (§ 4.20).
- **Input:** `namespace` (opt), `project_name` (**required**).
- **Output:** `deleted` — array of `{path, deletion_commit, deleted_at}`
  (`deleted_at` is RFC3339, UTC).
- **Permission:** **admin** (`LevelAdmin`) on the target namespace.
- **Side effects:** none (read-only). (Source: `internal/tools/deleted.go`;
  `cmd/shoka/main.go`.)

### 4.22 `get_diff`
- **Purpose:** the structured diff of **one file** between two explicit commits.
  Shoka commits **one file per commit** (§ 7), so this is deliberately a
  single-file diff, not a commit-wide changeset.
- **Input:** `namespace` (opt), `project_name` (**required**), `path`
  (**required**), `from_hash` (**required**), `to_hash` (**required**) — both are
  **git commit hashes** from `get_history` (not etags).
- **Output:** `diff` — a `FileDiff`: `path`, `fromHash`, `toHash`, `status`
  (`"modified" | "added" | "deleted"`), `binary` (bool), `suppressed`
  (`"" | "binary" | "too_large" | "timeout"`), `hunks` (array of
  `{oldStart, oldLines, newStart, newLines, lines:[{op:"equal"|"add"|"delete",
  text}]}`; 1-based line numbers, unified-diff semantics).
- **Behaviour / edge cases:** `status` is `"added"` when the file did not exist at
  `from_hash`, `"deleted"` when it does not exist at `to_hash`, else `"modified"`.
  Because commits are per-file, **comparing two commits in which the named file's
  content is unchanged returns `status:"modified"` with an empty `hunks` and empty
  `suppressed`** — the two commits differ (they changed other files) but this file
  has nothing to show. That is distinct from a **cap hit**, where `hunks` is empty
  **and** `suppressed` is set (`binary`/`too_large`/`timeout`) — content is never
  silently truncated to look like "no change".
- **Permission:** **read** (`LevelRead`).
- **Side effects:** none (read-only; lock-free git read). (Source:
  `internal/tools/file.go` `GetDiffHandler`; `internal/storage/diff.go`
  `DiffVersions`.)

### 4.23 `subscribe`
- **Purpose:** register scoped file-change notifications for the current MCP
  session. Matching **external** changes are then pushed to the session as
  `notifications/message`.
- **Input:** `pattern` (**required**) — `"<namespace>/<project>/<path>"`;
  `namespace` and `project` are **literal** (no wildcards); the `path` part is a
  **prefix** (e.g. `directives/`) or a **single-segment** `path.Match` glob (e.g.
  `directives/2026-*`). Recursive `**` is not supported. Additive — call again to
  add more patterns (Redis-`SUBSCRIBE` semantics).
- **Output:** `subscribed` (bool), `pattern` (the one just added), `patterns` (the
  session's full set after the call).
- **Behaviour:** the session receives a `notifications/message` for each external
  `file.write` / `file.move` / `file.delete` under a matching pattern — **never for
  its own writes**. The client must issue `logging/setLevel` to receive the
  messages.
- **Permission:** **read** (`LevelRead`).
- **Side effects:** none on storage; mutates only this session's subscription set.
  (Source: `internal/tools/subscribe.go`.)

### 4.24 `unsubscribe`
- **Purpose:** remove a previously-registered notification pattern, or clear all of
  the session's subscriptions.
- **Input:** `pattern` (opt) — the pattern to remove; **omit to clear ALL** of this
  session's subscriptions (Redis-`UNSUBSCRIBE` semantics).
- **Output:** `unsubscribed` (bool), `cleared` (bool — true when all were cleared),
  `patterns` (the remaining set).
- **Permission:** **read** (`LevelRead`).
- **Side effects:** none on storage; mutates only this session's subscription set.
  (Source: `internal/tools/subscribe.go`.)

### 4.25 `delete_project`
- **Purpose:** permanently delete an **entire project** — its working tree, git
  history, and every derivative sibling DB — distinct from `delete_file` (§ 4.8),
  which removes one file. **Destructive and irreversible.**
- **Input:** `namespace` (opt), `project_name` (**required**).
- **Output:** `message`.
- **Permission:** **admin** (`LevelAdmin`) on the target namespace.
- **Side effects:** removes the project directory (working tree + `.git`) and its
  sibling `@<proj>.*.db` files (catalog, index, deleted-log, vector), evicts the
  in-memory handles, and cascade-cleans every authorization grant that referenced
  the project. Not recoverable through Shoka. (Source: `internal/tools/lifecycle.go`;
  `internal/storage/projectlifecycle.go` `DeleteProject`.)

### 4.26 `create_namespace`
- **Purpose:** create an explicit, empty namespace that is listed even with zero
  projects and survives deleting its last project.
- **Input:** `namespace` (**required**).
- **Output:** `message`.
- **Permission:** **super-user** — the handler enforces `authz.IsSuperUser` beyond
  the middleware's namespace-targeted admin (see § 4.0 / `requireSuperUser`).
- **Side effects:** registers the namespace in the managed set. (Source:
  `internal/tools/lifecycle.go`; `internal/storage`.)

### 4.27 `delete_namespace`
- **Purpose:** permanently delete a namespace. **Destructive and irreversible.**
- **Input:** `namespace` (**required**).
- **Output:** `message`.
- **Permission:** **super-user** (enforced in the handler).
- **Behaviour:** the operation is **empty-only** — it **refuses a namespace that
  still has projects** (delete each project first, one at a time). The `default`
  namespace is delete-protected. *(Note: the input schema hint says "removes ALL its
  projects", which overstates it — the implementation refuses a non-empty namespace.
  Reported as a description-accuracy nit, § 5 of the completion report; behaviour
  documented here is the code's.)*
- **Side effects:** removes the (empty) namespace directory and cascade-cleans any
  namespace-wide grants. (Source: `internal/tools/lifecycle.go`;
  `internal/storage/projectlifecycle.go` `DeleteNamespace`.)

### 4.28 `move_project`
- **Purpose:** relocate an entire project from one namespace to another. The project
  **name is preserved** (a move is not a rename).
- **Input:** `namespace` (opt — the **source**), `project_name` (**required**),
  `new_namespace` (**required** — the **target**, which must already exist).
- **Output:** `message`.
- **Permission:** **super-user** (enforced in the handler; a future relaxation is
  admin-on-both-namespaces).
- **Behaviour / side effects:** refuses if the target namespace does not exist or
  already has a project of that name (**no overwrite**), and refuses a same-namespace
  move. Relocates the project directory **and all sibling DBs as-is** (git history
  travels; nothing is rebuilt); it is journaled so an interruption is auto-recovered
  at startup. History is preserved. (Source: `internal/tools/lifecycle.go`;
  `internal/storage/projectmove.go`.)

### 4.29 `rename_project`
- **Purpose:** rename a project **within its namespace**.
- **Input:** `namespace` (opt), `project_name` (**required** — current name),
  `new_project_name` (**required** — must be free in the namespace).
- **Output:** `message`.
- **Permission:** **admin** on the namespace (the project does not leave its
  namespace, so — unlike `move_project` — it is **not** tightened to super-user).
- **Behaviour / side effects:** refuses if the new name is taken; relocates the dir
  and sibling DBs as-is; git history preserved; journaled/recoverable. (Source:
  `internal/tools/lifecycle.go`; `internal/storage/projectrename.go`.)

### 4.30 `rename_namespace`
- **Purpose:** relabel an entire namespace (all its projects travel with it).
- **Input:** `namespace` (**required** — current name), `new_namespace`
  (**required** — must be free).
- **Output:** `message`.
- **Permission:** **super-user** (enforced in the handler). The `default` namespace
  is rename-protected (refused in storage).
- **Behaviour / side effects:** one atomic whole-directory rename carries every
  project + sibling DB; the registry is re-keyed and **both** namespace-wide and
  every project-specific grant are rewritten; journaled/recoverable. Unlike
  `delete_namespace` this is **not** empty-only — a populated namespace renames
  fine. (Source: `internal/tools/lifecycle.go`; `internal/storage/projectrename.go`.)

### 4.31 `namespace_health`
- **Purpose:** report the managed-namespace health picture (registry-vs-disk drift:
  missing targets, orphaned sibling DBs, unmanaged/foreign namespaces).
- **Input:** none.
- **Output:** `report` — a `HealthReport`, **filtered to the caller's admin scope**:
  a super-user sees every namespace plus base-level foreign namespaces; a
  namespace-admin sees only the namespaces it administers (and no foreign listing).
- **Permission:** **admin** somewhere (`LevelAdmin`, global target — the handler
  filters the result to the principal's admin namespaces).
- **Side effects:** none (read-only). (Source: `internal/tools/nshealth.go`.)

### 4.32 `namespace_recover`
- **Purpose:** apply **one explicit** recovery action to reconcile a drift that
  `namespace_health` surfaced between the managed registry and on-disk reality.
- **Input:** `action` (**required**) — one of `drop_missing` (drop a registry record
  whose on-disk target is confirmed absent), `clean_orphaned` (remove a stray
  catalog/index/… `.db` with no project dir — requires `project_name`), `adopt`
  (bring a valid untracked namespace/project under management); `namespace` (opt);
  `project_name` (opt — **empty targets the whole namespace**).
- **Output:** `message`.
- **Permission:** project-level actions need **admin** on the target namespace;
  **namespace-level** actions (empty `project_name`) are tightened to **super-user**
  in the handler.
- **Side effects:** mutates only the managed-set registry / removes a confirmed-stray
  sibling; it does **not** touch a live project's content. (Source:
  `internal/tools/nshealth.go`.)

### 4.33 `ask_the_librarian`
- **Purpose:** ask a natural-language question about a project's documents and get
  back just an answer, so the calling agent's context is not filled by the corpus.
- **Registration condition:** **registered only when the LLM is configured**
  (`services`/librarian config); absent otherwise (the retired-`translate_file`
  conditional-registration pattern). If the tool is not in the session's tool list,
  the server has no LLM configured.
- **Input:** `namespace` (opt), `project_name` (**required**), `question`
  (**required**), `scope_hint` (opt — a sub-path or topic to focus retrieval),
  `band` (string, opt — `strong` | `normal` (default) | `loose`).
<a id="clause-ask-band"></a>

- **`band` — how far from the question a document may sit and still be gathered for
  the answer.** Three values and no number: the caller says which, the product maps it,
  and the ranking's own seats bound what any of them admits.
  - **`normal`** is what a request that names no band gets. It is the floor the vector
    half always had, now the caller's default rather than the product's constant.
  - **`strong`** narrows. Fewer documents is acceptable — that is the point of asking
    for it.
  - **`loose`** is as loose as it can be: every document the index holds and the scan
    could measure is a candidate, and the seats are what stop it flooding. So an ask at
    `loose` gathers documents an ask at `strong` does not, and never the reverse.
  - **Any other value is an error**, never silently the default.
  - **It bounds GATHERING, not the answer.** What it changes is which documents reach
    the judge and, through it, the model — never how the answer is written, what is
    cited, or how `sources`, `citations` and `unindexed` are computed. A narrower band
    can leave the corpus without the material a question needs, and the honest outcome
    of that is `searched_and_not_found`, not a worse answer presented as a good one.
  - **Why this tool carries it and `search_files` does not.** `search_files` returns
    rows: its caller sees each row's score and provenance and decides for itself what to
    open, so a floor there only removes material that caller could have judged. This
    tool's reader never sees a row — candidates go to the judge, the judge's order goes
    to a model, and prose comes back — so nothing downstream can tell that a weak
    candidate was in the set, or that a good one was left out. That asymmetry is the
    whole reason the parameter exists, and it exists at one door.
  - **Why three values and not a number.** Vector search gathers candidates; it does
    not choose the answer. The ranked halves already bound what reaches the judge, so a
    cosine threshold in front of them costs the judge nothing and removes material it
    could have ordered — and a precise threshold is unobtainable in principle, because
    where the borderline falls depends on the dataset. A coarse band is the whole of
    what the quantity can honestly carry; this contract states **no number** for any of
    the three, and a numeric override, a fourth band or a per-embedder table would each
    be the precision the decision rejects. The product holds no cosine threshold of its
    own (the former `librarian.classifier.min_similarity` configuration key is removed).
  (Source: `pkg/search/band.go` (`Band`, `ParseBand`, `Floor`);
  `pkg/search/question.go` (`AtBand`); `internal/storage/corpus.go`
  (`Meanings`); `internal/storage/hybrid_search.go` (`SearchFilesForAnswer`);
  `internal/librariansrc/corpus.go` (`Corpus`); `internal/tools/librarian.go`
  (`AskTheLibrarianInput`).)
- **Output:** ten fields — `answer` always present, the other nine `omitempty` and
  present only when they apply:
  - `answer` (string) — the synthesized answer.
  - `sources` (array of `{path, snippet?}`) — the documents the answer drew on.
  - `references` (array of `{marker, path?, status}`, `status` ∈ `read | listed | false`) —
    the reference list the machine writes from the **markers** the answer contains. Every
    document the librarian hands its answering model — in a search result, in a read, in a
    listing — carries a marker `[[ref:N]]` (N the digits of the number, no leading zero),
    assigned the first time and the same for the rest of the run; the answering model is
    told to cite the source of a statement with it. `marker` is the text as the answer
    carries it; entries are in order of first appearance, each marker once. `read`: the
    document's text was put in front of the model; `listed`: only its name was. `false`:
    the run never handed that marker out (no `path`) — the only verdict there is, exact,
    from the run's own table. The `answer` text is never modified; the list is returned
    beside it. A file name in the prose is not a citation and is not read.
  - `uncited` (bool) — `true` when the answer contains no marker. It is not a false
    citation and it is not an all-clear.
  - `citations` (array of `{path, status, cited?, candidates?}`, `status` ∈
    `admitted | present_not_read | absent | ambiguous | unresolved`) — every document path the answer
    *names*, checked against what retrieval actually admitted. Each row is a **fact**
    about a name — whether a document stands there, which one, and whether the run read
    it — and none is a verdict about the answer. `absent` marks a path the answer named
    that is not in the project; naming one is ordinary, because a document may itself
    mention a file that moved, was deleted, or lives elsewhere. Whether the answer
    *offered* a name as a source is not decided here: it is the `evaluation`'s. The
    `fabricated` and `referenced` fields and the `[unverified: …]` annotation of earlier
    versions are removed, and the `answer` text is **never modified** by the check. `path` is the **document** the answer named, not the spelling it
    used: a leading `/` and a `./` are removed and the path is cleaned, so
    `/README.md`, `./README.md` and `README.md` are one citation of one document.
    Resolution against the **project** is exact — a basename or tail is never
    matched there, so a path naming a real document under the wrong directory is
    `absent`, and a bare name that several documents share resolves to none of
    them (below). The
    `answer` text always keeps the spelling the model wrote.
    A name that stands at no path of the project is resolved against the project's
    documents by the tail of their whole path: exactly one document ending with it
    makes the citation that document (`path` is its path, `cited` is what the answer
    wrote, `status` is `admitted` if the run read it, `present_not_read` if not);
    more than one makes it `ambiguous`, with `candidates` listing them sorted —
    except that when the run read exactly one of them, that one is the citation
    (`admitted`), and when it read several, `candidates` lists only the ones it read;
    none leaves it `absent`. Which documents a name identifies is the store's own
    answer, from its catalog, unbounded; the citation check asks per name and does not
    receive the project's document list. When several end with the name the store
    narrows by what the answer and the run hold (the paths the run read, then the
    directory of a path the answer named in full), and the above applies to what
    remains. If the question cannot be answered in full the status is
    `unresolved`, never `absent`. A real document is therefore never reported `absent`. The
    cost: a name such as `notes.md` identifies `release-notes.md` when that is the
    only document ending so.
  - `evaluation` (`{option, names}`) — **the decision model's** reading of the answer,
    made last and returned with it. For **each name** the answer writes (each row of
    `citations`) the model is asked, in the one request, which of three is true of the
    name: `in_project` (it refers to a file this project holds), `outside_project` (it
    refers to a file this project does not hold, which the material the answer read
    mentions) or `nowhere` (it refers to a file that neither the project holds nor the
    material the answer read mentions — the only one of the three that is a fabricated
    source). `names` is one row per name, in the order of `citations`:
    `{written, option, probabilities}` — the name as the answer wrote it, the name's
    higher option, and the probability the model gave each of the three ids. `option`
    (of the evaluation) is `names_missing_file` when some name's higher option is
    `nowhere` and `names_only_existing_files` when none is; an answer that names nothing
    has `names: []`, `names_only_existing_files`, and costs no request. The facts the
    model is given for a name are said in plain words — which project file the name
    refers to and whether the run read it, or that no file of the project matches it, and
    whether the text of a document the run read contains the name — and none of the
    status words above. It is the model's judgement from the answer and those facts, and
    nothing else — no rule of the server's decides it. **No threshold is applied:** a tie
    between probabilities is the earlier of `in_project`, `outside_project`, `nowhere`,
    and the client reads the probabilities and decides what to do. The answer is returned
    at once; it is never held, looped over or rewritten for the evaluation. It costs
    one request to the ranking role's decision-model wire (`librarian.rerank_provider:
    systemone`, the same address and model as the ranking), after the answer is written.
  - `evaluation_absent` (string) — present exactly when `evaluation` is not:
    `not_configured` (no decision model is installed, because the ranking wire is not
    `systemone` or no ranker is configured) or `failed` (the request returned no usable
    reading). The answer is returned either way and is not delayed or refused for it.
  - `kind` (string) — the classification when the call did not produce a clean
    answer: `ready | model_not_found | auth_failed | unreachable | misconfigured |
    empty_answer`.
  - `detail` (string) — a short, secret-free explanation of `kind`; never carries
    an API key.
  - `retryable` (bool) — `true` only for a transient failure (`unreachable`).
  - `searched_and_not_found` (bool) — `true` when retrieval ran, returned nothing to
    answer from, and `answer` is Shoka's statement of what was searched rather than a
    synthesis. It said "`true` when retrieval ran and the corpus genuinely does not
    answer the question" until 2026-09-09; that was a claim about the corpus's
    contents, which nothing in this design is entitled to make, and the predicate that
    made it is deleted.
<a id="clause-ask-unindexed"></a>

  - `unindexed` (int, omitted when zero) — **how many of the project's documents
    the semantic index did not hold** when this answer was synthesized. It is the
    same count `search_files` reports as [`unindexed`](#clause-search-unindexed),
    read from the search this tool ran and carried out; nothing here recounts it.
    - **It is a fact about the CORPUS the answer was made from**, not about the
      answer: the synthesis is what it always was, over the documents the meaning
      half held. What it tells a caller is that the retrieval which chose the
      documents the model read chose from fewer than the project has.
    - **A reader of this tool is owed it more than a reader of `search_files`
      is**, and that is why the field exists here at all: this tool never returns
      the corpus — that is its purpose — so a caller cannot notice a missing
      document the way a caller reading rows can. The absence is invisible to them
      by design.
    - **Absent means nothing to report**, and the two cases are not distinguished:
      the index holds every document, or no build has concluded, or the deployment
      has no semantic half. Absent is never a statement that the index is whole.
    - **It does not weaken `searched_and_not_found`, and is not folded into it.**
      That flag is not a verdict about the corpus: it says retrieval returned nothing
      to answer from. A short index cannot weaken a statement about what came back,
      and the two are reported side by side for a caller to read both.
    - **Which documents are missing is not in the answer**, for the reason
      [`unindexed`](#clause-search-unindexed) gives: a search is not where that is
      known. It is the embedding backend refusing a document, reported where an
      operator reads (`docs/OPERATIONS.md`, the embedding block's `embedding_input_tokens`).

  The last five exist so a calling agent can **branch** rather than parse prose: a
  `retryable` failure is worth retrying, a `searched_and_not_found` answer is not,
  and an `unindexed` answer can be re-asked of the term half through `search_files`
  in `exact` mode. (Source: `internal/tools/librarian.go` (`AskTheLibrarianOutput`,
  `AskTheLibrarianCitation`); `pkg/librarian/librarian.go` (`Trace`);
  `pkg/librarian/corpus.go` (`IndexShortfall`);
  `internal/librariansrc/corpus.go` (`Corpus.UnindexedOfLastSearch`).)
- **What it is (and is not):** the answer is **synthesized from retrieved
  documents**; retrieval is relevance-ordered with a bounded recency preference. It
  is a fast **reader** of the corpus, **not** an authority on current state — treat
  it as a starting point and verify specifics against the cited `sources`. Detail:
  `design/2026-07-25-embedding-and-semantic-search-findings.md` **in the Shoka
  `shoka/maintenance` project** (`shoka/maintenance/design/…`), not a path in this
  repository.
- **Permission:** **read** (`LevelRead`) on the target namespace/project; the inner
  read/list/search tools it uses are in-process, not separately MCP-exposed.
- **Side effects:** none on storage (read-only consultation). (Source:
  `internal/tools/librarian.go`; `cmd/shoka/main.go`.)

---

## 5. Optimistic concurrency (ETag / if_match)

(Source: `internal/storage/fs_git.go` write/delete paths and `VersionConflictError`;
`internal/tools/file.go`.)

- A file's **etag** is an opaque token (the SHA-256 of its content; `""`-equivalent
  for an absent file is the empty-content hash). It is returned by `read_file`
  (and in `read_summary`/`list_files` summaries), and is **not** a git commit hash.
- **To enforce a check:** pass `if_match` (an etag from `read_file` or a prior
  write) to `write_file`/`delete_file`. If it does not equal the file's current
  etag, the call is rejected with a conflict and **no change is made**.
- **To skip the check:** omit `if_match` (a blind write).
- **Conflict response shape:**

  ```json
  {
    "content": [
      { "type": "text", "text": "etag conflict: file is now at <current_etag> (you sent if_match <your_etag>); re-read the file and retry with the current etag" }
    ],
    "structuredContent": {
      "conflict": true,
      "current_etag": "<current_etag>"
    },
    "isError": true
  }
  ```

  - It is a **tool-level error** (`isError: true`), **not** a JSON-RPC error.
- **Recovery procedure:** on conflict, call `read_file` to get the current
  `etag`, reconcile your change against the current content, then retry the write
  with the new `if_match`.

---

## 6. Webhooks

Configured via `webhooks` in config (Source: `internal/config/config.go`
(`WebhookConfig`)). Emitted at the storage layer, so **every** write path (MCP
tools and the web UI) triggers them. (Source: `internal/storage/commit.go` and the
project-lifecycle files, which raise the change; `cmd/shoka/webhookevent.go`
(`webhookEventFor`), which is the whole of the bridge from a storage change to a
delivered body.)

- **HTTP method/target:** `POST` to each subscribed `url`.
- **Headers:**
  - `Content-Type: application/json`
  - `X-Shoka-Signature: <lowercase hex HMAC-SHA256>` — present **only** when the
    hook has a `secret`.
  - Go HTTP client defaults: `User-Agent: Go-http-client/1.1`,
    `Accept-Encoding: gzip`, `Content-Length`.
- **Body schema** (Source: `internal/webhooks/webhooks.go` (`Event`) — the
  delivered struct; `cmd/shoka/webhookevent.go` (`webhookEventFor`) — what is
  copied into it). One struct serves every event; `path`, `commit_hash`,
  `old_namespace` and `old_project` are `omitempty` and appear only where they
  apply. `event`, `namespace`, `project` and `timestamp` are always present.
  - File events (`file_written` / `file_deleted` / `file_moved`):
    ```json
    {"event":"file_written","namespace":"…","project":"…","path":"…","commit_hash":"…","timestamp":"<RFC3339Nano>"}
    ```
  - Project lifecycle (**no `path`, no `commit_hash`**):
    ```json
    {"event":"project_created","namespace":"…","project":"…","timestamp":"<RFC3339Nano>"}
    ```
  - Relocation (`project_moved` / `project_renamed` / `namespace_renamed`) — carries
    where it moved **from**:
    ```json
    {"event":"project_moved","namespace":"…","project":"…","old_namespace":"…","old_project":"…","timestamp":"<RFC3339Nano>"}
    ```
- **Event types (exactly eight):** `file_written`, `file_deleted`, `file_moved`,
  `project_created`, `project_deleted`, `project_moved`, `project_renamed`,
  `namespace_renamed`. A hook receives only the events listed in its `events`.

  | event | raised at |
  |---|---|
  | `file_written`, `file_deleted`, `file_moved` | `internal/storage/commit.go` |
  | `project_created` | `internal/storage/fs_git.go` |
  | `project_deleted` | `internal/storage/projectlifecycle.go` |
  | `project_moved` | `internal/storage/projectmove.go` |
  | `project_renamed`, `namespace_renamed` | `internal/storage/projectrename.go` |

  `file_moved` is the event § 4.13 names; this list is the one to read against it.
- **HMAC recipe:** `X-Shoka-Signature =
  lowercasehex(HMAC_SHA256(key=<hook secret>, msg=<exact raw request body bytes>))`.
  No canonicalization — sign/verify the exact bytes. Shell:
  `printf '%s' "$BODY" | openssl dgst -sha256 -hmac "$SECRET" -hex`.
- **Delivery semantics:** asynchronous and best-effort; the originating MCP call
  never blocks on or fails because of delivery. **2 attempts**, **200 ms** backoff
  (doubling), failures are logged and never propagated. In-flight deliveries are
  drained on graceful shutdown. (Source: `internal/webhooks/webhooks.go`
  (`Notifier`).)

---

## 7. Storage model

(Source: `internal/storage/`.)

**The file system is the ground truth; git is a background audit log** (2026-05-30
storage redesign).

- Files live at **`<base_dir>/<namespace>/<project>/<path>`**. Each project is its
  own Git repository (`git.PlainInit`).
- **Reads** (`read_file`, `list_files`, `read_summary`, `search_files`) take **no
  lock and put no git on the path**. They are not all served from the working tree:
  - `read_file` / `read_summary` read the working tree directly.
  - `list_files` is served from the **catalog** (`internal/storage/fs_git.go`
    (`ListFiles`)), which is why untracked working-tree noise never appears in a
    listing.
  - `search_files` consults the **derivative content index** when it is healthy
    (`internal/storage/discovery.go` (`SearchFiles`)) and, in `hybrid` mode,
    additionally the **vector store** (`internal/storage/corpus.go`).

  So a read can fail on a derivative being unreadable, not only on the file — which
  is what `degraded`/`notice` (§ 4.12) report for `search_files`.
- **Writes/deletes** update the working tree atomically and append to a
  **write-ahead log** at `<base_dir>/.shoka/wal/`, then return. A background worker
  pool commits each WAL entry to git asynchronously (`Update <path>` /
  `Delete <path>`, author `MCP Server <mcp-server@shoka.io>`), one commit per WAL
  entry. So `get_history`/`read_file_at_version`/`list_files_since` reflect a write
  only after its commit lands (typically within milliseconds; observable via
  `get_server_info`'s `wal_pending`).
- **Write-disabled mode:** if the WAL backs up past its configured threshold,
  `write_file`/`delete_file` are refused with `reason: "write_disabled"` until it
  drains. Reads are unaffected.
- **Per-project state:** a project is `healthy`, `corrupted` (working tree drifted
  from git HEAD outside the write path), or `dangerous` (`.git` unreadable).
  `corrupted`/`dangerous` projects refuse writes (`reason: "corrupted" |
  "dangerous"`); `dangerous` also refuses reads. **Recovery is available over MCP**:
  `recover_project` (§ 4.16) for a project and `namespace_recover` (§ 4.32) for a
  namespace, both non-destructive. The Web UI offers the same operation. There is
  no `shoka project recover` CLI command — `shoka-cli` dispatches `auth`,
  `projects`, `file`, `skill`, `workspace`, `init`, `version` and `help`
  (`cmd/shoka-cli/main.go` (`run`)), and `projects` has no `recover` subcommand.
- **History is preserved indefinitely.** Past content of deleted or overwritten
  files is retrievable with `read_file_at_version` against a commit from
  `get_history`.

### 7.1 Observability — the `/metrics` endpoint

An **optional Prometheus endpoint** for operators. It adds **no wire-visible
behaviour** to the MCP protocol — it is a separate, out-of-band scrape surface.

- **Off by default, loopback-only:** the endpoint is unregistered unless
  `metrics.addr` is set; a non-empty `metrics.addr` is forced to a loopback host
  (the pprof endpoint, `--profile-addr`, follows the same defaults). It is
  pull-based Prometheus text exposition over a private registry (no default
  Go/process collectors), so scraping it is opt-in and not exposed publicly.
- **Coverage — 38 metric families across seven subsystem groups:** **storage/WAL**
  (WAL depth/bytes/age, write-disabled state, background-commit counts, file-lock
  leases, per-project state, catalog and quarantine counters), the derivative
  **index** (index health, repair-sweep rebuilds, content-search fast-path
  outcomes, lazy rescans, fix-links rewrites/conflicts), **lost+found** (sweep
  passes, per-file dispose/move actions, skipped-project states), **OAuth** (active
  connections, tokens issued, revocations — present only when OAuth is enabled),
  **notify** (slow-subscriber drops), the **vector** pipeline
  (`shoka_vector_embeds_total`, `shoka_vector_sweep_runs_total`,
  `shoka_vector_worker_state`), and **subsystem health**
  (`shoka_subsystem_health`, `shoka_subsystem_errors_total`). The **live endpoint
  is the source of truth** for the exact family list; this contract names the
  groups, and the count is advisory — nothing enforces either.
- **Privacy guarantee (contract-level):** **no metric label carries a secret,
  token, id, path, or domain.** Labels are bounded enums (e.g. `result`, `reason`,
  `operation`, `outcome`, `action`, `state`, `source`) and per-project dimensions
  (`namespace`, `project`) only. The OAuth families in particular expose **counts
  and one gauge only** — never a series id, token, refresh, code, PKCE value,
  principal, or client domain (the source is type-constrained so a secret cannot
  reach a label by construction). Scraping `/metrics` therefore cannot leak
  document content, identities, or credentials.

(Source: `internal/metrics/metrics.go` (`Handler`, `Source`);
`internal/config/config.go` (`MetricsConfig`).)

---

## 8. What this contract does NOT cover

- **History rewriting** (e.g. `git filter-repo`) is **not** exposed through MCP. It
  is an operator procedure — see `docs/operations/sensitive-data-removal.md`.
- **MCP resource subscriptions / server push** are not implemented. Use **webhooks**
  for change notification. (No resources/subscriptions are registered in
  `cmd/shoka/main.go`.)
- **Diffing arbitrary commits** is not a tool as a general facility. `get_diff`
  (§ 4.22) does diff two arbitrary commits, but for **one path** at a time; there is
  no whole-tree diff. For anything wider, fetch versions with `read_file_at_version`
  and diff client-side.
- **The web UI's WebSocket payload** (`/ws/ui`, `/drafts/`) is **not** part of this
  contract. Its frames carry fields with no clause here (`SEARCH_RESULT`'s rows, the
  `SEARCH_FILES` request's `search_in`/`from`/`to`), and they are versioned with the
  web client rather than with the MCP surface. A client that is not the bundled web
  UI should use MCP.
- **No multi-tenancy beyond namespaces.** A namespace is a directory boundary, not
  a tenant with its own quota, billing, storage backend or lifecycle.
  > **Per-namespace ACLs *do* exist**, and this bullet used to deny them.
  > `pkg/authz` (`Grant`, `Level`, `EffectiveLevel`) carries per-namespace and
  > per-project grants at `LevelRead`/`LevelWrite`/`LevelAdmin`, with a wildcard
  > super-user (`pkg/authz` (`IsSuperUser`)); enforcement is `internal/tools`
  > (`AuthzMiddleware`). Scopes ride the OAuth token, the web user record and the
  > static-bearer principal alike. Ten clauses of § 4 depend on them — § 4.20,
  > § 4.21, § 4.25, § 4.26, § 4.27, § 4.28, § 4.30, § 4.31, § 4.32 and § 4.2's
  > read-scope filtering — so the denial contradicted the document it was in.
  > Authentication is also not "a single shared Bearer-token set": § 3 describes
  > two transports, one of them a full OAuth 2.1 authorization server.

---

## Sources

- **Source files:** `cmd/shoka/main.go` (transport, tool registration, auth and
  webhook wiring); `pkg/mcpserve/mcpserve.go` (`NewHandler`);
  `pkg/auth/auth.go` (`Authenticator`, `Principal`);
  `pkg/authz/authz.go` (`Grant`, `Level`, `EffectiveLevel`);
  `internal/config/config.go` (`Config`);
  `internal/storage/fs_git.go` (storage, locking, commits, events);
  `internal/storage/storage.go` (`CommitInfo`, `FileDiff`);
  `internal/storage/discovery.go` (`FileChange`, `SearchMatch`);
  `internal/webhooks/webhooks.go` (`Event`, `Notifier`);
  `cmd/shoka/webhookevent.go` (`webhookEventFor`);
  `internal/tools/` (per-tool schemas).
- **Conventions:** `docs/conventions/frontmatter.md`,
  `docs/conventions/document-lifecycle.md`, `docs/conventions/failure-records.md`.

---

## Operational notes (non-normative)

The server writes structured diagnostic logs to **stderr**. This adds **no
wire-visible behavior**: no request or response field is added, removed, or
changed. Logs never contain file content or auth tokens — metadata only (method
names, session IDs, outcome labels). See `docs/OPERATIONS.md` § Logging for
configuration details (`server.log.level`, `server.log.format`).
- **Diagnostic logging (non-normative).** When the server is run with
  `server.log.level: debug`, it emits redacted protocol-level traces (JSON-RPC
  request/response bodies, the assigned `Mcp-Session-Id`, and server→client
  stream frames) to stderr. This is operational instrumentation only: it does not
  change the wire protocol, message shapes, or any behavior described above, and
  never logs file contents or credentials.

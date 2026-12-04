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
  - the result forms of § 4.00 (the labels of a result's lines and the order of the fields in a row),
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

- **The upload route (not MCP):** each MCP listener also serves
  **`PUT /upload/<namespace>/<project>/<path>`** beside `/mcp`, behind the same
  credential check. It is not a tool and is absent from `tools/list`; it exists for
  `shoka-cli file add`, because the MCP handler refuses a request body over the SDK's
  **4 MiB** default (`DefaultMaxRequestBodyBytes`), which bounded every file sent as
  base64 inside a `write_file` call to about 3 MiB. The body is the file's **raw
  bytes** (nothing is encoded); no size limit is applied by the route. It is the Web
  UI's drag-and-drop add (`/ws/ui` `SAVE_FILE` with `content_encoding: "base64"`)
  reached over plain HTTP, and both end in the same write, so the two refuse the
  same things and make the same commit (`Update <path>`, authored by the
  authenticated principal):
  - the closed format allowlist (`.md` `.markdown` `.json` `.yaml` `.yml`) →
    **`415`**, `reason: "format_rejected"`;
  - write access to the target namespace/project (the scope gate every tool call
    and `/ws/ui` message passes) → **`403`**; no or a wrong credential → `401` from
    the listener;
  - a name that already exists → **`409`** with `current_etag`, and nothing is
    changed; resending with **`If-Match: <current_etag>`** replaces it (a stale
    `If-Match` is `409` again);
  - a malformed address or method → `400` / `405`.

  Success is **`200`** with `{"path","etag"}`. Every reply is JSON. One file per
  request. (Source: `internal/ui/upload.go` (`ServeUpload`); `internal/ui/manager.go`
  (`saveIngested`); `cmd/shoka/main.go` (`withUploadRoute`); `internal/ingest/ingest.go`
  (`CheckFormat`).)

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
registered **only when the librarian is configured** (§ 4.33). (Source:
`cmd/shoka/main.go`.) **Every tool returns text only** — no `outputSchema`, no
`structuredContent`; the forms are in § 4.00.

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

**What `tools/list` says (rules, written once).** Each tool's description is what the tool
does and when to use it instead of another, what it needs (a role), what a refusal means
where it is not the obvious one, and — in one sentence — the row order of its result
(§ 4.00). A parameter has a description only when its meaning or form is not its name: the
`required` list is the schema's, so no description says "optional" or "required"; a shared
sentence ("defaults to 'default'", the `if_match` etag) is short and the same everywhere; a
description carries no history ("since …") and no instruction that belongs in a skill. The
hash rule (a full hash or a unique prefix of at least 12 characters) is said once in each
tool that takes a hash, not on each argument. `TestToolsListRules` (`cmd/shoka`) holds the
list to this and to a byte budget; `TestToolsListDump` writes the real list for measuring.

### 4.00 Result forms
<a id="clause-result-forms"></a>

**Every tool returns text only.** A result is one `text` content block. **No tool
declares an `outputSchema` and no result carries `structuredContent`**: nothing
structured is sent, so a client reads the text and never parses an object. Where
this contract used to name an output field, it now names the line or the position
in a row that carries the same fact, and says what its absence means. (Source:
`internal/tools/forms.go` (`TextOnly`, `ErrorScrubber`); the renderers are the
`Render…` functions of that file, and `internal/tools/forms_test.go`
(`TestForms_OneSamplePerTool`) holds one sample per tool — the samples below are
those.)

The rules, stated once; each tool's section below gives only what is particular to it.

1. **Plain text.** No wrapper object, no markup, no trailing summary.
2. **A list is one item per line, and a result is never an empty text** (an empty
   text says nothing, and a client cannot tell it from a failure). An empty list is one
   word: `list_projects` prints `no projects`, `list_files` `no files`, `get_history`
   `no commits`, `list_files_since` `no changes`, `list_deleted` `no deleted files`,
   `search_files` `no matches`, `ask_the_librarian` `searched and found nothing`,
   `subscribe`/`unsubscribe` `no subscriptions`. `namespace_health` is the one list that
   can still be an empty text.
3. **A row is its fields on one line, space-separated, in a fixed order** — the order
   this contract states for the tool (the tool's own description in `tools/list`
   repeats it). Free text goes last, or on the following lines indented **two
   spaces**; a path that holds a space is therefore unambiguous only because it is
   last in its row.
4. **A label is kept where a bare value would be ambiguous** (`etag`, `size`,
   `modified`, `heading`, `excerpt`, `sim`, `bm25`, `chunk`, `window`,
   `resembles`, `spread`, `unindexed`, …).
5. **An empty or default field is not printed.** A line or field that is absent
   means *empty, zero, false or not measured*, as each tool's section states —
   never an error, and never a field the server forgot.
6. **A document body is printed raw** — byte for byte, with no escaping — **after a
   header ended by a blank line, and nothing after it** (`read_file`:
   `etag HASH`, a blank line, the body). `read_file_at_version` has no header: its
   whole text is the body.
7. **Timestamps are UTC to the second**, `2006-01-02T15:04:05Z`, **except a commit's
   own date** (`get_history`), which keeps the offset it was authored in
   (`2026-12-02T00:31:06+09:00`).
8. **Numbers keep the precision a reader uses**: `sim` and `resembles` and `spread`
   2 decimals, `bm25` 1 decimal, `wal_oldest_entry_age_s` whole seconds, counts and
   sizes as integers.
9. **An error is one line**, with no server filesystem path, saying what was wrong
   and what to do. `isError: true` stays on the result; the text is the whole error
   (see [Errors and refusals](#clause-errors)).
10. **A result says what happened.** A call that did nothing says so and is not worded as
   if it had done the thing: a write of the content the file already holds is
   `unchanged PATH`, a create of what exists is `ns/p already exists`, a recovery of a
   healthy project is `nothing to recover: ns/p is healthy`. A call whose target is not
   there is a **refusal** (`isError`, one line), never a success text. The words are decided
   where the thing is done, under the lock it is done under: of two calls that would do the
   same thing at once, one says it did it and the other says what it then found. Creating,
   deleting, moving, renaming and recovering projects and namespaces that name the same
   thing happen one after the other (a call on a namespace as a whole names its projects):
   a delete of a name a rename or a move has just taken away answers that it is not found,
   and takes no grant. Calls that name different things do not wait for each other. An
   adoption of a whole namespace takes its projects one at a time, and its answer names
   those it adopted itself: two at once name different projects.

A mutating tool answers with a **verb and the path** (`written`, `replaced`,
`appended`, `patched`, `moved A -> B`, `copied A -> B`, `deleted`, `revived`,
`restored`), then the new `etag` where the file exists afterwards.

#### Errors and refusals
<a id="clause-errors"></a>

An error is a **tool-level result** with `isError: true` and one line of text; it is
not a JSON-RPC protocol error. Nothing in it is structured: the conflict and the
project-state refusals that used to carry `conflict`, `current_etag` and `reason`
fields are now recognised **by `isError` and the text alone**. The text is made by
`ErrorScrubber`, which (a) removes the server's data directory from a message
(the project-relative path, which the caller knows, stays), (b) turns the operating
system's `open …: no such file or directory` into
`file not found: PATH (list_files shows what exists)`, (c) collapses a prefix that two
layers each added (`a: a: b` → `a: b`), and (d) joins lines with a space. A JSON-RPC
protocol error is passed through unchanged.

The texts a client may need to recognise (`…` is variable):

| situation | text (begins with) | tools |
|---|---|---|
| stale `if_match` | `etag conflict: file is now at CURRENT (you sent if_match SENT); re-read the file and retry with the current etag` (without the parenthesis when the call sent no `if_match`) | `write_file`, `delete_file`, `move_file`, `append_to_file`, `patch_file`, `restore_file_at_version`, `revive_file` |
| project `corrupted` | `project is in a corrupted state (uncommitted working-tree drift); recover it before writing` | the writers, `copy_file`, `restore_file_at_version` |
| project `dangerous` | `project is in a dangerous state (git repository unreadable); recover it before writing` | the same |
| write-ahead log full | `writes are temporarily disabled (write-ahead log is full); retry once it drains` | the same |
| missing argument | `project_name and path are required` (the tool's required names are listed) | every tool |
| bad name | `invalid namespace or project_name: only alphanumeric, hyphen, and underscore are allowed` | every tool taking them (variants below) |
| scope too narrow | `unauthorized: …` | every tool |
| argument the schema rejects | `validating "arguments": …` (the SDK's text, e.g. an unknown property or a missing required one) | every tool |

- **A conflict** is recognised by `isError` and the text beginning
  `etag conflict:`; the etag to retry with is the one after `file is now at `, up to
  ` (you sent`. It is the current etag of the file the check was made against; an
  absent file's etag is the empty-content etag. Recovery is in § 5.
- **A project-state refusal** is recognised by the three texts above, which name the
  state. They are tied to § 7 and cleared by `recover_project` (§ 4.16) for
  `corrupted`, by waiting for the log to drain for `writes are temporarily disabled`.
  A `dangerous` project also refuses reads, with the storage's own text.
- **Other failures** read `failed to DO THING: REASON` (`failed to write file: …`,
  `failed to read file: …`, `failed to list changes: …`, `search failed: …`) — the
  reason is the storage's, with the path scrubbed as above.
- The `unauthorized:` line comes from the authorization middleware and is not
  rewritten by `ErrorScrubber`; copy_file's source check (`unauthorized: insufficient
  read access on source project`) and the namespace tools' super-user check
  (`unauthorized: namespace management requires a super-user`) have their own texts.

#### Commit hashes
<a id="clause-commit-hashes"></a>

- **Inputs.** Wherever a tool takes a commit hash it accepts **a full 40-character
  hash or a unique prefix of at least 12 characters** (hexadecimal, case-insensitive).
  A full hash is used as given; a prefix is expanded against the project's own
  repository. The arguments:

  | tool | argument |
  |---|---|
  | `read_file_at_version` | `commit_hash` |
  | `get_diff` | `from_hash`, `to_hash` |
  | `restore_file_at_version` | `commit_hash` |
  | `revive_file` | `from_commit` |
  | `get_history` | `since` |
  | `list_files_since` | `since` |

  For the two `since` arguments **a timestamp is tried first**: a value that parses
  as RFC3339 is a time, anything else is a commit reference.
- **Outputs print 12.** Every hash a result prints is its first 12 characters
  (`MinCommitRefLen`): `get_history`, `list_files_since`, `list_deleted`,
  `restore_file_at_version`. Twelve characters is what every input accepts, so a
  printed hash can always be passed back.
- **Three refusals**, each one line (the tool's prefix, e.g.
  `failed to read file at version: `, `invalid 'since': `, `commit_hash: `,
  `from_commit: `, may come before it):
  - too short: `commit reference too short: give at least 12 characters of the hash (got N)`
  - not a hash (not hexadecimal, or longer than 40): `commit reference is not a commit hash: "VALUE"`
  - **ambiguous**: `commit reference is ambiguous: N commits start with PREFIX; give more characters`
    — names how many commits match and asks for more characters;
  - **unknown**: `no commit matches the reference: no commit starts with PREFIX`.
    A full 40-character hash that is not a commit of the project reads the same
    (`no commit starts with` the first 12 characters). `list_files_since` words a value
    that is neither a timestamp nor hexadecimal `invalid 'since': must be an RFC3339
    timestamp or a commit hash (at least 12 characters)`.
- **Where full hashes remain.** Nothing stores a prefix; whatever is stored or sent
  to a program is the full 40-character hash. That is: the webhook payload's
  `commit_hash` (§ 6; `internal/webhooks/webhooks.go` (`Event`)); the per-project
  deleted-file log's `deletion_commit` (`internal/storage/deletedlog_store.go`
  (`DeletedFile`)), which is what `list_deleted` abbreviates on its way out; and the
  Web UI's `/ws/ui` history and diff frames (`hash`, `fromHash`, `toHash` in
  `internal/ui/history.go`), which carry the commit's whole hash. The write-ahead log
  records a content `version` (the etag) and no commit hash. The Web UI's file-at-version
  and diff requests resolve through the same storage lookup, so a 12-character prefix
  works there too.
  (Source: `internal/storage/commitref.go` (`ResolveCommit`, `MinCommitRefLen`).)

### 4.0 Common argument conventions

Apply to every tool unless noted:

- **`namespace`** — optional on every tool; defaults to `"default"` when absent or
  empty. (Source: every handler applies it, e.g. `internal/tools/file.go`
  (`ReadFileHandler`); storage resolves the path at
  `internal/storage/fs_git.go` (`getProjectPath`).)
- **`namespace` / `project_name` validation** — must match `^[A-Za-z0-9_-]+$`
  (alphanumeric, hyphen, underscore). An invalid name returns a tool error
  (§ 4.00, [Errors and refusals](#clause-errors)). (Source: `internal/utils`
  (`IsValidName`), called by every handler.)
- **`if_match`** (`write_file`/`delete_file`/`append_to_file`/`patch_file`/
  `move_file`/`restore_file_at_version`/`revive_file`) — optional; when omitted,
  the optimistic-concurrency check is skipped. When present, the file's current
  `etag` must equal it or the call is rejected with an `etag conflict:` error. See
  § 5. It is the **only** integrity argument: there is deliberately no `sha256`
  argument on the partial-edit tools (see § 4.14/4.15).
- **`path`** — project-relative. Absolute paths and `..` traversal are rejected.
  (Source: `internal/storage/fs_git.go` `relWithin` and parallel checks.)
- **Errors** surface as a **tool-level result with `isError: true`** and one line of
  text; they are not JSON-RPC protocol errors. The texts are listed in § 4.00
  ([Errors and refusals](#clause-errors)). (Source: handlers in `internal/tools/*.go`;
  `internal/tools/forms.go` (`TextOnly`).)

> **ETag values are opaque to clients.** Use an `etag` only as `if_match` on the
> immediately-following `write_file`/`delete_file`. It is the SHA-256 of the
> file's content in the current implementation, but the protocol does not promise
> that and clients must not assume it. It is **not** a git commit hash and is
> **not** valid input to `read_file_at_version` (which takes a `commit_hash` from
> `get_history`).
- **Side effects:** read-only tools produce no commit and no webhook. Mutating
  tools commit and emit a webhook (§ 6). Listed per tool below.

### 4.1 `get_server_info`
- **Purpose:** report the server's configured public URLs, storage location and
  write-path health.
- **Input:** none. (Source: `internal/tools/info.go` (`GetServerInfoInput`).)
- **Result:** lines, in this order — `http ADDR`, `mcp ADDR`, `storage DIR`, then
  **only when set** `external_url URL`, `wal_pending N`, `wal_oldest_entry_age_s N`,
  `wal_write_disabled`.
  - `external_url` absent: no external URL is configured.
  - `wal_pending` absent: no entry awaits its background git commit (otherwise N
    entries do). `wal_oldest_entry_age_s` absent: nothing is waiting; otherwise the
    age of the oldest waiting entry, whole seconds.
  - `wal_write_disabled` present: some project's waiting changes have reached the
    threshold and its writes are refused (§ 7); absent: every project's are accepted.
  These mirror the metrics endpoint (§ 7.1) so an operator without Prometheus can
  observe write-path health over MCP. `storage DIR` is the server's data directory,
  the one place a server path is printed on purpose. (Source:
  `internal/tools/info.go`; `internal/tools/forms.go` (`RenderServerInfo`).)
  ```text
  http :8080
  mcp :8081
  storage /d
  external_url https://s.example
  wal_pending 3
  wal_oldest_entry_age_s 12
  wal_write_disabled
  ```
- **Errors:** none expected. **Side effects:** none.

### 4.2 `list_projects`
- **Purpose:** list projects, across all namespaces or scoped to one.
- **Input:** `namespace` (string, **optional**). When omitted, projects from
  **all** namespaces are returned; when given, only that namespace's projects.
- **Result:** one `namespace/project` per line, sorted ascending (namespace, then
  name); the prefix is present in **both** modes. `no projects` means no project
  matched *that the caller may read* — see below.
  ```text
  docs/notes
  lab/big
  ```
  - `list_projects()` → e.g. the two lines above;
    `list_projects(namespace="lab")` → `lab/big`.
- **Filtered to the caller's read scope.** A project the caller has no `LevelRead`
  grant for is not listed. `no projects` therefore means "no project you may read",
  which is not the same as "no project exists" — see § 8 on per-namespace ACLs.
  (Source: `internal/tools/project.go` (`ListProjectsHandler`).)
- **Errors:** `invalid namespace: only alphanumeric, hyphen, and underscore are
  allowed`; `failed to list projects: …`.
- **Side effects:** none. Read-only: no lock, no git access.

  > **Shape note (2026-05-30, B-22 / B-13):** entries are the prefixed
  > `"<namespace>/<name>"` form in both the unscoped and scoped cases — one shape,
  > merely filtered when a namespace is given. An omitted `namespace` means **all
  > namespaces**, not the `"default"` namespace. (Source:
  > `internal/tools/project.go`; `internal/storage/namespace.go`.)

### 4.3 `create_project`
- **Purpose:** create a project and initialize its Git repository.
- **Input:** `namespace` (optional, default `"default"`), `project_name` (string,
  **required**).
- **Result:** `created NAMESPACE/PROJECT` (the namespace is printed as `default`
  when it was omitted); for a project that was already there, `NAMESPACE/PROJECT already
  exists` and nothing is created (a plain result, not an error). The word is decided where
  the project is created: of concurrent creates of one name, exactly one answers
  `created`.
  ```text
  created docs/notes
  ```
  ```text
  docs/notes already exists
  ```
- **Errors:** `project_name is required`; the bad-name error; `failed to create
  project: …`.
- **Side effects:** `git init` the project directory (no commit is produced);
  emits a **`project_created`** webhook (no `commit_hash`). Creating an existing
  project does nothing and says so. (Source:
  `internal/tools/project.go` (`CreateProjectHandler`);
  `internal/storage/fs_git.go` (`CreateProject`).)

### 4.4 `list_files`
- **Purpose:** list files (non-recursive) in a project path, optionally with
  summaries.
- **Input:** `namespace` (opt), `project_name` (**required**), `path` (opt,
  default project root), `include_summaries` (bool, opt, default `false`).
- **Result:** one row per entry, in the order the listing returns them:
  `NAME  MODIFIED` — the name, **two spaces**, the modification time. A directory's
  name ends in `/`. `MODIFIED` is the **working-tree modification time**
  (`os.Stat().ModTime()`), **UTC to the second**; a row whose time is unknown prints
  the name alone. A project with no file is `no files`. A directory that holds nothing does
  not exist in Shoka (empty directories are not kept), so a listing of a `path` that returns
  nothing is a **refusal**: `failed to list files: file not found: NS/PROJECT/PATH
  (list_files shows what exists)`.
  ```text
  README.md  2026-12-01T15:30:16Z
  plans/  2026-12-01T15:30:17Z
  ```
  With `include_summaries`, each **file** (not a directory) is followed by its summary
  lines, indented two spaces: `  heading TEXT` (absent: the file has no heading), then
  one `  KEY: VALUE` per frontmatter key, sorted by key (none: no frontmatter, or it
  is malformed). A value is printed as it is when it is a scalar (`null` for null),
  as one line of compact JSON when it is a list or a map, with newlines turned to
  spaces. **There is no etag per row**; `read_file` or `read_summary` gives one. A
  file whose summary could not be read has no summary lines.
  ```text
  README.md  2026-12-01T15:30:16Z
    heading Notes
    status: active
    title: Notes
  plans/  2026-12-01T15:30:17Z
  ```
  `.git`, `.drafts` and `.shoka` are never listed — **not** by a name filter, but
  because the listing is served from the **catalog** of managed files, so nothing
  outside the managed set can appear at all. **No status filtering** — every file is
  returned regardless of frontmatter `status`. (Source: `internal/tools/project.go`
  (`ListFilesHandler`); `internal/storage/fs_git.go` (`ListFiles`);
  `internal/tools/forms.go` (`RenderListFiles`).)
  > `MODIFIED` reflects the **working tree**, not the git audit log, so it is
  > available immediately after a write. It shares its source with `read_summary`'s
  > `modified` **by design** — for any path that exists the two name the same
  > moment (this one cut to the second). (`get_history` returns git commit times,
  > which is the correct semantic for a history listing.) Directory mtimes
  > typically change only when entries are added or removed, not when a child's
  > contents change.
  > Removed in the storage redesign: the `include_versions` argument. Callers that
  > want an etag call `read_file` or `read_summary`.
- **Errors:** `project_name is required`; the bad-name error; `failed to list
  files: …`.
- **Side effects:** none.

### 4.5 `read_file`
- **Purpose:** read a file's full content plus its current etag.
- **Input:** `namespace` (opt), `project_name` (**required**), `path`
  (**required**).
- **Result:** `etag HASH`, a **blank line**, then the file's text **raw** with nothing
  after it (a file that ends in a newline ends the text with it). `HASH` is opaque
  (SHA-256 of the content); pass it as `if_match` on a later write/delete.
  ```text
  etag 05e761cc

  ---
  title: Q1
  ---
  # Q1
  Ship "it" <now>.
  ```
  (Source: `internal/tools/file.go`; `internal/storage/fs_git.go`
  `ReadFileWithETag`; `internal/tools/forms.go` (`RenderReadFile`).)
- **Errors:** `project_name and path are required`; the bad-name error; a missing
  file reads `failed to read file: file not found: NAMESPACE/PROJECT/PATH (list_files
  shows what exists)`; a directory, `failed to read file: NAMESPACE/PROJECT/PATH is a
  directory (read_file takes a file)`; a path that runs through a file, as `a.md/b.md`,
  `failed to read file: file not found: NAMESPACE/PROJECT/PATH (the path runs through a
  file)`; a project in `dangerous` state refuses with the storage's text.
  **Side effects:** none.

### 4.6 `read_file_at_version`
- **Purpose:** read a file's content as of a specific commit (e.g. to recover a
  deleted or superseded version). This is the "past access" API and is git-backed.
- **Input:** `namespace` (opt), `project_name` (**required**), `path`
  (**required**), `commit_hash` (string, **required** — a **git commit hash** from
  `get_history`, full or a unique prefix of at least 12 characters, see
  [Commit hashes](#clause-commit-hashes); *not* an `etag`).
- **Result:** the file's text as it was, **raw, with no header** — the whole text is
  the body.
  ```text
  # Old
  ```
- **Errors:** `project_name, path, and commit_hash are required`; the bad-name error;
  `failed to read file at version: …` followed by the reason — one of the commit-reference
  refusals (an unknown full hash is one of them), or the storage's own text for a path that
  is not in that commit
  (`failed to get file from tree: …`). **Side effects:** none. (Source:
  `internal/tools/file.go`; `internal/storage/fs_git.go` `ReadFileAtVersion`.)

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
  ordinary guarded write path. `content` is the file's **text itself**: the tool
  cannot read a file from the caller's machine, and a path passed as `content` is
  written as the file's text. To put a local file into a project, run
  `shoka-cli file add` where a shell is available; it uploads over the upload route
  (§ 2), not through this tool, so the file is not bounded by the MCP request cap.
- **Result:** `written PATH` or `replaced PATH`, then `etag HASH` (the new content
  etag). `replaced` means the write found a file at the path. An overwrite is therefore
  never silent. When that file already held exactly this content the answer is `unchanged
  PATH`, then the same `etag`: the file is as it was, and no commit is made unless the
  repository did not already hold those bytes.
  ```text
  replaced README.md
  etag a77b
  ```
- **Refusals** (all `isError`, text per § 4.00): a stale `if_match` (`etag conflict:
  …`); a project-state refusal (`project is in a corrupted state …`, `… dangerous
  state …`, `writes are temporarily disabled …`); and, **for both encodings**, a path
  outside the ingest allowlist — the closed set `.md`/`.markdown`/`.json`/`.yaml`/
  `.yml` (case-insensitive; an extensionless path is rejected) — which reads
  `unsupported file format for ingest: "PATH"; allowed formats are .md, .markdown,
  .json, .yaml, .yml`. A path that is a directory reads `failed to write file:
  NS/PROJECT/PATH is a directory (write_file takes a file)`, and a path that runs through
  a file (`a.md/b.md`) `failed to write file: file not found: NS/PROJECT/PATH (the path runs
  through a file)`. A bad encoding reads `unsupported content_encoding "X"; use
  "utf8" or "base64"`, and bad base64 reads `invalid base64 content: …`. Anything else
  reads `failed to write file: …`. (Source: `internal/ingest` (`DecodeContent`).)
- **A write that cannot be recorded is not left behind** (this holds for every tool that
  writes a file: `write_file`, `append_to_file`, `patch_file`, `restore_file_at_version`,
  `revive_file`, `copy_file`, and `move_file`). When the WAL append fails after the disk was
  changed, the disk is put back and the call is an error, `failed to append to WAL, the file
  was not written: …`. Where it cannot be put back the error says what is on disk and what
  was there: `failed to append to WAL: …; the disk could not be put back: PATH is now … and
  was …; the repository records no change`. A server killed between the change and the
  record starts with the project `corrupted` and the path listed.
- **Side effects:** synchronous atomic file write + WAL append; a background
  git commit (`Update <path>`) and a **`file_written`** webhook with `commit_hash`
  follow asynchronously. (Source: `internal/tools/file.go`;
  `internal/storage/fs_git.go` write path + `commit.go`.)

### 4.8 `delete_file`
- **Purpose:** remove a file from the current tree; the deletion is committed in
  the background. History is preserved — content remains recoverable (§ 7).
- **Input:** `namespace` (opt), `project_name` (**required**), `path`
  (**required**), `if_match` (string, optional — omit to skip the check).
- **Result:** `deleted PATH` — no etag, the file is gone.
  ```text
  deleted a.md
  ```
- **Refusals:** a path that is not there (or that runs through a file, as `a.md/b.md`),
  `failed to delete file: file not found: NS/PROJECT/PATH (list_files shows what exists)`;
  a directory, `failed to delete file: NS/PROJECT/PATH is a directory (delete_file takes a
  file)`, empty or not. Both are decided before anything is logged or committed, so nothing
  reaches the deleted log and `if_match` is not consulted; a stale
  `if_match` (`etag conflict: …`); a project-state refusal (§ 4.00); `failed to delete
  file: …` for anything else.
- **Side effects:** synchronous file removal, then the WAL append; a background commit
  (`Delete <path>`) and a **`file_deleted`** webhook with `commit_hash` follow. A removal is
  recorded only once it is made: one the filesystem refuses is an error (`failed to delete
  file: failed to remove file from disk: …`) and records nothing, and one that cannot be
  recorded is undone (`… the file was not deleted: …`). A server killed between the two
  leaves the file gone and not committed: at the next start the project is `corrupted` with
  the path among the deleted, and the operator accepts the removal or restores the file.
  (Source: `internal/tools/file.go`; `internal/storage/fs_git.go`.)

### 4.9 `get_history`
- **Purpose:** commit history for a project or a single file.
- **Input:** `namespace` (opt), `project_name` (**required**), `path` (opt — empty
  = whole-project history), `limit` (int, opt, default `10`), `since` (string,
  opt — an RFC3339 timestamp or a commit hash, full or at least 12 characters;
  **exclusive**; a timestamp is tried first, see
  [Commit hashes](#clause-commit-hashes)).
- **Result:** one commit per line, newest first:
  `HASH12 DATE OP AUTHOR | SUBJECT`.
  - `HASH12` — the commit's first 12 characters.
  - `DATE` — the commit's **author date**, RFC3339 **with the offset it was authored
    in** (the one timestamp that is not cut to UTC).
  - `OP` — `write`, `delete` or `move`, read from the commit's `Shoka-Op` trailer;
    **`-`** means the commit carries none (a commit not made by Shoka, or an initial
    commit).
  - `AUTHOR` — the git author (for a commit Shoka made, the self-declared agent);
    **quoted** (Go quoting) when it holds a space, a tab or a quote, and `""` when empty.
  - `SUBJECT` — the commit message's first line, after ` | `. The rest of the message
    (the trailers) and the committer pair are not in the text.
  ```text
  4071539be926 2026-12-02T00:31:06+09:00 write inv | Update plans/q2.md
  e073baf1ddc9 2026-12-02T00:31:06+09:00 delete "Test Operator" | Update plans/q1.md
  e073baf1ddc9 2026-12-02T00:31:06+09:00 - inv | Initial commit
  ```
  When `since` is set, results are filtered to commits after that point and then
  truncated to `limit`. `no commits` means no such commit. (Source:
  `internal/storage/storage.go` (`CommitInfo`); `internal/tools/file.go`
  (`GetHistoryHandler`); `internal/tools/forms.go` (`RenderGetHistory`).)
- **Errors:** `project_name is required`; the bad-name error; `invalid 'since': …`
  followed by a commit-reference refusal; `failed to get history: …`.
- **Side effects:** none.

### 4.10 `read_summary`
- **Purpose:** context-efficient view of a Markdown file — **never returns the
  full body**.
- **Input:** `namespace` (opt), `project_name` (**required**), `path`
  (**required**).
- **Result:** lines, in this order — `etag HASH`, `size BYTES`, `modified TIME`,
  `heading TEXT`, one `KEY: VALUE` per frontmatter key (sorted by key; values printed
  as in `list_files`), `excerpt TEXT`.
  - `size` is always printed; `etag` and `modified` are printed when known (always, for
    a file that exists). `modified` is the working-tree mtime, UTC to the second.
  - `heading` absent: the file has no heading.
  - frontmatter lines absent: no frontmatter, or it is malformed.
  - `excerpt` absent: the file has no first paragraph. The excerpt is the first
    paragraph, capped at **200 runes**; a continuation line is indented two spaces.
  ```text
  etag 05e761cc
  size 74
  modified 2026-12-01T15:30:16Z
  heading Q1
  summary: Quarter one plan
  tags: ["a","b"]
  title: Q1 plan
  excerpt Ship the librarian.
    Then rest.
  ```
  (Source: `internal/tools/summary.go`; `internal/tools/forms.go`
  (`RenderReadSummary`); `docs/conventions/frontmatter.md`.)
- **Errors:** `project_name and path are required`; the bad-name error; `failed to
  read file: …` (as `read_file`; the refusal of a directory names `read_summary`).
- **Side effects:** none.

### 4.11 `list_files_since`
- **Purpose:** list files changed after a point in time/history, with the kind of
  change.
- **Input:** `namespace` (opt), `project_name` (**required**), `since` (string,
  **required** — RFC3339 timestamp or commit hash, exclusive; a hash is full or at
  least 12 characters; a timestamp is tried first, see
  [Commit hashes](#clause-commit-hashes)).
- **Result:** one row per changed path, newest change first: `KIND HASH12 PATH` —
  `KIND` is `added`, `modified` or `deleted`, `HASH12` is the commit that made that
  change, `PATH` is last (so a path with a space is unambiguous). `no changes` means
  nothing changed after `since`.
  ```text
  modified 4071539be926 plans/q2.md
  added e073baf1ddc9 my notes.md
  ```
  (Source: `internal/tools/discovery.go` (`ListFilesSinceHandler`);
  `internal/storage/discovery.go` (`FileChange`); `internal/tools/forms.go`
  (`RenderListFilesSince`).)
- **Errors:** `project_name and since are required`; the bad-name error;
  `failed to list changes: invalid 'since': …` followed by a commit-reference
  refusal, or by `must be an RFC3339 timestamp or a commit hash (at least 12
  characters)`.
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
  **There is no `band`** — a request naming one is refused (the schema rejects the unknown argument, § 4.00), and the reason is under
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

- **Result form (both modes).** One row per match, best first:

  ```text
  PATH[:LINE] [MATCH] [sim S] [bm25 B] [chunk N] [window N] [resembles S PATH]
    SNIPPET, each line indented two spaces
  ```

  then, each **only when set**, the answer's own lines `spread S`, `degraded`,
  `notice TEXT`, `truncated`, `unindexed N`. An answer with **no row** prints
  `no matches` first (the lines that still apply follow it). The fields after the
  position appear only in `hybrid`, and only where they apply (below).
  (Source: `internal/tools/forms.go` (`RenderSearchFiles`).)

- **Result (`mode: "exact"`):** `PATH` or `PATH:LINE`, and the snippet on the lines
  after it:
  - `PATH` — always. **A row that is the bare path is a filename-only match**: the
    query's words are in the name and not in the text, so there is no snippet and no
    position.
  - `:LINE` — the 0-based line the snippet starts at. It is printed whenever the row
    carries a snippet (a match on the first line prints `:0`) and absent for a
    filename-only row.
  - the snippet — content snippets are bounded, ≤100 runes/side; each of its lines is
    on its own line indented two spaces, a blank line of the snippet included.
  - **no `MATCH` word and no score**: this mode makes no embedding call and carries
    no provenance.

  The result may additionally carry a `truncated` line (when the answer stopped short
  — see below) and a `notice` line (when the answer is **empty** and an embedding
  backend is configured: `No exact matches. Retry with mode:"hybrid" to include
  semantically related (non-substring) files.`). **This mode still makes no embedding
  call**, `notice` included: whether a backend is configured is a configuration
  check, not a network call.

  ```text
  beacon-log.md
  notes.md:2
    the beacon burns here
    trailing
  ```

  **What is unchanged since v1** is the substring **semantics** and the **walk
  order** — the same walk, bounded by the same ceiling, in both modes. The form is
  not v1's: it is the text above (the `offset` is now the `:LINE` after the path;
  `notice` and `truncated` are lines).

  **`MATCH` is omitted in this mode, and only in this mode.** The derivation's rows
  carry provenance; `internal/storage/discovery.go` (`ExactRows`) drops it at the
  boundary, so an exact row never names how it matched.
  > **Standing of this clause (recorded 2026-08-20).** Nothing reads the absence.
  > `ExactRows` exists only to keep this clause and has no other caller. The
  > clause is kept and stated with its standing rather than removed.
- **Result (`mode: "hybrid"`):** the same rows, each additionally carrying
  provenance (`MATCH`), up to two orthogonal scores (`sim`, `bm25`), a second
  position (`chunk`) and where within that part the passage that scored it begins
  (`window`), plus the answer-level `spread`, `degraded` and `notice` lines — and,
  when the semantic index does not hold every document of the project, `unindexed`.
  The clauses below keep the names of the quantities — `similarity`, `lexical`,
  `chunk_offset`, `window_offset`, `resembles`, `offset` — and a row prints them as
  `sim S`, `bm25 B`, `chunk N`, `window N`, `resembles S PATH` and `:LINE`; a quantity
  that is absent is **not printed**. `sim`, `resembles` and `spread` carry 2
  decimals, `bm25` 1.

  ```text
  docs/note-00.md:7 exact sim 0.81 bm25 9.9
    ...under load.

    Paragraph 0.
  docs/note-05.md semantic sim 0.55 chunk 12 window 40 resembles 0.93 docs/note-00.md
  spread 0.21
  unindexed 3
  ```

  - `match` — provenance, the word after the position: `exact` (contained the
    query as a substring), `semantic` (surfaced by vector similarity), `lexical`
    (surfaced by term overlap alone), or `both` (substring **and** a top semantic
    hit).
  - <a id="clause-search-similarity"></a>
    `similarity` (`sim S`) — the file's real cosine to the query, in ~0..1, computed
    for **every** result including substring matches. Never a fake `1.0`. Not
    printed when the file has no stored vector, which is not the same as `0.0`.
  - `chunk_offset` (`chunk N`) — the 0-based start line of the file's **best part**
    against the query: the same part whose cosine is reported in `similarity`. For a
    `semantic` or `lexical` hit it equals the row's line; only an `exact` hit makes
    the two differ, because there the line is the literal substring's own and the best
    part was never consulted. **`chunk` is printed only when it differs from the
    row's line**, so its absence means *the best part starts where the row does* **or**
    *no part position was determined* (nothing embedded, or the store was
    unreadable); the text does not tell the two apart.
  - <a id="clause-search-window-offset"></a>
    `window_offset` (`window N`) — where, **within the best part**, the passage that produced
    `similarity` begins: a 0-based **byte** offset from the part's own start. A part
    the embedder takes whole is embedded as one window and carries `0`. A part the
    embedder would not take whole is embedded as **overlapping windows** of its text
    — the chunk stays one row, one `chunk_offset`, one `similarity` — and its
    `similarity` is the **best** of its windows; this names the window that won. It
    is decided where the question meets the chunk and carried, never re-derived by a
    consumer. **`window` is printed only when it is non-zero**: a row without it
    either was embedded whole (`0`) or had no part measured. Its scale is bytes of the
    document's own text, the same unit `read_file` returns. **The `snippet` of a `semantic` or `lexical` row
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
    `lexical` (`bm25 B`) — the file's BM25 score for the query's **terms**. Unbounded,
    so comparable only against other `lexical` values for the same query. Not printed
    when no query term occurs in the file. This is what makes a multi-word query work:
    substring search asks whether the file contains the query as one literal
    phrase, which for a multi-word query is almost always false.
  - <a id="clause-search-resembles"></a>
    `resembles` (`resembles S PATH`) — how alike this row is to an **earlier row of
    the same answer**: `S` is the largest cosine between this row's best passage and
    the best passage of any row **above** it, and `PATH` names the row that cosine
    was measured against. The passages compared are the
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
    - **Not printed** when no earlier row could be measured against this one: the
      **first row** of every answer, **every row of a degraded answer** (that
      route computes no cosines), and any row whose document has **no stored
      vector**. Absence means "not measured", which is **not** a resemblance of
      `0.0` — that would be a measurement.
    - `mode:"exact"` never carries it (that mode never embeds, so nothing is
      measurable).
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
  - a `degraded` line + a `notice` line. There are **four** causes, each with its own
    notice text (printed as `notice TEXT`):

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

  - a `notice` line is also present when **no row** is returned and the answer is not
    `degraded`, stating that no document contains any of the query's words and none
    resembled it — there is no `degraded` line, because both derivations ran.

    | cause | `notice` |
    |---|---|
    | both derivations ran and neither returned a row | `No document contains any of the query's words, and none resembled the query closely enough to return.` |

    It is not a verdict: not *searched and not found*, and no statement about what the
    project contains. `mode:"exact"` has carried its own empty-answer notice since
    2026-07-26 and is untouched by this clause.
    (Source: `internal/storage/hybrid_search.go` (`SearchFilesHybrid`,
    `emptyHybridNotice`).)
<a id="clause-search-unindexed"></a>

- **`unindexed` (hybrid only; the line `unindexed N`).** How many of the project's documents the **semantic
  index does not hold**, as of the index build that last finished. It is a fact about
  the CORPUS the search ran over, not about the answer: the rows are what they always
  were, ranked over the documents the index has.
  - **No `unindexed` line** means one of two things, and they are distinguishable: the
    index holds every document of the project, or **its first build has not finished**
    — and that second case is already a `degraded` line with the *still building*
    notice. A client reading no `unindexed` line together with no `degraded` line is
    being told the index is whole.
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

- **`spread` (hybrid only; the line `spread S`).** One figure for the whole answer: the **standard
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
  - **No `spread` line** when the answer carries no `resembles` values at all — a
    **one-row answer**, **every degraded answer**, an answer whose rows have
    **no stored vectors**. Absence means "not measured", with exactly the
    meaning `resembles` absence has — it is **not** a spread of `0.0`, which
    would be a measurement (of an answer whose carried values are all alike).
  - `mode:"exact"` never carries it (that mode never embeds, so no row carries
    a value to measure).
  - The web UI's `SEARCH_RESULT` frame carries the field structurally (that frame is
    not an MCP result and keeps its own shape); its route is `mode:"exact"`-only
    today, so it is absent there, and the web client does **not** render it — stated
    plainly rather than left as a wired field nobody shows.
  (Source: `pkg/search/spread.go` (`spreadOf`);
  `pkg/search/answer.go` (`MakeResult`);
  `internal/tools/discovery.go` (`SearchFilesHandler`).)
<a id="clause-search-truncated"></a>

- **`truncated` (both modes).** A line, `truncated`, **printed only when true**. It means a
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
  - It is deliberately a flag and not a count. Counting what was passed over means
    walking exactly what the ceiling exists to avoid walking, so the field carries the
    one fact that costs nothing to know.
  - No `truncated` line is the strong statement: nothing ranked outside anything, so
    the answer holds **every** match there is.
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
- **Errors** (all `isError`): `project_name and query are required`; the bad-name
  error; `invalid mode: must be 'exact' or 'hybrid'`; `search failed: …` — which is
  also how a malformed date reads (`search failed: search: from/to must be
  YYYY-MM-DD, with from no later than to`).
- **Side effects:** none. `hybrid` embeds the query **once**; `exact` never
  embeds.

### 4.13 `move_file`
- **Purpose:** rename or move a file **within one project** as a single atomic,
  history-preserving git commit — a **pure path change**. Same-namespace,
  same-project only; cross-project move is not supported.
  > **Inbound-link rewriting is currently DISABLED** (2026-06-03). A move no longer
  > updates internal Markdown links that point at the moved file, so the
  > `links_rewritten` line is **never printed today**. It is retained so re-enabling
  > link auto-update later (once a reverse-link index exists) is additive. See
  > backlog B-33.
- **Input:** `namespace` (opt), `project_name` (**required**), `source_path`
  (**required**), `target_path` (**required**), `if_match` (string, optional —
  dual semantic: validates the **target's** etag when the target already exists
  (explicit overwrite), otherwise the **source's** etag).
- **Result:** `moved SOURCE -> TARGET`, then `etag HASH` (the destination's content
  etag — the bytes are unchanged, so it equals the source's), then, **only when
  greater than zero**, `links_rewritten N` (the number of Markdown links updated to
  point at the new path; absent means none were).
  ```text
  moved a.md -> b/a.md
  etag e3
  ```
- **Refusals:** a target that already exists with **no** `if_match` is refused (a move
  never silently overwrites) with the `etag conflict:` text, whose `file is now at`
  is the **target's** etag and which has no `(you sent if_match …)` part. A stale `if_match`
  names the relevant file's current etag (the target's when the target exists, the
  source's otherwise; see § 5). A target that is a directory, `failed to move file:
  NS/PROJECT/TARGET is a directory (move_file takes a file path as its target)`; a source
  that is one, `… NS/PROJECT/SOURCE is a directory (move_file takes a file)`; either path
  running through a file, `failed to move file: file not found: NS/PROJECT/PATH (the path
  runs through a file)`. A
  project-state refusal (§ 4.00). Anything else:
  `failed to move file: …`.
- **A move that cannot be completed or recorded is undone** (§ 4.7): a source that cannot
  be removed gives `move: remove source, the file was not moved: …`, and an append that
  fails `move: append to WAL, the file was not moved: …`, both after the target is put back.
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
- **Result:** `appended PATH`, then `etag HASH` (the new content etag of the
  **whole** file).
  ```text
  appended j.md
  etag e1
  ```
- **Refusals** (all `isError`): `project_name, path, and content are required`; the
  bad-name error; the anchor/argument errors, each the whole line —
  `anchor not found in file`, `anchor is ambiguous: N matches; include more
  surrounding context to make it unique`, `anchor is required when position is
  'before' or 'after'`, `anchor must not be set when position is 'end'`,
  `invalid position: must be 'end', 'before', or 'after'`, and, for a path that does
  not exist, `file not found: append_to_file and patch_file edit an existing file; use write_file
  to create it`. These are **not** conflicts: a client tells them from a conflict by
  the text, which does not begin `etag conflict:`. A stale `if_match` reads
  `etag conflict: …`; a project-state refusal is as § 4.00. A path that is a directory:
  `failed to append to file: NS/PROJECT/PATH is a directory (append_to_file takes a
  file)`; one that runs through a file: `failed to append to file: file not found:
  NS/PROJECT/PATH (the path runs through a file)`. Anything else: `failed to append to file: …`.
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
- **Result:** `patched PATH`, then `etag HASH` (the new content etag of the
  **whole** file). A replacement that leaves the file as it was (`new_string` equal to
  `old_string`) is `unchanged PATH`, then the same `etag`: the file is as it was.
  ```text
  patched j.md
  etag e2
  ```
- **Refusals** (all `isError`): `project_name, path, and old_string are required`; the
  bad-name error; `old_string must not be empty`; `old_string not found in file`;
  `old_string is ambiguous: N matches; include more surrounding context to make it
  unique`; for a path that does not exist the same text `append_to_file` gives
  (`file not found: append_to_file and patch_file edit an existing file; use write_file
  to create it`). None of these is a conflict. A
  stale `if_match` reads `etag conflict: …`; a project-state refusal is as § 4.00. A path
  that is a directory: `failed to patch file: NS/PROJECT/PATH is a directory (patch_file
  takes a file)`; one that runs through a file: `failed to patch file: file not found:
  NS/PROJECT/PATH (the path runs through a file)`. Anything else: `failed to patch file: …`.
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
- **Result:** one line, and three answers.
  - recovered (the project was not healthy and is now; writes are enabled):
    `recovered NAMESPACE/PROJECT`;
  - nothing to recover (it was healthy): `nothing to recover: NAMESPACE/PROJECT is healthy`
    — a plain result;
  - could not recover (it is still `corrupted` or `dangerous`): an **`isError`** result,
    `could not recover NAMESPACE/PROJECT: REASON`, where `REASON` says why and what to do.
  ```text
  recovered docs/notes
  ```
  ```text
  nothing to recover: docs/notes is healthy
  ```
  ```text
  could not recover docs/notes: it has genuine uncommitted working-tree drift, not a stale baseline; resolve it from the Web UI recover action (accept-working-tree to adopt the changes, accept-head to discard them)
  ```
- **Behaviour:** a clean-on-disk project is restored to `healthy` and writes are
  re-enabled. A project with **genuine** uncommitted drift stays `corrupted` and the
  message directs the operator to the Web UI recover action's destructive modes
  (`accept-working-tree` to adopt, `accept-head` to discard). A `dangerous` project
  (unreadable `.git`) is not recoverable over MCP.
- **Errors:** `project_name is required`; the bad-name error; `recover_project failed:
  project not found: NAMESPACE/PROJECT`; `recover_project failed: …`.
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
- **Result:** `copied SRC_NAMESPACE/SRC_PROJECT/SRC_PATH -> NAMESPACE/PROJECT/PATH`,
  then `etag HASH` (the destination file's etag). `PATH` is where the copy landed
  (the source's file name at the project root when no `path` was given). There is no
  `if_match` argument.
  ```text
  copied docs/notes/a.md -> lab/big/a.md
  etag e4
  ```
- **Behaviour:** reads the source file, then writes it to the destination. The
  write uses an `ifMatch=etagAbsent` guard (the SHA-256 of nil bytes) inside
  the per-file lock, so the copy **fails** if the destination path already
  exists — no overwrite, no TOCTOU window between the check and the write. The
  authorization middleware checks the caller's write access on the destination
  (namespace/project_name); the handler additionally verifies read access on
  the source.
- **Refusals:** `source_namespace, source_project_name, source_path, namespace, and
  project_name are required`; `invalid source namespace or project_name: …` and
  `invalid destination namespace or project_name: …` (the bad-name text, with the
  side named); `unauthorized: insufficient read access on source project`;
  `failed to read source file: …`; a source or destination that is a directory,
  `failed to copy file: NS/PROJECT/PATH is a directory (copy_file takes a file)` (for the
  destination `(copy_file takes a file path as its destination)`); either running through a
  file, `failed to copy file: file not found: NS/PROJECT/PATH (the path runs through a
  file)`; **`destination file already exists: PATH`** (also
  when another writer created it between the check and the write — **not** an `etag
  conflict:`); a project-state refusal (§ 4.00); `failed to write destination file: …`.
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
  `get_history`, full or a unique prefix of at least 12 characters, the same
  convention as `read_file_at_version` — see
  [Commit hashes](#clause-commit-hashes); *not* an `etag`),
  `if_match` (string, **optional** — an **etag** from `read_file` asserting the
  file's current state; when set and stale the restore is rejected with a conflict
  instead of overwriting; omit for a blind restore, last-write-wins; see § 5).
- **Result (restored):** `restored PATH to HASH12`, then `etag HASH` (the new content
  etag). `HASH12` is the commit restored from.
  ```text
  restored a.md to 4071539be926
  etag e5
  ```
- **Result (idempotent no-op):** when the requested version's content **already
  equals the current content**, nothing is written and **no commit is created**; the
  call still succeeds, with `unchanged PATH: already matches HASH12`, then `etag HASH`
  (the unchanged current etag). Callers tell the two outcomes apart by the first word,
  `restored` or `unchanged` (exactly one appears on success). **`if_match` is ignored
  on this no-op path:** if the content already equals the requested version the call
  succeeds as a no-op even when `if_match` is stale — `if_match` guards the
  *overwrite*, and no overwrite occurs (a deliberate decision — the file is already at
  the requested state).
  ```text
  unchanged a.md: already matches 4071539be926
  etag e5
  ```
- **Refusals** (all `isError`): `project_name, path, and commit_hash are required`; the
  bad-name error; a bad reference reads `commit_hash: ` followed by the too-short,
  not-a-hash, ambiguous or unknown text ([Commit hashes](#clause-commit-hashes)) — an
  unknown prefix and a full hash that is not in the repository both read as unknown; **path absent at
  that commit** — `"PATH" did not exist at commit HASH; nothing to restore` (HASH is
  the full hash) — when the path was not a file at that commit; when `if_match` is
  supplied, stale, **and** a write would occur (content differs), the `etag conflict:
  …` text, and **no commit is made**; a project-state refusal (§ 4.00) as for
  `write_file`; `failed to restore file: …` for anything else.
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
  `from_commit` (string, opt — **the deletion commit** to use, full or a unique prefix
  of at least 12 characters, see [Commit hashes](#clause-commit-hashes); when
  omitted, the recorded deletion commit from the deleted-log is used, falling back to
  a name-specified history lookup). Note `from_commit` names the *deletion* commit,
  **not** the version to restore — this is the key contrast with
  `restore_file_at_version` (§ 4.19). `if_match` (string, **optional**) makes the
  re-create conditional: since the target is a deleted file, its current etag is the
  **empty-content etag** (the SHA-256 of no bytes), so pass **that** to assert the
  file is *still deleted*; a concurrent re-creation then yields a conflict instead of
  a silent overwrite. Omit for a blind revive.
- **Result:** `revived PATH` — no etag.
  ```text
  revived plans/q1.md
  ```
- **Refusals** (all `isError`): `project_name and path are required`; the bad-name
  error; a bad `from_commit` reads `from_commit: ` followed by the commit-reference
  text; when `if_match` is supplied and stale, the `etag conflict: …` text, no commit;
  when the deletion can no longer be resolved — git no longer has the deletion commit
  (FIFO cap eviction of the deleted-log entry, or an external history rewrite) —
  `failed to revive file: deleted file can no longer be restored: the deletion record
  is out of sync with git history…` (the message is explicit that the record is out of
  sync with git); a project-state refusal, were one raised, would come as `failed to
  revive file: ` followed by the storage's own state text, not as the § 4.00 line.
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
> | idempotent no-op | yes (answers `unchanged …` when already matching) | n/a |
>
> **Reach for `revive_file`** to bring back a file someone deleted (you do not need
> to know any commit — `list_deleted` gives you the path). **Reach for
> `restore_file_at_version`** to roll a live file back to a known-good commit, or to
> restore a specific older version when you know the exact commit.

### 4.21 `list_deleted`
- **Purpose:** list a project's **currently-deleted** files — a cheap read of the
  per-project deleted-file log (no git walk). Pair it with `revive_file` (§ 4.20).
- **Input:** `namespace` (opt), `project_name` (**required**).
- **Result:** one row per deleted file: `PATH DELETED_AT HASH12` — the path, the
  deletion time (UTC to the second), and the first 12 characters of the **deleting
  commit** (the one `revive_file`'s `from_commit` names). `no deleted files`
  means no file is currently deleted. The deleted-log itself stores the full hash
  ([Commit hashes](#clause-commit-hashes)).
  ```text
  plans/q1-moved.md 2026-12-01T15:30:16Z 25b1d8e1646c
  ```
  The list includes every delete of the project answered before the call: it waits for
  that project's commits, and for no other's.
- **Errors:** `project_name is required`; the bad-name error; `failed to list deleted
  files: …`, among them, where the project's own commits are failing, `… N change(s) of
  NAMESPACE/PROJECT are not committed and its commits are failing: CAUSE`.
- **Permission:** **admin** (`LevelAdmin`) on the target namespace.
- **Side effects:** none (read-only). (Source: `internal/tools/deleted.go`;
  `cmd/shoka/main.go`.)

### 4.22 `get_diff`
- **Purpose:** the diff of **one file** between two explicit commits. Shoka commits
  **one file per commit** (§ 7), so this is deliberately a single-file diff, not a
  commit-wide changeset.
- **Input:** `namespace` (opt), `project_name` (**required**), `path`
  (**required**), `from_hash` (**required**), `to_hash` (**required**) — both are
  **git commit hashes** from `get_history` (not etags), each a full hash or a unique
  prefix of at least 12 characters ([Commit hashes](#clause-commit-hashes)).
- **Result:** the first line is `STATUS PATH`, where `STATUS` is `modified`, `added`
  or `deleted`. Then, **only when they apply**:
  - `binary` — the file is binary; no hunks follow;
  - `suppressed REASON` — the diff was **not made** (`too_large`, `timeout`; a
    binary file prints `binary` alone); no hunks follow;
  - each hunk: `@@ -OLDSTART,OLDLINES +NEWSTART,NEWLINES @@` (1-based, unified-diff
    semantics), then its lines, each prefixed with a space (unchanged), `-`
    (removed) or `+` (added).
  ```text
  modified plans/q2.md
  @@ -1,2 +1,3 @@
   # Q2
  -Stabilise.
  +Stabilise search.
  +More text.
  ```
  ```text
  modified big.md
  suppressed too_large
  ```
- **Behaviour / edge cases:** `STATUS` is `added` when the file did not exist at
  `from_hash`, `deleted` when it does not exist at `to_hash`, else `modified`.
  Because commits are per-file, **comparing two commits in which the named file's
  content is unchanged answers `modified PATH` alone, with no hunk and no
  `suppressed` line** — the two commits differ (they changed other files) but this
  file has nothing to show. That is distinct from a **cap hit**, where there is no
  hunk **and** a `suppressed` (or `binary`) line says why — content is never
  silently truncated to look like "no change".
- **Errors:** `project_name, path, from_hash, and to_hash are required`; the bad-name
  error; `failed to diff versions: ` followed by `'from' commit: ` or `'to' commit: `
  and the commit-reference text, or the storage's own.
- **Permission:** **read** (`LevelRead`).
- **Side effects:** none (read-only; lock-free git read). (Source:
  `internal/tools/file.go` `GetDiffHandler`; `internal/storage/diff.go`
  `DiffVersions`; `internal/tools/forms.go` (`RenderGetDiff`).)

### 4.23 `subscribe`
- **Purpose:** register scoped file-change notifications for the current MCP
  session. Matching **external** changes are then pushed to the session as
  `notifications/message`.
- **Input:** `pattern` (**required**) — `"<namespace>/<project>/<path>"`;
  `namespace` and `project` are **literal** (no wildcards); the `path` part is a
  **prefix** (e.g. `directives/`) or a **single-segment** `path.Match` glob (e.g.
  `directives/2026-*`). Recursive `**` is not supported. Additive — call again to
  add more patterns (Redis-`SUBSCRIBE` semantics).
- **Result:** `subscribed PATTERN` (the one just added), then the session's whole set
  after the call as `subscriptions:` and one pattern per line indented two spaces
  (sorted).
  ```text
  subscribed docs/notes/plans/
  subscriptions:
    docs/notes/plans/
    lab/big/x
  ```
- **Behaviour:** the session receives a `notifications/message` for each external
  `file.write` / `file.move` / `file.delete` under a matching pattern — **never for
  its own writes**. The client must issue `logging/setLevel` to receive the
  messages.
- **Errors:** `subscribe requires an MCP session`; the pattern refusals —
  `pattern must be '<namespace>/<project>[/<path>]' with a non-empty namespace and
  project`, `namespace and project must be literal (no wildcards): there is no
  all-projects subscription`, `recursive '**' glob is not supported; use a path prefix
  (e.g. 'src/') or a single-segment glob (e.g. 'src/*.md')`; and a project that does
  not exist, `project "P" does not exist in namespace "N"` (or `namespace "N" does not
  resolve: …`).
- **Permission:** **read** (`LevelRead`).
- **Side effects:** none on storage; mutates only this session's subscription set.
  (Source: `internal/tools/subscribe.go`.)

### 4.24 `unsubscribe`
- **Purpose:** remove a previously-registered notification pattern, or clear all of
  the session's subscriptions.
- **Input:** `pattern` (opt) — the pattern to remove; **omit to clear ALL** of this
  session's subscriptions (Redis-`UNSUBSCRIBE` semantics).
- **Result:** what it removed, then the remaining set.
  - `unsubscribed PATTERN` — the pattern was removed;
  - `not subscribed PATTERN` — the session held no such pattern (nothing changed);
  - with no pattern, one `unsubscribed PATTERN` line for **each** subscription it
    dropped, or just `no subscriptions` when the session held none (nothing is said to
    have been cleared that was not there).
  Then `no subscriptions` when none remain, otherwise `subscriptions:` and one
  pattern per line indented two spaces.
  ```text
  unsubscribed docs/notes/plans/
  subscriptions:
    lab/big/x
  ```
  ```text
  unsubscribed docs/notes/plans/
  unsubscribed lab/big/x
  no subscriptions
  ```
- **Errors:** `unsubscribe requires an MCP session`.
- **Permission:** **read** (`LevelRead`).
- **Side effects:** none on storage; mutates only this session's subscription set.
  (Source: `internal/tools/subscribe.go`.)

### 4.25 `delete_project`
- **Purpose:** permanently delete an **entire project** — its working tree, git
  history, and every derivative sibling DB — distinct from `delete_file` (§ 4.8),
  which removes one file. **Destructive and irreversible.**
- **Input:** `namespace` (opt), `project_name` (**required**).
- **Result:** `deleted NAMESPACE/PROJECT`.
  ```text
  deleted docs/notes
  ```
  Where changes that had been answered could not be committed (`namespace_health`:
  `uncommitted`), the project is deleted all the same, they are kept in lost+found, and a
  second line says how many: `never committed, kept in lost+found: 1 change(s)`.
- **Errors:** a project of which nothing is there (no directory, no record in the managed
  set, no sibling database), `failed to delete project: project not found:
  NAMESPACE/PROJECT` (nothing is removed). A broken project, such as one whose `.git` is
  gone, is there and is deleted. `failed to delete project: …` (e.g. `cannot
  delete project N/P: a write is in progress`); the missing-argument and bad-name errors.
- **Permission:** **admin** (`LevelAdmin`) on the target namespace.
- **Side effects:** removes the project directory (working tree + `.git`) and its
  sibling `@<proj>.*.db` files (catalog, index, deleted-log, vector), evicts the
  in-memory handles, and cascade-cleans every authorization grant that referenced
  the project. Not recoverable through Shoka. (Source: `internal/tools/lifecycle.go`;
  `internal/storage/projectlifecycle.go` `DeleteProject`.)

- **Calls beside a change to a project** (this tool, `move_project`, `rename_project`,
  `rename_namespace`): a write, move or delete of a file either finishes before the change
  acts or is refused. The change is refused with `a write is in progress` while one is under
  way, or while a recovery of the project from the admin surface is. A file call that arrives while the change is under way is refused with `project is
  being moved, renamed or deleted; retry shortly`; one that arrives after it, with
  `project not found: …`. Before it acts, the change waits for the commits of the writes
  already answered; if they do not land within 10 s it is refused with `… commit(s)
  acknowledged before this call have not landed after 10s` and changes nothing. A move or
  rename of a project whose commits are failing is refused at once: `… N change(s) of
  NAMESPACE/PROJECT are not committed and its commits are failing: CAUSE`. A delete does
  not wait for them (above).
- **An answered change is committed or kept.** While a commit cannot be made (the
  repository or the disk under it is at fault), the change stays in the write-ahead log
  and is tried again, with backoff, for as long as it takes, across restarts; the
  project's later changes wait behind it in order, and `namespace_health` reports the
  project `uncommitted`. It lands when the fault is cleared. Nothing moves it to
  lost+found but the removal of its project, by `delete_project` or `namespace_recover`'s
  `drop_missing`.
- **A move or rename left unfinished** (it failed after the directory had moved, or the
  server stopped during it) may still have grants under the old name. Until it is
  finished, nothing makes, takes away or takes over a project or namespace under either
  name: `create_project`, `create_namespace`, `delete_project`, `delete_namespace`,
  `move_project`, `rename_project`, `rename_namespace` and `namespace_recover`'s
  record and adoption actions first try to finish it, and while that fails they are
  refused with `… an earlier change of this name is not finished: the rename of N/OLD to
  N/NEW: CAUSE`. It is also tried at every start. It is finished, or undone, for what was
  being moved, which is told by an identity kept with it and not by its name; where that
  is at neither name, no grant is moved and the names stay refused.

### 4.26 `create_namespace`
- **Purpose:** create an explicit, empty namespace that is listed even with zero
  projects and survives deleting its last project.
- **Input:** `namespace` (**required**).
- **Result:** `created namespace NAME`; for one that was already there, `namespace NAME
  already exists` (a plain result; nothing is created). As with `create_project`, of
  concurrent creates of one name exactly one answers `created`.
  ```text
  created namespace lab
  ```
- **Errors:** `unauthorized: namespace management requires a super-user`;
  `failed to create namespace: …`; the bad-name error.
- **Permission:** **super-user** — the handler enforces `authz.IsSuperUser` beyond
  the middleware's namespace-targeted admin (see § 4.0 / `requireSuperUser`).
- **Side effects:** registers the namespace in the managed set. (Source:
  `internal/tools/lifecycle.go`; `internal/storage`.)

### 4.27 `delete_namespace`
- **Purpose:** permanently delete a namespace. **Destructive and irreversible.**
- **Input:** `namespace` (**required**).
- **Result:** `deleted namespace NAME`.
  ```text
  deleted namespace lab
  ```
- **Errors:** `unauthorized: namespace management requires a super-user`;
  `failed to delete namespace: ` followed by the refusal — `namespace not found: N`
  (neither in the managed set nor on disk; nothing is removed), `namespace N is not empty
  (K project(s)); delete its projects first`, or `the "default" namespace cannot be
  deleted (it is the default entry point)`.
- **Permission:** **super-user** (enforced in the handler).
- **Behaviour:** the operation is **empty-only** — it **refuses a namespace that
  still has projects** (delete each project first, one at a time). The `default`
  namespace is delete-protected.
- **Side effects:** removes the (empty) namespace directory and cascade-cleans any
  namespace-wide grants. (Source: `internal/tools/lifecycle.go`;
  `internal/storage/projectlifecycle.go` `DeleteNamespace`.)

### 4.28 `move_project`
- **Purpose:** relocate an entire project from one namespace to another. The project
  **name is preserved** (a move is not a rename).
- **Input:** `namespace` (opt — the **source**), `project_name` (**required**),
  `new_namespace` (**required** — the **target**, which must already exist).
- **Result:** `moved NAMESPACE/PROJECT -> NEW_NAMESPACE/PROJECT`.
  ```text
  moved lab/big -> docs/big
  ```
- **Errors:** `unauthorized: namespace management requires a super-user`;
  `failed to move project: ` followed by the refusal — `target namespace "N" does not
  exist (create it first)`, `a project named "P" already exists in namespace "N"`,
  `cannot move project N/P onto the same namespace`, `cannot move project N/P: a write
  is in progress`.
- **Permission:** **super-user** (enforced in the handler; a future relaxation is
  admin-on-both-namespaces).
- **Behaviour / side effects:** refuses if the target namespace does not exist or
  already has a project of that name (**no overwrite**), and refuses a same-namespace
  move. Relocates the project directory **and all sibling DBs as-is** (git history
  travels; nothing is rebuilt); it is journaled so an interruption is auto-recovered
  at startup. History is preserved. (Source: `internal/tools/lifecycle.go`;
  `internal/storage/projectmove.go`.) File calls beside it: see § 4.25.

### 4.29 `rename_project`
- **Purpose:** rename a project **within its namespace**.
- **Input:** `namespace` (opt), `project_name` (**required** — current name),
  `new_project_name` (**required** — must be free in the namespace).
- **Result:** `renamed NAMESPACE/OLD -> NAMESPACE/NEW`.
  ```text
  renamed lab/big -> lab/huge
  ```
- **Errors:** `failed to rename project: ` followed by the refusal — `a project named
  "P" already exists in namespace "N"`, `cannot rename project N/P onto the same name`,
  `cannot rename project N/P: a write is in progress`.
- **Permission:** **admin** on the namespace (the project does not leave its
  namespace, so — unlike `move_project` — it is **not** tightened to super-user).
- **Behaviour / side effects:** refuses if the new name is taken; relocates the dir
  and sibling DBs as-is; git history preserved; journaled/recoverable. (Source:
  `internal/tools/lifecycle.go`; `internal/storage/projectrename.go`.) File calls beside
  it: see § 4.25.

### 4.30 `rename_namespace`
- **Purpose:** relabel an entire namespace (all its projects travel with it).
- **Input:** `namespace` (**required** — current name), `new_namespace`
  (**required** — must be free).
- **Result:** `renamed namespace OLD -> NEW`.
  ```text
  renamed namespace lab -> lab2
  ```
- **Errors:** `unauthorized: namespace management requires a super-user`;
  `failed to rename namespace: …` (the new name is taken, or the namespace is
  `default`).
- **Permission:** **super-user** (enforced in the handler). The `default` namespace
  is rename-protected (refused in storage).
- **Behaviour / side effects:** one atomic whole-directory rename carries every
  project + sibling DB; the registry is re-keyed and **both** namespace-wide and
  every project-specific grant are rewritten; journaled/recoverable. Unlike
  `delete_namespace` this is **not** empty-only — a populated namespace renames
  fine. (Source: `internal/tools/lifecycle.go`; `internal/storage/projectrename.go`.)
  File calls beside it: see § 4.25.

### 4.31 `namespace_health`
- **Purpose:** report the managed-namespace health picture (registry-vs-disk drift:
  missing targets, orphaned sibling DBs, unmanaged/foreign namespaces).
- **Input:** none.
- **Result:** one block per namespace, **filtered to the caller's admin scope**: a
  super-user sees every namespace plus base-level foreign namespaces; a
  namespace-admin sees only the namespaces it administers (and no foreign listing).
  - the namespace's name on its own line, followed by `missing` (the registry names it
    but it is not on disk) or `unhealthy` (present, not healthy) when it is; a healthy,
    present namespace is the bare name;
  - under it, two-space-indented lines: `PROJECT STATE` (`healthy`, `corrupted`,
    `dangerous`, `missing`, `uncommitted` (answered changes whose commit keeps failing;
    § 4.25), …), `NAME foreign` or `NAME foreign adoptable` (an
    untracked directory), `BASE orphaned (FILE, FILE…)` (a stray
    catalog/index database set with no project directory, with the file names it
    left; `BASE` is the
    name `namespace_recover`'s `clean_orphaned` takes as `project_name`);
  - then, one per line with no indent, `NAME foreign [adoptable]` for each foreign
    **namespace** at the base level (super-user only).
  A namespace that is absent on disk, healthy and empty (the `default` placeholder) is
  not listed. An empty text means there is nothing to report in the caller's scope.
  ```text
  docs
    notes healthy
  lab unhealthy
    big corrupted
    stray foreign adoptable
  other foreign adoptable
  ```
  `adoptable` means `namespace_recover` with `adopt` can bring it under management.
- **Permission:** **admin** somewhere (`LevelAdmin`, global target — the handler
  filters the result to the principal's admin namespaces).
- **Side effects:** none (read-only). (Source: `internal/tools/nshealth.go`;
  `internal/tools/forms.go` (`RenderNamespaceHealth`).)

### 4.32 `namespace_recover`
- **Purpose:** apply **one explicit** recovery action to reconcile a drift that
  `namespace_health` surfaced between the managed registry and on-disk reality.
- **Input:** `action` (**required**) — one of `drop_missing` (drop a registry record
  whose on-disk target is confirmed absent), `clean_orphaned` (remove a stray
  catalog/index/… `.db` with no project dir — requires `project_name`), `adopt`
  (bring a valid untracked namespace/project under management); `namespace` (opt);
  `project_name` (opt — **empty targets the whole namespace**).
- **Result:** one line saying what was done: `Dropped missing namespace N from the
  managed set`, `Dropped missing project N/P from the managed set`, `Cleaned orphaned
  siblings for N/P`, or `Adopted N/P into the managed set`; for an adoption of a whole
  namespace, one line for each project this call adopted, `adopted N/P` (`adopted N`
  where only the namespace itself had to be recorded); or, when there was nothing
  to do, what was not there: `nothing to drop: N/P is not in the managed set` (also `nothing
  to drop: namespace N is not in the managed set`), `nothing to clean: N/P has no orphaned
  databases`, `nothing to adopt: N/P is already managed` or, for a whole namespace, `nothing
  to adopt: namespace N and its projects are already managed` (plain results). A
  `drop_missing` that gave up changes never committed adds `never committed, kept in
  lost+found: N change(s)`.
  ```text
  Adopted docs/stray into the managed set
  ```
  ```text
  adopted found/one
  adopted found/two
  ```
- **Errors:** `invalid action: must be drop_missing | clean_orphaned | adopt`;
  `clean_orphaned requires project_name (the stray's base name)`; the bad-name errors
  (`invalid namespace: …`, `invalid project_name: …`); `unauthorized: namespace
  management requires a super-user` for a whole-namespace action; and the action's own
  failure, prefixed by the action (`drop_missing project: …`, `clean_orphaned: …`,
  `adopt: …`).
- **Permission:** project-level actions need **admin** on the target namespace;
  **namespace-level** actions (empty `project_name`) are tightened to **super-user**
  in the handler.
- **Side effects:** mutates only the managed-set registry / removes a confirmed-stray
  sibling; it does **not** touch a live project's content. (Source:
  `internal/tools/nshealth.go`.)

### 4.33 `ask_the_librarian`
- **Purpose:** ask a natural-language question about a project's documents and get
  back the passages that bear on it: **what semantic search returns for the question**,
  the ranked results as the search produces them, with nothing written over them. No
  model composes an answer, and none is consulted.
- **Registration condition:** **registered only when the librarian is configured**
  (`librarian.enabled`); absent otherwise (the retired-`translate_file`
  conditional-registration pattern). If the tool is not in the session's tool list,
  the server has the librarian switched off.
- **Input:** `namespace` (opt), `project_name` (**required**), `question`
  (**required**), `scope_hint` (opt — a sub-path or topic to focus retrieval),
  `band` (string, opt — `strong` | `normal` (default) | `loose`).
<a id="clause-ask-band"></a>

- **`band` — how far from the question a document may sit and still be gathered.**
  Three values and no number: the caller says which, the product maps it, and the
  ranking's own seats bound what any of them admits.
  - **`normal`** is what a request that names no band gets. It is the floor the vector
    half always had, now the caller's default rather than the product's constant.
  - **`strong`** narrows. Fewer documents is acceptable — that is the point of asking
    for it.
  - **`loose`** is as loose as it can be: every document the index holds and the scan
    could measure is a candidate, and the seats are what stop it flooding. So an ask at
    `loose` gathers documents an ask at `strong` does not, and never the reverse.
  - **Any other value is an error**, never silently the default.
  - **It bounds GATHERING.** What it changes is which documents reach the judge and,
    through it, the rows — never how a row is written or how `unindexed` is computed. A
    narrower band can leave the corpus without the material a question needs, and the
    honest outcome of that is `searched and found nothing`, not a worse result presented
    as a good one.
  - **Why this tool carries it and `search_files` does not.** `search_files` returns
    rows with each row's score and provenance, so its caller sees them and decides for
    itself what to open; a floor there only removes material that caller could have
    judged. This tool's rows carry no score, so nothing in them can tell that a weak
    candidate was in the set, or that a good one was left out. That asymmetry is the
    reason the parameter exists, and it exists at one door.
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
- **Result:** one block per passage, in rank order, then the answer's own lines:

  ```text
  [[ref:N]] PATH (STATUS)
    TEXT, each line indented two spaces
  ```

  - the head line is **what the search returned for the question.** Each passage is
    one row of the search, in rank order, as the search path produces it (retrieval,
    the bonus ranking, the read cut):
    - `[[ref:N]]` — the marker, N the digits of a number with no leading zero, assigned
      the first time the search hands the document over. A document's own text that
      has the form is rewritten on its way out — `[[ref:` becomes `[[ ref:` (one
      space) in every piece of document-derived text (a body, a snippet) — so nothing
      in the text is mistaken for a marker the server attached.
    - `PATH` — the document.
    - `(STATUS)` — `(read)` when the text is the excerpt found in the document (the
      rows of the read cut: the top rows the ranking promoted, read at the match and
      bounded), `(listed)` when the text is only the snippet the row matched with.
    - the text lines — the excerpt or the snippet; no lines follow when it is empty.
    - **Nothing in a row was written by a model**, and the order is the search's: a
      consumer does not re-sort it.
  - `searched and found nothing` — printed when the search returned no row for the
    question. It is not a failure and not a verdict about the corpus's contents: it
    says the search returned nothing to show. Not printed otherwise.
<a id="clause-ask-unindexed"></a>

  - `unindexed N` — printed only when N is greater than zero: **how many of the
    project's documents the semantic index did not hold** when this search ran. It
    is the same count `search_files` reports as
    [`unindexed`](#clause-search-unindexed), read from the search this tool ran and
    carried out; nothing here recounts it.
    - **It is a fact about the CORPUS the rows were drawn from**: the search chose from
      the documents the meaning half held, which is fewer than the project has.
    - **No `unindexed` line means nothing to report**, and the cases are not
      distinguished: the index holds every document, or no build has concluded, or the
      deployment has no semantic half. Its absence is never a statement that the index
      is whole.
    - **It does not weaken `searched and found nothing`, and is not folded into it**;
      the two are reported side by side for a caller to read both. An `unindexed`
      result can be re-asked of the term half through `search_files` in `exact` mode.
    - **Which documents are missing is not in the result**, for the reason
      [`unindexed`](#clause-search-unindexed) gives: a search is not where that is
      known. It is the embedding backend refusing a document, reported where an
      operator reads (`docs/OPERATIONS.md`, the embedding block's
      `embedding_input_tokens`).

  ```text
  [[ref:1]] docs/a.md (read)
    First.
    Second.
  [[ref:6]] docs/b.md (listed)
    a snippet
  unindexed 2
  ```

  ```text
  searched and found nothing
  ```

  A request that fails before the search — a missing `project_name` or `question`
  (`project_name and question are required`), an invalid name (`invalid namespace or
  project_name: …`, `invalid project: …`), a `band` that is none of the three
  (`invalid band: search: band must be one of strong, normal or loose: "X"`) — is an
  error result with that one line; a failure of the search itself reads
  `search failed: …`.
  (Source: `internal/tools/librarian.go` (`AskTheLibrarianOutput`);
  `internal/tools/forms.go` (`RenderAsk`);
  `pkg/librarian/passages.go` (`Search`, `Passage`); `pkg/librarian/references.go`
  (`MarkerOf`, `EscapeMarkers`); `pkg/librarian/corpus.go` (`IndexShortfall`);
  `internal/librariansrc/corpus.go` (`Corpus.UnindexedOfLastSearch`).)
- **What it is (and is not):** the rows are **what retrieval found**; retrieval is
  relevance-ordered with a bounded recency preference. It is a fast **finder** of passages,
  **not** an authority on current state — treat the rows as a starting point and read the
  documents they name before relying on specifics. Detail:
  `design/2026-07-25-embedding-and-semantic-search-findings.md` **in the Shoka
  `shoka/maintenance` project** (`shoka/maintenance/design/…`), not a path in this
  repository.
- **Permission:** **read** (`LevelRead`) on the target namespace/project.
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
- **Conflict response.** A tool-level error (`isError: true`, **not** a JSON-RPC
  error) whose one line of text is

  ```text
  etag conflict: file is now at CURRENT (you sent if_match SENT); re-read the file and retry with the current etag
  ```

  Nothing else is sent: the current etag is the word after `file is now at `, and the
  call is recognised as a conflict by `isError` together with the text beginning
  `etag conflict:` (§ 4.00, [Errors and refusals](#clause-errors)). `SENT` is empty
  when no `if_match` was sent (a `move_file` onto an existing target). `CURRENT` is the
  file's current etag; an absent file's is the empty-content etag.
  (Source: `internal/tools/file.go` (`classifyWriteErr`).)

- **Recovery procedure:** on conflict, call `read_file` to get the current
  `etag` (or take it from the error text), reconcile your change against the current
  content, then retry the write with the new `if_match`.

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
    `commit_hash` is the commit's **full 40-character hash**; only MCP results print
    12 (§ 4.00, [Commit hashes](#clause-commit-hashes)).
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
- **Write-disabled mode:** if a project's changes waiting in the WAL reach the
  configured threshold, `write_file`/`delete_file` (and every other writer) of **that
  project** are refused with `writes are temporarily disabled (write-ahead log is full);
  retry once it drains` until it drains. Other projects, and reads, are unaffected.
- **Per-project state:** a project is `healthy`, `corrupted` (working tree drifted
  from git HEAD outside the write path), or `dangerous` (`.git` unreadable).
  `corrupted`/`dangerous` projects refuse writes (`project is in a corrupted state
  …` / `project is in a dangerous state …`, § 4.00); `dangerous` also refuses reads. **Recovery is available over MCP**:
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

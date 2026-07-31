# `github.com/sopranoworks/shoka/pkg`

**This directory is not "Shoka's shared packages." It is a separate Go module that
happens to be stored in Shoka's repository.**

That distinction is the whole point of this file. Reading the directory listing
alone produced the wrong conclusion twice during the 2026-07-31 package-layout
assessments, and the wrong conclusion is expensive: it makes `pkg/` look like an
implementation detail of the Shoka binary when it is in fact the family's shared
foundation, already consumed by two other products.

## What this module is

- **Module path:** `github.com/sopranoworks/shoka/pkg` (its own `go.mod`, its own
  dependency set, its own version — currently `v1.0.0-rc2`).
- **Origin:** step 1 of Shape A on the 2026-06-21 core-extraction line. The
  feasibility investigation
  (`shoka/maintenance reports/2026-06-21-shoka-core-submodule-extraction-feasibility-investigation-complete.md`)
  recommended extracting the core as a separate `go get`-able module and named an
  in-repo `pkg/` explicitly as *"a stepping stone… not the end state."* Shape B (the
  in-repo move) landed as `3a1d437`; Shape A step 1 (this module) landed as
  `08f4071`.
- **Consumers:** GitCote (15 packages, via an absolute-path `replace` plus a
  vendored tree) and Rohrpost (6 packages, via a relative `replace`, un-vendored).
  Shoka itself consumes it through the root `go.work`, exactly like any other
  consumer — it is not privileged.
- **Buildable with no knowledge of the root module.** `GOWORK=off go build ./...`
  inside this directory succeeds; that is what an external consumer sees.

## The invariant: nothing under `pkg/` may import the root module

No file here may import `github.com/sopranoworks/shoka/...` unless it is
`github.com/sopranoworks/shoka/pkg/...`.

This is not a style preference. When `pkg/` was promoted to a module in `08f4071`,
the work **halted**: `pkg/auth` and `pkg/oauth` imported
`github.com/sopranoworks/shoka/internal/reqtrace`, which forced `pkg/go.mod` to
require the root module — a **circular module dependency**. `go mod tidy` inside
`pkg/` could not resolve it, independent `go build` broke, and a consumer would have
dragged the entire Shoka application in to obtain one tracing package. The
resolution was to move `internal/reqtrace` into `pkg/reqtrace`, an operator decision
that overrode that directive's own "move no files" rule.

Until 2026-07-31 nothing enforced this; it held only because it happened to be true,
and one convenience import would have broken it silently. It is now enforced by
`TestPkgModuleImportsNothingFromRootModule` in `internal/archlint`, which fails the
ordinary `go test ./...` gate.

**A corollary worth stating:** a package that genuinely needs something from the
root module does not belong here. Either the dependency moves into `pkg/` (as
`reqtrace` did) or the package stays in the root module.

## The remaining extraction step is cheap

Moving this module into its own repository costs **one line per consumer** and
**zero import changes**, because a Go module's *path* is independent of where its
source is stored. Under the family's permanent local-`replace` mechanism nothing is
ever fetched by path, so the module keeps the path
`github.com/sopranoworks/shoka/pkg` wherever it lives; only each consumer's
`replace` target changes (plus a re-vendor for GitCote). Verified by construction in
`shoka/maintenance reports/2026-07-31-reassess-pkg-grouping-extraction-complete.md`
§2.3.

This is recorded so the option stays visible. It is **not** a plan: the 2026-07-19
web-core investigation assessed the same question and concluded *"the Go module can
stay where it is — its extraction would be a separate, analogous decision; nothing
here forces it."*

## What is deliberately NOT here

The packages below are grouped under headings for reading only — **they are not, and
should not be, grouped into subdirectories.** A hierarchical layout was proposed and
assessed twice on evidence and rejected both times: the real import edges cross every
concern boundary such a tree would draw (`uiws` would sit in "web" while importing
four "identity" packages), and extraction units are decided by the transitive import
closure, not by a taxonomy — which is exactly what the `reqtrace` halt demonstrated.
See `reports/2026-07-31-design-pkg-grouping-complete.md` and
`reports/2026-07-31-reassess-pkg-grouping-extraction-complete.md`.

Nesting here is reserved for a package's own internals. `librarian/llm`,
`librarian/classifier` and `librarian/classifier/util` are the only nested packages,
and they exist because they are `librarian`'s implementation, not because of a
concern taxonomy.

## The packages

Every immediate subdirectory of `pkg/` that contains Go files has a row below, and
`TestPkgReadmeHasNoDrift` (in `internal/archlint`) fails if one is missing. Nested
sub-packages are covered by their parent's row. A package may appear under more than
one heading — a table can do that, and a directory tree cannot.

Consumer counts are importing files, measured 2026-07-31.

### Identity — authentication, authorization, and their stores

Six of these names begin with "auth" or "oauth". The distinguishing clause in each
row is the point of this table.

| Package | What it is | Distinguishing clause | Consumers |
|---|---|---|---|
| `auth` | Bearer-token authentication + WebSocket origin policy for network endpoints; turns a credential into an `auth.Principal` | **Bearer tokens on the wire.** NOT browser login — that is `authapi`. NOT the permission decision — that is `authz` | Shoka 35, GitCote 34, Rohrpost 1 |
| `authz` | The single authorization decision: `Authorize`/`ParseScope`/`EffectiveLevel` over the scope grammar | **Decides what a principal may do**, and nothing else. It never authenticates and never touches HTTP. An empty scope parses to super-user — read `authz`'s doc before relying on that | Shoka 15, GitCote 18 |
| `authapi` | The WebUI login surface: `/auth/*` endpoints, WebAuthn passkey ceremonies, and the session middleware | **Browser login and session cookies.** An OAuth token is never accepted here, and this package never consults the OAuth `ValidateToken` closure (the B-50 decoupling) | Shoka 1, GitCote 1, Rohrpost 2 |
| `oauth` | The OAuth 2.1 authorization-server substrate: RFC 9728/8414 discovery, `NewSetup`, `ListenerHandler` | **Serving OAuth.** The protocol surface and listener assembly; the persistence behind it is `oauthstore` | Shoka 5, GitCote 1 |
| `oauthstore` | Durable bbolt store for authorization codes and issued token series | **Storage for `oauth`.** Transient auth state, deliberately never routed through the go-git layer (Anchor 1) | Shoka 25, GitCote 14 |
| `userstore` | Durable bbolt store for user accounts and live web sessions | **Storage for `authapi`.** Accounts and browser sessions — not OAuth tokens, which live in `oauthstore` | Shoka 22, GitCote 2, Rohrpost 1 |
| `tokenfp` | Non-secret one-way fingerprint of an opaque token | **For logs.** Correlates the same token across two log lines without ever logging its value. Used only by `auth` and `oauth`; no direct external importer | Shoka 4 (transitive elsewhere) |

### MCP — the shared client and server halves

| Package | What it is | Distinguishing clause | Consumers |
|---|---|---|---|
| `mcpclient` | Thin MCP client over Streamable HTTP, plus `NewBearerTransport` | **Calling someone else's MCP server.** `NewBearerTransport` is stdlib-typed on purpose, so a caller can reuse the request-`Clone` hygiene without adopting an SDK type | Shoka 4, GitCote 1, Rohrpost 2 |
| `mcpserve` | Streamable-HTTP handler construction plus the per-request principal middleware | **Serving MCP.** The sibling of `mcpclient`. Holds the SDK-typed half of the family's MCP surface deliberately, so `auth` need not | Shoka 2, GitCote 2 |

### Web — the browser-facing surface

| Package | What it is | Distinguishing clause | Consumers |
|---|---|---|---|
| `uiws` | The `/ws/ui` WebSocket transport, protocol, and hub (`BroadcastToAuthorized` scoped by default) | **The live WebSocket surface.** Shoka's own fan-out deliberately stays on `notify.Center`'s richer per-connection model; `uiws` owns the transport and the one `MsgNotify` wire constant | Shoka 29, GitCote 11, Rohrpost 2 |
| `webspa` | Serves a compiled SPA bundle from any `fs.FS`, falling back to the index document | **Static asset serving only.** Deliberately no routing policy — the surrounding mux is each service's own business | Shoka 1, GitCote 1, Rohrpost 1 |
| `authapi` | (see Identity) | Listed here too because it is the WebUI's login surface by consumer, and identity by subject | — |

### Runtime — service bootstrap and observability

| Package | What it is | Distinguishing clause | Consumers |
|---|---|---|---|
| `applog` | Structured-logging construction: slog handler plus lumberjack rotation | **Builds the logger.** Each service supplies its own config; this owns the mechanism | Shoka 1, GitCote 1 |
| `configload` | Strict-YAML config loader that rejects unknown keys | **Loads the file.** Each service defines its OWN config struct — this package does not own the schema | Shoka 2, GitCote 1 |
| `reqtrace` | Per-request correlation id and the outermost tracing middleware for every listener | **Traceability.** The package whose misplacement caused the `08f4071` halt — see the invariant above | Shoka 8, GitCote 1 |
| `serverurl` | Composes the public HTTPS base URL and the OAuth/MCP self-reference URLs derived from it | **Answers "what is my public name?"** for a service behind a TLS-terminating proxy that cannot read it from the request | Shoka 5, GitCote 1 |

### Domain — everything else

| Package | What it is | Distinguishing clause | Consumers |
|---|---|---|---|
| `reposcaffold` | Shared namespace/project git-repository scaffolding and enumeration | **The one go-git home outside `internal/storage`**, allowlisted in archlint. Confined to repo CONSTRUCTION; runtime ref writes stay banned | Shoka 5, GitCote 1 |
| `librarian` | The constraint-bearing LLM query module behind Shoka's `ask_the_librarian` tool | **The single Shoka-specific member** — see below | Shoka 11 |

## `librarian` is the one Shoka-specific package, and it costs consumers nothing

`librarian` is the only member with no external consumer, and by far the heaviest:
38 external dependencies (anthropic-sdk-go, openai-go/v3, genai) against nine or
fewer for every other package. That looks like a reason to split the module, and it
is not.

Go's per-package pruning already isolates it, more finely than any directory or
module boundary could:

- GitCote's `go.mod`: **0** requires for those SDKs. `go.sum`: **0** entries.
- Rohrpost's `go.sum`: **0** entries.
- GitCote's `vendor/modules.txt` lists **16 of this module's 20 packages** —
  `librarian` and its three sub-packages are absent.

A consumer that does not import `librarian` pays nothing for its existence: not a
build-list entry, not a checksum, not a vendored byte.

The provider SDKs are additionally confined to `librarian/llm` by
`TestLLMSDKsConfinedToSeam` in `internal/archlint`, so they cannot leak into the rest
of this module either.

## If you are adding a package here

1. It must not import the root module (enforced — see the invariant).
2. Add a row to the table above; the drift test fails otherwise.
3. Prefer the distinguishing clause over the description. The description says what
   the package does; the clause says why it is not its neighbour.

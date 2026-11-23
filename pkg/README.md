# `github.com/sopranoworks/shoka/pkg`

The shared Go foundation for the Shoka family of services: authentication,
authorization, the OAuth authorization server, the MCP client and server halves, the
WebSocket and SPA web surfaces, and service bootstrap.

This is a **separate Go module** with its own `go.mod`, its own dependency set and
its own version (`v1.0.0-rc2`). It is stored inside Shoka's repository, but it does
not belong to the Shoka binary — Shoka consumes it exactly as its peers do.

## Consuming it

| Consumer | Mechanism |
|---|---|
| GitCote | `require` + an absolute-path `replace`, with the result vendored (15 packages) |
| Rohrpost | `require` + a relative `replace`, un-vendored (6 packages) |
| Shoka | the repository's root `go.work` (`use . ./pkg`) |

The module is resolved by `replace`, never fetched, so **the module path is
independent of where the source lives**. If this directory moves — to another
location or another repository — the path stays `github.com/sopranoworks/shoka/pkg`
and a consumer changes only its `replace` target. No import statement changes.

Note the asymmetry: a vendored consumer keeps building until it chooses to
re-vendor, while an un-vendored one picks up every dependency change here at its
next build.

## Building it

```
cd pkg && GOWORK=off go build ./...
```

That is what an external consumer sees — no `go.work`, no root module. Keep it
working; the rule below is what makes it possible.

## Rule: nothing here may import the root module

No file under `pkg/` may import `github.com/sopranoworks/shoka/...` unless it is
`github.com/sopranoworks/shoka/pkg/...`.

Such an import forces `pkg/go.mod` to require the root module, which is a **circular
module dependency**: this module stops building on its own, `go mod tidy` here
cannot resolve the unpublished root, and every consumer drags the entire Shoka
application in to obtain one package.

The trap is that the ordinary build does not catch it. With the root `go.work`
unioning both modules, a violating import compiles cleanly from the repository root;
only `GOWORK=off` here, or a consumer's `go mod tidy`, will complain. So it is
enforced by a lint instead: `TestPkgModuleImportsNothingFromRootModule` in
`internal/archlint`, which fails the ordinary `go test ./...` gate.

**When it fires**, there are two correct fixes and one wrong one:

- Move the dependency into `pkg/`, if it belongs to the shared foundation. This is
  why `pkg/reqtrace` is here — `pkg/auth` and `pkg/oauth` import it.
- Keep the importing code in the root module, if the dependency does not belong here.
- Do not delete the rule. It is the module boundary, not a style preference.

## The packages

Every immediate subdirectory containing Go files has a row below;
`TestPkgReadmeHasNoDrift` in `internal/archlint` fails if one is missing. Nested
sub-packages are covered by their parent's row — nesting here is for a package's own
internals, not for grouping.

The headings are for reading. They are not directories, and a package may appear
under more than one.

Consumer counts are importing files, measured 2026-07-31.

### Identity — authentication, authorization, and their stores

Six of these names begin with "auth" or "oauth". The distinguishing clause in each
row is how you tell them apart.

| Package | What it is | Distinguishing clause | Consumers |
|---|---|---|---|
| `auth` | Bearer-token authentication + WebSocket origin policy for network endpoints; turns a credential into an `auth.Principal` | **Bearer tokens on the wire.** NOT browser login — that is `authapi`. NOT the permission decision — that is `authz` | Shoka 35, GitCote 34, Rohrpost 1 |
| `authz` | The single authorization decision: `Authorize`/`ParseScope`/`EffectiveLevel` over the scope grammar | **Decides what a principal may do**, and nothing else. It never authenticates and never touches HTTP. An empty scope parses to super-user — read its doc before relying on that | Shoka 15, GitCote 18 |
| `authapi` | The WebUI login surface: `/auth/*` endpoints, WebAuthn passkey ceremonies, and the session middleware | **Browser login and session cookies.** An OAuth token is never accepted here, and this package never consults the OAuth `ValidateToken` closure | Shoka 1, GitCote 1, Rohrpost 2 |
| `oauth` | The OAuth 2.1 authorization-server substrate: RFC 9728/8414 discovery, `NewSetup`, `ListenerHandler` | **Serving OAuth.** The protocol surface and listener assembly; the persistence behind it is `oauthstore` | Shoka 5, GitCote 1 |
| `oauthstore` | Durable bbolt store for authorization codes and issued token series | **Storage for `oauth`.** Transient auth state, deliberately never routed through the go-git storage layer | Shoka 25, GitCote 14 |
| `userstore` | Durable bbolt store for user accounts and live web sessions | **Storage for `authapi`.** Accounts and browser sessions — not OAuth tokens, which live in `oauthstore` | Shoka 22, GitCote 2, Rohrpost 1 |
| `tokenfp` | Non-secret one-way fingerprint of an opaque token | **For logs.** Correlates the same token across two log lines without ever logging its value. Used by `auth` and `oauth`; no direct external importer | Shoka 4 (transitive elsewhere) |

### MCP — the client and server halves

| Package | What it is | Distinguishing clause | Consumers |
|---|---|---|---|
| `mcpclient` | Thin MCP client over Streamable HTTP, plus `NewBearerTransport` | **Calling someone else's MCP server.** `NewBearerTransport` is stdlib-typed on purpose, so a caller can reuse the request-`Clone` hygiene without adopting an SDK type | Shoka 4, GitCote 1, Rohrpost 2 |
| `mcpserve` | Streamable-HTTP handler construction plus the per-request principal middleware | **Serving MCP.** The sibling of `mcpclient`. Holds the MCP-SDK-typed half of the family's identity plumbing, so `auth` need not depend on the SDK | Shoka 2, GitCote 2 |

### Web — the browser-facing surface

| Package | What it is | Distinguishing clause | Consumers |
|---|---|---|---|
| `uiws` | The `/ws/ui` WebSocket transport, protocol, and hub (`BroadcastToAuthorized` scoped by default) | **The live WebSocket surface.** Owns the transport and the one `MsgNotify` wire constant; Shoka's own fan-out deliberately stays on its richer per-connection model | Shoka 29, GitCote 11, Rohrpost 2 |
| `webspa` | Serves a compiled SPA bundle from any `fs.FS`, falling back to the index document | **Static asset serving only.** Deliberately no routing policy — the surrounding mux is each service's own business | Shoka 1, GitCote 1, Rohrpost 1 |
| `authapi` | (see Identity) | The WebUI's login surface by consumer, identity by subject | — |

### Runtime — service bootstrap and observability

| Package | What it is | Distinguishing clause | Consumers |
|---|---|---|---|
| `applog` | Structured-logging construction: slog handler plus lumberjack rotation | **Builds the logger.** Each service supplies its own config; this owns the mechanism | Shoka 1, GitCote 1 |
| `configload` | Strict-YAML config loader that rejects unknown keys | **Loads the file.** Each service defines its OWN config struct — this does not own the schema | Shoka 2, GitCote 1 |
| `reqtrace` | Per-request correlation id and the outermost tracing middleware for every listener | **Traceability.** Lives here because `auth` and `oauth` import it | Shoka 8, GitCote 1 |
| `serverurl` | Composes the public HTTPS base URL and the OAuth/MCP self-reference URLs derived from it | **Answers "what is my public name?"** for a service behind a TLS-terminating proxy that cannot read it from the request | Shoka 5, GitCote 1 |

### Domain

| Package | What it is | Distinguishing clause | Consumers |
|---|---|---|---|
| `reposcaffold` | Shared namespace/project git-repository scaffolding and enumeration | **The one go-git home outside Shoka's `internal/storage`**, allowlisted in `internal/archlint`. Confined to repository CONSTRUCTION; runtime ref writes stay banned | Shoka 5, GitCote 1 |
| `librarian` | The constraint-bearing LLM query module behind Shoka's `ask_the_librarian` tool | **The one Shoka-specific package here** — see below | Shoka 11 |
| `doctime` | WHEN a document is: the date written into its name, the instant its commit landed, and the rule that says which of the two answers | **The one derivation of a document's time.** A stdlib-only leaf both modules share, like `vector`: `vector` holds a measurement's operand, this holds a document's time. It PARSES a name and ORDERS the two steps; it never reads a record (the caller hands it a lookup) and never renders the answer as a key or a label (the caller does) | Shoka (storage + librarian) |
| `vector` | `EvaluationVector` — a vector and its norm, settled at creation — and the one `Cosine` | **The one vector type.** A stdlib-only leaf both modules share; the norm is computed by whatever produced the vector (the embedder's answer, the store's decode) and never recomputed. Not-comparable is an error, never a number | Shoka (storage + librarian) |
| `search` | The derivation: a question over a corpus, the candidates it selects, and the answer — `Q → C → R`, with retrieval, MMR, RRF and the ranking stage inside it | **The derivation, not the store.** It declares what it needs of a corpus (`search.Corpus`) and of a judge, and Shoka satisfies both; it opens no file, holds no index and calls no storage type. A consumer supplies a corpus and gets an ordered answer | Shoka (storage + tools) |
| `document` | The corpus vocabulary: a `FileRef`, the `Part` of it a candidate names, the `Chunk` at that position with its windows and their vectors, and the excerpt grown from the window a question chose | **What a candidate IS made of**, shared by the derivation, the chunker and the index. It measures (`Meets`, `Cosine`) and it renders an excerpt; it never reads a file — the caller hands it the bytes | Shoka (storage + search + chunking) |
| `testspan` | How a TEST reports the time inside the block its claim lives in: a named span with a kind, and a round trip recorded from request written to first byte and to last | **The measurement, not the runner.** `go test`'s own figure is a process lifetime — a compile, a launch, every wait — and nothing separates them; a span says which part was the work. It is read by `tools/shoka-test`, and it lives here rather than under a module's `internal/` because BOTH modules' tests report through it. Stdlib-only, and it names no host: a round-trip span carries the method and the path | Shoka (both modules' tests) |
| `recency` | The order key of a document's day: a 14-character key, its complement, and a closed range over it | **The KEY, not the rule.** `doctime` decides WHEN a document is; this is how that answer sorts and how a range holds it. Stdlib-only, like `vector` | Shoka (storage + search) |

## `librarian` is Shoka-specific, and costs other consumers nothing

`librarian` is the only package with no consumer outside Shoka, and the heaviest by
far: 38 external dependencies (anthropic-sdk-go, openai-go/v3, genai) against nine
or fewer for every other package.

Go's per-package pruning isolates it, so importing this module does not import that
weight. Measured in the current consumers: **0** requires and **0** `go.sum` entries
for those SDKs in GitCote, **0** in Rohrpost, and GitCote's `vendor/modules.txt`
lists 16 of this module's 20 packages — `librarian` and its three sub-packages are
absent. A consumer that does not import it pays nothing: not a build-list entry, not
a checksum, not a vendored byte.

Within this module the provider SDKs are additionally confined to `librarian/llm` by
`TestLLMSDKsConfinedToSeam` in `internal/archlint`, so they cannot leak into the
other packages either.

## Adding a package here

1. It must not import the root module — see the rule above; a lint enforces it.
2. Add a row to the table above, or `TestPkgReadmeHasNoDrift` fails.
3. Write the distinguishing clause, not just the description. The description says
   what the package does; the clause says why it is not its neighbour.

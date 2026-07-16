# Shoka Web UI

The Shoka web UI: a client-only React SPA, served as a static bundle embedded in
the Go server, that reads project documentation over the `/ws/ui` WebSocket.

> **Status:** browse, read, edit and search project documentation. The UI has
> rendered and plain-text views, an editor for existing and new files, per-file
> history with diffs, project search, settings, and an admin view of deleted
> files. Open views react to the server's `NOTIFY` frames.

## Stack

React 19 · TanStack Router v1 (typed search params + splat routes) · TanStack
Query · cmdk (command palette) · react-arborist (file tree) · react-markdown +
remark-gfm · react-resizable-panels · Vite + TypeScript. Design tokens are CSS
custom properties on `:root` (dark default + light toggle, persisted to
`localStorage`).

## Develop

The UI talks to a running Shoka binary (default HTTP listen `:8080`). Start
Shoka, then:

```bash
cd web2
npm install
npm run dev      # http://localhost:5173, proxies /ws/ui and /api to :8080
```

`vite.config.ts` proxies `/ws/ui` (WebSocket) and `/api` to `localhost:8080`, so
the dev server hot-reloads the UI while talking to the real backend.

## Build & serve

```bash
npm run build    # tsc -b && vite build  ->  ../server/dist
```

The build writes into `../server/dist`, the directory the Go server embeds
(`server/embed.go`: `//go:embed dist`). Go's embed pattern cannot use `..`, so
the build writes into `server/dist` directly; rebuild the Go binary to embed the
new bundle. The Go server serves the SPA at the domain root and falls back to
`index.html` for unknown non-asset paths.

### Asset base — why `base: '/'`

`vite.config.ts` sets `base: '/'` so `index.html` references assets with
**absolute** paths (`/assets/...`). Shoka serves the UI only at the domain root,
and a deep-link boot (opening e.g. `/p/shoka/notes-main/blob/backlog.md`
directly) must resolve its JS/CSS from the root, not against the deep URL. The
prototype's `base: './'` produced relative paths that 404 at depth, so this build
uses the absolute base instead.

## Test

```bash
npm run test        # Vitest + React Testing Library (unit/component)
npm run test:e2e    # builds the bundle, then Playwright against a real binary
```

`test:e2e` builds the Shoka binary (embedding the bundle), seeds a fixture data
dir over `/ws/ui`, starts the server, and runs the calibre smoke suite
(URL-as-state, deep-link boot, command palette, quick-open, theme persistence,
responsive reflow). See `tests/e2e/global-setup.ts`.

## Keybindings

| Shortcut               | Action                                   |
| ---------------------- | ---------------------------------------- |
| `⌘K` / `⇧⌘P`           | Open command palette                     |
| `⌘P`                   | Quick-open file (fuzzy, across projects) |
| `⌘⇧L`                  | Toggle theme                             |
| `⌘⇧C`                  | Copy deep-link to current view           |
| `↑ ↓ / Enter / Esc`    | Navigate / select / back-or-close        |

Palette commands: Go to File, Switch Project, Switch Namespace, Go Home, Toggle
Theme, Copy Deep-link — each shows its keybinding inline (VS Code style).

## Routes

- `/` — repository list. Namespace filter is a typed search param: `/?ns=shoka`.
- `/p/$namespace/$project` — project view (tree in the sidebar, welcome content).
- `/p/$namespace/$project/blob/$path` — rendered markdown / plain text (splat);
  `?highlight=` opens the in-view find bar with that query.
- `/p/$namespace/$project/history/$path` — a file's commits, a chosen version and
  diffs between two (`?at=`, `?from=`, `?to=`, `?mode=version|diff`).
- `/p/$namespace/$project/edit/$path` — editor for an existing file (lazy-loaded).
- `/p/$namespace/$project/new` — editor for a new file; the path is chosen at
  save, and `?in=` carries the starting directory.
- `/p/$namespace/$project/search` — filename and content search in the project
  (`?q=`).
- `/p/$namespace/$project/settings` and `/settings` — settings (`?item=`).
- `/p/$namespace/$project/deleted` — deleted files and revive (admin only).
- `/admin/connections` — redirects to `/settings?item=oauth`.

## Data flow

Project data is read and written over `/ws/ui` as request/response messages
(`GET_PROJECTS`, `GET_TREE`, `READ_FILE`, `SAVE_FILE` and others) through the
WebSocket client of `@shoka/web-core` — Shoka has no REST read API. The client
correlates responses to requests by FIFO order (the server answers one response
per request, in order). Reads flow through TanStack Query, keyed for example
`['projects']`, `['tree', ns, project]`, `['file', ns, project, path]`, so
navigation is cache-driven and instant on revisit. `NOTIFY` frames stay outside
that FIFO: `components/NotifyBridge.tsx` passes each to web-core's `routeNotify`,
which invalidates the affected queries. The open file is not reloaded on its
own: a banner offers the reload (the editor keeps its buffer and shows its own),
and the view of a moved file follows it to the new path. After a reconnect the
other active queries are refetched and a banner offers the displayed one.

## Layout

```
src/
  main.tsx                 providers + /ws/ui connect
  router.tsx               code-based typed route tree
  lib/                     wsClient, queries, tree, fuzzy, theme, palette, types
  components/              Shell, TitleBar, ActivityRail, Sidebar, FileTree,
                           StatusBar, CommandPalette, Markdown
  pages/                   RepoList, Project, Blob
  styles/global.css        design tokens (:root) + base styles
  test/setup.ts            Vitest + jest-dom setup
tests/e2e/                 Playwright harness + calibre smoke suite
```

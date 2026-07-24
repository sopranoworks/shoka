import { e2ePorts } from './ports'
import { stopE2EServer } from './harness'

// The real Shoka E2E server is started at config load by harness.ts (so the
// ports are known before spec import). globalSetup runs after that: it seeds the
// fixture data over /ws/ui and returns the teardown that stops the server. The
// tests then drive the real production path: Go static-serve + the /ws/ui
// request/response surface.

// The HTTP port the server bound (published to the env by harness.ensureE2EServer).
const { http: PORT } = e2ePorts()

interface Rpc {
  type: string
  payload: unknown
}

function rpc(ws: WebSocket, type: string, payload: unknown): Promise<unknown> {
  return new Promise((resolve, reject) => {
    const onMsg = (ev: MessageEvent) => {
      const m = JSON.parse(String(ev.data)) as { type: string; payload?: unknown }
      if (m.type === 'NOTIFY') return
      ws.removeEventListener('message', onMsg)
      if (m.type === 'ERROR') {
        const msg = (m.payload as { message?: string })?.message ?? 'error'
        reject(new Error(msg))
      } else resolve(m.payload)
    }
    ws.addEventListener('message', onMsg)
    ws.send(JSON.stringify({ type, payload } satisfies Rpc))
  })
}

async function seed(wsUrl: string): Promise<void> {
  const ws = new WebSocket(wsUrl)
  await new Promise<void>((resolve, reject) => {
    ws.addEventListener('open', () => resolve())
    ws.addEventListener('error', () => reject(new Error('ws connect failed')))
  })
  // demo/docs — a nested tree, GFM content, a deep file for deep-link tests.
  await rpc(ws, 'CREATE_PROJECT', { namespace: 'demo', projectName: 'docs' })
  await rpc(ws, 'SAVE_FILE', {
    namespace: 'demo',
    projectName: 'docs',
    path: 'README.md',
    content:
      '# Docs\n\nHello **world**. A table:\n\n| a | b |\n|---|---|\n| 1 | 2 |\n',
  })
  await rpc(ws, 'SAVE_FILE', {
    namespace: 'demo',
    projectName: 'docs',
    path: 'backlog.md',
    content: '# Backlog\n\n- [ ] one\n- [x] two\n',
  })
  await rpc(ws, 'SAVE_FILE', {
    namespace: 'demo',
    projectName: 'docs',
    path: 'guides/intro.md',
    content: '# Intro\n\nA nested document for expand-to-active.\n',
  })
  // A recognised code file (yaml): session 4 renders it in a read-only
  // CodeMirror (CodeView), highlighted — not markdown. The "#" line is a yaml
  // comment, never an <h1>.
  await rpc(ws, 'SAVE_FILE', {
    namespace: 'demo',
    projectName: 'docs',
    path: 'config.yaml',
    content: 'name: docs\nversion: 1\n# not a heading\n',
  })
  // (A plain-text notes.txt fixture was removed: commit 6b26ba5 gated every write
  // path — including SAVE_FILE — to the md/markdown/json/yaml allowlist, so a .txt
  // can no longer be created; the obsolete "plain <pre>" calibre test went with it.)
  // Markdown with a fenced code block: session 4 highlights fences via
  // rehype-highlight (the .hljs class is the stable hook).
  await rpc(ws, 'SAVE_FILE', {
    namespace: 'demo',
    projectName: 'docs',
    path: 'code.md',
    content:
      '# Code\n\n```go\nfunc main() {\n\tprintln("hi")\n}\n```\n',
  })
  // A long markdown file so scroll-position restoration is observable.
  await rpc(ws, 'SAVE_FILE', {
    namespace: 'demo',
    projectName: 'docs',
    path: 'long.md',
    content:
      '# Long\n\n' +
      Array.from({ length: 200 }, (_, i) => `Paragraph number ${i} with some text.`).join('\n\n') +
      '\n',
  })
  // team/handbook — a second namespace, for switch-namespace / switch-project.
  await rpc(ws, 'CREATE_PROJECT', { namespace: 'team', projectName: 'handbook' })
  await rpc(ws, 'SAVE_FILE', {
    namespace: 'team',
    projectName: 'handbook',
    path: 'index.md',
    content: '# Handbook\n\nTeam handbook home.\n',
  })
  ws.close()
}

export default async function globalSetup(): Promise<() => Promise<void>> {
  // The server is already running (started at config load). Seed the fixture
  // data over /ws/ui, then hand back the teardown that stops the server.
  await seed(`ws://localhost:${PORT}/ws/ui`)
  return async () => {
    await stopE2EServer()
  }
}

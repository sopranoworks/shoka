import { execFileSync, spawn, type ChildProcess } from 'node:child_process'
import { mkdtempSync, writeFileSync, rmSync, openSync, readFileSync, existsSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'
import type { Page } from '@playwright/test'
import {
  HTTP_PORT_ENV,
  MCP_PORT_ENV,
  OAUTH_PORT_ENV,
  PORTS_FILE_ENV,
  e2ePorts,
  type E2EPorts,
} from './ports'

// Starts the REAL Shoka E2E server and learns the ports it bound itself.
//
// Structural fix for the port-allocation TOCTOU (2026-07-24): the server binds
// every listener to ":0" and reports the OS-assigned ports back via a JSON file
// (SHOKA_E2E_PORTS_FILE — see cmd/shoka/e2eports.go). There is no Node-side
// probe-and-release, so no window in which a concurrent run could steal a
// "reserved" port: the process that binds the port is the one that serves it.
//
// The ports are needed at Playwright config-load and spec-import time (baseURL,
// the OAuth specs' OAUTH_BASE) — both BEFORE globalSetup — so the server is
// started here, from playwright.config.ts, not in globalSetup. It is started
// exactly once, in the Playwright main process; test workers re-load the config
// but inherit the published ports via the environment and reuse them.

const here = dirname(fileURLToPath(import.meta.url))
const repoRoot = join(here, '..', '..', '..') // tests/e2e -> repo root

let server: ChildProcess | null = null
let dataDir = ''

// Kept: polls for a child process coming up (HTTP) and for the ports file it writes; neither
// announces itself to this process. The 20 s / 30 s deadlines bound one process start.
async function waitForHttp(url: string, timeoutMs = 20000): Promise<void> {
  const deadline = Date.now() + timeoutMs
  while (Date.now() < deadline) {
    try {
      const res = await fetch(url)
      if (res.ok) return
    } catch {
      // not up yet
    }
    await new Promise((r) => setTimeout(r, 200))
  }
  throw new Error(`server did not become ready at ${url}`)
}

// The on-disk schema the server writes (cmd/shoka/e2eports.go portsFileContent):
// the {runServer-name: bound-port} map plus any rp_origins the server derived
// from the bound web port (present only for a per-spec server with passkeys on).
interface PortsFile {
  ports: Record<string, number>
  webauthn_origins?: string[]
}

// Poll the ports file the server writes after binding, until every required
// listener (keyed by its runServer name) has reported its port.
async function readPortsFile(
  file: string,
  required: string[],
  timeoutMs = 30000,
): Promise<PortsFile> {
  const deadline = Date.now() + timeoutMs
  while (Date.now() < deadline) {
    if (existsSync(file)) {
      try {
        const d = JSON.parse(readFileSync(file, 'utf8')) as PortsFile
        if (d.ports && required.every((k) => d.ports[k])) return d
      } catch {
        // partial/!yet-complete write; the server writes atomically, so retry
      }
    }
    await new Promise((r) => setTimeout(r, 100))
  }
  throw new Error(`server did not report its ports at ${file}`)
}

// The shared server's three listeners.
async function readReportedPorts(file: string, timeoutMs = 30000): Promise<E2EPorts> {
  const d = await readPortsFile(file, ['Web', 'MCP-plain', 'MCP-oauth'], timeoutMs)
  return { http: d.ports['Web'], mcp: d.ports['MCP-plain'], oauth: d.ports['MCP-oauth'] }
}

// Append the server's own log tail (incl. any "bind: address already in use") to
// a bring-up failure, so it is diagnosable rather than opaque.
function withServerLog(err: unknown, dir: string = dataDir): Error {
  let detail = ''
  try {
    const log = readFileSync(join(dir, 'server.log'), 'utf8').trim()
    if (log) detail = `\n--- server.log (tail) ---\n${log.split('\n').slice(-15).join('\n')}`
  } catch {
    // no log to add
  }
  return new Error(`${(err as Error).message}${detail}`)
}

function serverConfig(baseDir: string): string {
  // Every listener binds ":0"; the server reports the actual ports. No
  // external_url — the server composes public URLs from the request Host header
  // (the oauth transport already relied on this), so nothing here needs to know a
  // port before the server chooses it.
  return [
    'server:',
    '  http:',
    '    listen: ":0"',
    '  mcp:',
    '    plain:',
    '      listen: ":0"',
    '    oauth:',
    '      listen: ":0"',
    '      trusted_client_metadata_domains:',
    '        - "example.com"',
    '      consent_credential: "e2e-consent-secret"',
    '  log:',
    '    level: "warn"',
    '  auth:',
    '    enabled: false',
    '    users:',
    '      allow_first_run_admin: false',
    'storage:',
    `  base_dir: "${join(baseDir, 'data')}"`,
    '  drift_scan:',
    '    on_startup: true',
    '    interval: 0',
    'librarian:',
    '  enabled: true',
    '',
  ].join('\n')
}

/**
 * Start the E2E server (once, in the main process) and return the ports it bound.
 * Idempotent: if the ports are already in the environment — a worker that
 * inherited them, or a repeat config load — reuse them and do NOT start a second
 * server.
 */
export async function ensureE2EServer(): Promise<E2EPorts> {
  // A test worker re-loads the config but must NOT start its own server: it reuses
  // the ports the main process bound and published to the environment (inherited
  // at fork). Gate this on TEST_WORKER_INDEX (set only in workers), NOT on the
  // presence of SHOKA_E2E_PORT — that env var may be pre-set to a stale value by
  // the caller (e.g. e2e-docker.sh historically exported it), which must not be
  // mistaken for "a server is already running".
  if (process.env.TEST_WORKER_INDEX !== undefined) {
    if (!process.env[HTTP_PORT_ENV]) {
      throw new Error(
        'ensureE2EServer: a worker has no inherited E2E ports — the main process must start the server at config load',
      )
    }
    return e2ePorts()
  }
  // Main process: start the server exactly once. A repeat config load in the same
  // process reuses the already-started server (the module singleton), so we do not
  // spawn a second one.
  if (server !== null) return e2ePorts()

  const binPath = join(tmpdir(), 'shoka-e2e-bin')
  // Build the binary; it embeds the current server/dist (built by `npm run build`
  // in the test:e2e script before Playwright runs).
  execFileSync('go', ['build', '-o', binPath, './cmd/shoka'], { cwd: repoRoot, stdio: 'inherit' })

  dataDir = mkdtempSync(join(tmpdir(), 'shoka-e2e-data-'))
  const cfgPath = join(dataDir, 'shoka.yaml')
  const portsFile = join(dataDir, 'ports.json')
  writeFileSync(cfgPath, serverConfig(dataDir))

  // Seed one OAuth token series BEFORE the server starts (bbolt single-writer
  // lock), so the management view has a real connection to list/revoke.
  execFileSync('go', ['run', '-tags', 'devtool', './web/tests/e2e/seed-oauth', join(dataDir, 'data', 'oauth.db')], {
    cwd: repoRoot,
    stdio: 'inherit',
  })

  const logFd = openSync(join(dataDir, 'server.log'), 'w')
  server = spawn(binPath, ['--config', cfgPath], {
    stdio: ['ignore', logFd, logFd],
    env: { ...process.env, [PORTS_FILE_ENV]: portsFile },
  })

  // The server must OUTLIVE this config-load process — globalSetup, the test
  // workers, and teardown (stopE2EServer) all run later and connect to it. So we
  // deliberately do NOT tie its lifetime to this process (a process-exit handler
  // here would kill it if Playwright loads the config in a short-lived process,
  // as it does when enumerating tests). Normal shutdown is stopE2EServer; the
  // only leak risk is a bring-up FAILURE below, which we clean up explicitly.
  try {
    const reported = await readReportedPorts(portsFile)
    process.env[HTTP_PORT_ENV] = String(reported.http)
    process.env[MCP_PORT_ENV] = String(reported.mcp)
    process.env[OAUTH_PORT_ENV] = String(reported.oauth)
    await waitForHttp(`http://localhost:${reported.http}/`)
    return reported
  } catch (e) {
    const wrapped = withServerLog(e)
    await stopE2EServer() // don't leak the child on a failed start
    throw wrapped
  }
}

export async function stopE2EServer(): Promise<void> {
  const proc = server
  const dir = dataDir
  server = null
  dataDir = ''

  // Wait for the server to actually exit before removing its data dir — otherwise
  // rmSync can race a still-running server (it would try to write into a dir that
  // no longer exists). SIGKILL fallback if it does not stop promptly.
  if (proc && proc.exitCode === null && proc.signalCode === null) {
    await new Promise<void>((resolve) => {
      const timer = setTimeout(() => {
        try {
          proc.kill('SIGKILL')
        } catch {
          // already gone
        }
        resolve()
      }, 5000)
      proc.once('exit', () => {
        clearTimeout(timer)
        resolve()
      })
      proc.kill('SIGTERM')
    })
  }

  if (dir) rmSync(dir, { recursive: true, force: true })
}

// --- Per-spec auth servers ---------------------------------------------------
//
// Some specs (passkey, user-disable, my-account, settings, nsproj-manage,
// orphaned-render) need their OWN server with passkeys ON and a private, empty
// user store — they cannot share the auth-off shared server. They used to pick
// their ports with freePort() (a probe-bind-release-rebind gap: a TOCTOU race on
// a busy/host-shared machine). Now they use the SAME :0/self-report mechanism as
// the shared server: the config omits rp_origins, the server binds ":0", derives
// the origins from the actual bound web port (the cmd/shoka startup reorder), and
// reports both the ports and the derived origins back. No probe, no gap.

const E2E_BIN = join(tmpdir(), 'shoka-e2e-bin')

export interface PerSpecServer {
  http: number
  mcp: number
  base: string // http://localhost:<http>
  webauthnOrigins: string[] // the rp_origins the server derived from its bound port
  dataDir: string // the server's config dir; storage base_dir is join(dataDir, 'data')
  stop: () => Promise<void>
}

// Passkeys ON (rp_id=localhost), first-run wizard on, empty store. rp_origins is
// DELIBERATELY omitted so the server derives it from the bound ":0" web port —
// that is the whole point of the reorder, and what lets these servers drop
// freePort().
function perSpecConfig(baseDir: string): string {
  return [
    'server:',
    '  http:',
    '    listen: ":0"',
    '  mcp:',
    '    plain:',
    '      listen: ":0"',
    '  log:',
    '    level: "warn"',
    '  auth:',
    '    enabled: false',
    '    webauthn:',
    '      rp_id: "localhost"',
    '      rp_display_name: "Shoka Test"',
    'storage:',
    `  base_dir: "${join(baseDir, 'data')}"`,
    '  drift_scan:',
    '    on_startup: true',
    '    interval: 0',
    '',
  ].join('\n')
}

/**
 * Start a per-spec Shoka server with passkeys enabled, on OS-assigned ports it
 * reports itself. Returns the bound ports, the base URL, the rp_origins the
 * server derived from its bound port (so the ceremony's origin check is against a
 * real, confirmed value — not a wildcard), and a stop() that awaits exit before
 * removing the data dir. `label` only tags the temp dir for debugging.
 */
export async function startPerSpecServer(label: string): Promise<PerSpecServer> {
  const dir = mkdtempSync(join(tmpdir(), `shoka-e2e-${label}-`))
  const cfgPath = join(dir, 'shoka.yaml')
  const portsFile = join(dir, 'ports.json')
  writeFileSync(cfgPath, perSpecConfig(dir))

  const logFd = openSync(join(dir, 'server.log'), 'w')
  const proc = spawn(E2E_BIN, ['--config', cfgPath], {
    stdio: ['ignore', logFd, logFd],
    env: { ...process.env, [PORTS_FILE_ENV]: portsFile },
  })

  const stop = async (): Promise<void> => {
    if (proc.exitCode === null && proc.signalCode === null) {
      await new Promise<void>((resolve) => {
        const timer = setTimeout(() => {
          try {
            proc.kill('SIGKILL')
          } catch {
            // already gone
          }
          resolve()
        }, 5000)
        proc.once('exit', () => {
          clearTimeout(timer)
          resolve()
        })
        proc.kill('SIGTERM')
      })
    }
    rmSync(dir, { recursive: true, force: true })
  }

  try {
    const d = await readPortsFile(portsFile, ['Web', 'MCP-plain'])
    const origins = d.webauthn_origins ?? []
    if (origins.length === 0) {
      // The server derives origins only when passkeys are on; empty means the
      // WebAuthn engine was not built, so the ceremony would falsely 400 later.
      throw new Error('per-spec server reported no derived rp_origins (passkeys not enabled?)')
    }
    const base = `http://localhost:${d.ports['Web']}`
    await waitForHttp(`${base}/`)
    return { http: d.ports['Web'], mcp: d.ports['MCP-plain'], base, webauthnOrigins: origins, dataDir: dir, stop }
  } catch (e) {
    const wrapped = withServerLog(e, dir)
    await stop() // don't leak the child on a failed start
    throw wrapped
  }
}

/**
 * Sign the browser out for real, then clear its cookies.
 *
 * `page.context().clearCookies()` on its own is a race, and it lost on 2026-08-30 under
 * load, twice, in `my-account.spec.ts` "visibility": the server extends the session on
 * EVERY authenticated response (`pkg/authapi/authapi.go`, `slideSession`, a sliding
 * window) by re-sending the session cookie, so a response to a request the previous page
 * had in flight — three Settings-page asset requests started 17 ms before the clear and
 * answered 4–60 ms after it, in the archived trace — plants the cookie again after the
 * clear, and the next navigation arrives signed in. Deleting the session server-side
 * first makes any late cookie a cookie for a session that no longer exists, which the
 * server treats as no session at all; the clear then only tidies the jar.
 */
export async function signOut(page: Page, base: string): Promise<void> {
  await page.request.post(`${base}/auth/logout`)
  await page.context().clearCookies()
}

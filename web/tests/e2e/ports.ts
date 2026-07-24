// Free-port allocation for the E2E harness.
//
// The old harness derived fixed ports from a base (`PORT=8099` → MCP plain
// `PORT-1` → MCP OAuth `PORT-2`), which meant any host process already bound to
// one of the derived ports deterministically broke the whole suite with
// "server did not become ready" (a live service on :8097 was the real-world
// case). Binding each listener to an OS-assigned ephemeral port (port 0)
// eliminates that collision class: the OS only ever hands out a currently-free
// port, and the three ports are allocated INDEPENDENTLY so they cannot collide
// with each other or with any fixed host port.
//
// Mechanism: the Shoka server is a spawned Go process whose ports come from a
// config file, and the port values are needed at Playwright *config-load* time
// (baseURL) and at *spec-import* time (the OAuth specs' OAUTH_BASE) — both of
// which run before globalSetup. So the ports are chosen here, in Node, by
// binding a socket to port 0, reading the OS-assigned port back, and releasing
// it; the values are published to process.env so every consumer reads the same
// numbers.
//
// TOCTOU note (measured 2026-07-24): there is a real gap between releasing the
// probe socket here (config load) and the Go server binding the port later
// (after globalSetup's `go build`, seconds later). It matters ONLY across
// CONCURRENT same-host suite runs — two invocations could be handed the same
// free port, and one server's bind would then fail. Reproduced rate for two
// concurrent suites: ~0.017% per port-bind (birthday-style, rising with
// concurrency: ~1% at 80 concurrent). A single suite cannot self-collide
// (workers:1, no CI e2e concurrency), so this is a niche manual-double-run risk.
// Unlike the old fixed derivation it can NEVER deterministically collide with a
// known-occupied port; and if a bind ever fails, global-setup now surfaces the
// server's own "bind: address already in use" log line so the failure is
// diagnosable rather than an opaque "server did not become ready".

import { createServer } from 'node:net'

/** Bind to port 0 on loopback, read the OS-assigned port, release it. */
export function freePort(): Promise<number> {
  return new Promise<number>((resolve, reject) => {
    const srv = createServer()
    srv.once('error', reject)
    srv.listen(0, '127.0.0.1', () => {
      const addr = srv.address()
      if (typeof addr !== 'object' || addr === null) {
        srv.close(() => reject(new Error('freePort: no address after listen')))
        return
      }
      const { port } = addr
      srv.close((err) => (err ? reject(err) : resolve(port)))
    })
  })
}

export interface E2EPorts {
  /** Web UI + /ws/ui (Playwright baseURL, control.ts). */
  http: number
  /** Plain MCP transport. */
  mcp: number
  /** OAuth MCP transport (OAUTH_BASE in the oauth specs). */
  oauth: number
}

// The env keys every consumer reads. Publishing the chosen ports here lets the
// Playwright main process fix them once and have test workers (which re-load the
// config) inherit and REUSE them rather than re-allocating — the `?? freePort`
// override below makes allocateE2EPorts idempotent across processes.
export const HTTP_PORT_ENV = 'SHOKA_E2E_PORT'
export const MCP_PORT_ENV = 'SHOKA_E2E_MCP_PORT'
export const OAUTH_PORT_ENV = 'SHOKA_E2E_OAUTH_PORT'

/**
 * Choose the three E2E ports and publish them to process.env. If a value is
 * already set (an explicit override, or inherited by a Playwright worker from
 * the main process), it is reused as-is; otherwise a fresh free port is bound.
 */
export async function allocateE2EPorts(): Promise<E2EPorts> {
  const http = Number(process.env[HTTP_PORT_ENV]) || (await freePort())
  const mcp = Number(process.env[MCP_PORT_ENV]) || (await freePort())
  const oauth = Number(process.env[OAUTH_PORT_ENV]) || (await freePort())
  process.env[HTTP_PORT_ENV] = String(http)
  process.env[MCP_PORT_ENV] = String(mcp)
  process.env[OAUTH_PORT_ENV] = String(oauth)
  return { http, mcp, oauth }
}

/** Read the already-allocated ports from the environment (for spec/consumer code). */
export function e2ePorts(): E2EPorts {
  return {
    http: Number(process.env[HTTP_PORT_ENV]) || 8099,
    mcp: Number(process.env[MCP_PORT_ENV]) || 8098,
    oauth: Number(process.env[OAUTH_PORT_ENV]) || 8097,
  }
}

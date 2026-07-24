// Port helpers for the E2E harness.
//
// The SHARED server (started by harness.ts at config load) no longer picks ports
// in Node at all: the Go server binds each listener to ":0" and reports the
// ports it bound back via a file (see harness.ts / cmd/shoka/e2eports.go). That
// is the structural cure for the port TOCTOU — the process that binds the port
// is the one that uses it, so there is no probe-and-release gap in which a
// concurrent run could steal a "reserved" port.
//
// freePort() below is retained ONLY for the six per-spec SELF-HOSTED servers
// (passkey/settings/my-account/nsproj-manage/orphaned-render/user-disable). Those
// bake the server's own origin into the WebAuthn `rp_origins` config value, which
// is consumed when the auth handler is built — BEFORE any listener binds — so the
// server cannot self-assign that port without reordering the whole startup
// sequence. They therefore still need the port chosen before the server starts.
// They retain the small probe-and-release TOCTOU (measured ~0.017% per bind at
// two concurrent suites); eliminating it would require a server startup reorder
// (bind the HTTP listener, then build the auth config with the bound origin) —
// sketched as a follow-up. If a per-spec bind ever fails, its own waitForHttp
// still times out loudly.

import { createServer } from 'node:net'

/**
 * Bind to port 0 on loopback, read the OS-assigned port, release it. Used only by
 * the per-spec self-hosted servers (see the module comment) — the shared server
 * self-reports its ports and does not use this.
 */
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

// The env keys every consumer reads. The shared server (started at config load
// by harness.ts) publishes the ports it BOUND here; test workers re-load the
// config but inherit these via the environment and reuse them.
export const HTTP_PORT_ENV = 'SHOKA_E2E_PORT'
export const MCP_PORT_ENV = 'SHOKA_E2E_MCP_PORT'
export const OAUTH_PORT_ENV = 'SHOKA_E2E_OAUTH_PORT'
// The path the Go server writes its actual bound ports to (gates E2E
// port-reporting mode in cmd/shoka/e2eports.go).
export const PORTS_FILE_ENV = 'SHOKA_E2E_PORTS_FILE'

/** Read the E2E ports from the environment (for spec/consumer code). */
export function e2ePorts(): E2EPorts {
  return {
    http: Number(process.env[HTTP_PORT_ENV]) || 8099,
    mcp: Number(process.env[MCP_PORT_ENV]) || 8098,
    oauth: Number(process.env[OAUTH_PORT_ENV]) || 8097,
  }
}

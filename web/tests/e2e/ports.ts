// Port helpers for the E2E harness.
//
// NO Node-side port allocation exists anymore. Every Shoka server used by the
// suite — the SHARED server (started by harness.ts at config load) and each of
// the six per-spec SELF-HOSTED servers (started by startPerSpecServer in
// harness.ts) — binds each listener to ":0" and reports the ports it bound back
// via a file (see harness.ts / cmd/shoka/e2eports.go). That is the structural
// cure for the port TOCTOU: the process that binds the port is the one that uses
// it, so there is no probe-and-release gap in which a concurrent run could steal
// a "reserved" port. The per-spec servers used to need the port before bind
// (their WebAuthn rp_origins baked in the origin); the cmd/shoka startup reorder
// (bind the Web listener first, then derive rp_origins from the bound port)
// removed that constraint, so freePort() is gone entirely.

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

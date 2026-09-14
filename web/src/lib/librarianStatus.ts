import { wsClient } from '@shoka/web-core'

// ClassifierStatus is the vector index / embedding classifier health.
export interface ClassifierStatus {
  enabled: boolean
  provider?: string
  model?: string
  baseUrl?: string
  projectCount: number
  // kind and checkedAt are the embedding role's own probe outcome, run at start and on
  // every reload (2026-09-12, every-role-is-probed) — the same taxonomy as the
  // top-level kind below.
  kind?: string
  checkedAt?: string
  error?: string
}

// RankingStatus is the ranking judge's own health, on the same terms as
// ClassifierStatus (2026-09-12, every-role-is-probed). provider/model name the WIRE
// that is configured — a ranking service's own, or a CHAT-wire judge's writer.
export interface RankingStatus {
  configured: boolean
  provider?: string
  model?: string
  kind?: string
  detail?: string
  checkedAt?: string
}

// LibrarianStatus is the ask_the_librarian health snapshot (B-73). It carries
// only config validity — provider, model, a kind/detail — NEVER the API key.
export interface LibrarianStatus {
  configured: boolean
  provider?: string
  model?: string
  baseUrl?: string
  // kind: ready | model_not_found | auth_failed | unreachable | misconfigured
  //       | unconfigured | unknown
  kind: string
  detail?: string
  checkedAt?: string
  maxSteps?: number
  classifier?: ClassifierStatus
  ranking?: RankingStatus
}

// librarianStatus reads the cached snapshot (a cheap read; does NOT make an LLM
// call). The server runs the real check at startup and on explicit refresh.
export function librarianStatus(): Promise<LibrarianStatus> {
  return wsClient().request('LIBRARIAN_STATUS', {})
}

// refreshLibrarianStatus re-runs the one-call health-check on the server and
// returns the fresh snapshot (one real, tiny API call per invocation).
export function refreshLibrarianStatus(): Promise<LibrarianStatus> {
  return wsClient().request('REFRESH_LIBRARIAN_STATUS', {})
}

// reloadLibrarianConfig re-reads the server's config FILE, connection-tests the
// new llm block, and on success swaps the live LLM client (a new model/provider)
// WITHOUT a restart — the returned snapshot reflects the new config. On failure
// the previous setting is kept and the snapshot carries the typed detail. Shoka
// never writes config: persistence is the operator's own edit to the YAML.
// Super-user only.
export function reloadLibrarianConfig(): Promise<LibrarianStatus> {
  return wsClient().request('RELOAD_LIBRARIAN_CONFIG', {})
}

// setLibrarianMaxSteps updates the tool-call loop budget on the running server
// and returns the updated librarian status snapshot. Admin-only.
export function setLibrarianMaxSteps(maxSteps: number): Promise<LibrarianStatus> {
  return wsClient().request('SET_LIBRARIAN_MAX_STEPS', { maxSteps })
}

// setLibrarianBaseURL changes the LLM endpoint on the running server (persisted
// across restarts). The server recreates the LLM client and runs a health-check;
// the returned snapshot reflects the new config. Admin-only.
export function setLibrarianBaseURL(baseUrl: string): Promise<LibrarianStatus> {
  return wsClient().request('SET_LIBRARIAN_BASE_URL', { baseUrl })
}

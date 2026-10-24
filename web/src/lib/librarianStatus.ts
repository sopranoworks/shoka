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

// LibrarianStatus is the ask_the_librarian snapshot. ask_the_librarian is semantic search - it
// returns the passages the search ranks for a question and composes nothing - so it has no model
// of its own to be unwell: it is on or off, and what it searches with is the embedding and
// ranking roles below. It carries only config validity, NEVER the API key.
export interface LibrarianStatus {
  // configured: ask_the_librarian is switched on (librarian.enabled).
  configured: boolean
  // detail: a short, secret-free sentence about the last operation (what a reload applied, or
  // why it could not).
  detail?: string
  classifier?: ClassifierStatus
  ranking?: RankingStatus
}

// librarianStatus reads the cached snapshot (a cheap read; does NOT make a backend call).
// The server probes the embedding and ranking roles at startup and on explicit refresh.
export function librarianStatus(): Promise<LibrarianStatus> {
  return wsClient().request('LIBRARIAN_STATUS', {})
}

// refreshLibrarianStatus re-probes the embedding and ranking roles on the server and returns the
// fresh snapshot (one real, tiny request per configured role per invocation).
export function refreshLibrarianStatus(): Promise<LibrarianStatus> {
  return wsClient().request('REFRESH_LIBRARIAN_STATUS', {})
}

// reloadLibrarianConfig re-reads the server's config FILE and installs the classifier and the
// ranking judge from it WITHOUT a restart - the returned snapshot reflects the new config. Whether
// ask_the_librarian is registered is decided at startup and is not changed by a reload. Shoka
// never writes config: persistence is the operator's own edit to the YAML. Super-user only.
export function reloadLibrarianConfig(): Promise<LibrarianStatus> {
  return wsClient().request('RELOAD_LIBRARIAN_CONFIG', {})
}

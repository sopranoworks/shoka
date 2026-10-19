import { test, expect } from '@playwright/test'
import type { WebSocket } from '@playwright/test'
import { backendCreateProject, backendSearch, backendWrite } from './control'

// Whether the ends are wired, for the fields docs/contracts/mcp-v1.md promises:
// `truncated` and the date range (`from`/`to`).
//
// The web UI does not speak MCP — it speaks /ws/ui, whose SEARCH_FILES frame is
// mode:"exact" and is explicitly outside the MCP contract's scope. But the two
// surfaces answer out of the SAME derivation (internal/storage/discovery.go,
// `ExactRows`), so a field the contract made explicit is a field this frame
// carries too, and whether the client reads it is a separate question from
// whether the server sends it.
//
// On 2026-08-20 the answer to that second question was no, twice: `searchFiles`
// ended `return res.matches ?? []` so the envelope never left the socket, and no
// control existed that could produce a date bound. These two specs recorded that
// state. They now assert the repair, and they still answer with the WIRE rather
// than the DOM alone — a screenshot of a UI showing something is consistent with
// two different worlds, and only the frame separates them.

const SCREENSHOT_DIR = '/work/web/tests/e2e/screenshots'

// What truncates a mode:"exact" answer is PhraseSeats, not the caller's limit:
// exact matches are exempt from the limit by contract
// (docs/contracts/mcp-v1.md#clause-search-limit), so the substring walk is bounded
// only by the seats its derivation may fill — internal/storage/search/field.go
// (`PhraseSeats`), 200. The fixture seeds one document past the seats, which is the
// smallest corpus that makes the flag true.
const TERM = 'kumquat'
const SEEDED = 201
const SEATS = 200
const NS = 'demo'
const PROJ = 'seatcap'

test.beforeAll(async () => {
  test.setTimeout(300_000)
  // Its own project: 201 documents in the shared `docs` fixture would be visible
  // to every other spec's file tree.
  await backendCreateProject(NS, PROJ)
  for (let i = 0; i < SEEDED; i++) {
    const n = String(i).padStart(3, '0')
    await backendWrite(
      NS,
      PROJ,
      `doc-${n}.md`,
      `# Seat fixture ${n}\n\nThis document mentions ${TERM} exactly once.\n`,
    )
  }
})

// frames collects both directions of the /ws/ui socket for the life of a page.
function frames(page: import('@playwright/test').Page) {
  const sent: string[] = []
  const received: string[] = []
  page.on('websocket', (ws: WebSocket) => {
    ws.on('framesent', (f) => {
      if (typeof f.payload === 'string') sent.push(f.payload)
    })
    ws.on('framereceived', (f) => {
      if (typeof f.payload === 'string') received.push(f.payload)
    })
  })
  return { sent, received }
}

async function openSearch(page: import('@playwright/test').Page) {
  await page.goto(`/p/${NS}/${PROJ}`)
  await expect(page.getByRole('heading', { name: PROJ })).toBeVisible()
  await page.getByLabel('Search').click()
  const input = page.getByLabel('Search files')
  await expect(input).toBeVisible()
  return input
}

test('truncated: the server sends it, the client reads it, the UI says something true', async ({
  page,
}) => {
  test.setTimeout(60_000)
  const ws = frames(page)

  const searchInput = await openSearch(page)
  await searchInput.fill(TERM)

  const results = page.getByTestId('sidebar-search-results')
  await expect(results).toBeVisible({ timeout: 10_000 })
  await expect(results.locator('button').first()).toBeVisible()

  // --- What the server said -------------------------------------------------
  const searchResult = ws.received.find((p) => p.includes('SEARCH_RESULT'))
  expect(searchResult, 'no SEARCH_RESULT frame was observed').toBeTruthy()
  console.log('SEARCH_RESULT frame:', searchResult?.slice(0, 400))

  const parsed = JSON.parse(searchResult!)
  const payload = parsed.payload ?? parsed
  // The frame is 200 rows long and the flag is at its end, so a head-slice of it
  // shows the rows and hides the one field this spec is about. Print the envelope
  // without them, so what is claimed is what is on the record.
  console.log(
    'SEARCH_RESULT envelope (rows elided):',
    JSON.stringify({ ...payload, matches: `<${payload.matches.length} rows>` }),
  )
  expect(
    payload.truncated,
    'precondition: more documents match than the substring derivation has seats, so the ' +
      'answer must report itself cut — internal/ui/manager.go (`handleSearchFiles`) ' +
      'puts it on the frame',
  ).toBe(true)
  expect(
    payload.matches.length,
    'the answer holds PhraseSeats rows and STOPPED rather than ended',
  ).toBe(SEATS)

  // --- What the client does with it now -------------------------------------
  const notice = page.getByTestId('sidebar-search-truncated')
  await expect(
    notice,
    'the flag reached the UI and the UI acts on it',
  ).toBeVisible()
  await expect(notice).toContainText('there are more')
  await expect(notice).toContainText('narrow the date range')

  await page.screenshot({
    path: `${SCREENSHOT_DIR}/search-truncated.png`,
    fullPage: true,
  })

  const count = page.getByTestId('sidebar-search-count')
  await expect(count).toContainText(`showing ${SEATS}`)
  await expect(count).toContainText('more matched')

  // The claim that was false. "200 results" presents the number of rows received
  // as the number that matched; for this search the truthful statement is "at
  // least 201, showing 200". A count presented as a total when it is not one must
  // not come back.
  const body = (await page.locator('body').innerText()).toLowerCase()
  expect(
    body,
    'the UI must not state a bare total for an answer that stopped short',
  ).not.toContain(`${SEATS} results`)
})

test('date range: the UI can send from/to, and the server narrows', async ({ page }) => {
  test.setTimeout(60_000)
  const ws = frames(page)

  const searchInput = await openSearch(page)

  // --- The affordance exists ------------------------------------------------
  const from = page.getByLabel('From date')
  const to = page.getByLabel('To date')
  await expect(from).toBeVisible()
  await expect(to).toBeVisible()
  await expect(page.locator('input[type="date"]')).toHaveCount(2)
  expect((await page.locator('body').innerText()).toLowerCase()).toContain('date range')

  await searchInput.fill(TERM)
  await expect(page.getByTestId('sidebar-search-results')).toBeVisible({ timeout: 10_000 })

  // The same question with no range on it, kept for comparison: the narrowed shot
  // below is only evidence that the range did something if there is a picture of
  // what the search looked like before it was applied.
  await page.screenshot({
    path: `${SCREENSHOT_DIR}/search-unnarrowed.png`,
    fullPage: true,
  })

  // --- Narrowing to a range these documents are outside of ------------------
  //
  // Every seeded document's name carries no date, so its day is the day its commit
  // landed — today. A 2020 range therefore excludes all 201, and the UI must show
  // the empty answer rather than the cached unnarrowed one.
  await from.fill('2020-01-01')
  await to.fill('2020-12-31')
  await expect(page.getByText(`No results for`)).toBeVisible({ timeout: 10_000 })

  await page.screenshot({
    path: `${SCREENSHOT_DIR}/search-date-range.png`,
    fullPage: true,
  })

  // --- What the client actually sent ----------------------------------------
  const sentPayloads = ws.sent
    .filter((p) => p.includes('SEARCH_FILES'))
    .map((p) => (JSON.parse(p).payload ?? {}) as Record<string, unknown>)
  console.log('SEARCH_FILES payloads:', JSON.stringify(sentPayloads))

  // Filling `from` and then `to` is two state changes, so the socket carries two
  // ranged frames — and the intermediate one is worth asserting rather than
  // skipping past: it is the client omitting an open end rather than sending it
  // empty, which is what the contract means by "either end may be omitted".
  const openEnded = sentPayloads.find((p) => p.from !== undefined && p.to === undefined)
  expect(openEnded, 'no frame carried an open-ended range').toBeTruthy()
  expect(Object.keys(openEnded!).sort()).toEqual([
    'from',
    'namespace',
    'projectName',
    'query',
    'search_in',
  ])
  expect(openEnded!.from).toBe('2020-01-01')

  const ranged = sentPayloads.filter((p) => p.from !== undefined && p.to !== undefined).at(-1)
  expect(ranged, 'no SEARCH_FILES frame carried both date bounds').toBeTruthy()

  expect(Object.keys(ranged!).sort()).toEqual([
    'from',
    'namespace',
    'projectName',
    'query',
    'search_in',
    'to',
  ])
  expect(ranged!.from).toBe('2020-01-01')
  expect(ranged!.to).toBe('2020-12-31')

  // --- And the same two questions asked straight at the socket --------------
  //
  // The UI's answer is now the server's answer, so the control connection is a
  // cross-check rather than a way to reach something the UI cannot: unnarrowed
  // fills the seats, narrowed to 2020 returns nothing.
  const all = await backendSearch(NS, PROJ, TERM)
  expect(all.matches.length).toBe(SEATS)
  expect(all.truncated).toBe(true)

  const past = await backendSearch(NS, PROJ, TERM, { from: '2020-01-01', to: '2020-12-31' })
  expect(past.matches.length).toBe(0)
  expect(past.truncated ?? false).toBe(false)
})

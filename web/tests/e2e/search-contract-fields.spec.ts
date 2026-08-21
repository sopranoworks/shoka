import { test, expect } from '@playwright/test'
import type { WebSocket } from '@playwright/test'
import { backendCreateProject, backendSearch, backendWrite } from './control'

// Whether the ends are wired, for the fields docs/contracts/mcp-v1.md now
// promises: `truncated` and the date range (`from`/`to`).
//
// The web UI does not speak MCP — it speaks /ws/ui, whose SEARCH_FILES frame is
// mode:"exact" and is explicitly outside the MCP contract's scope. But the two
// surfaces answer out of the SAME derivation (internal/storage/discovery.go,
// `ExactRows`), so a field the contract made explicit is a field this frame
// carries too, and whether the client reads it is a separate question from
// whether the server sends it.
//
// These tests answer that question with the WIRE, not with the DOM alone. A
// screenshot of a UI showing nothing is consistent with two very different
// worlds — the server never sent it, or the client threw it away — and only the
// frame separates them. Playwright can observe the socket, so each case records
// what was sent and what was received beside the picture.
//
// Nothing here is a fix. The directive that asked for them asks for the state.

const SCREENSHOT_DIR = '/work/web/tests/e2e/screenshots'

// What actually truncates a mode:"exact" answer is PhraseSeats, not the caller's
// limit: exact matches are exempt from the limit by contract
// (docs/contracts/mcp-v1.md#clause-search-limit), so the substring walk is bounded
// only by the seats its derivation may fill — internal/storage/search/field.go
// (`PhraseSeats`), 200. DefaultAdditions bounds the RANKED additions, which an
// exact answer has none of.
//
// That is worth stating because it was got wrong on the way to writing this: 14
// documents produced 14 rows and no `truncated`, which looked like a client-side
// defect and was in fact the contract working. The fixture therefore seeds one
// document past the seats, which is the smallest corpus that makes the flag true.
const TERM = 'kumquat'
const SEEDED = 201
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

test('truncated: the server sends it, the client discards it, the UI shows nothing', async ({
  page,
}) => {
  test.setTimeout(60_000)
  const ws = frames(page)

  await page.goto(`/p/${NS}/${PROJ}`)
  await expect(page.getByRole('heading', { name: PROJ })).toBeVisible()
  await page.getByLabel('Search').click()

  const searchInput = page.getByLabel('Search files')
  await expect(searchInput).toBeVisible()
  await searchInput.fill(TERM)

  const results = page.getByTestId('sidebar-search-results')
  await expect(results).toBeVisible({ timeout: 10_000 })
  await expect(results.locator('button').first()).toBeVisible()

  await page.screenshot({
    path: `${SCREENSHOT_DIR}/search-truncated.png`,
    fullPage: true,
  })

  // --- What the server said -------------------------------------------------
  const searchResult = ws.received.find((p) => p.includes('SEARCH_RESULT'))
  expect(searchResult, 'no SEARCH_RESULT frame was observed').toBeTruthy()
  console.log('SEARCH_RESULT frame:', searchResult)

  const parsed = JSON.parse(searchResult!)
  const payload = parsed.payload ?? parsed
  expect(
    payload.truncated,
    'precondition: more documents match than the substring derivation has seats, so the ' +
      'answer must report itself cut — internal/ui/manager.go (`handleSearchFiles`) ' +
      'puts it on the frame',
  ).toBe(true)
  expect(
    payload.matches.length,
    'the answer holds PhraseSeats rows and STOPPED rather than ended',
  ).toBe(200)

  // --- What the client did with it -----------------------------------------
  //
  // @shoka/web-core src/lib/search.ts:20 is `return res.matches ?? []` — the
  // envelope is dropped on the floor at that line, and src/lib/types.ts:81-84
  // declares SearchMatch as {path, snippet?} so nothing downstream could read it
  // anyway. There is consequently no element to look for; the assertion is that
  // the seeded count appears NOWHERE, because a UI that had the flag would have
  // to say something like "10 of 14" or "more results".
  const body = (await page.locator('body').innerText()).toLowerCase()

  // The UI does not merely stay silent — it makes a POSITIVE claim. It reports
  // "200 results", which is the number of rows it received and not the number
  // that matched; the truthful statement is "at least 201, showing 200". A reader
  // is given a total that reads as complete, for a search that stopped.
  expect(
    body,
    'FINDING: the UI states a bare count taken from the rows it happened to receive',
  ).toContain(`${payload.matches.length} results`)

  for (const marker of ['truncat', 'more result', 'at least', 'first 200', String(SEEDED)]) {
    expect(
      body,
      `FINDING: the frame carried truncated=true and the UI says nothing like "${marker}" — ` +
        '@shoka/web-core src/lib/search.ts drops the envelope at `return res.matches ?? []`, ' +
        'and src/lib/types.ts declares SearchMatch as {path, snippet?}, so no layer above ' +
        'the socket ever sees the flag',
    ).not.toContain(marker)
  }
})

test('date range: the server accepts from/to, the client never sends them', async ({
  page,
}) => {
  test.setTimeout(60_000)
  const ws = frames(page)

  await page.goto(`/p/${NS}/${PROJ}`)
  await expect(page.getByRole('heading', { name: PROJ })).toBeVisible()
  await page.getByLabel('Search').click()

  const searchInput = page.getByLabel('Search files')
  await expect(searchInput).toBeVisible()
  await searchInput.fill(TERM)

  const results = page.getByTestId('sidebar-search-results')
  await expect(results).toBeVisible({ timeout: 10_000 })

  await page.screenshot({
    path: `${SCREENSHOT_DIR}/search-date-range.png`,
    fullPage: true,
  })

  // --- What the client sent -------------------------------------------------
  const req = ws.sent.find((p) => p.includes('SEARCH_FILES'))
  expect(req, 'no SEARCH_FILES frame was observed').toBeTruthy()
  console.log('SEARCH_FILES frame:', req)

  const sentPayload = (JSON.parse(req!).payload ?? {}) as Record<string, unknown>
  expect(
    Object.keys(sentPayload).sort(),
    'FINDING: internal/ui/manager.go (`SearchFilesPayload`) accepts `from` and `to`, and ' +
      '@shoka/web-core src/lib/search.ts (`searchFiles`) sends four fixed keys and no way ' +
      'to add them — so the date range is reachable over /ws/ui but not from the UI',
  ).toEqual(['namespace', 'projectName', 'query', 'search_in'])

  // --- And there is no control that could produce them ----------------------
  await expect(page.locator('input[type="date"]')).toHaveCount(0)
  const body = await page.locator('body').innerText()
  expect(body.toLowerCase()).not.toContain('date range')

  // --- The capability the UI cannot reach ----------------------------------
  //
  // The same socket, the same frame, the same project — with `from`/`to` added.
  // The server narrows, so the gap is entirely on the client side: this is a
  // field the UI is missing, not one the backend lacks.
  const all = await backendSearch(NS, PROJ, TERM)
  expect(all.matches.length, 'unnarrowed, the answer fills its seats').toBe(200)
  expect(all.truncated).toBe(true)

  const past = await backendSearch(NS, PROJ, TERM, { from: '2020-01-01', to: '2020-12-31' })
  expect(
    past.matches.length,
    'the same query narrowed to a range these documents are outside of returns nothing — ' +
      'the server honours from/to and the UI simply has no way to send them',
  ).toBe(0)

  // Note for the reader of the screenshots: search-date-range.png is byte-identical
  // to search-truncated.png. That is not a mistake in the capture — it is the
  // finding. There is no date affordance to photograph, so a "date-narrowed
  // search" and an unnarrowed one look exactly the same in this UI.
})

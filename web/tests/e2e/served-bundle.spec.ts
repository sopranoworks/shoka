import { test, expect } from '@playwright/test'

// What the browser suite runs against is the product's frontend, built the way the README builds
// it, from this tree. The container command (internal/e2e/playwright_test.go) hands in the id of
// the tree; the page the server serves must carry that id, and the bundle it serves must be the
// web-core the lock names (one that reads scope strings by asking the server) and not the one whose
// form took `*:rw` for a namespace called `*`.
//
// Outside that container (a developer's own `npx playwright test` after a build) there is no id and
// the spec says so instead of passing. Under CI (CI=true, which GitHub sets and e2e-docker.sh passes
// into the container) a missing id is a FAILURE naming the variable: a check that the served
// frontend is this tree's that skips on the runner reads as a pass of something nobody checked.
const want = process.env.SHOKA_FRONTEND_BUILD_ID
const inCI = process.env.CI === 'true'

test.describe('the served frontend is this tree\'s', () => {
  test.skip(!want && !inCI, 'NOT RUN: SHOKA_FRONTEND_BUILD_ID is not set (the frontend was not built by build/frontend)')

  test.beforeEach(() => {
    if (inCI) {
      expect(
        want,
        'CI=true and SHOKA_FRONTEND_BUILD_ID is not set: ci.yml\'s e2e job exports the id of the tree (go run ./build/frontend -id) before the Playwright step, and e2e-docker.sh passes it into the container',
      ).toBeTruthy()
    }
  })

  test('index.html carries the id of the tree', async ({ request }) => {
    const res = await request.get('/')
    expect(res.ok()).toBe(true)
    const html = await res.text()
    const m = html.match(/<meta name="shoka-frontend-build" content="([0-9a-f]+)"/)
    expect(m?.[1], 'the served page has no shoka-frontend-build').toBeTruthy()
    expect(m?.[1]).toBe(want)
  })

  test('the served bundle asks the server about a scope and carries no grammar of its own', async ({ request }) => {
    const html = await (await request.get('/')).text()
    const seen = new Set<string>()
    let queue = [...html.matchAll(/\/assets\/[A-Za-z0-9_.-]+\.js/g)].map((x) => x[0])
    let all = ''
    while (queue.length) {
      const next: string[] = []
      for (const f of queue) {
        if (seen.has(f)) continue
        seen.add(f)
        const body = await (await request.get(f)).text()
        all += body
        for (const x of body.matchAll(/"\.\/([A-Za-z0-9_.-]+\.js)"/g)) next.push('/assets/' + x[1])
      }
      queue = next
    }
    expect(seen.size).toBeGreaterThan(10)
    expect(all).toContain('SCOPE_ANALYZE')
    expect(all).not.toContain("' not found in '")
  })
})

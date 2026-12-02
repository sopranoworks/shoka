import { test, expect } from '@playwright/test'

// Verify that form inputs in the SELF-ISSUED and CONFIDENTIAL CLIENTS sections
// are NOT cleared when a WebSocket "oauth.change" notification triggers a
// query refetch. The form state lives in local useState; this test confirms
// that the components stay mounted across the re-render.

test('self-issued and confidential form inputs preserved during query refetch', async ({ page }) => {
  // The frames as the PAGE's own socket receives them: a listener on every WebSocket the page
  // creates, recording each frame's type. LAYERING: a recorder installed with addInitScript sits
  // beneath a page.routeWebSocket installed AFTER it (it then sees frames at network arrival,
  // not at delivery to the app); a test that holds frames installs its route first.
  await page.addInitScript(() => {
    const w = window as unknown as { __frames: string[] }
    w.__frames = []
    const Native = window.WebSocket
    window.WebSocket = new Proxy(Native, {
      construct(target, args: ConstructorParameters<typeof WebSocket>) {
        const ws = new target(...args)
        ws.addEventListener('message', (ev) => {
          try {
            w.__frames.push((JSON.parse(String(ev.data)) as { type: string }).type)
          } catch {
            w.__frames.push('?')
          }
        })
        return ws
      },
    })
  })
  const frames = () => page.evaluate(() => (window as unknown as { __frames: string[] }).__frames.slice())
  await page.goto('/settings?item=oauth')
  await expect(page.getByRole('heading', { name: 'Trusted domains' })).toBeVisible()

  // Fill the self-issued form
  await page.getByTestId('self-issue-name').fill('my-test-token')
  await page.getByTestId('self-issue-scope').fill('ns:proj:rw')
  await page.getByTestId('self-issue-days').fill('14')

  // Fill the confidential form
  await page.getByTestId('client-issue-name').fill('my-connector')
  await page.getByTestId('client-issue-scope').fill('ns:other:r')
  await page.getByTestId('client-issue-validity').fill('60')

  // Trigger a real oauth.change notification by clicking Regenerate consent
  // on the seeded domain. Use dispatchEvent to bypass Playwright's
  // actionability checks (the "stable" wait hangs on this platform).
  const framesBefore = (await frames()).length
  await page.locator('[data-testid^="domain-consent-generate-"]').first()
    .dispatchEvent('click')

  // Wait for the NOTIFY round-trip: server mutation → notify center → NOTIFY frame →
  // notifyRouter → invalidateQueries → refetch → re-render. Each is observable: the NOTIFY
  // frame arrives, then the refetch's answer (the first frame after it that is not a NOTIFY),
  // then React commits it; two animation frames later the re-render is in the DOM.
  await expect
    .poll(async () => (await frames()).slice(framesBefore).indexOf('NOTIFY'), {
      message: 'the oauth.change NOTIFY frame reaches the page',
    })
    .toBeGreaterThanOrEqual(0)
  // What the NOTIFY causes is a refetch of the OAuth list (the click's own mutation refetches
  // only the domain list, and does so BEFORE the NOTIFY is handled), so its answer is what
  // proves the refetch the test is about has come back.
  await expect
    .poll(
      async () => {
        const after = (await frames()).slice(framesBefore)
        const n = after.indexOf('NOTIFY')
        return n >= 0 && after.slice(n + 1).includes('OAUTH_LIST')
      },
      { message: "the NOTIFY's refetch (OAUTH_LIST) answer reaches the page" },
    )
    .toBe(true)
  await page.evaluate(
    () => new Promise<void>((r) => requestAnimationFrame(() => requestAnimationFrame(() => r()))),
  )

  // Verify all form values are preserved after the re-render
  await expect(page.getByTestId('self-issue-name')).toHaveValue('my-test-token')
  await expect(page.getByTestId('self-issue-scope')).toHaveValue('ns:proj:rw')
  await expect(page.getByTestId('self-issue-days')).toHaveValue('14')
  await expect(page.getByTestId('client-issue-name')).toHaveValue('my-connector')
  await expect(page.getByTestId('client-issue-scope')).toHaveValue('ns:other:r')
  await expect(page.getByTestId('client-issue-validity')).toHaveValue('60')
})

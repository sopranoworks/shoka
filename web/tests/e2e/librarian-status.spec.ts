import { test, expect } from '@playwright/test'

// B-73 config-and-validation: the ask_the_librarian health surfaces as a
// super-user Settings item with a manual Refresh. The e2e server is configured
// with provider: "openai", model: "gpt-e2e-test", base_url: "http://localhost:1"
// — configured but unreachable, which is enough to test the full UI surface.

test('the Librarian item appears in the Settings list', async ({ page }) => {
  await page.goto('/settings')
  await expect(page.getByText('Librarian')).toBeVisible()
})

test('Librarian status renders and Refresh re-checks (configured server)', async ({ page }) => {
  await page.goto('/settings?item=librarian')
  await expect(page.getByRole('heading', { name: 'Librarian' })).toBeVisible()

  // Configured with an unreachable endpoint — status should settle to a
  // non-"unconfigured" value after a refresh.
  const refresh = page.getByTestId('librarian-refresh')
  await expect(refresh).toBeVisible()
  await refresh.click()

  // After refresh, the kind should be one of the failure kinds (not "unconfigured").
  await expect(page.getByTestId('librarian-kind')).not.toHaveText('Not configured')

  // The Reload-from-config action is present.
  const reload = page.getByTestId('librarian-reload')
  await expect(reload).toBeVisible()
})

test('Settings section is visible when librarian is configured', async ({ page }) => {
  await page.goto('/settings?item=librarian')
  await expect(page.getByRole('heading', { name: 'Librarian' })).toBeVisible()
  await expect(page.getByTestId('librarian-settings')).toBeVisible()
})

test('Librarian panel shows its Base URL (defect 1)', async ({ page }) => {
  await page.goto('/settings?item=librarian')
  await expect(page.getByRole('heading', { name: 'Librarian' })).toBeVisible()
  // The e2e config sets base_url: "http://localhost:1" — the Librarian panel must
  // now display it (previously only the Settings input showed it).
  await expect(page.getByTestId('librarian-base-url')).toHaveText('http://localhost:1')
})

test('editable field is labelled Librarian, and the classifier is noted as config-only (defect 2)', async ({ page }) => {
  await page.goto('/settings?item=librarian')
  await expect(page.getByTestId('librarian-settings')).toBeVisible()
  // The single editable Base URL field is unambiguously the librarian's.
  await expect(page.getByText('Librarian Base URL')).toBeVisible()
  // The classifier's endpoint is documented as config-file only (not editable here).
  const note = page.getByTestId('classifier-config-note')
  await expect(note).toBeVisible()
  await expect(note).toContainText('embedding_base_url')
  await expect(note).toContainText('not editable here')
})

test('capture a screenshot of the fixed Librarian settings page', async ({ page }, testInfo) => {
  await page.goto('/settings?item=librarian')
  await expect(page.getByTestId('librarian-settings')).toBeVisible()
  await expect(page.getByTestId('librarian-base-url')).toBeVisible()
  const shot = await page.screenshot({ path: 'e2e-artifacts/librarian-settings-after.png', fullPage: true })
  await testInfo.attach('librarian-settings-after', { body: shot, contentType: 'image/png' })
})

test('Classifier section shows "Not configured" when classifier is disabled', async ({ page }) => {
  await page.goto('/settings?item=librarian')
  await expect(page.getByRole('heading', { name: 'Librarian' })).toBeVisible()

  const section = page.getByTestId('classifier-section')
  await expect(section).toBeVisible()
  await expect(page.getByTestId('classifier-status')).toHaveText('Not configured')
})

// RE-PINNED 2026-08-30. Until f50602e8 (2026-08-28) this spec was "Base URL field shows
// current value and saves a new value": it saved http://localhost:9999/v1 — an endpoint
// that does not answer — and asserted that after a page reload the field showed it,
// "the value round-tripped via the settings store". That was the behaviour of a save that
// swapped the loop's client without asking whether the backend answered, and f50602e8
// says why that was wrong: the card then named an endpoint the loop was not running
// on, "the fingerprint lie one field over". Since that commit SetBaseURL is Reload with
// a write in front — the override is persisted, the backend is CHECKED, and a backend
// that does not answer is NOT installed (internal/libconfig/owner.go, keepLoop): the
// previous one stays in force and the card describes it. The spec was left asserting
// the old rule and has been red since; found while running the browser suite for
// 2026-08-29-bound-the-concurrency.md, bisected to f50602e8 (its parent 9b9a4d23 passes).
//
// What this no longer observes, and what it would take: that the override WAS persisted.
// It takes effect at the next start, and nothing on the card says so; showing it needs
// either a reachable stand-in backend in the e2e harness (so a save can be installed and
// seen) or a "saved, not in force" line on the card. Neither is decided here.
test('saving a Base URL that does not answer leaves the previous one in force, and the field shows it', async ({ page }) => {
  // The save is answered on the wire with a LIBRARIAN_STATUS frame carrying the whole
  // card. That frame is the deterministic signal the server has checked and decided;
  // the button's "Saving…" is too brief to wait on, and the card's kind and detail do
  // not change (the e2e server has no credential, so the check stops at that rung
  // whichever endpoint it is given).
  const statusFrames: Array<{ baseUrl?: string; kind?: string }> = []
  page.on('websocket', (ws) => {
    ws.on('framereceived', (f) => {
      if (typeof f.payload !== 'string') return
      try {
        const msg = JSON.parse(f.payload) as { type?: string; payload?: { baseUrl?: string; kind?: string } }
        if (msg.type === 'LIBRARIAN_STATUS' && msg.payload) statusFrames.push(msg.payload)
      } catch {
        // not JSON: not a frame this test reads
      }
    })
  })

  await page.goto('/settings?item=librarian')
  await expect(page.getByTestId('librarian-settings')).toBeVisible()

  const input = page.getByTestId('base-url-input')
  await expect(input).toBeVisible()

  // The config sets base_url: "http://localhost:1" — verify it's shown.
  await expect(input).toHaveValue('http://localhost:1')

  // Save a base URL that does not answer.
  const before = statusFrames.length
  await input.fill('http://localhost:9999/v1')
  await page.getByTestId('base-url-save').click()
  await expect.poll(() => statusFrames.length, { timeout: 15000 }).toBeGreaterThan(before)

  // The reply describes what is IN FORCE, which is the previous backend, not what was typed.
  const reply = statusFrames[statusFrames.length - 1]
  expect(reply.baseUrl).toBe('http://localhost:1')
  expect(reply.kind).not.toBe('ready')
  await expect(page.getByTestId('librarian-base-url')).toHaveText('http://localhost:1')

  // And a fresh load of the page shows the one in force.
  await page.goto('/settings?item=librarian')
  await expect(page.getByTestId('librarian-settings')).toBeVisible()
  await expect(page.getByTestId('base-url-input')).toHaveValue('http://localhost:1')
})

test('max_steps persists across config reload', async ({ page }) => {
  await page.goto('/settings?item=librarian')
  await expect(page.getByTestId('librarian-settings')).toBeVisible()

  // Set max_steps to 15.
  const input = page.getByTestId('max-steps-input')
  await input.fill('15')
  await page.getByTestId('max-steps-save').click()
  await expect(input).toHaveValue('15')

  // Reload from config file — this re-reads the YAML (max_steps: 8) but the
  // persisted WebUI value (15) should win.
  await page.getByTestId('librarian-reload').click()

  // Wait for the reload to complete (status card updates).
  await expect(page.getByTestId('librarian-kind')).not.toHaveText('Not checked yet', { timeout: 10000 })

  // The max_steps value should still be 15 (persisted), not 8 (config default).
  await expect(input).toHaveValue('15')
})

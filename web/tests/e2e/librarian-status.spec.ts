import { test, expect } from '@playwright/test'

// The ask_the_librarian surface: it is semantic search, so it has no chat model to show - the page
// says whether the tool is on and carries the health of the two roles it searches with (the
// embedding role and the ranking judge). The e2e server is configured with
// `librarian.enabled: true` and nothing else: no chat model, no embedding, no judge.

test('the Librarian item appears in the Settings list', async ({ page }) => {
  await page.goto('/settings')
  await expect(page.getByText('Librarian')).toBeVisible()
})

test('Librarian status renders and Refresh re-probes the roles (enabled server)', async ({ page }) => {
  await page.goto('/settings?item=librarian')
  await expect(page.getByRole('heading', { name: 'Librarian' })).toBeVisible()

  // The tool is on, and the page says so in one word - it has no provider or model to name.
  await expect(page.getByTestId('librarian-kind')).toHaveText('On')

  const refresh = page.getByTestId('librarian-refresh')
  await expect(refresh).toBeVisible()
  await refresh.click()
  await expect(page.getByTestId('librarian-kind')).toHaveText('On')

  // The Reload-from-config action is present.
  await expect(page.getByTestId('librarian-reload')).toBeVisible()
})

test('there is no chat model, step budget or endpoint to edit', async ({ page }) => {
  await page.goto('/settings?item=librarian')
  await expect(page.getByTestId('librarian-kind')).toBeVisible()
  await expect(page.getByTestId('librarian-settings')).toHaveCount(0)
  await expect(page.getByTestId('max-steps-input')).toHaveCount(0)
  await expect(page.getByTestId('base-url-input')).toHaveCount(0)
  await expect(page.getByTestId('librarian-base-url')).toHaveCount(0)
})

test('the embedding role is noted as config-only', async ({ page }) => {
  await page.goto('/settings?item=librarian')
  await expect(page.getByRole('heading', { name: 'Librarian' })).toBeVisible()
  // The embedding role's endpoint is documented as config-file only (not editable here).
  const note = page.getByTestId('embedding-config-note')
  await expect(note).toBeVisible()
  await expect(note).toContainText('embedding_base_url')
  await expect(note).toContainText('not editable here')
})

test('Embedding section shows "Not configured" when embedding is disabled', async ({ page }) => {
  await page.goto('/settings?item=librarian')
  await expect(page.getByRole('heading', { name: 'Librarian' })).toBeVisible()

  const section = page.getByTestId('embedding-section')
  await expect(section).toBeVisible()
  await expect(page.getByTestId('embedding-status')).toHaveText('Not configured')
})

test('Reload from the config file applies it and says what it applied', async ({ page }) => {
  await page.goto('/settings?item=librarian')
  await expect(page.getByTestId('librarian-kind')).toHaveText('On')

  await page.getByTestId('librarian-reload').click()

  const detail = page.getByTestId('librarian-detail')
  await expect(detail).toContainText('ask_the_librarian is on', { timeout: 15000 })
  await expect(detail).toContainText('the ranking judge was removed')
  await expect(detail).toContainText('the embedding role is off')
})

test('capture a screenshot of the Librarian settings page', async ({ page }, testInfo) => {
  await page.goto('/settings?item=librarian')
  await expect(page.getByTestId('librarian-kind')).toHaveText('On')
  const shot = await page.screenshot({ path: 'e2e-artifacts/librarian-settings-after.png', fullPage: true })
  await testInfo.attach('librarian-settings-after', { body: shot, contentType: 'image/png' })
})

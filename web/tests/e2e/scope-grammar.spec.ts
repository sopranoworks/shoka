import { test, expect, type Page } from '@playwright/test'

// The scope the operator entered on 2026-12-01 (directives/2026-12-01-shoka-cli-global-https.md):
// the grammar has one reading, the server's, so the form accepts what the grammar lists and says
// why when it does not.

async function openForm(page: Page) {
  await page.goto('/settings?item=oauth')
  await expect(page.getByText('OAuth connections')).toBeVisible()
}

const selfSection = (page: Page) => page.getByTestId('self-issued-section')

for (const scope of ['*:rw', '*:r', '*:admin', 'git/*:rw']) {
  test(`${scope} creates a token with no dialog and is listed as entered`, async ({ page }) => {
    await openForm(page)
    const input = page.getByTestId('self-issue-scope')
    await input.click()
    await input.pressSequentially(scope)
    await expect(input).toHaveValue(scope)
    await page.getByRole('button', { name: 'Generate a token for the CLI' }).click()

    await expect(page.getByRole('dialog', { name: 'Non-existent scope references' })).toHaveCount(0)
    await expect(page.getByText('Copy this token now')).toBeVisible()
    // Listed exactly as entered: a scope cell that is the entered text.
    await expect(selfSection(page).locator('td', { hasText: new RegExp(`^${scope.replace(/[*/]/g, '\\$&')}$`) }).first()).toBeVisible()
  })
}

test(':rw is refused with the server\'s parse error and no token appears', async ({ page }) => {
  await openForm(page)
  const input = page.getByTestId('self-issue-scope')
  await input.click()
  await input.pressSequentially(':rw')
  await page.getByRole('button', { name: 'Generate a token for the CLI' }).click()

  await expect(page.getByText(/scope ":rw" is not valid/)).toBeVisible()
  await expect(page.getByText('Copy this token now')).toHaveCount(0)
  // Other specs issue tokens on the same server, so the count of rows is not this test's to
  // compare; no row may carry the refused scope.
  await expect(selfSection(page).locator('td', { hasText: /^:rw$/ })).toHaveCount(0)
})

test('a name that does not exist is still offered for confirmation, from the server\'s answer', async ({ page }) => {
  await openForm(page)
  await page.getByTestId('self-issue-scope').fill('nowhere:rw')
  await page.getByRole('button', { name: 'Generate a token for the CLI' }).click()
  const dialog = page.getByRole('dialog', { name: 'Non-existent scope references' })
  await expect(dialog).toBeVisible()
  await expect(dialog.getByText("namespace 'nowhere' not found")).toBeVisible()
})

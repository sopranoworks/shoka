import { test, expect } from '@playwright/test'
import { backendWrite } from './control'

// The Move dialog is opened from the palette's setTimeout(fn, 0), so React commits it at
// default priority and runs its passive effects in a LATER task. A destination typed
// between the commit and that task (Playwright's fill does, when the machine is slow
// enough; so does a fast typist or a paste) must survive the effects. GitHub's run
// 46876522851 failed in move.spec.ts 'collision -> Overwrite' because PromptDialog's
// seeding effect re-ran on mount and put the source path back; Move was then refused as
// "That is the current path." with nothing sent, so the warning never appeared.
//
// move.spec.ts waits for nothing between opening the dialog and typing, and wins the race
// whenever the machine is not slow. This spec removes the dependence on the machine: the
// destination is typed from the MutationObserver callback that sees the input arrive - a
// microtask after the commit, before any task React scheduled - on every run.

const NS = 'demo'
const PROJ = 'docs'

test("a destination typed as the dialog mounts survives the dialog's effects", async ({
  page,
}) => {
  await backendWrite(NS, PROJ, '_e2e/mnt-src.md', '# Typed At Mount\n')
  await backendWrite(NS, PROJ, '_e2e/mnt-dst.md', '# Occupied\n')

  await page.addInitScript((destination) => {
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!
    new MutationObserver((_, observer) => {
      const input = document.querySelector<HTMLInputElement>(
        '[role="dialog"][aria-label="Move file"] input',
      )
      if (!input) return
      observer.disconnect()
      setter.call(input, destination)
      input.dispatchEvent(new Event('input', { bubbles: true }))
      ;(window as unknown as { __typedAtMount: string }).__typedAtMount = destination
    }).observe(document, { childList: true, subtree: true })
  }, '_e2e/mnt-dst.md')

  await page.goto(`/p/${NS}/${PROJ}/blob/_e2e/mnt-src.md`)
  await page.keyboard.press('Meta+k')
  const input = page.getByPlaceholder('Type a command or search…')
  await expect(input).toBeVisible()
  await input.fill('Move file')
  await page.keyboard.press('Enter')

  const dialog = page.getByRole('dialog', { name: 'Move file' })
  await expect(dialog.locator('input')).toBeVisible()
  // The destination was typed at the mount; it is still what the field holds.
  await page.waitForFunction(
    () => (window as unknown as { __typedAtMount?: string }).__typedAtMount !== undefined,
  )
  await expect(dialog.locator('input')).toHaveValue('_e2e/mnt-dst.md')
  await dialog.getByRole('button', { name: 'Move' }).click()

  const warn = page.getByRole('alertdialog')
  await expect(warn).toContainText('already exists')
})

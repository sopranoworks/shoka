import { test, expect, type Page } from '@playwright/test'
import { startPerSpecServer, type PerSpecServer } from './harness'

// The namespace/project dialogs (web-core RenameDialog, MoveProjectDialog, TypeToConfirmDialog)
// each seeded their field in an effect that also ran on mount. What is entered between the
// dialog's commit and that effect must survive it (see move-dialog-typed-at-mount.spec.ts for
// the Move dialog). The value is entered from the MutationObserver callback that sees the
// field arrive - a microtask after the commit - so the order is the same on every run.
//
// WHAT THIS DOES AND DOES NOT SHOW. These dialogs are opened by a click, a discrete event, for
// which React runs the passive effects at the end of the commit - before the microtask in which
// the observer enters its value. So on the previous web-core tarball (the one with
// only PromptDialog fixed) these three specs PASS TOO: the defect is not reachable through the Shoka UI
// for these three dialogs, and no spec can be red on them. They pin the behaviour (what is
// entered at mount is kept); the red-before is the unit tests in web-core
// (src/components/dialogsTypedAtMount.test.tsx), which render at default priority. The click
// below is dispatched from a timer, which does not change that: React takes the priority of a
// click from the event type.

let BASE: string
let PORT: number
let srv: PerSpecServer | null = null

test.beforeAll(async () => {
  srv = await startPerSpecServer('nsprojmount')
  PORT = srv.http
  BASE = srv.base
  const ws = new WebSocket(`ws://localhost:${PORT}/ws/ui`)
  await new Promise<void>((resolve, reject) => {
    ws.addEventListener('open', () => resolve())
    ws.addEventListener('error', () => reject(new Error('seed ws connect failed')))
  })
  const rpc = (type: string, payload: unknown) =>
    new Promise<void>((resolve, reject) => {
      const onMsg = (ev: MessageEvent) => {
        const m = JSON.parse(String(ev.data)) as { type: string }
        if (m.type === 'NOTIFY') return
        ws.removeEventListener('message', onMsg)
        m.type === 'ERROR' ? reject(new Error(String(ev.data))) : resolve()
      }
      ws.addEventListener('message', onMsg)
      ws.send(JSON.stringify({ type, payload }))
    })
  await rpc('CREATE_PROJECT', { namespace: 'rnp', projectName: 'old' })
  await rpc('CREATE_PROJECT', { namespace: 'mvs', projectName: 'mover' })
  await rpc('CREATE_PROJECT', { namespace: 'delp', projectName: 'victim' })
  await rpc('CREATE_NAMESPACE', { namespace: 'mvd' })
  ws.close()
})

test.afterAll(async () => {
  await srv?.stop()
})

async function loginAdmin(page: Page) {
  await page.goto(BASE)
  const wizard = page.getByRole('heading', { name: 'Welcome to Shoka' })
  const login = page.getByRole('heading', { name: 'Sign in to Shoka' })
  await expect(wizard.or(login)).toBeVisible({ timeout: 15000 })
  if (await wizard.isVisible()) {
    await page.locator('#fr-email').fill('admin@example.com')
    await page.locator('#fr-pw').fill('hunter2hunter2')
    await page.locator('#fr-pw2').fill('hunter2hunter2')
    await page.getByRole('button', { name: /Create administrator/ }).click()
    await expect(wizard).toBeHidden({ timeout: 15000 })
  } else {
    await page.locator('#lg-email').fill('admin@example.com')
    await page.locator('#lg-pw').fill('hunter2hunter2')
    await page.getByRole('button', { name: 'Sign in', exact: true }).click()
    await expect(login).toBeHidden({ timeout: 15000 })
  }
}

// Install, before any page script, an observer that enters `value` into the field of the
// dialog named `dialogName` the moment the field is added to the document.
async function enterAtMount(page: Page, dialogName: string, field: 'input' | 'select', value: string) {
  await page.addInitScript(
    ([name, sel, val]) => {
      const proto = sel === 'select' ? HTMLSelectElement : HTMLInputElement
      const setter = Object.getOwnPropertyDescriptor(proto.prototype, 'value')!.set!
      new MutationObserver((_, observer) => {
        const el = document.querySelector<HTMLInputElement | HTMLSelectElement>(
          `[role="dialog"][aria-label="${name}"] ${sel}`,
        )
        if (!el) return
        observer.disconnect()
        setter.call(el, val)
        el.dispatchEvent(new Event(sel === 'select' ? 'change' : 'input', { bubbles: true }))
        ;(window as unknown as { __enteredAtMount: boolean }).__enteredAtMount = true
      }).observe(document, { childList: true, subtree: true })
    },
    [dialogName, field, value],
  )
}

async function open(page: Page, testId: string, button: string | null) {
  await page.goto(`${BASE}/settings?item=namespaces`)
  await expect(page.getByRole('heading', { name: 'Namespace / project management' })).toBeVisible()
  const target = button ? page.getByTestId(testId).getByRole('button', { name: button }) : page.getByTestId(testId)
  await expect(target).toBeVisible()
  // Dispatched from a timer (it does not make the render non-discrete; see the header).
  await target.evaluate((el) => {
    setTimeout(() => (el as HTMLElement).click(), 0)
  })
  await page.waitForFunction(
    () => (window as unknown as { __enteredAtMount?: boolean }).__enteredAtMount === true,
  )
}

test('rename project: the name entered as the dialog mounts survives its effects', async ({ page }) => {
  await loginAdmin(page)
  await enterAtMount(page, 'Rename project old', 'input', 'renamedmount')
  await open(page, 'rename-slot-rnp-old', 'Rename…')
  await expect(page.getByRole('dialog', { name: /rename project old/i }).getByLabel('New project name')).toHaveValue(
    'renamedmount',
  )
})

test('move project: the target chosen as the dialog mounts survives its effects', async ({ page }) => {
  await loginAdmin(page)
  await enterAtMount(page, 'Move project mover', 'select', 'mvd')
  await open(page, 'move-slot-mvs-mover', 'Move…')
  await expect(page.getByRole('dialog', { name: /move project mover/i }).getByLabel('target namespace')).toHaveValue(
    'mvd',
  )
})

test('delete project: the name typed as the type-to-confirm dialog mounts survives its effects', async ({
  page,
}) => {
  await loginAdmin(page)
  await enterAtMount(page, 'Delete project victim', 'input', 'victim')
  await open(page, 'proj-delp-victim', 'Delete')
  const dialog = page.getByRole('dialog')
  await expect(dialog.getByLabel('confirm name')).toHaveValue('victim')
  await expect(dialog.getByRole('button', { name: 'Delete' })).toBeEnabled()
})

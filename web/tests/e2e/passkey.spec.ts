import { test, expect } from '@playwright/test'
import { startPerSpecServer, type PerSpecServer } from './harness'

// B-28 stage 1 — the real-browser passkey ceremony. WebAuthn needs a genuine secure
// context, so this MUST run in a real browser with a virtual authenticator (a jsdom
// unit test cannot — the trash-DnD lesson). It stands up its OWN Shoka server with
// passkeys enabled (rp_id=localhost, the secure-context dev origin) and an EMPTY user
// store so the first-run wizard appears, then drives:
//   register: first-run wizard -> create admin -> enrol a passkey (attestation);
//   assert:   drop the session -> login screen -> sign in with the passkey (assertion).

let BASE: string
let srv: PerSpecServer | null = null

// Passkeys ON (rp_id=localhost), first-run wizard on, empty store — on ports the
// server binds and reports itself (rp_origins derived from the bound port). No
// freePort() probe: see startPerSpecServer in ./harness.
test.beforeAll(async () => {
  srv = await startPerSpecServer('passkey')
  BASE = srv.base
})

test.afterAll(async () => {
  await srv?.stop()
})

test('first-run enrols a passkey, then a fresh session logs in by passkey assertion', async ({ page }) => {
  // A CDP virtual authenticator satisfies navigator.credentials.create/get without
  // real hardware or a user gesture.
  const client = await page.context().newCDPSession(page)
  await client.send('WebAuthn.enable')
  await client.send('WebAuthn.addVirtualAuthenticator', {
    options: {
      protocol: 'ctap2',
      transport: 'internal',
      hasResidentKey: true,
      hasUserVerification: true,
      isUserVerified: true,
      automaticPresenceSimulation: true,
    },
  })
  // The wizard offers the passkey via window.confirm — accept it.
  page.on('dialog', (d) => d.accept())

  // --- register ---
  await page.goto(BASE)
  await expect(page.getByRole('heading', { name: 'Welcome to Shoka' })).toBeVisible()
  await page.locator('#fr-email').fill('admin@example.com')
  await page.locator('#fr-name').fill('Admin')
  await page.locator('#fr-pw').fill('hunter2hunter2')
  await page.locator('#fr-pw2').fill('hunter2hunter2')
  await page.getByRole('button', { name: /Create administrator/ }).click()

  // The wizard is replaced by the app, and the session is authenticated with a
  // passkey enrolled.
  await expect(page.getByRole('heading', { name: 'Welcome to Shoka' })).toBeHidden({ timeout: 15000 })
  const status = await page.evaluate(async () => (await fetch('/auth/status')).json())
  expect(status.authenticated).toBe(true)
  expect(status.principal.email).toBe('admin@example.com')
  expect(status.principal.is_admin).toBe(true)

  // --- assert (passwordless login) ---
  await page.context().clearCookies()
  await page.goto(BASE)
  await expect(page.getByRole('heading', { name: 'Sign in to Shoka' })).toBeVisible()
  await page.locator('#lg-email').fill('admin@example.com')
  await page.getByRole('button', { name: 'Sign in with a passkey' }).click()

  await expect(page.getByRole('heading', { name: 'Sign in to Shoka' })).toBeHidden({ timeout: 15000 })
  const status2 = await page.evaluate(async () => (await fetch('/auth/status')).json())
  expect(status2.authenticated).toBe(true)
  expect(status2.principal.email).toBe('admin@example.com')
})

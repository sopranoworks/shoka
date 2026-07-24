import { defineConfig, devices } from '@playwright/test'
import { allocateE2EPorts } from './tests/e2e/ports'

// E2E runs against a REAL Shoka binary serving the production bundle, exercising
// the actual /ws/ui request/response path and the Go SPA-fallback static serve.
// tests/e2e/global-setup.ts builds the binary, seeds a fixture data dir over
// /ws/ui, starts the server on PORT, and returns a teardown. The tests assert
// the v3 §2 calibre properties (URL-as-state, deep-link boot, palette,
// responsive). Run via `npm run test:e2e` (builds the bundle first).
//
// Ports are chosen here, at config load — the earliest point, before globalSetup
// and before any spec module reads them — by binding to OS-assigned ephemeral
// ports and publishing them to process.env. This eliminates the fixed/derived
// port collision class (see tests/e2e/ports.ts). The main process fixes the
// values; test workers inherit them via the environment and reuse them.
const { http: PORT } = await allocateE2EPorts()

export default defineConfig({
  testDir: './tests/e2e',
  fullyParallel: false,
  forbidOnly: !!process.env.CI,
  retries: 0,
  workers: 1,
  reporter: (() => {
    const r: import('@playwright/test').ReporterDescription[] = [
      ['list'],
      ['./tests/e2e/failure-archiver.ts'],
    ]
    if (process.env.PLAYWRIGHT_JSON_OUTPUT_FILE) {
      r.push(['json', { outputFile: process.env.PLAYWRIGHT_JSON_OUTPUT_FILE }])
    }
    return r
  })(),
  globalSetup: './tests/e2e/global-setup.ts',
  use: {
    baseURL: `http://localhost:${PORT}`,
    // Retain on failure (NOT on-first-retry, which never fires at retries:0): the trace
    // carries DOM snapshots + console + network + step timing; video + screenshot complete
    // the moment. The archiver copies them out before test-results is wiped.
    trace: 'retain-on-failure',
    video: 'retain-on-failure',
    screenshot: 'only-on-failure',
  },
  projects: [{
    name: 'chromium',
    use: {
      ...devices['Desktop Chrome'],
      launchOptions: {
        executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH ||
          undefined,
      },
    },
  }],
})

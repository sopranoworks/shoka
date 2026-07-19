/// <reference types="vitest/config" />
import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import { fileURLToPath } from 'node:url'
import path from 'node:path'

// @shoka/web-core is consumed as the published git-tagged package
// (github:sopranoworks/web-core#v1.0.0) via node_modules — the same way GitCote
// and Rohrpost consume it. For co-development against a local checkout, set
// SHOKA_WEB_CORE_SRC to the checkout's `src` dir (absolute, or relative to this
// config file) — this mirrors the optional sibling-checkout dev convenience
// GitCote/Rohrpost use, without making it the only resolution path.
const configDir = fileURLToPath(new URL('.', import.meta.url))
const localWebCore = process.env.SHOKA_WEB_CORE_SRC
  ? path.resolve(configDir, process.env.SHOKA_WEB_CORE_SRC)
  : null

const webCoreAlias: Record<string, string> = localWebCore
  ? {
      '@shoka/web-core/tokens.css': path.join(localWebCore, 'styles/tokens.css'),
      '@shoka/web-core/pages/SettingsPage': path.join(localWebCore, 'pages/SettingsPage.tsx'),
      '@shoka/web-core/repo-screens': path.join(localWebCore, 'repo-screens.ts'),
      '@shoka/web-core': path.join(localWebCore, 'index.ts'),
      // Force singletons so the aliased source shares the app's own copies
      // (duplicate React / context providers are runtime-breaking).
      react: path.join(configDir, 'node_modules/react'),
      'react-dom': path.join(configDir, 'node_modules/react-dom'),
      '@tanstack/react-router': path.join(configDir, 'node_modules/@tanstack/react-router'),
      '@tanstack/react-query': path.join(configDir, 'node_modules/@tanstack/react-query'),
      'react-resizable-panels': path.join(configDir, 'node_modules/react-resizable-panels'),
    }
  : {}

export default defineConfig({
  base: '/',
  plugins: [react()],
  resolve: {
    alias: webCoreAlias,
  },
  build: {
    outDir: '../server/dist',
    emptyOutDir: true,
  },
  server: {
    proxy: {
      '/ws/ui': { target: 'ws://localhost:8080', ws: true },
      '/api': { target: 'http://localhost:8080' },
    },
  },
  test: {
    environment: 'jsdom',
    globals: true,
    setupFiles: ['./src/test/setup.ts'],
    css: true,
    include: ['src/**/*.{test,spec}.{ts,tsx}'],
  },
})

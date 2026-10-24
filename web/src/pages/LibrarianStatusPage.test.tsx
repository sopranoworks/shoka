import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, it, expect, vi, beforeEach } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { ReactNode } from 'react'

// Mock the imperative ops so the test asserts the rendered view + the refresh
// wiring, not the /ws/ui path.
const { librarianStatus, refreshLibrarianStatus, reloadLibrarianConfig } = vi.hoisted(() => ({
  librarianStatus: vi.fn(),
  refreshLibrarianStatus: vi.fn(),
  reloadLibrarianConfig: vi.fn(),
}))
vi.mock('../lib/librarianStatus', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../lib/librarianStatus')>()
  return { ...actual, librarianStatus, refreshLibrarianStatus, reloadLibrarianConfig }
})

import { LibrarianStatusPage } from './LibrarianStatusPage'

function wrap(node: ReactNode) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return <QueryClientProvider client={qc}>{node}</QueryClientProvider>
}

beforeEach(() => {
  librarianStatus.mockReset()
  refreshLibrarianStatus.mockReset()
  reloadLibrarianConfig.mockReset()
})

describe('LibrarianStatusPage', () => {
  it('shows whether ask_the_librarian is on, from the cached status, with no chat model named', async () => {
    librarianStatus.mockResolvedValue({ configured: true })
    render(wrap(<LibrarianStatusPage />))

    await waitFor(() => expect(screen.getByTestId('librarian-kind')).toHaveTextContent('On'))
    // It has no model of its own: nothing on the page names a provider, a model or a step budget.
    expect(screen.queryByText('Provider')).not.toBeInTheDocument()
    expect(screen.queryByText('Max steps')).not.toBeInTheDocument()
    expect(screen.queryByTestId('max-steps-input')).not.toBeInTheDocument()
    expect(screen.queryByTestId('base-url-input')).not.toBeInTheDocument()
    // The cached read does not trigger a refresh call.
    expect(refreshLibrarianStatus).not.toHaveBeenCalled()
  })

  it('shows it as off when the librarian is not configured', async () => {
    librarianStatus.mockResolvedValue({ configured: false })
    render(wrap(<LibrarianStatusPage />))
    await waitFor(() => expect(screen.getByTestId('librarian-kind')).toHaveTextContent('Off'))
  })

  it('re-probes the roles when Refresh is clicked and shows the new status', async () => {
    librarianStatus.mockResolvedValue({
      configured: true,
      ranking: { configured: true, provider: 'crossencoder', kind: 'unreachable', detail: 'dial tcp: connection refused' },
    })
    refreshLibrarianStatus.mockResolvedValue({
      configured: true,
      ranking: { configured: true, provider: 'crossencoder', kind: 'ready' },
    })

    render(wrap(<LibrarianStatusPage />))
    await waitFor(() => expect(screen.getByTestId('ranking-status')).toHaveTextContent('Endpoint unreachable'))

    await userEvent.click(screen.getByTestId('librarian-refresh'))

    await waitFor(() => expect(screen.getByTestId('ranking-status')).toHaveTextContent('Ready'))
    expect(refreshLibrarianStatus).toHaveBeenCalledTimes(1)
  })

  it('reloads from the config file and shows what was applied', async () => {
    librarianStatus.mockResolvedValue({ configured: true })
    reloadLibrarianConfig.mockResolvedValue({
      configured: true,
      detail: 'ask_the_librarian is on; the ranking judge was reconfigured (crossencoder, bge-reranker)',
    })

    render(wrap(<LibrarianStatusPage />))
    await waitFor(() => expect(screen.getByTestId('librarian-kind')).toHaveTextContent('On'))

    await userEvent.click(screen.getByTestId('librarian-reload'))

    await waitFor(() => expect(screen.getByTestId('librarian-detail')).toHaveTextContent('ranking judge was reconfigured'))
    expect(reloadLibrarianConfig).toHaveBeenCalledTimes(1)
  })

  it('shows the reason when a reload could not apply the file', async () => {
    librarianStatus.mockResolvedValue({ configured: true })
    reloadLibrarianConfig.mockResolvedValue({ configured: true, detail: 'config reload failed: unknown field max_steps' })

    render(wrap(<LibrarianStatusPage />))
    await waitFor(() => expect(screen.getByTestId('librarian-kind')).toHaveTextContent('On'))

    await userEvent.click(screen.getByTestId('librarian-reload'))

    await waitFor(() => expect(screen.getByTestId('librarian-detail')).toHaveTextContent('config reload failed'))
  })

  it('notes the classifier endpoint is config-only', async () => {
    librarianStatus.mockResolvedValue({
      configured: true,
      classifier: { enabled: true, provider: 'openai', model: 'text-embed', baseUrl: 'http://localhost:11434/v1', projectCount: 2 },
    })
    render(wrap(<LibrarianStatusPage />))
    await waitFor(() => expect(screen.getByTestId('classifier-section')).toBeInTheDocument())
    const note = screen.getByTestId('classifier-config-note')
    expect(note).toHaveTextContent('embedding_base_url')
    expect(note).toHaveTextContent('not editable here')
  })

  it('updates the Classifier panel Base URL after a reload', async () => {
    librarianStatus.mockResolvedValue({
      configured: true,
      classifier: { enabled: true, provider: 'openai', model: 'text-embed', baseUrl: 'http://old:11434/v1', projectCount: 1 },
    })
    reloadLibrarianConfig.mockResolvedValue({
      configured: true,
      classifier: { enabled: true, provider: 'openai', model: 'text-embed', baseUrl: 'http://new:11434/v1', projectCount: 1 },
    })
    render(wrap(<LibrarianStatusPage />))
    await waitFor(() => expect(screen.getByTestId('classifier-section')).toHaveTextContent('http://old:11434/v1'))

    await userEvent.click(screen.getByTestId('librarian-reload'))

    await waitFor(() => expect(screen.getByTestId('classifier-section')).toHaveTextContent('http://new:11434/v1'))
    expect(screen.getByTestId('classifier-section')).not.toHaveTextContent('http://old:11434/v1')
  })

  it('shows the ranking judge status, provider and model', async () => {
    librarianStatus.mockResolvedValue({
      configured: true,
      ranking: { configured: true, provider: 'crossencoder', model: 'bge-reranker', kind: 'ready', checkedAt: '2026-09-12T00:00:00Z' },
    })
    render(wrap(<LibrarianStatusPage />))
    await waitFor(() => expect(screen.getByTestId('ranking-status')).toHaveTextContent('Ready'))
    expect(screen.getByTestId('ranking-model')).toHaveTextContent('bge-reranker')
    expect(screen.getByTestId('ranking-section')).toHaveTextContent('crossencoder')
  })

  it('shows the ranking judge as not configured when no judge is set', async () => {
    librarianStatus.mockResolvedValue({ configured: true, ranking: { configured: false } })
    render(wrap(<LibrarianStatusPage />))
    await waitFor(() => expect(screen.getByTestId('ranking-status')).toHaveTextContent('Not configured'))
  })

  it('shows the ranking judge failure detail without stopping on it', async () => {
    librarianStatus.mockResolvedValue({
      configured: true,
      ranking: { configured: true, provider: 'crossencoder', kind: 'unreachable', detail: 'dial tcp: connection refused' },
    })
    render(wrap(<LibrarianStatusPage />))
    await waitFor(() => expect(screen.getByTestId('ranking-status')).toHaveTextContent('Endpoint unreachable'))
    expect(screen.getByTestId('ranking-section')).toHaveTextContent('connection refused')
    // A ranking failure records and reports; ask_the_librarian is still on.
    expect(screen.getByTestId('librarian-kind')).toHaveTextContent('On')
  })

  it('never renders an API key', async () => {
    librarianStatus.mockResolvedValue({
      configured: true,
      ranking: { configured: true, provider: 'anthropic', kind: 'auth_failed', detail: 'the API key (environment variable) is missing or invalid' },
    })
    render(wrap(<LibrarianStatusPage />))
    await waitFor(() => expect(screen.getByTestId('ranking-status')).toHaveTextContent('Authentication failed'))
    expect(screen.queryByText(/sk-/)).not.toBeInTheDocument()
  })
})

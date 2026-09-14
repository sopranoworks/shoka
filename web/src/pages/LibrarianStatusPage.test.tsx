import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, it, expect, vi, beforeEach } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { ReactNode } from 'react'

// Mock the imperative ops so the test asserts the rendered view + the refresh
// wiring, not the /ws/ui path.
const { librarianStatus, refreshLibrarianStatus, reloadLibrarianConfig, setLibrarianMaxSteps, setLibrarianBaseURL } = vi.hoisted(() => ({
  librarianStatus: vi.fn(),
  refreshLibrarianStatus: vi.fn(),
  reloadLibrarianConfig: vi.fn(),
  setLibrarianMaxSteps: vi.fn(),
  setLibrarianBaseURL: vi.fn(),
}))
vi.mock('../lib/librarianStatus', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../lib/librarianStatus')>()
  return { ...actual, librarianStatus, refreshLibrarianStatus, reloadLibrarianConfig, setLibrarianMaxSteps, setLibrarianBaseURL }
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
  setLibrarianMaxSteps.mockReset()
  setLibrarianBaseURL.mockReset()
})

describe('LibrarianStatusPage', () => {
  it('shows the cached status (provider + model) on load', async () => {
    librarianStatus.mockResolvedValue({
      configured: true,
      provider: 'anthropic',
      model: 'claude-3-5-haiku-latest',
      kind: 'ready',
    })
    render(wrap(<LibrarianStatusPage />))

    await waitFor(() => expect(screen.getByTestId('librarian-kind')).toHaveTextContent('Ready'))
    expect(screen.getByText('anthropic')).toBeInTheDocument()
    expect(screen.getByText('claude-3-5-haiku-latest')).toBeInTheDocument()
    // The cached read does not trigger a refresh call.
    expect(refreshLibrarianStatus).not.toHaveBeenCalled()
  })

  it('re-runs the check when Refresh is clicked and shows the new status', async () => {
    librarianStatus.mockResolvedValue({ configured: true, provider: 'openai', model: 'gpt-x', kind: 'model_not_found', detail: 'the model "gpt-x" does not exist' })
    refreshLibrarianStatus.mockResolvedValue({ configured: true, provider: 'openai', model: 'gpt-4o', kind: 'ready' })

    render(wrap(<LibrarianStatusPage />))
    await waitFor(() => expect(screen.getByTestId('librarian-kind')).toHaveTextContent('Model not found'))
    expect(screen.getByTestId('librarian-detail')).toHaveTextContent('does not exist')

    await userEvent.click(screen.getByTestId('librarian-refresh'))

    await waitFor(() => expect(screen.getByTestId('librarian-kind')).toHaveTextContent('Ready'))
    expect(refreshLibrarianStatus).toHaveBeenCalledTimes(1)
  })

  it('reloads from the config file and shows the new model on success', async () => {
    librarianStatus.mockResolvedValue({ configured: true, provider: 'openai', model: 'gpt-4o', kind: 'ready' })
    reloadLibrarianConfig.mockResolvedValue({ configured: true, provider: 'gemini', model: 'gemini-2.5-flash', kind: 'ready' })

    render(wrap(<LibrarianStatusPage />))
    await waitFor(() => expect(screen.getByText('gpt-4o')).toBeInTheDocument())

    await userEvent.click(screen.getByTestId('librarian-reload'))

    await waitFor(() => expect(screen.getByText('gemini-2.5-flash')).toBeInTheDocument())
    expect(reloadLibrarianConfig).toHaveBeenCalledTimes(1)
  })

  it('keeps the previous status and shows the detail when a reload fails the connection test', async () => {
    librarianStatus.mockResolvedValue({ configured: true, provider: 'openai', model: 'gpt-4o', kind: 'ready' })
    reloadLibrarianConfig.mockResolvedValue({ configured: true, provider: 'openai', model: 'gpt-typo', kind: 'model_not_found', detail: 'the model "gpt-typo" does not exist' })

    render(wrap(<LibrarianStatusPage />))
    await waitFor(() => expect(screen.getByTestId('librarian-kind')).toHaveTextContent('Ready'))

    await userEvent.click(screen.getByTestId('librarian-reload'))

    await waitFor(() => expect(screen.getByTestId('librarian-kind')).toHaveTextContent('Model not found'))
    expect(screen.getByTestId('librarian-detail')).toHaveTextContent('does not exist')
    expect(reloadLibrarianConfig).toHaveBeenCalledTimes(1)
  })

  it('shows the max steps setting and saves a new value', async () => {
    librarianStatus.mockResolvedValue({
      configured: true,
      provider: 'openai',
      model: 'gpt-4o',
      kind: 'ready',
      maxSteps: 8,
    })
    setLibrarianMaxSteps.mockResolvedValue({
      configured: true,
      provider: 'openai',
      model: 'gpt-4o',
      kind: 'ready',
      maxSteps: 12,
    })
    render(wrap(<LibrarianStatusPage />))

    await waitFor(() => expect(screen.getByTestId('max-steps-input')).toHaveValue(8))

    const input = screen.getByTestId('max-steps-input')
    await userEvent.clear(input)
    await userEvent.type(input, '12')
    await userEvent.click(screen.getByTestId('max-steps-save'))

    await waitFor(() => expect(setLibrarianMaxSteps).toHaveBeenCalledWith(12))
  })

  it('shows the base URL field and saves a new value', async () => {
    librarianStatus.mockResolvedValue({
      configured: true,
      provider: 'openai',
      model: 'gpt-4o',
      kind: 'ready',
      maxSteps: 8,
      baseUrl: 'http://localhost:1234/v1',
    })
    setLibrarianBaseURL.mockResolvedValue({
      configured: true,
      provider: 'openai',
      model: 'gpt-4o',
      kind: 'ready',
      maxSteps: 8,
      baseUrl: 'http://localhost:5678/v1',
    })
    render(wrap(<LibrarianStatusPage />))

    await waitFor(() => expect(screen.getByTestId('base-url-input')).toHaveValue('http://localhost:1234/v1'))

    const input = screen.getByTestId('base-url-input')
    await userEvent.clear(input)
    await userEvent.type(input, 'http://localhost:5678/v1')
    await userEvent.click(screen.getByTestId('base-url-save'))

    await waitFor(() => expect(setLibrarianBaseURL).toHaveBeenCalledWith('http://localhost:5678/v1'))
  })

  it('shows an empty base URL as placeholder when not set', async () => {
    librarianStatus.mockResolvedValue({
      configured: true,
      provider: 'anthropic',
      model: 'claude-3-5-haiku-latest',
      kind: 'ready',
      maxSteps: 8,
    })
    render(wrap(<LibrarianStatusPage />))

    await waitFor(() => expect(screen.getByTestId('base-url-input')).toHaveValue(''))
    expect(screen.getByTestId('base-url-input')).toHaveAttribute('placeholder', 'Provider default')
  })

  it('shows the librarian Base URL in the status panel (defect 1)', async () => {
    librarianStatus.mockResolvedValue({
      configured: true,
      provider: 'openai',
      model: 'gpt-4o',
      kind: 'ready',
      baseUrl: 'http://localhost:11434/v1',
    })
    render(wrap(<LibrarianStatusPage />))
    await waitFor(() => expect(screen.getByTestId('librarian-base-url')).toHaveTextContent('http://localhost:11434/v1'))
  })

  it('shows "Provider default" for the librarian Base URL when unset (defect 1)', async () => {
    librarianStatus.mockResolvedValue({ configured: true, provider: 'anthropic', model: 'claude-x', kind: 'ready' })
    render(wrap(<LibrarianStatusPage />))
    await waitFor(() => expect(screen.getByTestId('librarian-base-url')).toHaveTextContent('Provider default'))
  })

  it('labels the editable field as the Librarian Base URL and notes the classifier is config-only (defect 2)', async () => {
    librarianStatus.mockResolvedValue({
      configured: true,
      provider: 'openai',
      model: 'gpt-4o',
      kind: 'ready',
      baseUrl: 'http://localhost:11434/v1',
      classifier: { enabled: true, provider: 'openai', model: 'text-embed', baseUrl: 'http://localhost:11434/v1', projectCount: 2 },
    })
    render(wrap(<LibrarianStatusPage />))
    await waitFor(() => expect(screen.getByTestId('librarian-settings')).toBeInTheDocument())
    // The editable field is unambiguously the LIBRARIAN's.
    expect(screen.getByText('Librarian Base URL')).toBeInTheDocument()
    // The classifier endpoint is documented as config-file only, applied on reload.
    const note = screen.getByTestId('classifier-config-note')
    expect(note).toHaveTextContent('embedding_base_url')
    expect(note).toHaveTextContent('not editable here')
  })

  it('updates the Classifier panel Base URL after a reload (defect 3, frontend half)', async () => {
    librarianStatus.mockResolvedValue({
      configured: true, provider: 'openai', model: 'gpt-4o', kind: 'ready',
      classifier: { enabled: true, provider: 'openai', model: 'text-embed', baseUrl: 'http://old:11434/v1', projectCount: 1 },
    })
    reloadLibrarianConfig.mockResolvedValue({
      configured: true, provider: 'openai', model: 'gpt-4o', kind: 'ready',
      classifier: { enabled: true, provider: 'openai', model: 'text-embed', baseUrl: 'http://new:11434/v1', projectCount: 1 },
    })
    render(wrap(<LibrarianStatusPage />))
    await waitFor(() => expect(screen.getByTestId('classifier-section')).toHaveTextContent('http://old:11434/v1'))

    await userEvent.click(screen.getByTestId('librarian-reload'))

    await waitFor(() => expect(screen.getByTestId('classifier-section')).toHaveTextContent('http://new:11434/v1'))
    expect(screen.getByTestId('classifier-section')).not.toHaveTextContent('http://old:11434/v1')
  })

  it('shows the ranking judge status, provider and model (2026-09-12, every-role-is-probed)', async () => {
    librarianStatus.mockResolvedValue({
      configured: true, provider: 'openai', model: 'gpt-4o', kind: 'ready',
      ranking: { configured: true, provider: 'crossencoder', model: 'bge-reranker', kind: 'ready', checkedAt: '2026-09-12T00:00:00Z' },
    })
    render(wrap(<LibrarianStatusPage />))
    await waitFor(() => expect(screen.getByTestId('ranking-status')).toHaveTextContent('Ready'))
    expect(screen.getByTestId('ranking-model')).toHaveTextContent('bge-reranker')
    expect(screen.getByTestId('ranking-section')).toHaveTextContent('crossencoder')
  })

  it('shows the ranking judge as not configured when no judge is set', async () => {
    librarianStatus.mockResolvedValue({
      configured: true, provider: 'openai', model: 'gpt-4o', kind: 'ready',
      ranking: { configured: false },
    })
    render(wrap(<LibrarianStatusPage />))
    await waitFor(() => expect(screen.getByTestId('ranking-status')).toHaveTextContent('Not configured'))
  })

  it('shows the ranking judge failure detail without stopping on it', async () => {
    librarianStatus.mockResolvedValue({
      configured: true, provider: 'openai', model: 'gpt-4o', kind: 'ready',
      ranking: { configured: true, provider: 'crossencoder', kind: 'unreachable', detail: 'dial tcp: connection refused' },
    })
    render(wrap(<LibrarianStatusPage />))
    await waitFor(() => expect(screen.getByTestId('ranking-status')).toHaveTextContent('Endpoint unreachable'))
    expect(screen.getByTestId('ranking-section')).toHaveTextContent('connection refused')
    // The librarian card itself is unaffected: a ranking failure records and reports,
    // it does not veto the chat backend that answered.
    expect(screen.getByTestId('librarian-kind')).toHaveTextContent('Ready')
  })

  it('never renders an API key', async () => {
    librarianStatus.mockResolvedValue({ configured: true, provider: 'anthropic', model: 'claude-x', kind: 'auth_failed', detail: 'the API key (environment variable) is missing or invalid' })
    render(wrap(<LibrarianStatusPage />))
    await waitFor(() => expect(screen.getByTestId('librarian-kind')).toHaveTextContent('Authentication failed'))
    // Sanity: the detail talks about the env var, not a secret value.
    expect(screen.queryByText(/sk-/)).not.toBeInTheDocument()
  })
})

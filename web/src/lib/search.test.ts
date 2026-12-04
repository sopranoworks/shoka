import { describe, it, expect, vi, beforeEach } from 'vitest'

const request = vi.fn()
vi.mock('../../../node_modules/@shoka/web-core/src/lib/wsClient', async (importOriginal) => ({
  ...(await importOriginal<Record<string, unknown>>()),
  wsClient: () => ({ request }),
}))

import { searchFiles } from '@shoka/web-core/repo-screens'

// searchFiles returns the whole SEARCH_RESULT envelope, not just its rows.
//
// It used to return the rows alone — `return res.matches ?? []` — and this file
// asserted that. 77a992a repaired the function (with web-core 9b9b3b1) and left the
// assertion, so from that commit until 2026-08-21 these two cases were RED and
// nobody saw it: nothing in the repository ran vitest, here or on a runner. The
// cases below are the same two questions asked of the repaired contract, plus the
// one the repair exists for.
describe('searchFiles', () => {
  beforeEach(() => {
    request.mockReset()
  })

  it('sends a project-scoped SEARCH_FILES request and returns the answer', async () => {
    request.mockResolvedValue({
      matches: [
        { path: 'a.md', snippet: '…hit…' },
        { path: 'dir/b.md' },
      ],
    })
    const answer = await searchFiles('ns', 'proj', 'query')
    expect(request).toHaveBeenCalledWith('SEARCH_FILES', {
      namespace: 'ns',
      projectName: 'proj',
      query: 'query',
      search_in: 'both',
    })
    expect(answer.matches).toEqual([
      { path: 'a.md', snippet: '…hit…' },
      { path: 'dir/b.md' },
    ])
  })

  it('normalises a missing matches field to an empty array', async () => {
    request.mockResolvedValue({})
    const answer = await searchFiles('ns', 'proj', 'q')
    expect(answer.matches).toEqual([])
  })

  // `truncated` is ABSENT on the wire when false, and absent must mean "the answer
  // holds every match there is" rather than "unknown" — the caller renders a notice
  // off this boolean and `undefined` would render nothing while looking like a value.
  it('reads truncated, and treats absent as false', async () => {
    request.mockResolvedValue({ matches: [], truncated: true })
    expect((await searchFiles('ns', 'proj', 'q')).truncated).toBe(true)

    request.mockResolvedValue({ matches: [] })
    expect((await searchFiles('ns', 'proj', 'q')).truncated).toBe(false)
  })

  // Either end of the range may be omitted, and an omitted end is ABSENT from the
  // frame rather than sent empty: an empty string is a different request from an
  // absent bound, and the server parses what it is given.
  it('sends only the range ends it was given', async () => {
    request.mockResolvedValue({ matches: [] })
    await searchFiles('ns', 'proj', 'q', { from: '2020-01-01' })
    expect(request).toHaveBeenCalledWith('SEARCH_FILES', {
      namespace: 'ns',
      projectName: 'proj',
      query: 'q',
      search_in: 'both',
      from: '2020-01-01',
    })
  })
})

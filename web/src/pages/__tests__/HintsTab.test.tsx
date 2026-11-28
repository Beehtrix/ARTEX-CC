import { describe, it, expect, vi, afterEach } from 'vitest'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import type { Hint } from '../../lib/types'

vi.mock('sonner', () => ({ toast: { success: vi.fn(), error: vi.fn() } }))

const { HintsTab } = await import('../Tasks')

const hints: Hint[] = [
  { id: 1, kind: 'hint', state: 'active', payload: { text: 'Try the admin panel' } },
  {
    id: 2,
    kind: 'hint',
    state: 'consumed',
    payload: { text: 'Check backups', consumed_by: 'qa-alice', consumed_at: '2026-11-25T12:00:00Z', consume_note: 'queued intent 9' },
  },
  { id: 3, kind: 'hint', state: 'active', payload: { text: 'Old lead', expires_at: '2020-01-01T00:00:00Z' }, expired: true },
  { id: 4, kind: 'hint', state: 'active', payload: { text: 'Server says live', expires_at: '2000-01-01T00:00:00Z' } },
]

function stubFetch() {
  const fetchMock = vi.fn((input: RequestInfo | URL, _init?: RequestInit) => {
    const url = String(input)
    if (url.endsWith('/reactivate')) return Promise.resolve(new Response(JSON.stringify({ id: 2, state: 'active' }), { status: 200 }))
    return Promise.resolve(new Response(JSON.stringify(hints), { status: 200 }))
  })
  vi.stubGlobal('fetch', fetchMock)
  return fetchMock
}

function renderTab() {
  return render(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter>
        <HintsTab />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

afterEach(() => {
  vi.unstubAllGlobals()
})

describe('HintsTab', () => {
  it('shows who consumed a hint and offers reactivation only for consumed or expired hints', async () => {
    stubFetch()
    renderTab()
    const consumed = (await screen.findByText('Check backups')).closest('li')!
    expect(within(consumed).getByText('qa-alice')).toBeInTheDocument()
    expect(within(consumed).getByText(/queued intent 9/)).toBeInTheDocument()
    expect(within(consumed).getByText('Consumed')).toBeInTheDocument()
    expect(within(consumed).getByRole('button', { name: 'Reactivate' })).toBeInTheDocument()

    const expired = screen.getByText('Old lead').closest('li')!
    expect(within(expired).getAllByText(/Expired/).length).toBeGreaterThan(0)
    expect(within(expired).getByRole('button', { name: 'Reactivate' })).toBeInTheDocument()

    const active = screen.getByText('Try the admin panel').closest('li')!
    expect(within(active).getByText('Active')).toBeInTheDocument()
    expect(within(active).queryByRole('button', { name: 'Reactivate' })).not.toBeInTheDocument()

    const notExpired = screen.getByText('Server says live').closest('li')!
    expect(within(notExpired).getByText('Active')).toBeInTheDocument()
    expect(within(notExpired).queryByRole('button', { name: 'Reactivate' })).not.toBeInTheDocument()
  })

  it('posts the reactivation with its optional reason', async () => {
    const fetchMock = stubFetch()
    const user = userEvent.setup()
    renderTab()
    const consumed = (await screen.findByText('Check backups')).closest('li')!
    await user.click(within(consumed).getByRole('button', { name: 'Reactivate' }))
    await user.type(screen.getByLabelText('Reason'), 'backups were never checked')
    await user.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Reactivate' }))

    await waitFor(() => {
      const call = fetchMock.mock.calls.find(([u]) => String(u).endsWith('/api/hints/2/reactivate'))
      expect(call).toBeDefined()
      expect(JSON.parse(String((call![1] as RequestInit).body))).toEqual({ reason: 'backups were never checked' })
    })
  })
})

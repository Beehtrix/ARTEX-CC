import { describe, it, expect, vi, afterEach } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { pendingAutomaticWrapup, type Wrapup } from '../../../lib/api/wrapup'

vi.mock('sonner', () => ({ toast: { success: vi.fn(), error: vi.fn() } }))

const { WrapupHoldCard } = await import('../WrapupPrompt')

afterEach(() => vi.unstubAllGlobals())

const weekly: Wrapup = {
  level: 'hard',
  window: 'seven_day',
  utilization: 0.95,
  automatic: true,
  windows: [{ window: 'seven_day', level: 'hard' }],
}

describe('pendingAutomaticWrapup', () => {
  it('asks only for an undecided wrap-up from usage windows', () => {
    expect(pendingAutomaticWrapup(weekly)).toBe(weekly)
    expect(pendingAutomaticWrapup({ ...weekly, decided: true })).toBeUndefined()
    expect(pendingAutomaticWrapup({ level: 'none', automatic: true })).toBeUndefined()
    expect(pendingAutomaticWrapup({ ...weekly, windows: [...weekly.windows!, { window: 'manual', level: 'soft' }] })).toBeUndefined()
  })
})

describe('WrapupHoldCard', () => {
  function renderCard(active: boolean) {
    const fetchMock = vi.fn(() => Promise.resolve(new Response(JSON.stringify({ level: 'none', automatic: true }), { status: 200 })))
    vi.stubGlobal('fetch', fetchMock)
    render(
      <QueryClientProvider client={new QueryClient()}>
        <WrapupHoldCard hold={{ level: 'hard', window: 'seven_day', reason: 'weekly', utilization: 0.95 }} active={active} />
      </QueryClientProvider>,
    )
    return fetchMock
  }

  it('sends the operator choice and explains how to change the thresholds', async () => {
    const fetchMock = renderCard(true)
    expect(screen.getByText(/Weekly usage is at 95%/)).toBeInTheDocument()
    expect(screen.getByText(/ARTEX_WRAPUP=off/)).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Proceed anyway' }))
    await waitFor(() => expect(fetchMock).toHaveBeenCalled())
    const [url, init] = fetchMock.mock.calls[0] as unknown as [string, RequestInit]
    expect(url).toBe('/api/wrapup/decision')
    expect(JSON.parse(String(init.body))).toEqual({ decision: 'proceed' })
  })

  it('shows no buttons once decided', () => {
    renderCard(false)
    expect(screen.queryByRole('button')).toBeNull()
  })
})

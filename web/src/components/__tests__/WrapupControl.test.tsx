import { describe, it, expect, vi, afterEach } from 'vitest'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { Wrapup } from '../../lib/api/wrapup'

vi.mock('sonner', () => ({ toast: { success: vi.fn(), error: vi.fn() } }))

const { WrapupControl } = await import('../WrapupControl')

function stubFetch(initial: Wrapup) {
  let state = initial
  const fetchMock = vi.fn((_input: RequestInfo | URL, init?: RequestInit) => {
    if (init?.method === 'POST') {
      const body = JSON.parse(String(init.body)) as { level: Wrapup['level']; reason: string }
      state =
        body.level === 'none'
          ? { level: 'none', last: { level: state.level, reason: state.reason ?? '', window: 'manual' }, automatic: true }
          : { level: body.level, reason: body.reason, window: 'manual', automatic: true, set_at: '2026-11-25T12:00:00Z' }
    }
    return Promise.resolve(new Response(JSON.stringify(state), { status: 200 }))
  })
  vi.stubGlobal('fetch', fetchMock)
  return fetchMock
}

function posts(fetchMock: ReturnType<typeof stubFetch>) {
  return fetchMock.mock.calls.filter(([, init]) => init?.method === 'POST').map(([, init]) => JSON.parse(String(init!.body)))
}

function renderControl() {
  return render(
    <QueryClientProvider client={new QueryClient()}>
      <WrapupControl />
    </QueryClientProvider>,
  )
}

afterEach(() => {
  vi.unstubAllGlobals()
})

describe('WrapupControl', () => {
  it('asks for a reason and posts a soft wrap-up', async () => {
    const fetchMock = stubFetch({ level: 'none', automatic: true })
    const user = userEvent.setup()
    renderControl()
    await user.click(await screen.findByRole('button', { name: 'Wrap up now' }))
    const dialog = screen.getByRole('dialog')
    expect(within(dialog).getByRole('button', { name: 'Wrap up' })).toBeDisabled()
    await user.type(within(dialog).getByLabelText('Reason'), 'report due at noon')
    await user.click(within(dialog).getByRole('button', { name: 'Wrap up' }))

    await waitFor(() => expect(posts(fetchMock)).toEqual([{ level: 'soft', reason: 'report due at noon' }]))
    expect(await screen.findByText('Wrapping up (soft)')).toBeInTheDocument()
    expect(screen.getByText('report due at noon')).toBeInTheDocument()
  })

  it('posts a hard wrap-up from the refuse button', async () => {
    const fetchMock = stubFetch({ level: 'none', automatic: true })
    const user = userEvent.setup()
    renderControl()
    await user.click(await screen.findByRole('button', { name: 'Wrap up now' }))
    const dialog = screen.getByRole('dialog')
    await user.type(within(dialog).getByLabelText('Reason'), 'stop now')
    await user.click(within(dialog).getByRole('button', { name: 'Wrap up and refuse new work' }))
    await waitFor(() => expect(posts(fetchMock)).toEqual([{ level: 'hard', reason: 'stop now' }]))
    expect(await screen.findByText('Wrapping up (hard)')).toBeInTheDocument()
  })

  it('shows an active wrap-up and clears it', async () => {
    const fetchMock = stubFetch({ level: 'soft', reason: 'five-hour window at 88%', window: 'five_hour', automatic: true })
    const user = userEvent.setup()
    renderControl()
    expect(await screen.findByText('Wrapping up (soft)')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Wrap up now' })).not.toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Clear wrap-up' }))
    await waitFor(() => expect(posts(fetchMock)).toEqual([{ level: 'none', reason: '' }]))
    expect(await screen.findByRole('button', { name: 'Wrap up now' })).toBeInTheDocument()
  })

  it('shows other active windows', async () => {
    stubFetch({
      level: 'hard',
      reason: 'five-hour window spent',
      window: 'five_hour',
      automatic: true,
      windows: [
        { window: 'five_hour', level: 'hard' },
        { window: 'seven_day', level: 'soft' },
      ],
    })
    renderControl()
    expect(await screen.findByText('Wrapping up (hard)')).toBeInTheDocument()
    expect(screen.getByText('also seven_day (soft)')).toBeInTheDocument()
  })

  it('shows an error when the state cannot be read', async () => {
    vi.stubGlobal('fetch', vi.fn(() => Promise.resolve(new Response(JSON.stringify({ error: 'internal error' }), { status: 500 }))))
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <WrapupControl />
      </QueryClientProvider>,
    )
    expect(await screen.findByRole('alert')).toHaveTextContent('internal error')
    expect(screen.queryByRole('button', { name: 'Wrap up now' })).not.toBeInTheDocument()
  })
})

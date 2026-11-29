import { describe, it, expect, vi, afterEach } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

vi.mock('sonner', () => ({ toast: { success: vi.fn(), error: vi.fn() } }))

const { ApprovalCard } = await import('../ApprovalCard')

afterEach(() => vi.unstubAllGlobals())

function renderCard(status: string) {
  const fetchMock = vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input)
    if (init?.method === 'POST') return Promise.resolve(new Response(JSON.stringify({ id: 'a1', status: 'approved' }), { status: 200 }))
    if (url.startsWith('/api/approvals')) return Promise.resolve(new Response(JSON.stringify([{ id: 'a1', status }]), { status: 200 }))
    return Promise.resolve(new Response('{}', { status: 200 }))
  })
  vi.stubGlobal('fetch', fetchMock)
  render(
    <QueryClientProvider client={new QueryClient()}>
      <ApprovalCard
        approval={{
          id: 'a1',
          tool_name: 'Bash',
          input: { command: 'rm -rf ./loot' },
          rule: '"Require approval for high-risk shell commands"',
          risk: { score: 70, level: 'high', reasons: ['destructive command'] },
        }}
      />
    </QueryClientProvider>,
  )
  return fetchMock
}

describe('ApprovalCard', () => {
  it('shows the command and risk and sends the decision', async () => {
    const fetchMock = renderCard('pending')
    expect(screen.getByText('rm -rf ./loot')).toBeInTheDocument()
    expect(screen.getByText('high risk')).toBeInTheDocument()
    await userEvent.click(await screen.findByRole('button', { name: 'Approve' }))
    await waitFor(() => expect(fetchMock.mock.calls.some(([u, i]) => String(u) === '/api/approvals/a1/decide' && i?.method === 'POST')).toBe(true))
  })

  it('shows the outcome once decided', async () => {
    renderCard('expired')
    expect(await screen.findByText('Expired')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Approve' })).toBeNull()
  })
})

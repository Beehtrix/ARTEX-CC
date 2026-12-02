import { describe, it, expect, vi, afterEach } from 'vitest'
import { render, screen, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import type { ScopeEntry } from '../../lib/api/scope'

vi.mock('sonner', () => ({ toast: { success: vi.fn(), error: vi.fn() } }))

const { ScopeTab } = await import('../Tasks')

const created_at = '2026-12-01T12:00:00Z'
const entries: ScopeEntry[] = [
  { id: 1, table: 'task', kind: 'cidr', value: '0.0.0.0/0', source: 'manual', pending: false, created_at, ignored: '0.0.0.0/0 is too broad for scope' },
  { id: 2, table: 'task', kind: 'root_domain', value: 'example.com', source: 'manual', pending: false, created_at },
]

function renderTab() {
  vi.stubGlobal('fetch', vi.fn(() => Promise.resolve(new Response(JSON.stringify({ entries }), { status: 200 }))))
  return render(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter>
        <ScopeTab />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

afterEach(() => {
  vi.unstubAllGlobals()
})

describe('ScopeTab', () => {
  it('marks too-broad entries as ignored with the reason', async () => {
    renderTab()
    const broad = (await screen.findByText('0.0.0.0/0')).closest('li')!
    expect(within(broad).getByText('ignored')).toBeInTheDocument()
    expect(within(broad).getByText(/Ignored by scope checks: 0\.0\.0\.0\/0 is too broad/)).toBeInTheDocument()
    expect(within(broad).getByRole('button', { name: 'Remove' })).toBeInTheDocument()

    const narrow = screen.getByText('example.com').closest('li')!
    expect(within(narrow).queryByText('ignored')).not.toBeInTheDocument()
    expect(screen.getByText(/1 entry is too broad to enforce/)).toBeInTheDocument()
  })
})

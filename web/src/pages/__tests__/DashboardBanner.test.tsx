import { describe, it, expect, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'

vi.mock('../../lib/api', () => ({
  getEngagement: vi.fn(async () => ({
    task_id: 1,
    exploration_id: 2,
    description: '',
    goal: '',
    done_intents_total: 0,
    frontier_open: 0,
    findings_total: 0,
    facts: 0,
    coverage: {},
    unrestored_target_changes: [{ id: 3, target: '192.0.2.5', resource: '/etc/sudoers', kind: 'file', intent_id: 41, unowned: 'claim_lapsed' }],
    unowned_target_changes: { count: 1, change_ids: [3], over_threshold: [3], threshold_minutes: 10 },
  })),
  getActivity: vi.fn(async () => []),
  getAssets: vi.fn(async () => ({ assets: [], total: 0 })),
}))

const { Dashboard } = await import('../Dashboard')

describe('Dashboard', () => {
  it('shows the unowned change banner from the engagement data', async () => {
    render(
      <QueryClientProvider client={new QueryClient()}>
        <MemoryRouter>
          <Dashboard />
        </MemoryRouter>
      </QueryClientProvider>,
    )
    expect(await screen.findByRole('alert')).toHaveTextContent('1 target change has had no live owner for over 10 min')
    expect(screen.getByRole('link', { name: '#3 192.0.2.5: /etc/sudoers' })).toHaveAttribute('href', '/graph?focus=41')
  })
})

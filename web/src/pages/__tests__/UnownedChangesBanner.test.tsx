import { describe, it, expect } from 'vitest'
import { render, screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { UnownedChangesBanner } from '../Dashboard'
import type { UnownedWarning, UnrestoredChange } from '../../lib/types'

const changes: UnrestoredChange[] = [
  { id: 3, target: '192.0.2.5', resource: '/etc/sudoers', kind: 'file', intent_id: 41, unowned: 'claim_lapsed' },
  { id: 4, target: '192.0.2.6', resource: 'svc:nginx', kind: 'service', unowned: 'no_intent' },
  { id: 5, target: '10.0.0.7', resource: 'user:tmp', kind: 'account', unowned: 'claim_lapsed' },
]

function renderBanner(warning?: UnownedWarning) {
  return render(
    <MemoryRouter>
      <UnownedChangesBanner warning={warning} changes={changes} />
    </MemoryRouter>,
  )
}

describe('UnownedChangesBanner', () => {
  it('lists the changes over the threshold and links to their intent', () => {
    renderBanner({ count: 3, change_ids: [3, 4, 5], over_threshold: [3, 4], threshold_minutes: 10 })
    expect(screen.getByRole('alert')).toHaveTextContent('2 target changes have had no live owner for over 10 min')
    expect(screen.getByRole('link', { name: '#3 192.0.2.5: /etc/sudoers' })).toHaveAttribute('href', '/graph?focus=41')
    expect(screen.getByText('#4 192.0.2.6: svc:nginx')).toBeInTheDocument()
    expect(screen.queryByText(/user:tmp/)).not.toBeInTheDocument()
  })

  it('stays hidden while no change is over the threshold', () => {
    renderBanner({ count: 1, change_ids: [5], threshold_minutes: 10 })
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('stays hidden without unowned changes', () => {
    renderBanner(undefined)
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })
})

import { describe, it, expect } from 'vitest'
import { render, screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { HintsCard } from '../Dashboard'

const hints = [
  { id: 1, kind: 'hint' as const, state: 'active', payload: { text: 'Try the admin panel' } },
  { id: 2, kind: 'hint' as const, state: 'active', payload: { text: 'Check backups' } },
]

describe('HintsCard', () => {
  it('says how many active hints the overview left out', () => {
    render(<MemoryRouter><HintsCard hints={hints} total={14} /></MemoryRouter>)
    expect(screen.getByText('Try the admin panel')).toBeInTheDocument()
    expect(screen.getByRole('link', { name: '12 more' })).toHaveAttribute('href', '/tasks')
  })

  it('shows no count when every active hint is listed', () => {
    render(<MemoryRouter><HintsCard hints={hints} total={2} /></MemoryRouter>)
    expect(screen.queryByText(/more/)).not.toBeInTheDocument()
  })
})

import { describe, it, expect } from 'vitest'
import { render, screen } from '@testing-library/react'
import { HealthBar, healthSignals, resetTime } from '../HealthBar'
import type { ChatHealth } from '../../../lib/chat-types'

const limited: ChatHealth = {
  requested_model: 'sonnet',
  model: 'claude-opus-5-5',
  model_mismatch: true,
  rate_limit: {
    status: 'rejected',
    rate_limit_type: 'five_hour',
    resets_at: 1795630800,
    windows: {
      five_hour: { utilization: 1, resets_at: 1795630800, status: 'rejected' },
      seven_day: { utilization: 0.28, resets_at: 1796144400, status: 'allowed' },
    },
  },
  terminal_reason: 'api_error',
  api_error: 'usage_limit_reached',
  error_results: 1,
}

describe('HealthBar', () => {
  it('shows the usage limit with its reset time and the meter', () => {
    render(<HealthBar status="limited" health={limited} />)
    expect(screen.getByText(`Usage limit, resets ${resetTime(1795630800)}`)).toBeInTheDocument()
    expect(screen.getByText('100%')).toBeInTheDocument()
    expect(screen.getByText('28%')).toBeInTheDocument()
    expect(screen.getByText('Model: claude-opus-5-5')).toHaveAttribute('title', 'Requested sonnet')
    expect(screen.queryByText(/^Stopped:/)).not.toBeInTheDocument()
  })

  it('renders nothing for a healthy conversation', () => {
    const { container } = render(<HealthBar status="idle" health={{ model: 'claude-sonnet-5-5', requested_model: 'sonnet' }} />)
    expect(container).toBeEmptyDOMElement()
  })
})

describe('healthSignals', () => {
  it('reports retries, refusals and repeated error stops', () => {
    const labels = healthSignals('idle', {
      api_retries: 2,
      last_retry_error: 'overloaded',
      refusal: 'cyber',
      terminal_reason: 'model_error',
      error_results: 3,
      rate_limit: { status: 'allowed_warning', utilization: 0.91, rate_limit_type: 'five_hour' },
    }).map(s => s.label)
    expect(labels).toEqual(['Near usage limit (91%)', 'Retrying (2)', 'Refused: cyber', 'Stopped: model_error x3'])
  })

  it('flags a limited conversation even before health arrives', () => {
    expect(healthSignals('limited', undefined).map(s => s.label)).toEqual(['Usage limit reached'])
  })
})

import { describe, it, expect } from 'vitest'
import { render, screen } from '@testing-library/react'
import { HealthBar, healthSignals, resetTime } from '../HealthBar'
import { Transcript } from '../Transcript'
import type { ChatEvent, ChatHealth } from '../../../lib/chat-types'

const FIVE_HOUR_RESET = 4102462800
const SEVEN_DAY_RESET = 4102833600
const sameDay = new Date(FIVE_HOUR_RESET * 1000)
const longBefore = new Date((FIVE_HOUR_RESET - 30 * 24 * 60 * 60) * 1000)

const limited: ChatHealth = {
  requested_model: 'sonnet',
  model: 'claude-opus-5-5',
  model_mismatch: true,
  rate_limit: {
    status: 'rejected',
    rate_limit_type: 'five_hour',
    resets_at: FIVE_HOUR_RESET,
    windows: {
      five_hour: { utilization: 1, resets_at: FIVE_HOUR_RESET, status: 'rejected' },
      seven_day: { utilization: 0.3, resets_at: SEVEN_DAY_RESET, status: 'allowed' },
    },
  },
  terminal_reason: 'api_error',
  api_error: 'usage_limit_reached',
  error_results: 1,
}

describe('resetTime', () => {
  it('shows only the time on the same day and adds the date otherwise', () => {
    const time = new Date(FIVE_HOUR_RESET * 1000).toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' })
    expect(resetTime(FIVE_HOUR_RESET, sameDay)).toBe(time)
    const date = new Date(FIVE_HOUR_RESET * 1000).toLocaleDateString([], { month: 'short', day: 'numeric' })
    expect(resetTime(FIVE_HOUR_RESET, longBefore)).toBe(`${date}, ${time}`)
  })
})

describe('HealthBar', () => {
  it('shows the usage limit with its reset time and labeled meters', () => {
    render(<HealthBar status="limited" health={limited} now={longBefore} />)
    expect(screen.getByRole('group', { name: 'Conversation health' })).toBeInTheDocument()
    expect(screen.getByText(`Usage limit, resets ${resetTime(FIVE_HOUR_RESET, longBefore)}`)).toBeInTheDocument()
    expect(screen.getByRole('progressbar', { name: '5h usage' })).toHaveAttribute('aria-valuenow', '100')
    expect(screen.getByRole('progressbar', { name: '7d usage' })).toHaveAttribute('aria-valuenow', '30')
    expect(screen.getByText('Model: claude-opus-5-5')).toHaveAttribute('title', 'Requested sonnet')
    expect(screen.queryByText(/^Stopped:/)).not.toBeInTheDocument()
  })

  it('ignores a rate limit whose reset time has passed', () => {
    const after = new Date((SEVEN_DAY_RESET + 60) * 1000)
    const { container } = render(<HealthBar status="idle" health={{ rate_limit: limited.rate_limit }} now={after} />)
    expect(container).toBeEmptyDOMElement()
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

describe('Transcript notices', () => {
  const retry = (seq: number, attempt: number): ChatEvent => ({
    seq,
    kind: 'api_retry',
    text: `API retry ${attempt}/10 in 1s`,
    api_error: 'overloaded',
    time: '2100-01-01T00:00:00Z',
  })

  it('keeps only the latest retry of a turn and is not a live region', () => {
    render(
      <Transcript
        events={[
          { seq: 1, kind: 'user', text: 'go', time: '2100-01-01T00:00:00Z' },
          retry(2, 1),
          retry(3, 2),
          { seq: 4, kind: 'user', text: 'again', time: '2100-01-01T00:00:00Z' },
          retry(5, 1),
        ]}
      />,
    )
    expect(screen.queryByText(/API retry 1\/10/, { selector: 'div' })).toBeInTheDocument()
    expect(screen.getByText(/API retry 2\/10/)).toBeInTheDocument()
    expect(screen.getAllByText(/API retry/)).toHaveLength(2)
    expect(screen.queryByRole('status')).not.toBeInTheDocument()
  })
})

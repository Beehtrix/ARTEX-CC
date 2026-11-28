import type { ChatHealth, ChatRateLimit, ConversationStatus } from '../../lib/chat-types'
import { cn } from '../../lib/utils'
import { Badge, type BadgeVariant } from '../ui/badge'
import { Progress } from '../ui/progress'

const WINDOW_LABELS: Record<string, string> = {
  five_hour: '5h',
  seven_day: '7d',
  seven_day_overage_included: '7d+',
}

export function resetTime(epoch?: number, now = new Date()) {
  if (!epoch) return ''
  const at = new Date(epoch * 1000)
  const time = at.toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' })
  if (at.toDateString() === now.toDateString()) return time
  return `${at.toLocaleDateString([], { month: 'short', day: 'numeric' })}, ${time}`
}

export function liveRateLimit(rl: ChatRateLimit | undefined, now = new Date()) {
  if (!rl || (rl.resets_at && rl.resets_at * 1000 <= now.getTime())) return undefined
  return rl
}

function pct(u: number) {
  return `${Math.round(u * 100)}%`
}

function UsageMeter({ rateLimit, now }: { rateLimit: ChatRateLimit; now: Date }) {
  const windows = Object.entries(rateLimit.windows ?? {}).filter(([name]) => WINDOW_LABELS[name])
  if (windows.length === 0) return null
  return (
    <div role="group" aria-label="Usage limits" className="hidden items-center gap-2 sm:flex">
      {windows.map(([name, w]) => (
        <span
          key={name}
          className="flex items-center gap-1 text-[10px] text-muted-foreground"
          title={w.resets_at ? `Resets ${resetTime(w.resets_at, now)}` : undefined}
        >
          <span>{WINDOW_LABELS[name]}</span>
          <Progress
            value={Math.min(w.utilization, 1) * 100}
            aria-label={`${WINDOW_LABELS[name]} usage`}
            className="w-10"
          />
          <span>{pct(w.utilization)}</span>
        </span>
      ))}
    </div>
  )
}

interface Signal {
  label: string
  variant: BadgeVariant
  title?: string
  minor?: boolean
}

export function healthSignals(status: ConversationStatus | null, health?: ChatHealth, now = new Date()): Signal[] {
  const out: Signal[] = []
  const rl = liveRateLimit(health?.rate_limit, now)
  if (status === 'limited') {
    const at = resetTime(rl?.resets_at, now)
    out.push({ label: at ? `Usage limit, resets ${at}` : 'Usage limit reached', variant: 'critical', title: rl?.rate_limit_type })
  } else if (rl?.status === 'rejected') {
    out.push({ label: 'Rate limited', variant: 'critical', title: rl.rate_limit_type })
  } else if (rl?.status === 'allowed_warning') {
    const used = rl.utilization !== undefined ? ` (${pct(rl.utilization)})` : ''
    out.push({ label: `Near usage limit${used}`, variant: 'medium', title: rl.rate_limit_type, minor: true })
  }
  if (!health) return out
  if (health.api_retries) {
    out.push({ label: `Retrying (${health.api_retries})`, variant: 'medium', title: health.last_retry_error })
  }
  if (health.refusal) {
    out.push({ label: `Refused: ${health.refusal}`, variant: 'high' })
  }
  if (health.terminal_reason && status !== 'limited') {
    const repeated = (health.error_results ?? 0) > 1 ? ` x${health.error_results}` : ''
    out.push({ label: `Stopped: ${health.terminal_reason}${repeated}`, variant: 'critical', title: health.api_error })
  }
  if (health.model_mismatch && health.model) {
    out.push({ label: `Model: ${health.model}`, variant: 'medium', title: `Requested ${health.requested_model}`, minor: true })
  }
  return out
}

export function HealthBar({
  status,
  health,
  now = new Date(),
}: {
  status: ConversationStatus | null
  health?: ChatHealth
  now?: Date
}) {
  const signals = healthSignals(status, health, now)
  const rl = liveRateLimit(health?.rate_limit, now)
  if (signals.length === 0 && !rl) return null
  return (
    <div role="group" aria-label="Conversation health" className="flex min-w-0 flex-wrap items-center justify-end gap-1">
      {rl && <UsageMeter rateLimit={rl} now={now} />}
      {signals.map(s => (
        <Badge
          key={s.label}
          variant={s.variant}
          className={cn('px-1.5 py-0 text-[10px] whitespace-nowrap', s.minor && 'hidden sm:inline-flex')}
          title={s.title}
        >
          {s.label}
        </Badge>
      ))}
    </div>
  )
}

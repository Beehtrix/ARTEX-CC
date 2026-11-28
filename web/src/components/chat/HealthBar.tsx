import type { ChatHealth, ChatRateLimit, ConversationStatus } from '../../lib/chat-types'
import { Badge, type BadgeVariant } from '../ui/badge'
import { Progress } from '../ui/progress'

const WINDOW_LABELS: Record<string, string> = {
  five_hour: '5h',
  seven_day: '7d',
  seven_day_overage_included: '7d+',
}

export function resetTime(epoch?: number) {
  if (!epoch) return ''
  return new Date(epoch * 1000).toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' })
}

function pct(u: number) {
  return `${Math.round(u * 100)}%`
}

function UsageMeter({ rateLimit }: { rateLimit: ChatRateLimit }) {
  const windows = Object.entries(rateLimit.windows ?? {}).filter(([name]) => WINDOW_LABELS[name])
  if (windows.length === 0) return null
  return (
    <div className="hidden items-center gap-2 sm:flex" aria-label="Usage limits">
      {windows.map(([name, w]) => (
        <span
          key={name}
          className="flex items-center gap-1 text-[10px] text-muted-foreground"
          title={w.resets_at ? `Resets ${resetTime(w.resets_at)}` : undefined}
        >
          <span>{WINDOW_LABELS[name]}</span>
          <Progress value={Math.min(w.utilization, 1) * 100} className="w-10" />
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
}

export function healthSignals(status: ConversationStatus | null, health?: ChatHealth): Signal[] {
  if (!health) return status === 'limited' ? [{ label: 'Usage limit reached', variant: 'critical' }] : []
  const out: Signal[] = []
  const rl = health.rate_limit
  if (status === 'limited') {
    const at = resetTime(rl?.resets_at)
    out.push({ label: at ? `Usage limit, resets ${at}` : 'Usage limit reached', variant: 'critical', title: rl?.rate_limit_type })
  } else if (rl?.status === 'rejected') {
    out.push({ label: 'Rate limited', variant: 'critical', title: rl.rate_limit_type })
  } else if (rl?.status === 'allowed_warning') {
    const used = rl.utilization !== undefined ? ` (${pct(rl.utilization)})` : ''
    out.push({ label: `Near usage limit${used}`, variant: 'medium', title: rl.rate_limit_type })
  }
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
    out.push({ label: `Model: ${health.model}`, variant: 'medium', title: `Requested ${health.requested_model}` })
  }
  return out
}

export function HealthBar({ status, health }: { status: ConversationStatus | null; health?: ChatHealth }) {
  const signals = healthSignals(status, health)
  return (
    <>
      {health?.rate_limit && <UsageMeter rateLimit={health.rate_limit} />}
      {signals.map(s => (
        <Badge key={s.label} variant={s.variant} className="px-1.5 py-0 text-[10px] whitespace-nowrap" title={s.title}>
          {s.label}
        </Badge>
      ))}
    </>
  )
}

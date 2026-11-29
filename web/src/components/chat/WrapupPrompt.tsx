import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Hourglass } from 'lucide-react'
import { toast } from 'sonner'
import type { ChatWrapupHold } from '../../lib/chat-types'
import { decideWrapup, getWrapup, pendingAutomaticWrapup, wrapupKey, type WrapupDecision } from '../../lib/api/wrapup'
import { conversationsKey } from '../../hooks/useConversations'
import { Button } from '../ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '../ui/dialog'

const WINDOW_NAMES: Record<string, string> = {
  five_hour: 'Five-hour usage',
  seven_day: 'Weekly usage',
  budget: 'Web runner spend',
}

export function wrapupSummary(w: { window?: string; utilization?: number; resets_at?: string; reason?: string }) {
  const name = WINDOW_NAMES[w.window ?? '']
  if (!name || w.utilization === undefined) return w.reason ?? 'A usage limit is nearly reached'
  let out = `${name} is at ${Math.round(w.utilization * 100)}%`
  if (w.resets_at) {
    const at = new Date(w.resets_at)
    out += ` (resets ${at.toLocaleDateString([], { weekday: 'short', month: 'short', day: 'numeric' })}, ${at.toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' })})`
  }
  return out
}

function HowToChange() {
  return (
    <p className="text-xs text-muted-foreground">
      Proceed clears wrap-up until the usage window resets. To stop being asked, raise the thresholds under Settings &gt; LLM &gt;
      Wrap-up, or start <code className="font-mono">serve</code> with <code className="font-mono">ARTEX_WRAPUP=off</code>.
    </p>
  )
}

export function useWrapupDecision() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (decision: WrapupDecision) => decideWrapup(decision),
    onSuccess: (w) => {
      qc.setQueryData(wrapupKey, w)
      qc.invalidateQueries({ queryKey: conversationsKey })
      qc.invalidateQueries({ queryKey: ['engagement'] })
    },
    onError: (err: Error) => toast.error(`Wrap-up decision failed: ${err.message}`),
  })
}

export function WrapupHoldCard({ hold, active }: { hold: ChatWrapupHold; active: boolean }) {
  const decide = useWrapupDecision()
  return (
    <div role={active ? 'alert' : undefined} className="space-y-2 rounded-lg border border-amber-500/30 bg-amber-500/10 px-3 py-2 text-sm">
      <div className="flex items-center gap-2 font-medium text-amber-700 dark:text-amber-400">
        <Hourglass className="size-4 shrink-0" />
        <span>Paused: {wrapupSummary(hold)}</span>
      </div>
      <p className="text-xs">
        ARTEX would wrap up this engagement{hold.level === 'hard' ? ' and refuse new work' : ''}.{active && ' The conversation is waiting for you.'}
      </p>
      {active ? (
        <>
          <div className="flex flex-wrap gap-2">
            <Button size="xs" disabled={decide.isPending} onClick={() => decide.mutate('proceed')}>
              Proceed anyway
            </Button>
            <Button size="xs" variant="outline" disabled={decide.isPending} onClick={() => decide.mutate('wrapup')}>
              Wrap up
            </Button>
          </div>
          <HowToChange />
        </>
      ) : (
        <p className="text-xs text-muted-foreground">Decided.</p>
      )}
    </div>
  )
}

export function useWrapupGate() {
  const wrapup = useQuery({ queryKey: wrapupKey, queryFn: getWrapup, refetchInterval: 10_000 })
  return pendingAutomaticWrapup(wrapup.data)
}

export function WrapupGateDialog({
  open,
  onOpenChange,
  onSend,
}: {
  open: boolean
  onOpenChange: (open: boolean) => void
  onSend: () => void
}) {
  const pending = useWrapupGate()
  const decide = useWrapupDecision()
  const choose = (decision: WrapupDecision) =>
    decide.mutate(decision, {
      onSuccess: () => {
        onOpenChange(false)
        onSend()
      },
    })
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>Send while wrapping up?</DialogTitle>
          <DialogDescription>
            {pending ? wrapupSummary(pending) : 'A usage limit is nearly reached'}, so ARTEX has the engagement wrapping up
            {pending?.level === 'hard' ? ' and agents refuse new work' : ''}.
          </DialogDescription>
        </DialogHeader>
        <HowToChange />
        <DialogFooter className="flex-wrap">
          <Button variant="outline" disabled={decide.isPending} onClick={() => onOpenChange(false)}>
            Cancel
          </Button>
          <Button variant="outline" disabled={decide.isPending} onClick={() => choose('wrapup')}>
            Send and wrap up
          </Button>
          <Button disabled={decide.isPending} onClick={() => choose('proceed')}>
            Proceed anyway
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

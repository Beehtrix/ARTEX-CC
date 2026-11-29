import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Hourglass, X } from 'lucide-react'
import { toast } from 'sonner'
import { Badge } from './ui/badge'
import { Button } from './ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from './ui/dialog'
import { Textarea } from './ui/textarea'
import { getWrapup, setWrapup, type WrapupLevel } from '../lib/api/wrapup'
import { timeAgo } from '../lib/format'

const wrapupKey = ['wrapup'] as const

export function WrapupControl() {
  const qc = useQueryClient()
  const [open, setOpen] = useState(false)
  const [reason, setReason] = useState('')
  const wrapup = useQuery({ queryKey: wrapupKey, queryFn: getWrapup, refetchInterval: 10_000 })
  const change = useMutation({
    mutationFn: ({ level, r }: { level: WrapupLevel; r?: string }) => setWrapup(level, r),
    onSuccess: (w) => {
      qc.setQueryData(wrapupKey, w)
      qc.invalidateQueries({ queryKey: ['engagement'] })
      toast.success(w.level === 'none' ? 'Wrap-up cleared' : `Agents are wrapping up (${w.level})`)
      setReason('')
      setOpen(false)
    },
    onError: (err: Error) => toast.error(`Wrap-up failed: ${err.message}`),
  })

  if (wrapup.isError) {
    return (
      <p className="text-xs text-rose-600 dark:text-rose-400" role="alert">
        Wrap-up state unavailable: {(wrapup.error as Error).message}
      </p>
    )
  }
  const w = wrapup.data
  if (!w) return null
  const submit = (level: WrapupLevel) => {
    const r = reason.trim()
    if (r) change.mutate({ level, r })
  }

  if (w.level !== 'none') {
    const others = (w.windows ?? []).filter((x) => x.window !== w.window)
    return (
      <div className="flex flex-wrap items-center gap-2" aria-label="Wrap-up state">
        <Badge variant={w.level === 'hard' ? 'critical' : 'medium'}>
          <Hourglass className="mr-1 h-3 w-3" />
          Wrapping up ({w.level})
        </Badge>
        {w.reason && <span className="text-xs text-muted-foreground">{w.reason}</span>}
        {w.window && w.window !== 'manual' && <span className="font-mono text-xs text-muted-foreground">{w.window}</span>}
        {w.set_at && (
          <span className="text-xs text-muted-foreground" title={w.set_at}>
            {timeAgo(w.set_at)}
          </span>
        )}
        {others.length > 0 && (
          <span className="text-xs text-muted-foreground">
            also {others.map((x) => `${x.window} (${x.level})`).join(', ')}
          </span>
        )}
        <Button size="xs" variant="outline" disabled={change.isPending} onClick={() => change.mutate({ level: 'none' })}>
          <X />
          Clear wrap-up
        </Button>
      </div>
    )
  }

  return (
    <>
      <Button size="sm" variant="outline" onClick={() => setOpen(true)}>
        <Hourglass />
        Wrap up now
      </Button>
      <Dialog open={open} onOpenChange={setOpen}>
        <DialogContent>
          <form
            className="space-y-4"
            onSubmit={(e) => {
              e.preventDefault()
              submit('soft')
            }}
          >
            <DialogHeader>
              <DialogTitle>Wrap up the engagement?</DialogTitle>
              <DialogDescription>
                Every agent sees a wrap-up notice on its next ARTEX call: save results, restore target changes, hand back its intents with a
                resume note, then stop. Hard also refuses new intents and claims. It stays until you clear it.
              </DialogDescription>
            </DialogHeader>
            <Textarea
              autoFocus
              value={reason}
              onChange={(e) => setReason(e.target.value)}
              placeholder="Why the agents should stop"
              aria-label="Reason"
            />
            <DialogFooter>
              <Button type="button" variant="destructive" disabled={change.isPending || !reason.trim()} onClick={() => submit('hard')}>
                Wrap up and refuse new work
              </Button>
              <Button type="submit" disabled={change.isPending || !reason.trim()}>
                Wrap up
              </Button>
            </DialogFooter>
          </form>
        </DialogContent>
      </Dialog>
    </>
  )
}

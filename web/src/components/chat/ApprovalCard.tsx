import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { ShieldQuestion } from 'lucide-react'
import { toast } from 'sonner'
import type { ChatApproval } from '../../lib/chat-types'
import { decideApproval, getApprovals } from '../../lib/api/intercept'
import { Button } from '../ui/button'
import { StatusBadge } from '../StatusBadge'

function summary(a: ChatApproval) {
  const cmd = a.input?.command
  if (typeof cmd === 'string') return cmd
  return JSON.stringify(a.input ?? {})
}

export function ApprovalCard({ approval }: { approval: ChatApproval }) {
  const qc = useQueryClient()
  const { data } = useQuery({ queryKey: ['approvals'], queryFn: () => getApprovals(), refetchInterval: 3000 })
  const status = data?.find(a => a.id === approval.id)?.status ?? 'pending'
  const decide = useMutation({
    mutationFn: (action: 'approve' | 'deny') => decideApproval(approval.id, action),
    onSettled: () => qc.invalidateQueries({ queryKey: ['approvals'] }),
    onError: (err: Error) => toast.error(`Approval failed: ${err.message}`),
  })
  const risk = approval.risk
  return (
    <div role={status === 'pending' ? 'alert' : undefined} className="space-y-2 rounded-lg border border-sky-500/30 bg-sky-500/10 px-3 py-2 text-sm">
      <div className="flex flex-wrap items-center gap-2 font-medium text-sky-700 dark:text-sky-400">
        <ShieldQuestion className="size-4 shrink-0" />
        <span>Approve this {approval.tool_name} call?</span>
        {risk && risk.level !== 'low' && (
          <span className={risk.level === 'high' ? 'text-rose-600 dark:text-rose-400' : 'text-amber-600 dark:text-amber-400'}>
            {risk.level} risk
          </span>
        )}
      </div>
      <pre className="overflow-x-auto rounded bg-muted p-2 font-mono text-xs whitespace-pre-wrap break-all">{summary(approval)}</pre>
      {risk?.reasons && risk.reasons.length > 0 && <p className="text-xs text-muted-foreground">{risk.reasons.join('; ')}</p>}
      <p className="text-xs text-muted-foreground">Asked by rule {approval.rule}.</p>
      {status === 'pending' ? (
        <div className="flex gap-2">
          <Button size="xs" disabled={decide.isPending} onClick={() => decide.mutate('approve')}>
            Approve
          </Button>
          <Button size="xs" variant="destructive" disabled={decide.isPending} onClick={() => decide.mutate('deny')}>
            Deny
          </Button>
        </div>
      ) : (
        <StatusBadge domain="approval" value={status} />
      )}
    </div>
  )
}

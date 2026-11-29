export type WrapupLevel = 'none' | 'soft' | 'hard'

export interface WrapupWindow {
  window: string
  level: WrapupLevel
  reason?: string
  source?: string
  by_agent?: boolean
  utilization?: number
  resets_at?: string
  expires_at?: string
  set_at?: string
}

export interface Wrapup {
  level: WrapupLevel
  reason?: string
  window?: string
  source?: string
  utilization?: number
  resets_at?: string
  expires_at?: string
  set_at?: string
  windows?: WrapupWindow[]
  last?: { level: WrapupLevel; reason: string; window: string; ended_at?: string; ended_by?: string }
  automatic: boolean
  checklist?: string[]
  decided?: boolean
}

export type WrapupDecision = 'proceed' | 'wrapup'

export const wrapupKey = ['wrapup'] as const

async function request(init?: RequestInit, path = '/api/wrapup'): Promise<Wrapup> {
  const res = await fetch(path, init)
  if (!res.ok) {
    const body = await res.json().catch(() => null)
    throw new Error(body?.error ?? `${res.status} ${res.statusText}`)
  }
  return (await res.json()) as Wrapup
}

export function getWrapup() {
  return request()
}

export function setWrapup(level: WrapupLevel, reason = '') {
  return request({
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ level, reason }),
  })
}

export function decideWrapup(decision: WrapupDecision) {
  return request(
    {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ decision }),
    },
    '/api/wrapup/decision',
  )
}

// pendingAutomaticWrapup is the active wrap-up the runner's usage windows set, when
// nobody asked for one by hand and the operator has not chosen yet.
export function pendingAutomaticWrapup(w: Wrapup | undefined) {
  if (!w || w.level === 'none' || w.decided) return undefined
  if ((w.windows ?? []).some((x) => x.window === 'manual')) return undefined
  return w
}

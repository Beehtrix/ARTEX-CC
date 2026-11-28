export type WrapupLevel = 'none' | 'soft' | 'hard'

export interface Wrapup {
  level: WrapupLevel
  reason?: string
  source?: string
  window?: string
  utilization?: number
  resets_at?: string
  set_at?: string
  cleared_at?: string
  cleared_by?: string
  last_level?: WrapupLevel
  automatic: boolean
  checklist?: string[]
}

async function request(init?: RequestInit): Promise<Wrapup> {
  const res = await fetch('/api/wrapup', init)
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

import { describe, it, expect } from 'vitest'
import { generateFullReport, generateReport } from '../report'
import type { Activity, EngagementData, Finding } from '../types'

describe('generateFullReport', () => {
  it('handles activity entries the server sent without a summary', () => {
    const engagement: EngagementData = {
      task_id: 1,
      exploration_id: 1,
      description: '',
      goal: 'test',
      goals: [],
      open_intents: [],
      running_intents: [],
      recent_done_intents: [],
      done_intents_total: 0,
      frontier_open: 0,
      findings_total: 0,
      findings_dismissed: 0,
      findings_merged: 0,
      facts: 0,
      finding_list: [],
      recent_facts: [],
      coverage: {},
      task_credentials: [],
      hints: [],
    }
    const activity: Activity[] = [
      { id: 1, exploration_id: 1, kind: 'scan', created_at: '2026-01-01T00:00:00Z' },
      { id: 2, exploration_id: 1, kind: 'scan', summary: 'nmap | top ports', created_at: '2026-01-01T00:00:00Z' },
    ]
    const md = generateFullReport(engagement, [], [], activity)
    expect(md).toContain('nmap \\| top ports')
  })

  it('lists every hint with its state', () => {
    const engagement = {
      goals: [], open_intents: [], running_intents: [], recent_done_intents: [], finding_list: [], recent_facts: [],
      task_credentials: [], coverage: {}, done_intents_total: 0,
      hints: [
        { id: 1, kind: 'hint', state: 'active', payload: { text: 'Try the admin panel' } },
        { id: 2, kind: 'hint', state: 'consumed', payload: { text: 'Check backups', consumed_by: 'qa-alice', consumed_at: '2026-11-25T12:00:00Z', consume_note: 'queued intent 9' } },
        { id: 3, kind: 'hint', state: 'active', payload: { text: 'Old lead', expires_at: '2020-01-01T00:00:00Z' }, expired: true },
        { id: 4, kind: 'hint', state: 'active', payload: { text: 'Clock skew', expires_at: '2000-01-01T00:00:00Z' } },
      ],
    } as unknown as EngagementData
    const md = generateFullReport(engagement, [], [], [])
    expect(md).toContain('- Try the admin panel (active)')
    expect(md).toContain('- Check backups (consumed by qa-alice at 2026-11-25T12:00:00Z: queued intent 9)')
    expect(md).toContain('- Old lead (expired at 2020-01-01T00:00:00Z)')
    expect(md).toContain('- Clock skew (active)')
  })
})

describe('generateReport', () => {
  it('keeps a superseded finding and marks it', () => {
    const findings: Finding[] = [
      { id: 1, node_id: 11, vulnclass: 'xss', severity: 'high', summary: 'Reflected XSS', state: 'confirmed', status: 'confirmed', merged_into: 0, dismissed: false, dismiss_reason: '', superseded_by_reopen: 7 },
      { id: 2, node_id: 12, vulnclass: 'sqli', severity: 'low', summary: 'Blind SQLi', state: 'confirmed', status: 'confirmed', merged_into: 0, dismissed: false, dismiss_reason: '' },
    ]
    const md = generateReport(findings)
    expect(md).toContain('Reflected XSS')
    expect(md.match(/\*\*Superseded:\*\* intent #7 was reopened for a redo/g)).toHaveLength(1)
  })
})

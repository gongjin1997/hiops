import type { RegionRuleInput } from '@/api/schema'
import type { Navigation } from '@/lib/auth'
import type { RegionRule } from '../api'
import L from './messages.json'

export function canManage(env: string, nav?: Navigation) {
  return (
    !!nav &&
    (nav.environmentId === undefined || nav.environmentId === env) &&
    Array.isArray(nav.permissions) &&
    nav.permissions.includes('cmdb.asset:read') &&
    nav.permissions.includes('cmdb.region:write')
  )
}

// The generated input uses unknown for nullable properties. Missing/null mean
// server defaults. A nonempty ID is opaque: never coerce or rewrite an edit URL.
export function ruleDefaults(input: Pick<RegionRuleInput, 'id' | 'priority' | 'enabled'>) {
  const id = input.id === undefined || input.id === null || input.id === '' ? undefined : input.id
  if (
    id !== undefined &&
    (typeof id !== 'string' ||
      !id.trim() ||
      /[\r\n\0]/.test(id) ||
      id === '.' ||
      id === '..' ||
      [...id].length > 128)
  )
    return
  let { priority, enabled } = input
  if (priority === undefined || priority === null || priority === 0) priority = 100
  if (
    typeof priority !== 'number' ||
    !Number.isInteger(priority) ||
    priority < 1 ||
    priority > 100000
  )
    return
  if (enabled === undefined || enabled === null) enabled = true
  if (typeof enabled !== 'boolean') return
  return { id, priority, enabled }
}

const strings = (v: unknown) =>
  v == null || (Array.isArray(v) && v.every((item) => typeof item === 'string'))
const text = (v: unknown) => v == null || typeof v === 'string'

export function validRule(row: RegionRule & { projectId?: unknown }, env: string) {
  if (!row || (row.projectId !== undefined && row.projectId !== env) || !ruleDefaults(row)?.id)
    return false
  return (
    typeof row.name === 'string' &&
    strings(row.cidrs) &&
    strings(row.hostnamePatterns) &&
    [
      row.targetRegion,
      row.targetSecurityZone,
      row.targetTopologyNode,
      row.description,
      row.updatedAt,
    ].every(text) &&
    (row.labels == null ||
      (typeof row.labels === 'object' &&
        !Array.isArray(row.labels) &&
        Object.values(row.labels).every((v) => typeof v === 'string')))
  )
}

export interface RuleForm {
  name: string
  priority?: number | null
  enabled: boolean
  cidrsText: string
  patternsText: string
  labels: { key: string; value: string }[]
  targetRegion?: string
  targetSecurityZone?: string
  targetTopologyNode?: string
  description?: string
}

export function draft(row: RegionRule | null): RuleForm {
  const { priority, enabled } = ruleDefaults(row ?? {})!
  return {
    name: row?.name ?? '',
    priority,
    enabled,
    cidrsText: row?.cidrs?.join('\n') ?? '',
    patternsText: row?.hostnamePatterns?.join('\n') ?? '',
    labels: Object.entries(row?.labels ?? {}).map(([key, value]) => ({ key, value })),
    targetRegion: row?.targetRegion || undefined,
    targetSecurityZone: row?.targetSecurityZone || undefined,
    targetTopologyNode: row?.targetTopologyNode || undefined,
    description: row?.description ?? '',
  }
}

// Match the existing splitLines normalization, retaining physical lines for 422 indices.
function lines(raw: string) {
  const first = new Map<string, number>()
  raw.split(/\r?\n/).forEach((line, i) => {
    const item = line.trim()
    if (item && !first.has(item)) first.set(item, i + 1)
  })
  return { values: [...first.keys()], rows: [...first.values()] }
}

export function submission(v: RuleForm) {
  const cidrs = lines(v.cidrsText)
  const patterns = lines(v.patternsText)
  const keys = v.labels.map((pair) => pair.key.trim())
  const labels = Object.fromEntries(v.labels.map(({ value }, i) => [keys[i], value.trim()]))
  const body = {
    name: v.name.trim(),
    priority: v.priority === 0 ? 100 : (v.priority ?? 100),
    enabled: v.enabled,
    cidrs: cidrs.values,
    hostnamePatterns: patterns.values,
    ...(keys.length ? { labels } : {}),
    targetRegion: v.targetRegion,
    targetSecurityZone: v.targetSecurityZone,
    targetTopologyNode: v.targetTopologyNode,
    description: (v.description ?? '').trim(),
  } satisfies RegionRuleInput
  return { body, keys, cidrs: cidrs.rows, hostnamePatterns: patterns.rows }
}

export function labelError(value: string, key: boolean, keys: string[] = []) {
  const trimmed = value.trim()
  if (
    !trimmed ||
    /[\r\n\0]/.test(value) ||
    new TextEncoder().encode(trimmed).length > (key ? 64 : 255) ||
    (key && keys.filter((k) => k.trim() === trimmed).length > 1)
  )
    return key ? L.labelKeyError : L.labelValueError
}

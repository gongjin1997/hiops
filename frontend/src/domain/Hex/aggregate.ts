import type { HexGroup, HexMode } from './HexGrid'

export const GROUP_THRESHOLD = 5000
export const KEYBOARD_LIMIT = 500

// 从需优先排查的状态到正常状态。未知值保持空心，单独计数，不能当作正常。
const priority: Record<HexMode, readonly string[]> = {
  node: ['err', 'warn', 'unknown', 'idle', 'ok'],
  check: [
    'err',
    'warn',
    'running',
    'unknown',
    'pending',
    'idle',
    'unconfigured',
    'waived',
    'skipped',
    'ok',
  ],
  run: ['err', 'warn', 'run', 'unknown', 'wait', 'skip', 'ok'],
  version: ['unknown', 'idle', 'v3', 'v2', 'v1'],
}

export interface GroupSummary {
  group: HexGroup
  state: string
  counts: Map<string, number>
  selected: number
  firstSelected?: string
}

/** 按传入的分组键保留身份，计数始终按成员计算，不受图例淡化、排序或同名组影响。 */
export function summarize(mode: HexMode, groups: HexGroup[], selected?: Set<string>) {
  const order = priority[mode]
  const summaries = new Map<string, GroupSummary>()
  let total = 0,
    errors = 0,
    warnings = 0
  for (const group of groups) {
    if (!group.items.length) continue
    const counts = new Map<string, number>()
    let picked = 0,
      firstSelected: string | undefined
    for (const item of group.items) {
      const key = order.includes(item.state) ? item.state : 'unknown'
      counts.set(key, (counts.get(key) ?? 0) + 1)
      if (selected?.has(item.id)) {
        picked++
        firstSelected ??= item.id
      }
    }
    const state = order.find((k) => counts.has(k))!
    summaries.set(group.key, { group, counts, state, selected: picked, firstSelected })
    total += group.items.length
    errors += counts.get('err') ?? 0
    warnings += counts.get('warn') ?? 0
  }
  return { summaries, total, errors, warnings }
}

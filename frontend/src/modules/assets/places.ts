// 主机的归属选项：区域、安全域来自基础数据，业务节点来自业务拓扑。
// 值用稳定的编号，不用名称；业务节点写全路径，同名节点也分得清。
import type { MasterDataItem } from '@/api/schema'
import type { Kind } from '@/lib/kind'
import type { TopologyNode } from './api'

export interface Place {
  value: string
  label: string
}

/** 业务拓扑、基础数据的每一层对应哪种图标。 */
export const nodeKinds: Record<TopologyNode['level'], Kind> = {
  business: 'business',
  cluster: 'set',
  module: 'module',
}
export const placeKinds: Record<MasterDataItem['level'], Kind> = {
  enterprise: 'enterprise',
  region: 'region',
  security_domain: 'zone',
}

// 各企业的区域可以同名。只在有歧义时补企业名。
function regionLabels(rows: MasterDataItem[]) {
  const names = new Map(rows.map((m) => [m.id, m.name]))
  const seen = new Set<string>()
  const duplicate = new Set<string>()
  for (const m of rows)
    if (m.level === 'region') {
      if (seen.has(m.name)) duplicate.add(m.name)
      seen.add(m.name)
    }
  for (const m of rows)
    if (m.level === 'region' && duplicate.has(m.name) && names.has(m.parentId)) {
      names.set(m.id, `${names.get(m.parentId)} / ${m.name}`)
    }
  return names
}

export function regionPlaces(rows: MasterDataItem[] = []): Place[] {
  const labels = regionLabels(rows)
  return rows
    .filter((m) => m.level === 'region')
    .map((m) => ({ value: m.id, label: labels.get(m.id)! }))
}

export function zonePlaces(rows: MasterDataItem[] = [], region?: string): Place[] {
  const names = regionLabels(rows)
  return rows
    .filter((m) => m.level === 'security_domain' && (!region || m.parentId === region))
    .map((m) => ({
      value: m.id,
      label: [names.get(m.parentId), m.name].filter(Boolean).join(' / '),
    }))
}

// 断开缺失的上级和环。正常子节点仍留在对应父节点下。
export function parentIds(rows: readonly { id: string; parentId: string }[]) {
  const ids = new Set(rows.map((r) => r.id))
  const parents = new Map<string, string>()
  for (const r of rows) if (r.parentId && ids.has(r.parentId)) parents.set(r.id, r.parentId)
  const done = new Set<string>()
  for (const { id } of rows) {
    if (done.has(id)) continue
    const path = new Map<string, number>()
    let at: string | undefined = id
    while (at && !done.has(at)) {
      const start = path.get(at)
      if (start !== undefined) {
        for (const [key, i] of path) if (i >= start) parents.delete(key)
        break
      }
      path.set(at, path.size)
      at = parents.get(at)
    }
    for (const key of path.keys()) done.add(key)
  }
  return parents
}

/** 每个业务节点从最上层写起的路径。 */
export function topologyPlaces(rows: TopologyNode[] = []): Place[] {
  const parents = parentIds(rows)
  const labels = new Map(rows.map((row) => [row.id, row.name]))
  return rows.map((row) => {
    const path = [row.name]
    for (let id = parents.get(row.id); id; id = parents.get(id)) path.push(labels.get(id)!)
    return { value: row.id, label: path.reverse().join(' / ') }
  })
}

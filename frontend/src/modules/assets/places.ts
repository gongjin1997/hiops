// 主机的归属选项：区域、安全域来自基础数据，业务节点来自业务拓扑。
// 值用稳定的编号，不用名称；业务节点写全路径，同名节点也分得清。
import type { Kind } from '@/lib/kind'
import type { MasterDataItem, TopologyNode } from './api'

export interface Place {
  value: string
  label: string
}

// 同一企业下区域名唯一，同一区域下安全域名唯一。重名时显示完整上级路径。
export function masterPlaces(rows: MasterDataItem[] = [], level: MasterDataItem['level']): Place[] {
  const byID = new Map(rows.map((m) => [m.id, m]))
  const options = rows.filter((m) => m.level === level)
  const counts = new Map<string, number>()
  for (const m of options) counts.set(m.name, (counts.get(m.name) ?? 0) + 1)
  return options.map(({ id, name, parentId }) => {
    const parent = byID.get(parentId)
    if (!parent || counts.get(name) === 1) return { value: id, label: name }
    const company = byID.get(parent.parentId)
    return { value: id, label: [company?.name, parent.name, name].filter(Boolean).join(' / ') }
  })
}

const levelKinds: Record<string, Kind> = {
  business: 'business',
  cluster: 'set',
  module: 'module',
}
export const levelKind = (level?: string): Kind => levelKinds[level ?? ''] ?? 'other'

export const masterKind = (type: MasterDataItem['level']): Kind =>
  type === 'security_domain' ? 'zone' : type

/** 每个业务节点从最上层写起的路径。上级缺失或成环时到断开的地方为止。 */
export function topologyPlaces(rows: TopologyNode[] | undefined): Place[] {
  const byId = new Map((rows ?? []).map((n) => [n.id, n]))
  return (rows ?? []).map((n) => {
    const path = [n.name]
    const seen = new Set([n.id])
    for (let up = byId.get(n.parentId); up && !seen.has(up.id); up = byId.get(up.parentId)) {
      seen.add(up.id)
      path.push(up.name)
    }
    return { value: n.id, label: path.reverse().join(' / ') }
  })
}

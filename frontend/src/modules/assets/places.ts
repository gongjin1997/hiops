// 主机的归属选项：区域、安全域来自基础数据，业务节点来自业务拓扑。
// 值用稳定的编号，不用名称；业务节点写全路径，同名节点也分得清。
import type { Kind } from '@/lib/kind'
import type { MasterDataItem, TopologyNode } from './api'

export interface Place {
  value: string
  label: string
}

export const masterPlaces = (
  rows: MasterDataItem[] | undefined,
  level: MasterDataItem['sourceType'],
): Place[] =>
  (rows ?? [])
    .filter((m) => m.sourceType === level)
    .map((m) => ({ value: m.id, label: m.sourceName }))

const levelKinds: Record<string, Kind> = {
  business: 'business',
  cluster: 'set',
  module: 'module',
}
export const levelKind = (level?: string): Kind => levelKinds[level ?? ''] ?? 'other'

export const masterKind = (type: MasterDataItem['sourceType']): Kind =>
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

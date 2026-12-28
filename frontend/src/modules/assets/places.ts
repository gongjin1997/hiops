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

export const regionPlaces = (rows: MasterDataItem[] = []): Place[] =>
  rows.filter((m) => m.level === 'region').map((m) => ({ value: m.id, label: m.name }))

/** 安全域带上区域名称：不同区域里常有同名的安全域。选了区域时只列它里面的。 */
export function zonePlaces(rows: MasterDataItem[] = [], region?: string): Place[] {
  const names = new Map(rows.map((m) => [m.id, m.name]))
  return rows
    .filter((m) => m.level === 'security_domain' && (!region || m.parentId === region))
    .map((m) => ({ value: m.id, label: `${names.get(m.parentId)} / ${m.name}` }))
}

/** 每个业务节点从最上层写起的路径。 */
export function topologyPlaces(rows: TopologyNode[] = []): Place[] {
  const byId = new Map(rows.map((n) => [n.id, n]))
  const path = (n: TopologyNode): string => {
    const up = byId.get(n.parentId)
    return up ? `${path(up)} / ${n.name}` : n.name
  }
  return rows.map((n) => ({ value: n.id, label: path(n) }))
}

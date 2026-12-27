// 主机的归属选项：区域、安全域来自基础数据，业务节点来自业务拓扑。
// 值用稳定的编号，不用名称；业务节点写全路径，同名节点也分得清。
import { isKind, type Kind } from '@/lib/kind'
import { masterLevel, type MasterDataItem, type MasterLevel, type TopologyNode } from './api'

export interface Place {
  value: string
  label: string
}

const masterLabel = (m: MasterDataItem) => m.sourceName || m.code || m.sourceId || m.id
const masterRef = (m: MasterDataItem) => m.sourceId || m.id

export const masterPlaces = (rows: MasterDataItem[] | undefined, level: MasterLevel): Place[] =>
  (rows ?? [])
    .filter((m) => masterLevel(m.sourceType) === level)
    .map((m) => ({ value: masterRef(m), label: masterLabel(m) }))

/** 主机上存的可能是基础数据的编号或来源编号，统一成选项里的值。 */
export function masterValue(rows: MasterDataItem[] | undefined, ref: string | undefined) {
  if (!ref) return undefined
  const hit = rows?.find((m) => m.sourceId === ref || m.id === ref)
  return hit ? masterRef(hit) : ref
}

const levelKinds: Record<string, Kind> = {
  business: 'business',
  biz: 'business',
  cluster: 'set',
  set: 'set',
  module: 'module',
}
/** 业务拓扑的层级对应哪种图标。一般是业务、集群、模块，也有按区域、安全域分层的。 */
export function levelKind(level: string | undefined): Kind {
  const key = level?.trim().toLowerCase() ?? ''
  return levelKinds[key] ?? (isKind(key) ? key : 'other')
}

const masterKinds: Record<MasterLevel, Kind> = {
  enterprise: 'enterprise',
  region: 'region',
  zone: 'zone',
  other: 'other',
}
export const masterKind = (type: string | undefined): Kind => masterKinds[masterLevel(type)]

/** 早先有的地方存的是节点名称：没有重名时换成编号，对不上的原样返回。 */
export function topologyValue(rows: TopologyNode[] | undefined, ref: string | undefined) {
  if (!ref) return undefined
  if (rows?.some((n) => n.id === ref)) return ref
  const named = (rows ?? []).filter((n) => n.name === ref)
  return named.length === 1 ? named[0].id : ref
}

/** 每个业务节点从最上层写起的路径。上级缺失或成环时到断开的地方为止。 */
export function topologyPlaces(rows: TopologyNode[] | undefined): Place[] {
  const byId = new Map((rows ?? []).map((n) => [n.id, n]))
  return (rows ?? []).map((n) => {
    const path = [n.name || n.id]
    const seen = new Set([n.id])
    for (
      let up = byId.get(n.parentId ?? '');
      up && !seen.has(up.id);
      up = byId.get(up.parentId ?? '')
    ) {
      seen.add(up.id)
      path.unshift(up.name || up.id)
    }
    return { value: n.id, label: path.join(' / ') }
  })
}

// 左栏的树：业务拓扑（业务、集群、模块）或资源分组（企业、区域、安全域），和每个节点下有哪些主机。
import type { MasterDataItem } from '@/api/schema'
import { msg } from '@/i18n'
import type { TreeItem } from '@/kit'
import type { Host, TopologyNode } from './api'
import { nodeKinds, placeKinds } from './places'

export type TreeKind = 'business' | 'resource'
export const ALL = 'all'
export const UNASSIGNED = 'unassigned'

export interface AssetNode extends TreeItem {
  children: AssetNode[]
  /** 这个节点和它全部下级的主机 */
  hostIds: Set<string>
  parent?: AssetNode
  business?: TopologyNode
  resource?: MasterDataItem
}

export function levelName({ business, resource }: AssetNode) {
  if (business) return msg.assets.topology.business.levels[business.level]
  return resource && msg.config.masterData.levels[resource.level]
}

const node = (key: string, label: string): AssetNode => ({
  key,
  label,
  children: [],
  hostIds: new Set(),
})

export function assetTree(
  kind: TreeKind,
  business: TopologyNode[],
  resources: MasterDataItem[],
  hosts: Host[],
) {
  const root = node(ALL, msg.assets.hosts.allHosts)
  const loose = node(UNASSIGNED, msg.assets.hosts.unassigned)
  const byKey = new Map([
    [ALL, root],
    [UNASSIGNED, loose],
  ])
  const nodes =
    kind === 'business'
      ? business.map((row) => ({
          ...node(row.id, row.name),
          kind: nodeKinds[row.level],
          business: row,
        }))
      : resources.map((row) => ({
          ...node(row.id, row.name),
          kind: placeKinds[row.level],
          keywords: row.code,
          resource: row,
        }))
  for (const item of nodes) byKey.set(item.key, item)

  root.children.push(loose)
  for (const item of nodes as AssetNode[]) {
    const record = (item.business ?? item.resource)!
    item.parent = byKey.get(record.parentId)
    item.title = [item.label, levelName(item), record.description].filter(Boolean).join(' · ')
    ;(item.parent ?? root).children.push(item)
  }

  for (const host of hosts) {
    root.hostIds.add(host.id)
    // 归在最细的一层，再往上算进每一级
    const at = kind === 'business' ? host.topologyNodeId : host.securityZoneId || host.regionId
    let item: AssetNode | undefined = byKey.get(at ?? '') ?? loose
    for (; item; item = item.parent) item.hostIds.add(host.id)
  }
  for (const item of byKey.values()) item.count = item.hostIds.size
  return { root, byKey, nodes: nodes as AssetNode[] }
}

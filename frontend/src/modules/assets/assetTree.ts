import { msg } from '@/i18n'
import type { Host, MasterDataItem, TopologyNode } from './api'
import M from './treeMessages.json'
import { levelKind, masterKind } from './places'
import { type TreeItem } from '@/kit'

export type TreeKind = 'business' | 'resource'
export const ALL = 'all'
export const UNASSIGNED = 'unassigned'

export interface AssetNode extends TreeItem {
  children: AssetNode[]
  hostIds: Set<string>
  parent?: string
  level?: string
  description?: string
  business?: TopologyNode
  resource?: MasterDataItem
  unresolved?: boolean
}

function node(key: string, label: string): AssetNode {
  return { key, label, children: [], hostIds: new Set() }
}

const T = msg.assets.topology

export function levelName(item: AssetNode) {
  const resource = item.resource
  if (resource) return msg.config.masterData.types[resource.sourceType]
  if (!item.level) return T.business.noLevel
  const kind = levelKind(item.level)
  return T.business.levels[item.level] || (kind === 'other' ? item.level : msg.kinds[kind])
}

export function assetTree(
  kind: TreeKind,
  business: TopologyNode[],
  resources: MasterDataItem[],
  hosts: Host[],
) {
  const root = node(ALL, msg.assets.hosts.allHosts)
  const loose = node(UNASSIGNED, msg.assets.hosts.unassigned)
  const byKey = new Map<string, AssetNode>([
    [ALL, root],
    [UNASSIGNED, loose],
  ])
  const ids = new Map<string, AssetNode>()
  const parents = new Map<AssetNode, string>()
  const nodes: AssetNode[] = []

  if (kind === 'business') {
    for (const row of business) {
      const item = node('biz:' + encodeURIComponent(row.id), row.name)
      item.business = row
      item.level = row.level
      item.kind = levelKind(row.level)
      item.description = row.description || undefined
      nodes.push(item)
      byKey.set(item.key, item)
      ids.set(row.id, item)
      if (row.parentId) parents.set(item, row.parentId)
    }
  } else {
    for (const row of resources) {
      const item = node('res:' + encodeURIComponent(row.id), row.sourceName)
      item.resource = row
      item.kind = masterKind(row.sourceType)
      item.keywords = row.code
      item.description = row.description || undefined
      nodes.push(item)
      byKey.set(item.key, item)
      ids.set(row.id, item)
      if (row.parentId) parents.set(item, row.parentId)
    }
  }
  for (const [item, parent] of parents) {
    item.parent = ids.get(parent)?.key
    if (!item.parent) item.unresolved = true
  }

  // 保留接口遍历次序。父级不存在、指向自身或成环时不按名称或类型编造关系。
  const done = new Set<AssetNode>()
  for (const item of nodes) {
    const path = new Map<AssetNode, number>()
    let current: AssetNode | undefined = item
    while (current && !done.has(current)) {
      if (path.has(current)) {
        for (const [entry, i] of path)
          if (i >= path.get(current)!) {
            entry.parent = undefined
            entry.unresolved = true
          }
        break
      }
      path.set(current, path.size)
      current = current.parent ? byKey.get(current.parent) : undefined
    }
    path.forEach((_, entry) => done.add(entry))
  }
  for (const item of nodes) {
    const parent = item.parent && byKey.get(item.parent)
    ;(parent || root).children.push(item)
    item.title = [item.label, levelName(item), item.unresolved && M.unresolved, item.description]
      .filter(Boolean)
      .join(' · ')
  }

  for (const host of hosts) {
    root.hostIds.add(host.id)
    const refs =
      kind === 'business'
        ? [host.topologyNodeId]
        : [host.enterpriseId, host.regionId, host.securityZoneId]
    // 仍有归属但节点未返回时，只计入全部主机。
    if (!refs.some(Boolean)) loose.hostIds.add(host.id)
    for (const ref of refs) if (ref) ids.get(ref)?.hostIds.add(host.id)
  }
  function rollup(item: AssetNode) {
    for (const child of item.children) {
      rollup(child)
      if (item !== root) child.hostIds.forEach((id) => item.hostIds.add(id))
    }
    item.count = item.hostIds.size
  }
  root.children.unshift(loose)
  rollup(root)
  return {
    root,
    byKey,
    nodes,
    unresolved: nodes.some((x) => x.unresolved),
    /** 按记录编号找节点：别的页面只知道编号，不知道树里的地址 */
    find: (id: string) => ids.get(id),
  }
}

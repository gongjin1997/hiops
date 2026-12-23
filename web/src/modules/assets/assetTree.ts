import { msg } from '@/i18n'
import {
  masterLevel,
  type Host,
  type MasterDataItem,
  type TopologyBranch,
  type TopologyNode,
} from './api'
import M from './treeMessages.json'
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

const str = (v: unknown) => (typeof v === 'string' ? v.trim() : '')
const T = msg.assets.topology

export function levelName(item: AssetNode) {
  const resource = item.resource
  if (resource)
    return resource.sourceType === 'account'
      ? M.account
      : T.resource.levels[masterLevel(resource.sourceType)]
  return T.business.levels[item.level ?? ''] || item.level || msg.common.empty
}

// 同名的节点不能靠名称确定唯一归属。保留原始记录 ID 和旧 sourceId / instId 的独立索引。
function index() {
  const records = new Map<string, AssetNode | null>()
  return {
    add: (raw: unknown, item: AssetNode) => {
      const key = str(raw)
      if (key) records.set(key, records.has(key) && records.get(key) !== item ? null : item)
    },
    get: (raw: unknown) => records.get(str(raw)),
  }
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
  const ids = index()
  const names = index()
  const regions = index()
  const zones = index()
  const parents = new Map<AssetNode, string>()
  const explicit = new Map<string, Set<AssetNode>>()
  const nodes: AssetNode[] = []

  function addBranch(record: TopologyBranch, key: string, parent?: AssetNode) {
    const label = str(record.name) || str(record.objName) || str(record.instName)
    const item = node(key, label || record.id || record.instId || M.unlabelled)
    nodes.push(item)
    byKey.set(key, item)
    item.level = str(record.level)
    item.description = str(record.description) || undefined
    item.keywords = [record.instName, record.objName].filter(Boolean).join(' ')
    ids.add(record.id, item)
    ids.add(record.instId, item)
    names.add(label, item)
    if (parent) item.parent = parent.key
    else if (str(record.parentId)) parents.set(item, str(record.parentId))
    for (const id of Array.isArray(record.hostIds) ? record.hostIds : []) {
      const set = explicit.get(id) ?? new Set<AssetNode>()
      set.add(item)
      explicit.set(id, set)
    }
    // 内嵌节点的定位符只用于地址，绝不把它提交为可写记录 ID。
    const used = new Set<string>()
    if (Array.isArray(record.child))
      record.child.forEach((child, i) => {
        if (!child || typeof child !== 'object') return
        const identity = str(child.id) || str(child.instId)
        const part =
          identity && !used.has(identity) ? 'id:' + encodeURIComponent(identity) : 'index:' + i
        used.add(identity)
        addBranch(child, key + '/' + part, item)
      })
    return item
  }

  if (kind === 'business') {
    for (const row of business) {
      const item = addBranch(row, 'biz:' + encodeURIComponent(row.id))
      item.business = row
    }
  } else {
    for (const row of resources) {
      const label =
        str(row.sourceName) ||
        str(row.code) ||
        str(row.sourceObj?.data) ||
        str(row.sourceId) ||
        row.id
      const item = node('res:' + encodeURIComponent(row.id), label)
      item.resource = row
      item.keywords = [str(row.code), str(row.sourceObj?.data)].join(' ')
      item.description = str(row.description) || undefined
      nodes.push(item)
      byKey.set(item.key, item)
      ids.add(row.sourceId, item)
      ids.add(row.id, item)
      const level = masterLevel(row.sourceType)
      if (level === 'region') regions.add(label, item)
      if (level === 'zone') zones.add(label, item)
      const parent = str(row.sourceParentId) || str(row.parentId)
      if (parent && parent !== 'default') parents.set(item, parent)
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
    item.title = [
      item.label,
      levelName(item),
      item.unresolved && M.unresolved,
      !item.business && !item.resource && M.legacy,
      item.description,
    ]
      .filter(Boolean)
      .join(' · ')
  }

  let ambiguous = false
  for (const host of hosts) {
    root.hostIds.add(host.id)
    let conflict = false
    const targets = new Set<AssetNode>()
    const attach = (item?: AssetNode | null) => {
      if (item) targets.add(item)
      if (item === null) conflict = true
    }
    if (kind === 'business') {
      explicit.get(host.id)?.forEach(attach)
      for (const ref of [host.topologyNode, host.businessGroup]) {
        if (ref) {
          const exact = ids.get(ref)
          attach(exact === undefined ? names.get(ref) : exact)
        }
      }
    } else {
      if (host.enterpriseId) attach(ids.get(host.enterpriseId))
      attach(host.regionId ? ids.get(host.regionId) : regions.get(host.regionName))
      attach(host.securityZoneId ? ids.get(host.securityZoneId) : zones.get(host.securityZoneName))
    }
    // 缺少可见节点并不表示主机未归入任何分组。
    const hasReference =
      kind === 'business'
        ? host.businessGroup || host.topologyNode
        : host.enterpriseId ||
          host.regionId ||
          host.regionName ||
          host.securityZoneId ||
          host.securityZoneName
    if (!targets.size) {
      if (conflict) ambiguous = true
      if (conflict || !hasReference) loose.hostIds.add(host.id)
    }
    targets.forEach((target) => target.hostIds.add(host.id))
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
  return { root, byKey, nodes, ambiguous, unresolved: nodes.some((x) => x.unresolved) }
}

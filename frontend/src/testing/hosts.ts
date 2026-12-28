// 假的主机、业务拓扑和基础数据。字段按接口类型写全：接口变了，类型检查先在这里报错。
import type { CMDBTopologyNode, MasterDataItem } from '@/api/schema'
import type { Host } from '@/lib/query/hosts'

/** 一台没接入 hiops-agent 的在用主机；接入了的写 nodeId 和 nodeOnline。 */
export const hostOf = (id: string, extra: Partial<Host> = {}): Host => ({
  id,
  hostName: `host-${id}`,
  address: '192.0.2.1',
  lifecycleStatus: 'active',
  labels: {},
  nodeOnline: false,
  locationManual: false,
  topologyManual: false,
  revision: 1,
  ...extra,
})

export const online = (id: string, extra: Partial<Host> = {}) =>
  hostOf(id, { nodeId: `n-${id}`, nodeOnline: true, ...extra })

const saved = { description: '', updatedAt: '2026-10-01T08:00:00Z', updatedBy: 'u1' }

export const nodeOf = (
  id: string,
  level: CMDBTopologyNode['level'],
  name: string,
  parentId = '',
): CMDBTopologyNode => ({ id, level, name, parentId, ...saved })

export const placeOf = (
  id: string,
  level: MasterDataItem['level'],
  name: string,
  parentId = '',
  extra: Partial<MasterDataItem> = {},
): MasterDataItem => ({
  id,
  level,
  name,
  parentId,
  code: '',
  groupCount: 0,
  hostCount: 0,
  ruleCount: 0,
  ...saved,
  ...extra,
})

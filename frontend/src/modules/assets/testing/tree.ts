// 业务拓扑测试共用的一小棵树、基础数据和主机
import { list, mountEnv } from '@/testing/env'
import type { MasterDataItem } from '@/api/schema'
import { screen } from '@testing-library/react'
import { Component } from '../routes'

export const READ = ['cmdb.asset:read', 'config.item:read']
export const WRITE = [...READ, 'cmdb.asset:write']

export const nodes = [
  { id: 'p', name: 'Alpha业务', level: 'business', description: '核心', editable: true },
  { id: 'c', name: '集群', parentId: 'p', level: 'cluster', editable: true },
  { id: 'l', name: '模块', parentId: 'c', level: 'module', editable: true },
  { id: 'b', name: 'Beta业务', level: 'business', editable: true },
]
const count = { description: '', hostCount: 0, ruleCount: 0, updatedAt: '', updatedBy: '' }
export const master: MasterDataItem[] = [
  { id: 't', name: '企业甲', level: 'enterprise', parentId: '', code: '', ...count },
  { id: 'r', name: '区域甲', level: 'region', parentId: 't', code: 'NORTH', ...count },
  { id: 'z', name: '内网', level: 'security_domain', parentId: 'r', code: '', ...count },
]
const host = (id: string, extra: object = {}) => ({
  id,
  hostName: `host-${id}`,
  address: '192.0.2.1',
  lifecycleStatus: 'active',
  channelType: 'none',
  revision: 1,
  ...extra,
})
export const hosts = [
  host('one', { topologyNodeId: 'l', topologyNodeName: '模块', regionId: 'r' }),
  host('two', { topologyNodeId: 'l', topologyNodeName: '模块' }),
  host('free'),
]

export const mountTree = (at: string, perms = READ, routes = {}) =>
  mountEnv({
    page: Component,
    at: `assets/${at}`,
    perms,
    routes: {
      '/cmdb/topology': list(nodes),
      '/master-data': list(master),
      '/hosts': list(hosts),
      ...routes,
    },
  })

export const item = (name: string) => screen.getByRole('treeitem', { name })
export const seen = (name: string) => screen.findByRole('treeitem', { name })

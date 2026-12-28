// 业务拓扑测试共用的一小棵树、基础数据和主机
import { list, mountEnv } from '@/testing/env'
import { screen } from '@testing-library/react'
import { Component } from '../routes'

export const READ = ['cmdb.asset:read', 'config.item:read']
export const WRITE = [...READ, 'cmdb.asset:write']

export const nodes = [
  { id: 'p', name: 'Alpha业务', level: 'business', description: '核心' },
  { id: 'c', name: '集群', parentId: 'p', level: 'cluster' },
  { id: 'l', name: '模块', parentId: 'c', level: 'module' },
  { id: 'b', name: 'Beta业务', level: 'business' },
]
const masterBase = {
  appId: 'lab',
  parentId: '',
  code: '',
  description: '',
  childCount: 0,
  hostCount: 0,
  ruleCount: 0,
  referenceCount: 0,
  updatedBy: 'test',
  createDate: '2026-01-01T00:00:00Z',
}
export const master = [
  { ...masterBase, id: 't', sourceName: '企业甲', sourceType: 'enterprise', childCount: 1 },
  {
    ...masterBase,
    id: 'r',
    sourceName: '区域甲',
    parentId: 't',
    code: 'NORTH',
    sourceType: 'region',
    childCount: 1,
  },
  { ...masterBase, id: 'z', sourceName: '内网', parentId: 'r', sourceType: 'security_domain' },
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

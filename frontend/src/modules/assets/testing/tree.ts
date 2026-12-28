// 资产页面测试共用的一小棵树、基础数据和主机
import { list, mountEnv } from '@/testing/env'
import { hostOf, nodeOf, placeOf } from '@/testing/hosts'
import { screen } from '@testing-library/react'
import { Component } from '../routes'

export const READ = ['cmdb.asset:read', 'config.item:read']
export const WRITE = [...READ, 'cmdb.asset:write']

export const nodes = [
  { ...nodeOf('p', 'business', 'Alpha业务'), description: '核心' },
  nodeOf('c', 'cluster', '集群', 'p'),
  nodeOf('l', 'module', '模块', 'c'),
  nodeOf('b', 'business', 'Beta业务'),
]
export const master = [
  placeOf('t', 'enterprise', '企业甲'),
  placeOf('r', 'region', '区域甲', 't', { code: 'NORTH' }),
  placeOf('z', 'security_domain', '内网', 'r'),
  placeOf('r2', 'region', '区域乙', 't'),
  placeOf('z2', 'security_domain', '外网', 'r2'),
]
export const hosts = [
  hostOf('one', { topologyNodeId: 'l', topologyNodeName: '模块', regionId: 'r' }),
  hostOf('two', { topologyNodeId: 'l', topologyNodeName: '模块' }),
  hostOf('free'),
]

/** 打开资产管理的一个页面；at 是 assets/ 后面的地址。 */
export const mountAssets = (
  at: string,
  perms = READ,
  routes: object = {},
  env: { class?: string; name?: string } = {},
) =>
  mountEnv({
    page: Component,
    at: `assets/${at}`,
    perms,
    env,
    routes: {
      '/cmdb/topology': list(nodes),
      '/master-data': list(master),
      '/hosts': list(hosts),
      ...routes,
    },
  })

export const item = (name: string) => screen.getByRole('treeitem', { name })
export const seen = (name: string) => screen.findByRole('treeitem', { name })

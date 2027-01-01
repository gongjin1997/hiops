import { expect, it } from 'vitest'
import { switchEnvPath } from '@/lib/env'

const next = (path: string, query = '', list = path) =>
  switchEnvPath('/console/env/a/' + path, query, 'b', list)

it.each([
  ['delivery/projects/lab/precheck', 'delivery/projects'],
  ['apps/workflows/runs/lab', 'apps/workflows'],
  ['assets/nodes/agents/lab', 'assets/nodes'],
  ['assets/hosts/lab/services', 'assets/hosts'],
  ['apps/templates/lab/edit', 'apps/templates'],
  ['apps/records/new', 'apps/records'],
  ['api/calls/lab', 'api/calls'],
  ['config/items/lab', 'config/items'],
])('切换环境不保留对象路径 %s 或附带的查询', (path, list) => {
  expect(next(path, '?id=lab&precheckId=r', list)).toBe('/console/env/b/' + list)
})

it.each([
  ['apps/templates/groups', 'apps/templates'],
  ['apps/templates/software', 'apps/templates'],
  ['apps/templates/components', 'apps/templates'],
  ['apps/workflows/schedules', 'apps/workflows'],
  ['assets/nodes/inspection', 'assets/nodes'],
  ['delivery/projects/planning/service', 'delivery/projects'],
  ['delivery/projects/ledger', 'delivery/projects'],
  ['assets/topology/region', 'assets/topology'],
  ['config/manifests', 'config/manifests'],
])('切换环境保留分区 %s 和重复筛选', (path, list) => {
  expect(next(path, '?q=abc&tag=x&tag=y&pageSize=50&page=8&before=old', list)).toBe(
    '/console/env/b/' + path + '?q=abc&tag=x&tag=y&pageSize=50',
  )
})

it.each([
  ['api/apis', 'appId'],
  ['api/calls', 'ruleId'],
  ['assets/hosts', 'treeEnv=a&node'],
  ['assets/topology', 'treeEnv=a&node'],
  ['config/items', 'label'],
  ['delivery/projects/planning', 'versionId'],
  ['delivery/projects/planning/environment', 'versionId'],
  ['delivery/versions', 'service'],
  ['monitor/alerts', 'checkId'],
  ['monitor/checks', 'check'],
  ['monitor/metrics', 'route'],
  ['ops/commands', 'scriptId'],
  ['apps/records', 'application'],
  ['apps/records', 'serviceName'],
  ['apps/records', 'publish'],
])('切换环境只去掉 %s 的对象筛选和旧位置', (path, key) => {
  expect(next(path, '?' + key + '=lab&status=running&before=old&page=2')).toBe(
    '/console/env/b/' + path + '?status=running',
  )
})

it('切换环境后服务清单详情回到清单列表，数字页码和只含游标的地址都回到首页', () => {
  expect(next('config/manifests/erp/orders', '?rev=7', 'config/manifests')).toBe(
    '/console/env/b/config/manifests',
  )
  expect(next('delivery/projects', '?page=4')).toBe('/console/env/b/delivery/projects')
  expect(next('apps/records', '?before=x')).toBe('/console/env/b/apps/records')
  const path = '/console/env/b/monitor/checks'
  expect(switchEnvPath(path, '?check=one', 'b', 'monitor/checks')).toBe(path + '?check=one')
})

it('编辑步骤组件时切换环境回到组件列表，不携带原环境的编号', () => {
  expect(next('apps/templates/components/c1/edit', '?from=c2', 'apps/templates')).toBe(
    '/console/env/b/apps/templates/components',
  )
})

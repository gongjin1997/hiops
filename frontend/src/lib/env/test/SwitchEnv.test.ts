import { expect, it } from 'vitest'
import { switchEnvPath } from '@/lib/env'

const next = (path: string, query = '', list = path) =>
  switchEnvPath('/console/env/a/' + path, query, 'b', list)

it.each([
  ['delivery/projects/lab/precheck', 'delivery/projects'],
  ['release/workflows/runs/lab', 'release/workflows'],
  ['assets/nodes/agents/lab', 'assets/nodes'],
  ['assets/hosts/lab/services', 'assets/hosts'],
  ['apps/templates/lab/edit', 'apps/templates'],
  ['apps/stacks/new', 'apps/stacks'],
  ['api/calls/lab', 'api/calls'],
  ['config/items/lab', 'config/items'],
])('切换环境不保留对象路径 %s 或附带的查询', (path, list) => {
  expect(next(path, '?id=lab&precheckId=r', list)).toBe('/console/env/b/' + list)
})

it.each([
  ['delivery/params/certs', 'delivery/params'],
  ['assets/nodes/inspection', 'assets/nodes'],
  ['assets/topology/region', 'assets/topology'],
  ['config/files/manifests', 'config/files'],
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
  ['monitor/alerts', 'checkId'],
  ['monitor/checks', 'check'],
  ['monitor/metrics', 'route'],
  ['ops/commands', 'scriptId'],
  ['release/releases', 'application'],
])('切换环境只去掉 %s 的对象筛选和旧位置', (path, key) => {
  expect(next(path, '?' + key + '=lab&status=running&before=old&page=2')).toBe(
    '/console/env/b/' + path + '?status=running',
  )
})

it('切换环境后服务清单详情回到清单列表，数字页码和只含游标的地址都回到首页', () => {
  expect(next('config/files/manifests/orders', '?rev=7', 'config/files')).toBe(
    '/console/env/b/config/files/manifests',
  )
  expect(next('delivery/projects', '?page=4')).toBe('/console/env/b/delivery/projects')
  expect(next('apps/stacks', '?before=x')).toBe('/console/env/b/apps/stacks')
  const path = '/console/env/b/monitor/checks'
  expect(switchEnvPath(path, '?check=one', 'b', 'monitor/checks')).toBe(path + '?check=one')
})

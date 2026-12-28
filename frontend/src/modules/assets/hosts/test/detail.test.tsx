// 主机详情：归属是谁定的，hiops-agent 按权限显示，各分区的空状态
import { cleanup, fireEvent, screen, waitFor } from '@testing-library/react'
import { expect, it } from 'vitest'
import { msg } from '@/i18n'
import { list, refuse } from '@/testing/env'
import { online } from '@/testing/hosts'
import { mountAssets } from '../../testing/tree'

const D = msg.assets.hostDetail
const O = D.overview
const P = D.agent
const READ = ['cmdb.asset:read']
const host = online('h1', { hostName: 'api_01', nodeId: 'n1' })
const mount = (at: string, perms = READ, routes = {}) =>
  mountAssets(`hosts/h1/${at}`, perms, {
    '/hosts/h1': host,
    '/nodes': list([
      { id: 'n1', name: 'api_01', state: 'online', lastSeen: new Date().toISOString() },
    ]),
    ...routes,
  })
const panel = () => screen.findByRole('heading', { name: P.title })

it('没有节点权限时不去读节点，在不在线看主机资料，也没有操作', async () => {
  const { reads } = mount('overview')
  await panel()
  // 左栏摘要和 hiops-agent 分区各写一次
  expect(screen.getAllByText(msg.status.agent.online)).toHaveLength(2)
  expect(reads('/nodes')).toBe(0)
  expect(screen.queryByRole('button', { name: P.rotate })).toBeNull()
})

it('节点名称点进节点详情；能管理节点时可以轮换凭据', async () => {
  const { at } = mount('overview', [...READ, 'node.agent:read', 'node.agent:write'])
  expect(await screen.findByRole('button', { name: P.rotate })).toBeTruthy()
  fireEvent.click(await screen.findByRole('link', { name: 'api_01' }))
  await waitFor(() => expect(at()).toBe('assets/nodes/agents/n1'))
})

it('没接入的主机写明并给接入入口；退役的不给', async () => {
  const bare = { ...host, nodeId: undefined, nodeOnline: false }
  const perms = [...READ, 'node.agent:read', 'node.agent:write']
  mount('overview', perms, { '/hosts/h1': bare })
  expect(await screen.findByRole('button', { name: P.enroll })).toBeTruthy()
  expect(screen.getAllByText(msg.assets.access.none)).toHaveLength(2)
  cleanup()
  mount('overview', perms, { '/hosts/h1': { ...bare, lifecycleStatus: 'retired' } })
  await panel()
  expect(screen.queryByRole('button', { name: P.enroll })).toBeNull()
})

it('归属写明是人工选的还是哪条规则定的；没归类的不写', async () => {
  mount('overview', READ, {
    '/hosts/h1': {
      ...host,
      topologyNodeId: 'l',
      topologyNodeName: '模块',
      topologyManual: true,
      regionId: 'r',
      regionName: '区域甲',
      ruleName: '华东内网',
    },
  })
  expect(await screen.findByText(O.manual)).toBeTruthy()
  expect(screen.getByText(O.byRule('华东内网'))).toBeTruthy()
  expect(screen.getByRole('link', { name: '模块' }).getAttribute('href')).toContain('node=l')
})

it('没有采集到配置时说明怎么会有，不写成 0；采集到了写核数、内存、磁盘', async () => {
  mount('overview')
  expect(await screen.findByText(O.unmeasured)).toBeTruthy()
  cleanup()
  const disks = [{ mountPoint: '/', totalBytes: 100 * 2 ** 30, freeBytes: 40 * 2 ** 30 }]
  mount('overview', READ, {
    '/hosts/h1': { ...host, cpu: 8, memoryBytes: 16 * 2 ** 30, arch: 'amd64', disks },
  })
  expect(await screen.findByText('16 GiB')).toBeTruthy()
  expect(screen.getByText(O.diskFree('40 GiB'))).toBeTruthy()
  expect(screen.queryByText(O.unmeasured)).toBeNull()
})

it('执行记录按这台主机查；没有时写明', async () => {
  const { calls } = mount('runs', [...READ, 'ops.record:read'])
  expect(await screen.findByText(D.runs.empty)).toBeTruthy()
  expect(calls.find((c) => c.path === '/executions')?.query.get('host')).toBe('h1')
})

it('主机不存在、分区写错时说明，不显示空页面', async () => {
  const { go } = mount('overview', READ, { '/hosts/h1': () => refuse(404) })
  expect(await screen.findByText(msg.shell.states.objectGone(D.what))).toBeTruthy()
  await go('assets/hosts/h1/other')
  expect(await screen.findByText(msg.shell.states.notFoundTitle)).toBeTruthy()
})

it('刷新失败时留着上次读到的内容，可以重试', async () => {
  const { client, answer } = mount('overview')
  await panel()
  answer('/hosts/h1', () => refuse(503))
  void client.invalidateQueries({ queryKey: ['lab', 'assets'] })
  expect(await screen.findByText(D.readError)).toBeTruthy()
  expect(screen.getAllByText('api_01').length).toBeGreaterThan(0)
  answer('/hosts/h1', host)
  fireEvent.click(screen.getByRole('button', { name: msg.common.retry }))
  await waitFor(() => expect(screen.queryByText(D.readError)).toBeNull())
})

it('变更历史按主机读取，按服务端的顺序写明谁改了什么、为什么', async () => {
  const entry = (id: number, from: string, to: string) => ({
    id,
    at: '2026-10-01T08:00:00Z',
    actorName: '管理员',
    action: 'cmdb.host.update',
    changes: { 地址: { from, to } },
  })
  mount('history', READ, {
    '/hosts/h1/history': list([
      { ...entry(3, '', ''), action: 'cmdb.host.retire', changes: undefined, reason: '搬迁' },
      entry(2, '', '192.0.2.11'),
      entry(1, '192.0.2.9', '192.0.2.10'),
    ]),
  })
  const rows = await screen.findAllByRole('row', { name: /管理员/ })
  expect(rows.map((r) => r.textContent)).toEqual([
    expect.stringContaining('搬迁'),
    expect.stringContaining('192.0.2.11'),
    expect.stringContaining('192.0.2.10'),
  ])
})

// 主机详情：hiops-agent 按权限显示，无效分区不发请求，各分区的空状态
import { hostOf } from '@/testing/hosts'
import { cleanup, fireEvent, screen, waitFor } from '@testing-library/react'
import { expect, it } from 'vitest'
import { msg } from '@/i18n'
import { statusOf } from '@/lib/status'
import { list, mountEnv, refuse } from '@/testing/env'
import { Component } from '../../routes'

const D = msg.assets.hostDetail
const P = D.agent
const READ = ['cmdb.asset:read']
const host = hostOf('h1', {
  hostName: 'api_01',
  address: '192.0.2.11',
  nodeId: 'n1',
  nodeOnline: true,
})
const mount = (at: string, perms = READ, routes = {}) =>
  mountEnv({
    page: Component,
    at: `assets/hosts/h1/${at}`,
    perms,
    routes: {
      '/hosts/h1': host,
      '/nodes': list([
        { id: 'n1', projectId: 'other', name: '外部节点', address: '192.0.2.12', status: 'online' },
        {
          id: 'n1',
          projectId: 'lab',
          name: 'api_01',
          address: '192.0.2.11',
          status: 'online',
          lastSeen: new Date().toISOString(),
        },
      ]),
      ...routes,
    },
  })
const panel = () => screen.findByRole('heading', { name: P.title })

const software = '/host-services'
const services = {
  [software]: list([
    {
      nodeId: 'n1',
      nodeName: 'api_01',
      application: 'sample',
      releaseId: 'r1',
      taskId: 't1',
      packageFormat: 'executable',
      version: '1.2',
    },
  ]),
}
it('主机没有可核对的当前安装时不提供服务控制', async () => {
  mount('services', [...READ, 'node.agent:read', 'node.service:control'], { [software]: list([]) })
  expect(await screen.findByText('暂无已确认安装且可管理的软件服务')).toBeTruthy()
  expect(screen.queryByRole('button', { name: D.services.status })).toBeNull()
})
it('软件列表只请求当前节点，只有服务控制权限才显示操作', async () => {
  const perms = [...READ, 'node.agent:read']
  const view = mount('services', [...perms, 'node.agent:write', 'ops.command:execute'], services)
  expect(await screen.findByText('sample')).toBeTruthy()
  expect(view.lastQuery(software)).toEqual({ nodeId: 'n1' })
  expect(screen.queryByRole('button', { name: D.services.status })).toBeNull()
  cleanup()
  const allowed = mount('services', [...perms, 'node.service:control'], {
    ...services,
    'POST /host-services/n1/operations': { id: 'job1' },
  })
  fireEvent.click(await screen.findByRole('button', { name: D.services.status }))
  await waitFor(() =>
    expect(
      allowed.calls.some((c) => c.method === 'POST' && c.path === '/host-services/n1/operations'),
    ).toBe(true),
  )
  await waitFor(() => expect(allowed.reads(software)).toBe(2))
  expect(allowed.lastQuery(software)).toEqual({ nodeId: 'n1' })
})
it('没有节点查看权限和未接入节点都不请求软件列表', async () => {
  const view = mount('services', READ, services)
  expect(await screen.findByText(msg.shell.states.forbiddenBlockTitle)).toBeTruthy()
  expect(view.reads(software)).toBe(0)
  cleanup()
  const free = mount('services', [...READ, 'node.agent:read'], {
    '/hosts/h1': { ...host, nodeId: '' },
  })
  expect(await screen.findByText(D.services.emptyNoAgent)).toBeTruthy()
  expect(free.reads(software)).toBe(0)
})

it('进程列表按主机编号查找，翻页不受全环境前 200 条限制', async () => {
  const path = '/cmdb/processes'
  const { lastQuery } = mount('processes?page=22&pageSize=10', READ, {
    [path]: {
      items: [
        {
          id: 'p1',
          name: '支付对账',
          processName: 'settle',
          port: 0,
          workDir: '',
          hosts: [{ id: 'h1', state: 'running' }],
        },
      ],
      total: 211,
    },
  })
  expect(await screen.findByText('支付对账')).toBeTruthy()
  expect(screen.getByText(msg.status.process.running)).toBeTruthy()
  expect(lastQuery(path)).toEqual({ 'filter[hostId]': 'h1', page: '22', pageSize: '10' })
})

it('没有节点权限时不去读节点，在不在线看主机资料，也没有操作', async () => {
  const { reads } = mount('overview')
  await panel()
  // 左栏摘要和 hiops-agent 分区各写一次
  expect(screen.getAllByText(statusOf('agent', 'online').label)).toHaveLength(2)
  expect(reads('/nodes')).toBe(0)
  expect(screen.queryByRole('button', { name: P.rotate })).toBeNull()
})

it('没有节点权限时，停用状态优先于最后一次心跳', async () => {
  const { reads } = mount('overview', READ, { '/hosts/h1': { ...host, nodeDisabled: true } })
  await panel()
  expect(screen.getAllByText(statusOf('agent', 'disabled').label)).toHaveLength(2)
  expect(reads('/nodes')).toBe(0)
})

it('节点名称点进节点详情；能管理节点时可以轮换凭据', async () => {
  const { at, lastQuery } = mount('overview', [...READ, 'node.agent:read', 'node.agent:write'])
  expect(await screen.findByRole('button', { name: P.rotate })).toBeTruthy()
  expect(lastQuery('/nodes')).toEqual({ nodeId: 'n1' })
  expect(screen.queryByText('外部节点')).toBeNull()
  fireEvent.click(await screen.findByRole('link', { name: 'api_01' }))
  await waitFor(() => expect(at()).toBe('assets/nodes/agents/n1'))
})

it('没接入的主机写明并给接入入口；退役的不给', async () => {
  const bare = { ...host, nodeId: undefined, nodeOnline: false }
  const perms = [...READ, 'node.agent:read', 'node.agent:write']
  const { reads } = mount('overview', perms, { '/hosts/h1': bare })
  expect(await screen.findByRole('button', { name: msg.assets.hosts.enrollOne })).toBeTruthy()
  expect(reads('/nodes')).toBe(0)
  expect(screen.getAllByText(msg.assets.access.none)).toHaveLength(2)
  cleanup()
  mount('overview', perms, { '/hosts/h1': { ...bare, lifecycleStatus: 'retired' } })
  await panel()
  expect(screen.queryByRole('button', { name: msg.assets.hosts.enrollOne })).toBeNull()
})

it('无效详情分区不读取主机和关联资料', async () => {
  const { reads } = mount('channels')
  expect(await screen.findByText(msg.shell.states.notFoundTitle)).toBeTruthy()
  expect(reads('/hosts/h1')).toBe(0)
  expect(reads('/cmdb/topology')).toBe(0)
})

it('没有采集到配置时说明怎么会有，不写成 0', async () => {
  mount('overview')
  expect(await screen.findByText(D.overview.unmeasured)).toBeTruthy()
})

it('执行记录首次返回旧列表时显示读取失败，重试成功后才显示空记录', async () => {
  const { answer } = mount('runs', [...READ, 'ops.record:read'], { '/executions': () => [] })
  expect(await screen.findByText(msg.common.invalidList)).toBeTruthy()
  expect(screen.queryByText(msg.common.staleRows)).toBeNull()
  expect(screen.queryByText(D.runs.empty)).toBeNull()
  answer('/executions', list([]))
  fireEvent.click(screen.getByRole('button', { name: msg.common.retry }))
  expect(await screen.findByText(D.runs.empty)).toBeTruthy()
  expect(screen.queryByText(msg.common.invalidList)).toBeNull()
})

it('进程首次读取失败时不误报为空', async () => {
  mount('processes', READ, { '/cmdb/processes': () => refuse(503) })
  expect(await screen.findByText(msg.common.errors.readFailed)).toBeTruthy()
  expect(screen.queryByText(D.processes.empty)).toBeNull()
})
it('软件列表首次失败不显示没有安装服务', async () => {
  mount('services', [...READ, 'node.agent:read'], { [software]: () => refuse(503) })
  expect(await screen.findByText(msg.common.errors.readFailed)).toBeTruthy()
  expect(screen.queryByText(msg.common.staleRows)).toBeNull()
  expect(screen.queryByText(D.services.empty)).toBeNull()
})

it('执行记录按这台主机查；没有时写明', async () => {
  const { calls } = mount('runs', [...READ, 'ops.record:read'])
  expect(await screen.findByText(D.runs.empty)).toBeTruthy()
  expect(screen.getByText(D.runs.note)).toBeTruthy()
  expect(Object.fromEntries(calls.find((c) => c.path === '/executions')!.query)).toEqual({
    host: 'h1',
    limit: '20',
  })
})

it('主机不存在、分区写错时说明，不显示空页面', async () => {
  const { go } = mount('overview', READ, { '/hosts/h1': () => refuse(404) })
  expect(await screen.findByText(msg.shell.states.objectGone(D.what))).toBeTruthy()
  await go('assets/hosts/h1/other')
  expect(await screen.findByText(msg.shell.states.notFoundTitle)).toBeTruthy()
})

it('变更历史按主机读取，新的在前，写明谁改了什么', async () => {
  const entry = (id: number, from: string, to: string) => ({
    id,
    at: '2026-10-01T08:00:00Z',
    actorName: '管理员',
    action: 'cmdb.host.update',
    changes: { 地址: { from, to } },
  })
  const { calls } = mount('history', READ, {
    '/hosts/h1/history': {
      items: [entry(2, '', '192.0.2.11'), entry(1, '192.0.2.9', '192.0.2.10')],
    },
  })
  const rows = await screen.findAllByRole('row', { name: /管理员/ })
  expect(rows.map((r) => r.textContent)).toEqual([
    expect.stringContaining('192.0.2.11'),
    expect.stringContaining('192.0.2.10'),
  ])
  expect(calls.some((c) => c.path === '/hosts/h1/history')).toBe(true)
})

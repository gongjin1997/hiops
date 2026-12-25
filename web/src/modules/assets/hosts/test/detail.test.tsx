// 主机详情：执行通道按权限显示，旧地址带到新位置，各分区的空状态
import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import { expect, it } from 'vitest'
import { msg } from '@/i18n'
import { list, mountEnv, refuse } from '@/testing/env'
import { Component } from '../../routes'

const D = msg.assets.hostDetail
const CH = D.channels
const READ = ['cmdb.asset:read']
const host = {
  id: 'h1',
  hostName: 'api_01',
  address: '192.0.2.11',
  revision: 1,
  channelType: 'agent',
  goNodeId: 'n1',
  goNodeOnline: true,
  saltMinionId: 'm1',
  lifecycleStatus: 'active',
}
const mount = (at: string, perms = READ, routes = {}) =>
  mountEnv({
    page: Component,
    at: `assets/hosts/h1/${at}`,
    perms,
    routes: {
      '/hosts/h1': host,
      '/nodes': list([
        { id: 'n1', name: 'api_01', state: 'online', lastSeen: new Date().toISOString() },
      ]),
      '/salt/bindings': list([{ assetId: 'h1', minionId: 'm1', masterIp: '10.0.0.9' }]),
      ...routes,
    },
  })
const channel = async (name: string) =>
  within((await screen.findByRole('cell', { name })).closest('tr')!)

it('没有节点权限时不去读节点和 Salt，也没有巡检入口', async () => {
  const { reads } = mount('overview')
  await channel(CH.agent)
  expect(reads('/nodes') + reads('/salt/bindings')).toBe(0)
  expect(screen.queryByRole('button', { name: CH.checkSalt })).toBeNull()
})

it('能看节点时写明标识和主控；Salt 有没有应答以巡检为准，不冒充在线', async () => {
  mount('overview', [...READ, 'node.agent:read'])
  const salt = await channel(CH.salt)
  expect(await salt.findByText('m1')).toBeTruthy()
  expect(salt.getByText(CH.saltMaster('10.0.0.9'))).toBeTruthy()
  const status = salt.getByText(CH.saltStatus)
  expect(status.closest('[data-tone]')?.getAttribute('data-tone') ?? 'neutral').toBe('neutral')
  expect(salt.queryByRole('button', { name: CH.checkSalt })).toBeNull()
})

it('Go Agent 的标识点进节点详情', async () => {
  const { at } = mount('overview', [...READ, 'node.agent:read'])
  fireEvent.click(await (await channel(CH.agent)).findByRole('link', { name: 'api_01' }))
  await waitFor(() => expect(at()).toBe('assets/nodes/agents/n1'))
})

it('有巡检权限时可以直接去巡检；旧的“执行通道”地址带到概览', async () => {
  const { at } = mount('channels', [...READ, 'node.agent:read', 'node.inspect:execute'])
  await waitFor(() => expect(at()).toBe('assets/hosts/h1/overview'))
  fireEvent.click((await channel(CH.salt)).getByRole('button', { name: CH.checkSalt }))
  await waitFor(() => expect(at()).toBe('assets/nodes/inspection'))
})

it('没有采集到配置时说明怎么会有，不写成 0', async () => {
  mount('overview')
  expect(await screen.findByText(D.overview.unmeasured)).toBeTruthy()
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

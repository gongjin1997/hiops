// 主机列表（页面设计「主机资产」）：列、筛选、勾选以后的归类、改状态、退役、删除、导出
import { hostOf } from '@/testing/hosts'
import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import { expect, it } from 'vitest'
import { blobBytes, captureDownloads } from '@/testing/download'
import { msg } from '@/i18n'
import { hostListKey } from '@/lib/query/hosts'
import { type Call, list, mountEnv, refuse } from '@/testing/env'
import { nodes, master, READ, WRITE } from '../../testing/tree'
import { Component } from '../../routes'

const H = msg.assets.hosts
const host = (n: number, extra: Parameters<typeof hostOf>[1] = {}) =>
  hostOf(`h${n}`, {
    hostName: `app-${String(n).padStart(2, '0')}`,
    address: `10.0.0.${n}`,
    nodeId: `n${n}`,
    nodeOnline: true,
    topologyNodeId: 'l',
    topologyNodeName: '模块',
    regionId: 'r',
    regionName: '区域甲',
    ...extra,
  })
const three = [
  host(1),
  host(2, { lifecycleStatus: 'maintenance', regionId: '', regionName: '' }),
  host(3, { lifecycleStatus: 'retired', nodeId: undefined, nodeOnline: false }),
]

const mount = (at = 'hosts', perms = WRITE, routes = {}, env = {}) =>
  mountEnv({
    page: Component,
    at: `assets/${at}`,
    perms,
    env,
    routes: {
      '/hosts': list(three),
      '/cmdb/topology': list(nodes),
      '/master-data': list(master),
      ...routes,
    },
  })
const row = async (name: string) =>
  within((await screen.findByRole('link', { name })).closest('tr')!)
const pick = async (...names: string[]) => {
  for (const name of names) fireEvent.click((await row(name)).getByRole('checkbox'))
}
const bar = () => within(screen.getByRole('region', { name: /已选/ }))
const ask = async () => within(await screen.findByRole('dialog'))
const closed = () => waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())

it('名称进详情；业务节点、状态、在不在线都写明；列可以自己选', async () => {
  mount()
  const r = await row('app-01')
  expect(r.getByRole('link', { name: 'app-01' }).getAttribute('href')).toBe(
    '/console/env/lab/assets/hosts/h1',
  )
  expect(r.getByText('模块')).toBeTruthy()
  expect(r.getByText(msg.status.hostLifecycle.active)).toBeTruthy()
  expect(r.getByText(msg.status.agent.online)).toBeTruthy()
  fireEvent.click(screen.getByRole('button', { name: msg.common.columnSettings }))
  const columns = await screen.findByRole('list', { name: msg.common.columnSettings })
  const region = within(columns).getByRole('checkbox', { name: msg.assets.places.region })
  const shown = !!screen.queryByRole('columnheader', { name: msg.assets.places.region })
  fireEvent.click(region)
  await waitFor(() =>
    expect(!!screen.queryByRole('columnheader', { name: msg.assets.places.region })).toBe(!shown),
  )
})

it('粘贴几个地址就筛出几台；按区域筛选认编号；筛空了一键清除', async () => {
  const { at, go } = mount(`hosts?q=${encodeURIComponent('10.0.0.1, 10.0.0.2')}`)
  await row('app-01')
  expect(screen.queryByText('app-03')).toBeNull()
  await go('assets/hosts?region=r')
  await row('app-01')
  expect(screen.queryByText('app-02')).toBeNull()
  await go('assets/hosts?q=none')
  expect(await screen.findByText(H.noMatch)).toBeTruthy()
  fireEvent.click(screen.getByRole('button', { name: msg.common.clearFilters }))
  await row('app-01')
  expect(at()).toBe('assets/hosts')
})

it('主机多时每页 20 台，总数写全量；页码超出范围停在最后一页', async () => {
  mount('hosts?page=9', WRITE, {
    '/hosts': list(Array.from({ length: 45 }, (_, i) => host(i + 1))),
  })
  await row('app-45')
  expect(screen.queryByText('app-40')).toBeNull()
  expect(screen.getByText(/共 45/)).toBeTruthy()
})

it('只读成员没有勾选框，也没有添加、编辑、导入，仍可以导出', async () => {
  mount('hosts', READ)
  await row('app-01')
  expect(screen.queryByRole('checkbox')).toBeNull()
  expect(screen.queryByRole('button', { name: H.add })).toBeNull()
  fireEvent.click(screen.getByRole('button', { name: H.more }))
  const menu = within(await screen.findByRole('menu'))
  expect(menu.queryByText(msg.common.import)).toBeNull()
  expect(menu.getByText(msg.sheet.exportAll)).toBeTruthy()
})

it('退役一批只发一次请求，写明跳过几台；非生产也要输入环境名称', async () => {
  const { writes } = mount('hosts', WRITE, { 'POST /hosts/batch-lifecycle': { changed: 2 } })
  await pick('app-01', 'app-02', 'app-03')
  fireEvent.click(bar().getByRole('button', { name: H.retire }))
  const dialog = await ask()
  expect(dialog.getByText(H.retireTitle(2, 'app-01'))).toBeTruthy()
  expect(dialog.getByText('app-01、app-02' + H.skipped(1))).toBeTruthy()
  const ok = dialog.getByRole<HTMLButtonElement>('button', { name: H.retire })
  expect(ok.disabled).toBe(true)
  fireEvent.change(dialog.getByRole('textbox', { name: /实施验证/ }), {
    target: { value: '实施验证' },
  })
  fireEvent.click(ok)
  await closed()
  expect(writes()).toEqual([
    {
      method: 'POST',
      path: '/hosts/batch-lifecycle',
      body: {
        hosts: [
          { id: 'h1', revision: 1 },
          { id: 'h2', revision: 1 },
        ],
        status: 'retired',
        reason: '',
      },
    },
  ])
})

it('设为维护中：普通确认，只改需要改的', async () => {
  const { writes } = mount('hosts', WRITE, { 'POST /hosts/batch-lifecycle': { changed: 1 } })
  await pick('app-01', 'app-02')
  fireEvent.click(bar().getByRole('button', { name: H.setMaintenance }))
  const dialog = await ask()
  fireEvent.change(dialog.getByPlaceholderText(H.reasonPlaceholder), {
    target: { value: '硬件检查' },
  })
  fireEvent.click(dialog.getByRole('button', { name: H.setMaintenance }))
  await closed()
  expect(writes()[0]!.body).toEqual({
    hosts: [{ id: 'h1', revision: 1 }],
    status: 'maintenance',
    reason: '硬件检查',
  })
})

it('确认框打开后即使列表更新，也要按原修订提交，重新确认才用新修订', async () => {
  const route = 'POST /hosts/batch-lifecycle'
  const why = 'app-01：主机修订已变化，请刷新后重试'
  const { client, answer, writes } = mount('hosts', WRITE, { [route]: () => refuse(409, why) })
  const confirm = () => bar().getByRole('button', { name: H.setMaintenance })
  await pick('app-01')
  fireEvent.click(confirm())
  const first = await ask()
  const latest = [host(1, { revision: 2, hostName: 'app-04' }), ...three.slice(1)]
  answer('/hosts', list(latest))
  client.setQueryData(hostListKey('lab'), latest)
  await screen.findByText('app-04')
  fireEvent.click(first.getByRole('button', { name: H.setMaintenance }))
  expect(await first.findByText(why)).toBeTruthy()
  expect(writes()[0]!.body).toMatchObject({ hosts: [{ id: 'h1', revision: 1 }] })
  fireEvent.click(first.getByRole('button', { name: msg.common.cancel }))
  await closed()
  answer(route, { changed: 1 })
  fireEvent.click(confirm())
  const second = await ask()
  fireEvent.click(second.getByRole('button', { name: H.setMaintenance }))
  await closed()
  expect(writes()[1]!.body).toMatchObject({ hosts: [{ id: 'h1', revision: 2 }] })
})

it('包含使用中的登记时整批不能退役或删除，仍可以维护', async () => {
  const { writes } = mount('hosts', WRITE, {
    '/hosts': list([
      host(1),
      host(2, {
        activeUse: {
          id: 'u',
          userId: 'me',
          userName: '测试',
          startedAt: '2026-01-01T00:00:00Z',
          purpose: '联调',
        },
      }),
    ]),
  })
  await pick('app-01', 'app-02')
  for (const name of [H.retire, msg.common.delete]) {
    const action = bar().getByRole<HTMLButtonElement>('button', { name })
    expect(action.disabled).toBe(true)
    fireEvent.click(action)
  }
  expect(bar().getByRole<HTMLButtonElement>('button', { name: H.setMaintenance }).disabled).toBe(
    false,
  )
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(writes()).toEqual([])
})

it('删除有一台不行时整批不删，原因留在确认框里；改好以后可以再试', async () => {
  const why = 'app-02 有未结束的使用登记，先归还再删除'
  const { answer, writes } = mount('hosts', WRITE, {
    'POST /hosts/batch-delete': () => refuse(409, why),
  })
  await pick('app-01', 'app-02')
  fireEvent.click(bar().getByRole('button', { name: msg.common.delete }))
  const dialog = await ask()
  expect(dialog.getByText(H.deleteTitle(2, ''))).toBeTruthy()
  fireEvent.change(dialog.getByRole('textbox'), { target: { value: '实施验证' } })
  fireEvent.click(dialog.getByRole('button', { name: msg.common.delete }))
  expect(await dialog.findByText(why)).toBeTruthy()
  answer('POST /hosts/batch-delete', { changed: 2 })
  answer('/hosts', list(three.slice(2)))
  fireEvent.click(dialog.getByRole('button', { name: msg.common.delete }))
  await closed()
  await waitFor(() => expect(screen.queryByText('app-01')).toBeNull())
  expect(writes()).toHaveLength(2)
})

it('生产环境删一台也要输入主机名，确认框写明是生产环境', async () => {
  const { writes } = mount(
    'hosts',
    WRITE,
    { 'POST /hosts/batch-delete': { changed: 1 } },
    { class: 'production', name: '生产' },
  )
  await pick('app-01')
  fireEvent.click(bar().getByRole('button', { name: msg.common.delete }))
  const dialog = await ask()
  expect(dialog.getByText(msg.common.productionTarget('生产'))).toBeTruthy()
  const ok = dialog.getByRole<HTMLButtonElement>('button', { name: msg.common.delete })
  expect(ok.disabled).toBe(true)
  fireEvent.change(dialog.getByRole('textbox'), { target: { value: 'app-01' } })
  fireEvent.click(ok)
  await waitFor(() => expect(writes()).toHaveLength(1))
  expect(writes()[0]!.body).toEqual({ hosts: [{ id: 'h1', revision: 1 }] })
})

it('归类只改选了的项，退役的不参与；什么都没选时不提交', async () => {
  const A = H.assign
  const { writes } = mount('hosts', WRITE, { 'POST /hosts/batch-assign': { changed: 2 } })
  await pick('app-01', 'app-02', 'app-03')
  fireEvent.click(bar().getByRole('button', { name: A.action }))
  const dialog = await ask()
  expect(dialog.getByText(A.title(2))).toBeTruthy()
  fireEvent.click(dialog.getByRole('button', { name: A.action }))
  expect(await dialog.findByText(A.nothing)).toBeTruthy()
  const choose = async (label: string, option: string) => {
    fireEvent.mouseDown(dialog.getByRole('combobox', { name: label }))
    fireEvent.click(await screen.findByRole('option', { name: option }))
  }
  await choose(msg.assets.places.node, 'Beta业务')
  await choose(msg.assets.places.region, A.auto)
  fireEvent.click(dialog.getByRole('button', { name: A.action }))
  await closed()
  expect(writes()).toEqual([
    {
      method: 'POST',
      path: '/hosts/batch-assign',
      body: {
        hosts: [
          { id: 'h1', revision: 1 },
          { id: 'h2', revision: 1 },
        ],
        topologyNodeId: 'b',
        regionId: '',
      },
    },
  ])
})

it('导出全部和维护中的主机时，各保存一份与筛选结果对应的工作簿', async () => {
  const saved = captureDownloads()
  const sheet = ({ body }: Call) => new Response(body.ids?.join(',') || 'all')
  const { writes, go } = mount('hosts', READ, { 'POST /hosts/export': sheet })
  const exportAll = async (nth: number, expected: string) => {
    fireEvent.click(screen.getByRole('button', { name: H.more }))
    fireEvent.click(await screen.findByRole('menuitem', { name: msg.sheet.exportAll }))
    await waitFor(() => expect(saved).toHaveLength(nth))
    expect(writes()).toHaveLength(nth)
    const { blob, name } = saved[nth - 1]!
    expect(name).toBe(`${H.sheet}.xlsx`)
    expect(new TextDecoder().decode(await blobBytes(blob))).toBe(expected)
  }
  await row('app-01')
  await exportAll(1, 'all')
  expect(writes()[0]!.body.ids ?? []).toEqual([])
  await go('assets/hosts?lifecycle=maintenance')
  await waitFor(() => expect(screen.queryByText('app-01')).toBeNull())
  await exportAll(2, 'h2')
  expect(writes()[1]!.body.ids).toEqual(['h2'])
})

it('换环境以后不带着原来的勾选', async () => {
  const { go } = mount()
  await pick('app-01')
  await go('/console/env/next/assets/hosts')
  await row('app-01')
  expect(screen.queryByRole('region', { name: /已选/ })).toBeNull()
})

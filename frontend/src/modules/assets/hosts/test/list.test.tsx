// 主机列表（页面设计「主机资产」）：列、筛选、勾选以后的归类、改状态、退役、删除、导出
import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import { expect, it } from 'vitest'
import { msg } from '@/i18n'
import { list, refuse } from '@/testing/env'
import { online } from '@/testing/hosts'
import { mountAssets, READ, WRITE } from '../../testing/tree'

const H = msg.assets.hosts
const host = (n: number, extra: Parameters<typeof online>[1] = {}) =>
  online(`h${n}`, {
    hostName: `app-${String(n).padStart(2, '0')}`,
    address: `10.0.0.${n}`,
    topologyNodeId: 'l',
    topologyNodeName: '模块',
    regionId: 'r',
    regionName: '区域甲',
    ...extra,
  })
const three = [
  host(1),
  host(2, { lifecycleStatus: 'maintenance', regionId: undefined, regionName: undefined }),
  host(3, { lifecycleStatus: 'retired', nodeId: undefined, nodeOnline: false }),
]
const mount = (at = 'hosts', perms = WRITE, routes = {}, env = {}) =>
  mountAssets(at, perms, { '/hosts': list(three), ...routes }, env)
const row = async (name: string) =>
  within((await screen.findByRole('link', { name })).closest('tr')!)
const pick = async (...names: string[]) => {
  for (const name of names) fireEvent.click((await row(name)).getByRole('checkbox'))
}
const bar = () => within(screen.getByRole('region', { name: /已选/ }))
const ask = async () => within(await screen.findByRole('dialog'))
const closed = () => waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
const typed = (dialog: ReturnType<typeof within>, value: string) =>
  fireEvent.change(dialog.getByRole('textbox', { name: /以确认/ }), { target: { value } })

it('名称进详情；业务节点、状态、在不在线都写明；列可以自己选', async () => {
  mount()
  const r = await row('app-01')
  expect(r.getByRole('link', { name: 'app-01' }).getAttribute('href')).toBe(
    '/console/env/lab/assets/hosts/h1',
  )
  expect(r.getByText('模块')).toBeTruthy()
  expect(r.getByText(msg.status.hostLifecycle.active)).toBeTruthy()
  expect(r.getByText(msg.status.agent.online)).toBeTruthy()
  expect((await row('app-03')).getByText(msg.assets.access.none)).toBeTruthy()
  fireEvent.click(screen.getByRole('button', { name: msg.common.columnSettings }))
  const columns = await screen.findByRole('list', { name: msg.common.columnSettings })
  const name = msg.assets.places.region
  const shown = !!screen.queryByRole('columnheader', { name })
  fireEvent.click(within(columns).getByRole('checkbox', { name }))
  await waitFor(() => expect(!!screen.queryByRole('columnheader', { name })).toBe(!shown))
})

it('粘贴几个地址就筛出几台；按区域、接入状态筛选；筛空了一键清除', async () => {
  const { at, go } = mount(`hosts?q=${encodeURIComponent('10.0.0.1, 10.0.0.2')}`)
  await row('app-01')
  expect(screen.queryByText('app-03')).toBeNull()
  await go('assets/hosts?region=r')
  await row('app-01')
  expect(screen.queryByText('app-02')).toBeNull()
  await go('assets/hosts?access=none')
  await row('app-03')
  expect(screen.queryByText('app-01')).toBeNull()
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

it('只读成员没有勾选框，也没有添加、编辑、导入、重新归类，仍可以导出', async () => {
  mount('hosts', READ)
  await row('app-01')
  expect(screen.queryByRole('checkbox')).toBeNull()
  expect(screen.queryByRole('button', { name: H.add })).toBeNull()
  expect(screen.queryByRole('button', { name: msg.common.edit })).toBeNull()
  fireEvent.click(screen.getByRole('button', { name: H.more }))
  const menu = within(await screen.findByRole('menu'))
  expect(menu.queryByText(msg.common.import)).toBeNull()
  expect(menu.queryByText(H.reclassify)).toBeNull()
  expect(menu.getByText(msg.sheet.exportAll)).toBeTruthy()
})

it('退役一批只发一次请求，写明跳过几台；非生产也要输入环境名称，原因一起提交', async () => {
  const { writes } = mount('hosts', WRITE, { 'POST /hosts/batch-lifecycle': { changed: 2 } })
  await pick('app-01', 'app-02', 'app-03')
  fireEvent.click(bar().getByRole('button', { name: H.retire }))
  const dialog = await ask()
  expect(dialog.getByText(H.retireTitle(2, 'app-01'))).toBeTruthy()
  expect(dialog.getByText(`app-01、app-02${H.skipped(1)}`)).toBeTruthy()
  const ok = dialog.getByRole<HTMLButtonElement>('button', { name: H.retire })
  expect(ok.disabled).toBe(true)
  fireEvent.change(dialog.getByRole('textbox', { name: H.reason }), {
    target: { value: ' 机房搬迁 ' },
  })
  typed(dialog, '实施验证')
  fireEvent.click(ok)
  await closed()
  expect(writes()).toEqual([
    {
      method: 'POST',
      path: '/hosts/batch-lifecycle',
      body: { ids: ['h1', 'h2'], status: 'retired', reason: '机房搬迁' },
    },
  ])
  // 没参与的那台还勾着
  expect(screen.getByRole('region', { name: /已选/ }).textContent).toContain('1')
})

it('设为维护中：不用输入名称，只改需要改的', async () => {
  const { writes } = mount('hosts', WRITE, { 'POST /hosts/batch-lifecycle': { changed: 1 } })
  await pick('app-01', 'app-02')
  fireEvent.click(bar().getByRole('button', { name: H.setMaintenance }))
  const dialog = await ask()
  expect(dialog.queryByRole('textbox', { name: /以确认/ })).toBeNull()
  fireEvent.click(dialog.getByRole('button', { name: H.setMaintenance }))
  await closed()
  expect(writes()[0]!.body).toEqual({ ids: ['h1'], status: 'maintenance', reason: '' })
})

it('删除有一台不行时整批不删，原因留在确认框里，列表重新读过；改好以后可以再试', async () => {
  const why = 'app-02：李四正在使用这台主机。这一批都没有删除'
  const { answer, writes, reads } = mount('hosts', WRITE, {
    'POST /hosts/batch-delete': () => refuse(409, why),
  })
  await pick('app-01', 'app-02')
  fireEvent.click(bar().getByRole('button', { name: msg.common.delete }))
  const dialog = await ask()
  expect(dialog.getByText(H.deleteTitle(2, ''))).toBeTruthy()
  typed(dialog, '实施验证')
  const before = reads('/hosts')
  fireEvent.click(dialog.getByRole('button', { name: msg.common.delete }))
  expect(await dialog.findByText(why)).toBeTruthy()
  await waitFor(() => expect(reads('/hosts')).toBe(before + 1))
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
  typed(dialog, 'app-01')
  fireEvent.click(ok)
  await waitFor(() => expect(writes()).toHaveLength(1))
  expect(writes()[0]!.body).toEqual({ ids: ['h1'] })
})

it('归类只改选了的项，退役的不参与；什么都没选时不提交；安全域跟着区域收窄', async () => {
  const A = H.assign
  const P = msg.assets.places
  const { writes } = mount('hosts', WRITE, { 'POST /hosts/batch-assign': { changed: 2 } })
  await pick('app-01', 'app-02', 'app-03')
  fireEvent.click(bar().getByRole('button', { name: A.action }))
  const dialog = await ask()
  expect(dialog.getByText(A.title(2))).toBeTruthy()
  fireEvent.click(dialog.getByRole('button', { name: A.action }))
  expect(await dialog.findByText(A.nothing)).toBeTruthy()
  const options = async (label: string) => {
    fireEvent.mouseDown(dialog.getByRole('combobox', { name: label }))
    await screen.findByRole('listbox')
    return screen.getAllByRole('option').map((o) => o.textContent)
  }
  const choose = async (label: string, option: string) => {
    await options(label)
    fireEvent.click(screen.getByRole('option', { name: option }))
  }
  expect(await options(P.zone)).toEqual([A.auto, '区域甲 / 内网', '区域乙 / 外网'])
  fireEvent.click(screen.getByRole('option', { name: '区域甲 / 内网' }))
  // 换成别的区域后，原来的安全域不在里面了
  await choose(P.region, '区域乙')
  expect(await options(P.zone)).toEqual([A.auto, '区域乙 / 外网'])
  fireEvent.keyDown(document.activeElement!, { key: 'Escape' })
  await choose(P.node, 'Beta业务')
  await choose(P.region, A.auto)
  fireEvent.click(dialog.getByRole('button', { name: A.action }))
  await closed()
  expect(writes()).toEqual([
    {
      method: 'POST',
      path: '/hosts/batch-assign',
      body: { ids: ['h1', 'h2'], topologyNodeId: 'b', regionId: '' },
    },
  ])
})

it('筛选以后导出只要筛出来的，没有筛选时导出全部', async () => {
  const sheet = () => new Response('x', { headers: { 'Content-Type': 'text/csv' } })
  Object.assign(URL, { createObjectURL: () => 'blob:x', revokeObjectURL: () => undefined })
  const { writes, go } = mount('hosts', READ, { 'POST /hosts/export': sheet })
  const exportAll = async () => {
    fireEvent.click(screen.getByRole('button', { name: H.more }))
    fireEvent.click(await screen.findByRole('menuitem', { name: msg.sheet.exportAll }))
  }
  await row('app-01')
  await exportAll()
  await waitFor(() => expect(writes()).toHaveLength(1))
  expect(writes()[0]!.body.ids ?? []).toEqual([])
  await go('assets/hosts?lifecycle=maintenance')
  await waitFor(() => expect(screen.queryByText('app-01')).toBeNull())
  await exportAll()
  await waitFor(() => expect(writes()).toHaveLength(2))
  expect(writes()[1]!.body.ids).toEqual(['h2'])
})

it('换环境以后不带着原来的勾选', async () => {
  const { go } = mount()
  await pick('app-01')
  await go('/console/env/next/assets/hosts')
  await row('app-01')
  expect(screen.queryByRole('region', { name: /已选/ })).toBeNull()
})

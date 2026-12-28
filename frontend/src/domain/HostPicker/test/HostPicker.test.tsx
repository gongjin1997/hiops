// 主机选择器：按动态分组、业务节点筛选后一次全选，粘贴 IP，已退役的不能选
import { useState } from 'react'
import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import { expect, it } from 'vitest'
import { msg } from '@/i18n'
import type { Host } from '@/lib/query/hosts'
import { list, mountEnv, refuse } from '@/testing/env'
import { online } from '@/testing/hosts'
import { HostPicker, TargetHostList } from '../HostPicker'
import type { ValueKey } from '../hosts'

const T = msg.assets.hostPicker
const host = (id: string, extra: Partial<Host> = {}) =>
  online(id, { address: `10.0.0.${id}`, topologyNodeName: '应用', ...extra })
const hosts = [
  host('1'),
  host('2', { topologyNodeName: '数据库' }),
  host('3', { topologyNodeName: '数据库', lifecycleStatus: 'maintenance', nodeOnline: false }),
  host('4', { topologyNodeName: '数据库', lifecycleStatus: 'retired' }),
  host('5', { nodeId: undefined, nodeOnline: false }),
]
const groups = [{ id: 'g', name: '核心库', conditions: [], hostCount: 3 }]

async function mount(
  props: { valueKey?: ValueKey; requireAgent?: boolean } = {},
  routes = {},
  initial: string[] = [],
) {
  let value: string[] = []
  const Page = () => {
    const [v, set] = useState<string[]>(initial)
    value = v
    return <HostPicker env="lab" value={v} onChange={set} {...props} />
  }
  await mountEnv({
    page: Page,
    at: 'assets',
    perms: ['cmdb.asset:read'],
    routes: {
      '/hosts': list(hosts),
      '/cmdb/dynamic-groups': list(groups),
      '/cmdb/dynamic-groups/g/members': list(hosts.slice(1, 4)),
      ...routes,
    },
  })
  return () => value
}
const open = async (name = T.choose) => {
  fireEvent.click(await screen.findByRole('button', { name }))
  const drawer = within(await screen.findByRole('dialog'))
  await drawer.findByText('host-1')
  return drawer
}
const filter = async (label: string, option: string) => {
  fireEvent.mouseDown(await screen.findByRole('combobox', { name: label }))
  fireEvent.click(await screen.findByRole('option', { name: option }))
}
const confirm = (drawer: ReturnType<typeof within>) =>
  fireEvent.click(drawer.getByRole('button', { name: msg.common.ok }))
const box = (drawer: ReturnType<typeof within>, id: string) =>
  drawer.getByRole('checkbox', { name: T.selectOne(`host-${id}`) }) as HTMLButtonElement

it('选动态分组后只列命中的主机，一次全选，退役的不算', async () => {
  const value = await mount()
  const drawer = await open()
  expect(drawer.queryByRole('button', { name: /选中筛出/ })).toBeNull()
  await filter(T.group, '核心库')
  await drawer.findByText('host-2')
  await waitFor(() => expect(drawer.queryByText('host-1')).toBeNull())
  await drawer.findByText(T.retired)
  expect(box(drawer, '4').disabled).toBe(true)
  expect(drawer.getByText(T.retired)).toBeTruthy()
  expect(drawer.getByText(T.maintenance)).toBeTruthy()
  fireEvent.click(drawer.getByRole('button', { name: T.pickFound(2) }))
  // 都选上以后不再提示
  expect(drawer.queryByRole('button', { name: /选中筛出/ })).toBeNull()
  confirm(drawer)
  await waitFor(() => expect(value()).toEqual(['2', '3']))
})

it('按业务节点筛选，换筛选后之前选的还在', async () => {
  const value = await mount()
  const drawer = await open()
  fireEvent.click(box(drawer, '1'))
  await filter(T.cols.node, '数据库')
  await waitFor(() => expect(drawer.queryByText('host-1')).toBeNull())
  fireEvent.click(box(drawer, '2'))
  expect(drawer.getByText(T.selectedCount(2))).toBeTruthy()
  confirm(drawer)
  await waitFor(() => expect(value()).toEqual(['1', '2']))
})

it('在线、离线、没接入各写各的；按接入状态筛选', async () => {
  await mount()
  const drawer = await open()
  expect(drawer.getAllByText(msg.status.agent.online)).toHaveLength(3)
  expect(drawer.getByText(msg.status.agent.offline)).toBeTruthy()
  await filter(T.access, msg.assets.access.none)
  await waitFor(() => expect(drawer.queryByText('host-1')).toBeNull())
  expect(drawer.getByText('host-5')).toBeTruthy()
})

it('只能选接入了 hiops-agent 的；粘贴的列表里没找到或不能选的逐个列出', async () => {
  const value = await mount({ requireAgent: true, valueKey: 'hostName' })
  const drawer = await open()
  expect(box(drawer, '5').disabled).toBe(true)
  fireEvent.click(drawer.getByRole('button', { name: T.paste }))
  fireEvent.change(drawer.getByRole('textbox', { name: T.paste }), {
    target: { value: '10.0.0.1，host-2\n10.0.0.5 10.9.9.9' },
  })
  fireEvent.click(drawer.getByRole('button', { name: T.pasteApply }))
  expect(drawer.getByText(T.pasteMatched(2) + T.pasteMissing(2, '10.0.0.5、10.9.9.9'))).toBeTruthy()
  confirm(drawer)
  await waitFor(() => expect(value()).toEqual(['host-1', 'host-2']))
})

it('分组读不到时照样能选主机；筛空了可以一键清除', async () => {
  await mount({}, { '/cmdb/dynamic-groups': () => refuse(500) })
  const drawer = await open()
  expect(drawer.queryByRole('combobox', { name: T.group })).toBeNull()
  fireEvent.change(drawer.getByRole('searchbox'), { target: { value: 'nothing' } })
  fireEvent.keyDown(drawer.getByRole('searchbox'), { key: 'Enter' })
  expect(await drawer.findByText(T.noMatch)).toBeTruthy()
  fireEvent.click(drawer.getByRole('button', { name: msg.common.clearFilters }))
  expect(await drawer.findByText('host-1')).toBeTruthy()
})

const pasteInto = (drawer: ReturnType<typeof within>, text: string) => {
  fireEvent.click(drawer.getByRole('button', { name: T.paste }))
  fireEvent.change(drawer.getByRole('textbox', { name: T.paste }), { target: { value: text } })
  fireEvent.click(drawer.getByRole('button', { name: T.pasteApply }))
}

it('粘贴时跳过已退役的同名主机，同一台按主机名和地址只算一次，选完仍提示维护', async () => {
  const current = host('3', { lifecycleStatus: 'maintenance' })
  const old = { ...current, id: 'old', lifecycleStatus: 'retired' }
  const value = await mount({ valueKey: 'hostName' }, { '/hosts': list([host('1'), old, current]) })
  const drawer = await open()
  pasteInto(drawer, 'host-3, 10.0.0.3, host-3')
  expect(drawer.getByText(T.pasteMatched(1))).toBeTruthy()
  expect(drawer.getByText(T.selectedCount(1))).toBeTruthy()
  const checks = drawer.getAllByRole('checkbox', { name: T.selectOne('host-3') })
  expect(checks.map((x) => x.getAttribute('aria-checked'))).toEqual(['false', 'true'])
  confirm(drawer)
  await waitFor(() => expect(value()).toEqual(['host-3']))
  expect(await screen.findByText(/host-3正在维护/)).toBeTruthy()
  fireEvent.click(screen.getByRole('button', { name: T.removeOne('host-3') }))
  expect(screen.queryByText(/正在维护/)).toBeNull()
})

it('粘贴地址有歧义时不代选，粘贴主机名仍可以选中唯一的资产编号', async () => {
  const value = await mount(
    {},
    { '/hosts': list([host('1'), host('2', { address: '10.0.0.1' }), host('3')]) },
  )
  const drawer = await open()
  pasteInto(drawer, '10.0.0.1, host-3, 10.0.0.3')
  expect(drawer.getByText(/匹配多台主机.*10\.0\.0\.1/)).toBeTruthy()
  expect(drawer.getByText(T.selectedCount(1))).toBeTruthy()
  confirm(drawer)
  await waitFor(() => expect(value()).toEqual(['3']))
})

it('按名称派发时同名的在用主机不能混选，失效的原选择要显式移除', async () => {
  const value = await mount(
    { valueKey: 'hostName', requireAgent: true },
    { '/hosts': list([host('1'), host('2'), host('3', { hostName: 'host-2' })]) },
    ['host-1', 'host-2'],
  )
  const drawer = await open(T.change)
  const duplicates = drawer.getAllByRole('checkbox', { name: T.selectOne('host-2') })
  expect(duplicates.every((c) => (c as HTMLButtonElement).disabled)).toBe(true)
  expect(drawer.getAllByText('主机重名')).toHaveLength(2)
  confirm(drawer)
  expect(value()).toEqual(['host-1', 'host-2'])
  fireEvent.click(drawer.getByRole('button', { name: /移除不可用/ }))
  confirm(drawer)
  await waitFor(() => expect(value()).toEqual(['host-1']))
})

it('停用的节点不能接作业，未停用的离线节点仍可选', async () => {
  const value = await mount(
    { valueKey: 'hostName', requireAgent: true },
    {
      '/hosts': list([
        host('1', { nodeDisabled: true, nodeOnline: false }),
        host('2', { nodeOnline: false }),
      ]),
    },
  )
  const drawer = await open()
  expect(box(drawer, '1').disabled).toBe(true)
  expect(drawer.getByText('已停用')).toBeTruthy()
  expect(drawer.getByText(T.cannotPick)).toBeTruthy()
  expect(box(drawer, '2').disabled).toBe(false)
  pasteInto(drawer, '10.0.0.1 host-2')
  expect(drawer.getByText(T.pasteMatched(1) + T.pasteMissing(1, '10.0.0.1'))).toBeTruthy()
  confirm(drawer)
  await waitFor(() => expect(value()).toEqual(['host-2']))
})

it('目标清单统计折叠主机的维护状态，不把同名旧主机或已停用节点计入在线', async () => {
  const current = Array.from({ length: 10 }, (_, i) =>
    host(
      String(i + 1),
      i === 0 ? { nodeDisabled: true } : i === 9 ? { lifecycleStatus: 'maintenance' } : {},
    ),
  )
  const old = host('old', { hostName: 'host-10', lifecycleStatus: 'retired', nodeOnline: false })
  const names = current.map((h) => h.hostName)
  await mountEnv({
    page: () => <TargetHostList env="lab" value={names} valueKey="hostName" />,
    at: 'assets',
    perms: ['cmdb.asset:read'],
    routes: { '/hosts': list([...current, old]) },
  })
  expect(await screen.findByText(T.targetSummary(10, 9) + T.maintenanceCount(1))).toBeTruthy()
  expect(screen.getByText(T.moreHosts(2))).toBeTruthy()
  expect(screen.queryByText('host-10')).toBeNull()
})

it('选主机资产时仍可选已停用节点对应的在用主机', async () => {
  const value = await mount(
    {},
    { '/hosts': list([host('1', { nodeDisabled: true, nodeOnline: false })]) },
  )
  const drawer = await open()
  fireEvent.click(box(drawer, '1'))
  confirm(drawer)
  await waitFor(() => expect(value()).toEqual(['1']))
})

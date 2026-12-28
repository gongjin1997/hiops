// 主机选择器：按动态分组、业务节点筛选后一次全选，粘贴 IP，已退役的不能选
import { useState } from 'react'
import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import { expect, it } from 'vitest'
import { msg } from '@/i18n'
import type { Host } from '@/lib/query/hosts'
import { list, mountEnv, refuse } from '@/testing/env'
import { online } from '@/testing/hosts'
import { HostPicker } from '../HostPicker'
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
const groups = [{ id: 'g', name: '核心库', conditions: [], hostIds: ['2', '3', '4'] }]

async function mount(props: { valueKey?: ValueKey; requireAgent?: boolean } = {}, routes = {}) {
  let value: string[] = []
  const Page = () => {
    const [v, set] = useState<string[]>([])
    value = v
    return <HostPicker env="lab" value={v} onChange={set} {...props} />
  }
  await mountEnv({
    page: Page,
    at: 'assets',
    perms: ['cmdb.asset:read'],
    routes: { '/hosts': list(hosts), '/cmdb/dynamic-groups': list(groups), ...routes },
  })
  return () => value
}
const open = async () => {
  fireEvent.click(await screen.findByRole('button', { name: T.choose }))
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
  await waitFor(() => expect(drawer.queryByText('host-1')).toBeNull())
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

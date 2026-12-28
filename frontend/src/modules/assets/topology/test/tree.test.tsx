// 左栏的树（主机资产和业务拓扑共用）：键盘、搜索、选中写进地址、换环境、读不到时怎么说
import { act, fireEvent, screen, waitFor, within } from '@testing-library/react'
import { expect, it } from 'vitest'
import { msg } from '@/i18n'
import { list, refuse } from '@/testing/env'
import { nodeOf } from '@/testing/hosts'
import { item, mountAssets, READ, seen } from '../../testing/tree'

const H = msg.assets.hosts
const T = msg.assets.topology
const B = T.business
const selected = (name: string) => screen.getByRole('treeitem', { name, selected: true })
const search = (value: string) => {
  const input = screen.getByRole('searchbox', { name: /搜索业务|搜索企业/ })
  fireEvent.change(input, { target: { value } })
  fireEvent.keyDown(input, { key: 'Enter' })
}
const names = () => screen.getAllByRole('treeitem').map((n) => n.getAttribute('aria-label'))

it('方向键与首字只移动焦点，回车和空格选中，左右键展开收起', async () => {
  mountAssets('topology')
  await seen('模块')
  const key = (from: string, k: string, to: string) => {
    fireEvent.keyDown(item(from), { key: k })
    expect(document.activeElement).toBe(item(to))
  }
  act(() => item(H.allHosts).focus())
  key(H.allHosts, 'ArrowDown', H.unassigned)
  key(H.unassigned, 'ArrowDown', 'Alpha业务')
  key('Alpha业务', 'ArrowRight', '集群')
  key('集群', 'ArrowLeft', '集群')
  expect(item('集群').getAttribute('aria-expanded')).toBe('false')
  key('集群', 'ArrowRight', '集群')
  key('集群', 'ArrowRight', '模块')
  key('模块', 'ArrowLeft', '集群')
  key('集群', 'b', 'Beta业务')
  key('Beta业务', 'Home', H.allHosts)
  key(H.allHosts, 'End', 'Beta业务')
  key('Beta业务', 'ArrowUp', '模块')
  expect(selected(H.allHosts)).toBeTruthy()
  key('模块', 'Enter', '模块')
  expect(selected('模块').getAttribute('aria-level')).toBe('4')
})

it('搜索只留命中的路径，清除后恢复折叠，不改变选择', async () => {
  mountAssets('topology')
  await seen('模块')
  fireEvent.click(item('Alpha业务'))
  fireEvent.keyDown(item('Alpha业务'), { key: 'ArrowLeft' })
  expect(screen.queryByRole('treeitem', { name: '模块' })).toBeNull()
  search('模块')
  expect(names()).toEqual([H.allHosts, 'Alpha业务', '集群', '模块'])
  expect(selected('Alpha业务')).toBeTruthy()
  search('没有这个')
  expect(await screen.findByText(B.noMatch)).toBeTruthy()
  search('')
  expect(item('Alpha业务').getAttribute('aria-expanded')).toBe('false')
})

it('选中的节点写在地址里，主机的筛选和排序保留，页码回到第一页', async () => {
  const { at } = mountAssets('hosts?node=l&access=none&q=two&page=4&pageSize=50')
  expect(await screen.findByText('host-two')).toBeTruthy()
  expect(selected('模块')).toBeTruthy()
  expect(screen.queryByText('host-one')).toBeNull()
  fireEvent.click(item('Alpha业务'))
  expect(Object.fromEntries(new URLSearchParams(at().split('?')[1]))).toEqual({
    node: 'p',
    access: 'none',
    q: 'two',
    pageSize: '50',
  })
  fireEvent.click(item(H.allHosts))
  expect(at()).not.toContain('node=')
})

it('资源分组按区域、安全域归主机，可以按编码搜索；换树时不带着原来的节点', async () => {
  const { at } = mountAssets('hosts?tree=resource&node=t')
  expect(await screen.findByText('host-one')).toBeTruthy()
  expect(screen.queryByText('host-two')).toBeNull()
  search('north')
  expect(item('区域甲').getAttribute('aria-level')).toBe('3')
  search('')
  fireEvent.click(item(H.unassigned))
  expect(await screen.findByText('host-two')).toBeTruthy()
  expect(screen.queryByText('host-one')).toBeNull()
  fireEvent.click(screen.getByText(H.treeBusiness))
  await seen('模块')
  expect(selected(H.allHosts)).toBeTruthy()
  expect(at()).toBe('assets/hosts')
})

it('读不到时可以重试；选中的节点不存在时说明，不悄悄换成全部主机', async () => {
  const { answer } = mountAssets('hosts?node=missing', READ, {
    '/cmdb/topology': () => refuse(503),
  })
  expect(await screen.findByText(T.loadFailed)).toBeTruthy()
  const retry = screen.getAllByRole('button', { name: msg.common.retry })
  answer('/cmdb/topology', list([nodeOf('p', 'business', 'Alpha业务')]))
  fireEvent.click(retry[0]!)
  expect(await screen.findByText(T.missing)).toBeTruthy()
  expect(screen.queryByText('host-one')).toBeNull()
  fireEvent.click(item(H.allHosts))
  expect(await screen.findByText('host-one')).toBeTruthy()
})

it('没有基础数据的查看权限时说明原因，也不去请求', async () => {
  const { reads } = mountAssets('hosts', ['cmdb.asset:read'])
  await seen('模块')
  fireEvent.click(screen.getByText(H.treeResource))
  expect(await screen.findByText(T.resource.denied)).toBeTruthy()
  expect(reads('/master-data')).toBe(0)
})

it('资源分组在“配置管理 › 基础数据”维护，菜单直接带过去', async () => {
  const { at } = mountAssets('topology?tree=resource', [...READ, 'config.masterdata:write'])
  fireEvent.click(within(await seen('区域甲')).getByRole('button'))
  fireEvent.click(await screen.findByRole('menuitem', { name: T.resource.maintain }))
  await waitFor(() => expect(at()).toBe(`config/master-data?q=${encodeURIComponent('区域甲')}`))
})

it('只读成员没有菜单和新建', async () => {
  mountAssets('topology')
  await seen('模块')
  expect(within(screen.getByRole('tree')).queryByRole('button')).toBeNull()
  expect(screen.queryByRole('button', { name: B.add })).toBeNull()
})

// 执行节点列表和启停、轮换（页面设计「执行节点」）
import { expect, it } from 'vitest'
import { act, fireEvent, screen, waitFor, within } from '@testing-library/react'
import { msg } from '@/i18n'
import { list, mountEnv, refuse } from '@/testing/env'
import { assetKeys } from '../../api'
import { Component } from '../../routes'

const A = msg.assets.nodes.agents
const READ = ['node.agent:read']
const WRITE = [...READ, 'node.agent:write']
const node = (id: string, extra: object = {}) => ({
  id,
  projectId: 'lab',
  name: id,
  address: '10.0.0.1',
  status: 'online',
  agentVersion: '1.0.1',
  ...extra,
})
const many = (n: number) =>
  Array.from({ length: n }, (_, i) =>
    node(`n-${i}`, i === 3 ? { status: 'offline' } : i === 5 ? { status: 'registered' } : {}),
  )
const mount = (at: string, nodes: object[], perms = READ, routes = {}) =>
  mountEnv({
    page: Component,
    at,
    perms,
    // 接口带回别的环境的节点时，页面不能算进来
    routes: { '/nodes': list([...nodes, node('foreign', { projectId: 'other' })]), ...routes },
  })
const rowOf = async (name: string) => within((await screen.findByText(name)).closest('tr')!)
const menu = async (name: string, label: string) => {
  fireEvent.click((await rowOf(name)).getByRole('button', { name: /更多/ }))
  fireEvent.click(await screen.findByRole('menuitem', { name: label }))
}
const ask = async (title: string) => within(await screen.findByRole('dialog', { name: title }))

it('首次读取节点失败不显示空记录和旧内容', async () => {
  mount('assets/nodes', [], READ, { '/nodes': () => refuse(503) })
  expect(await screen.findByText(msg.common.errors.readFailed)).toBeTruthy()
  expect(screen.queryByText(A.empty)).toBeNull()
  expect(screen.queryByText(msg.common.staleRows)).toBeNull()
})

it('列出本环境的节点，名称进详情，显示版本；只读成员没有操作列', async () => {
  const { at } = mount('assets/nodes', [node('web-1'), node('old', { agentVersion: undefined })])
  const row = await rowOf('web-1')
  expect(row.getByText('1.0.1')).toBeTruthy()
  expect(row.getByText(msg.status.agent.online)).toBeTruthy()
  expect(screen.queryByText('foreign')).toBeNull()
  expect(screen.queryByText(A.cols.actions)).toBeNull()
  expect(screen.queryByRole('checkbox')).toBeNull()
  fireEvent.click(row.getByRole('link', { name: 'web-1' }))
  expect(at()).toBe('assets/nodes/agents/web-1')
})

it('筛选没有命中时写明原因，点一下恢复全部', async () => {
  mount('assets/nodes?status=disabled', [node('web-1')])
  expect(await screen.findByText(A.noMatch)).toBeTruthy()
  fireEvent.click(screen.getAllByRole('button', { name: msg.common.clearFilters }).at(-1)!)
  expect(await screen.findByText('web-1')).toBeTruthy()
})

it('直接打开带状态筛选的执行节点列表', async () => {
  const { at } = mount('assets/nodes?status=registered', many(8))
  expect(await screen.findByText('n-5')).toBeTruthy()
  expect(screen.queryByText('n-0')).toBeNull()
  expect(at()).toBe('assets/nodes?status=registered')
})

it('不到 20 个节点没有蜂窝视图', async () => {
  mount('assets/nodes?view=hex', many(19))
  expect(await screen.findByText('n-0')).toBeTruthy()
  expect(screen.queryByRole('grid')).toBeNull()
  expect(screen.queryByText(msg.assets.hosts.viewHex)).toBeNull()
})

it('切换视图保留搜索和状态，刷新失败时收起失效的切换入口', async () => {
  let failed = false
  const start = 'assets/nodes?q=n-5&status=registered'
  const { at, client } = mount(start, [], READ, {
    '/nodes': () => (failed ? refuse(503) : list(many(20))),
  })
  const { viewHex, viewTable } = msg.assets.hosts
  fireEvent.click(await screen.findByRole('radio', { name: viewHex }))
  expect(within(await screen.findByRole('grid')).getAllByRole('gridcell')).toHaveLength(1)
  expect(at()).toBe(start + '&view=hex')
  fireEvent.click(screen.getByRole('radio', { name: viewTable }))
  expect(await screen.findByText('n-5')).toBeTruthy()
  expect(at()).toBe(start)
  fireEvent.click(screen.getByRole('radio', { name: viewHex }))
  failed = true
  await act(() => client.refetchQueries({ queryKey: assetKeys.nodes('lab') }))
  await waitFor(() => expect(screen.queryByRole('grid')).toBeNull())
  expect(screen.queryByRole('radio', { name: viewHex })).toBeNull()
  expect(at()).toBe(start + '&view=hex')
  failed = false
  await act(() => client.refetchQueries({ queryKey: assetKeys.nodes('lab') }))
  expect(await screen.findByRole('grid')).toBeTruthy()
})

it('蜂窝视图的图例写数量，回车进详情', async () => {
  const { at } = mount('assets/nodes?view=hex', many(20))
  const grid = await screen.findByRole('grid')
  expect(within(grid).getAllByRole('gridcell')).toHaveLength(20)
  const legend = within(screen.getByRole('group', { name: '图例' }))
  expect(legend.getByRole('button', { name: /在线/ }).textContent).toContain('18')
  expect(legend.getByRole('button', { name: /离线/ }).textContent).toContain('1')
  fireEvent.keyDown(grid, { key: 'Enter' })
  await waitFor(() => expect(at()).toMatch(/^assets\/nodes\/agents\/n-\d+$/))
})

it('轮换凭据先确认，新凭据只在弹窗里显示一次', async () => {
  const { writes } = mount('assets/nodes', [node('web-1')], WRITE, {
    'POST /nodes/web-1/rotate': { id: 'web-1', name: 'web-1', token: 'tok-once' },
  })
  fireEvent.click((await rowOf('web-1')).getByRole('button', { name: A.rotate }))
  const dialog = await ask(A.rotateTitle('web-1'))
  expect(writes()).toEqual([])
  fireEvent.click(dialog.getByRole('button', { name: A.rotateOk }))
  const issued = await ask(A.rotatedTitle('web-1'))
  expect(issued.getByText(A.rotatedWarning)).toBeTruthy()
  expect(document.body.innerHTML).toContain('tok-once')
  fireEvent.click(issued.getAllByRole('button', { name: msg.common.close }).at(-1)!)
  await waitFor(() => expect(document.body.innerHTML).not.toContain('tok-once'))
})

it('停用的节点只有“启用”：重新签发凭据，拿到新凭据才算恢复', async () => {
  const off = node('web-1', { disabledAt: '2026-01-01T00:00:00Z', status: 'offline' })
  const { writes } = mount('assets/nodes', [off], WRITE, {
    'POST /nodes/web-1/rotate': { id: 'web-1', name: 'web-1', token: 'tok-new' },
  })
  const row = await rowOf('web-1')
  expect(row.queryByRole('button', { name: /更多/ })).toBeNull()
  fireEvent.click(row.getByRole('button', { name: A.enable }))
  const dialog = await ask(A.enableTitle('web-1'))
  expect(dialog.getByText(A.enableBody)).toBeTruthy()
  fireEvent.click(dialog.getByRole('button', { name: A.enable }))
  await ask(A.rotatedTitle('web-1'))
  expect(writes()).toEqual([{ method: 'POST', path: '/nodes/web-1/rotate', body: {} }])
})

it('停用被拒绝时原因留在确认框里', async () => {
  const { writes } = mount('assets/nodes', [node('web-1')], WRITE, {
    'POST /nodes/web-1/offline': () => refuse(409, '节点有在途任务，不能停用'),
  })
  await menu('web-1', A.disable)
  const dialog = await ask(A.disableTitle('web-1'))
  fireEvent.click(dialog.getByRole('button', { name: A.disable }))
  expect(await dialog.findByText('节点有在途任务，不能停用')).toBeTruthy()
  expect(writes()).toHaveLength(1)
})

it('轮换脚本密钥：取消不提交，确认后不带请求体，提示新版本', async () => {
  const { writes } = mount('assets/nodes', [node('web-1')], WRITE, {
    'POST /ops/scripts/nodes/web-1/rotate-key': { nodeId: 'web-1', keyVersion: 3 },
  })
  await menu('web-1', A.scriptKey)
  fireEvent.click(
    (await ask(A.scriptKeyTitle('web-1'))).getByRole('button', { name: msg.common.cancel }),
  )
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(writes()).toEqual([])
  await menu('web-1', A.scriptKey)
  fireEvent.click(
    (await ask(A.scriptKeyTitle('web-1'))).getByRole('button', { name: A.scriptKeyOk }),
  )
  expect(await screen.findByText(A.scriptKeyDone(3))).toBeTruthy()
  expect(writes()).toEqual([
    { method: 'POST', path: '/ops/scripts/nodes/web-1/rotate-key', body: undefined },
  ])
})

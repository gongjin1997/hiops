// 添加、编辑、改状态、登记使用、归还：校验、服务端报错对到字段、别人先改了怎么办
import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import { expect, it } from 'vitest'
import { msg } from '@/i18n'
import { list, mountEnv, refuse } from '@/testing/env'
import { expectFieldFocus, fieldEl } from '@/testing/field'
import { master, nodes } from '../../testing/tree'
import M from '../../hostMessages.json'
import { Component } from '../../routes'

const H = msg.assets.hosts
const U = msg.assets.hostDetail.usage
const WRITE = ['cmdb.asset:read', 'config.item:read', 'cmdb.asset:write']
const host = {
  id: 'h1',
  hostName: 'api_01',
  address: '192.0.2.11',
  revision: 3,
  channelType: 'none',
  lifecycleStatus: 'active',
  topologyNodeId: 'l',
  labels: { env: 'prod' },
}
const use = {
  id: 'r1',
  assetId: 'h1',
  revision: 2,
  requesterName: '经办人',
  purpose: '联调验证',
  state: 'assigned',
}

function mount(own: object = {}, routes = {}, env = {}, at = 'hosts/h1/usage') {
  const row = { ...host, ...own }
  const use = 'activeRequest' in row ? [row.activeRequest] : []
  return mountEnv({
    page: Component,
    at: `assets/${at}`,
    perms: WRITE,
    env,
    routes: {
      '/hosts': list([row]),
      '/hosts/h1': row,
      '/hosts/h1/requests': list(use),
      '/cmdb/topology': list(nodes),
      '/master-data': list(master),
      ...routes,
    },
  })
}
const field = (name: string) => fieldEl(name) as HTMLInputElement
const type = (name: string, value: string) => fireEvent.change(field(name), { target: { value } })
const dialog = () => within(screen.getByRole('dialog'))
const submit = (label: string) => fireEvent.click(dialog().getByRole('button', { name: label }))
const closed = () => waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
const open = async (label: string) => {
  fireEvent.click(await screen.findByRole('button', { name: label }))
  await screen.findByRole('dialog')
}
const more = async (label: string) => {
  fireEvent.click(await screen.findByRole('button', { name: msg.common.more }))
  fireEvent.click(await screen.findByRole('menuitem', { name: label }))
  await screen.findByRole('dialog')
}

it('添加主机：名称和地址先在页面上核对，服务端的报错对到字段，不把原文显示出来', async () => {
  const secret = 'private-marker'
  const { writes, answer } = mount(
    {},
    { 'POST /hosts': () => refuse(422, secret, { hostName: secret, other: secret }) },
    {},
    'hosts',
  )
  await open(H.add)
  type('hostName', '应用 01')
  type('address', '300.1.1.1')
  submit(H.add)
  expect(await dialog().findByText(M.nameError)).toBeTruthy()
  expect(dialog().getByText(H.form.invalidIp)).toBeTruthy()
  expect(writes()).toEqual([])
  type('hostName', 'test_01')
  type('address', ' 192.0.2.25 ')
  type('labels', 'env=prod\nrole=web')
  submit(H.add)
  await expectFieldFocus('hostName')
  expect(dialog().getByText(M.hidden)).toBeTruthy()
  expect(document.body.innerHTML).not.toContain(secret)
  answer('POST /hosts', host)
  type('hostName', 'test_02')
  fireEvent.mouseDown(dialog().getByRole('combobox', { name: H.form.business }))
  fireEvent.click(await screen.findByRole('option', { name: 'Beta业务' }))
  submit(H.add)
  await closed()
  expect(writes().at(-1)!.body).toEqual({
    hostName: 'test_02',
    topologyNodeId: 'b',
    address: '192.0.2.25',
    lifecycleStatus: 'active',
    labels: { env: 'prod', role: 'web' },
  })
})

it('编辑只提交改了的字段；没改就关掉，不发请求', async () => {
  const { writes } = mount({}, { 'PUT /hosts/h1': host })
  await open(H.edit)
  submit(msg.common.save)
  await closed()
  expect(writes()).toEqual([])
  await open(H.edit)
  expect(field('labels').value).toBe('env=prod')
  type('description', '网关')
  submit(msg.common.save)
  await closed()
  expect(writes()).toEqual([
    { method: 'PUT', path: '/hosts/h1', body: { description: '网关', revision: 3 } },
  ])
})

it('接入了 hiops-agent 的主机，名称和地址不能改，其他照样能改', async () => {
  mount({ goNodeId: 'n1', channelType: 'agent' })
  await open(H.edit)
  expect(field('hostName').disabled).toBe(true)
  expect(field('address').disabled).toBe(true)
  expect(field('description').disabled).toBe(false)
  expect(dialog().getByText(H.form.locked)).toBeTruthy()
})

it('别人先改了：保存被拒后重新读一遍，写明原因，旧内容不能再提交', async () => {
  const why = '主机已被别人修改，请重新打开'
  const { writes, reads, answer } = mount({}, { 'PUT /hosts/h1': () => refuse(409, why) })
  await open(H.edit)
  type('description', '网关')
  answer('/hosts/h1', { ...host, revision: 4 })
  const before = reads('/hosts/h1')
  submit(msg.common.save)
  expect(await dialog().findByText(why)).toBeTruthy()
  expect(reads('/hosts/h1')).toBe(before + 1)
  expect(await dialog().findByText(M.changed)).toBeTruthy()
  submit(msg.common.save)
  expect(writes()).toHaveLength(1)
  expect(field('description').value).toBe('网关')
})

it('读不到最新状态时草稿留着，重新读取以后才能再提交', async () => {
  let broken = false
  const { writes } = mount(
    {},
    {
      'PUT /hosts/h1': () => refuse(500),
      '/hosts/h1': () => (broken ? refuse(503) : host),
    },
  )
  await open(H.edit)
  type('description', '网关')
  broken = true
  submit(msg.common.save)
  expect(await dialog().findByText(M.readError)).toBeTruthy()
  expect(field('description').value).toBe('网关')
  broken = false
  fireEvent.click(dialog().getByRole('button', { name: M.load }))
  await waitFor(() => expect(dialog().queryByText(M.readError)).toBeNull())
  submit(msg.common.save)
  await waitFor(() => expect(writes()).toHaveLength(2))
})

it('退役的主机只能恢复使用，带着打开时的修订', async () => {
  const { writes } = mount({ lifecycleStatus: 'retired' }, { 'PUT /hosts/h1/lifecycle': host })
  await open(H.restore)
  type('reason', '重新启用')
  submit(H.lifecycleOk)
  await closed()
  expect(writes()[0]!.body).toEqual({ status: 'active', reason: '重新启用', revision: 3 })
})

it('生产环境退役一台要输入主机名', async () => {
  const { writes } = mount(
    {},
    { 'PUT /hosts/h1/lifecycle': host },
    { class: 'production', name: '生产' },
  )
  await more(H.retire)
  expect(dialog().getByText(msg.common.productionTarget('生产'))).toBeTruthy()
  const ok = dialog().getByRole<HTMLButtonElement>('button', { name: H.retireOk })
  expect(ok.disabled).toBe(true)
  type('confirmName', 'api_01')
  await waitFor(() => expect(ok.disabled).toBe(false))
  submit(H.retireOk)
  await closed()
  expect(writes()[0]!.body).toEqual({ status: 'retired', reason: '', revision: 3 })
})

it('登记使用：用途必填；登记以后详情写明谁在用，可以归还', async () => {
  const { writes, answer } = mount({}, { 'POST /hosts/h1/requests': use })
  await more(H.registerUse)
  submit(U.register)
  expect(await dialog().findByText(U.purposeRequired)).toBeTruthy()
  type('purpose', '联调验证')
  answer('/hosts/h1', { ...host, activeRequest: use })
  answer('/hosts/h1/requests', list([use]))
  submit(U.register)
  await closed()
  expect(writes()[0]!.body).toEqual({ purpose: '联调验证', reason: '联调验证' })
  expect((await screen.findAllByText('经办人')).length).toBeGreaterThan(1)
  answer('POST /hosts/h1/requests/r1/return', { ...use, state: 'returned' })
  await more(U.giveBack)
  submit(U.giveBack)
  await closed()
  expect(writes()[1]).toEqual({
    method: 'POST',
    path: '/hosts/h1/requests/r1/return',
    body: { reason: '' },
  })
})

it('有登记时退役点不动并写明原因；没批的旧登记可以撤回', async () => {
  const { writes } = mount(
    { activeRequest: { ...use, state: 'requested' } },
    { 'POST /hosts/h1/requests/r1/return': use },
  )
  fireEvent.click(await screen.findByRole('button', { name: msg.common.more }))
  const retire = await screen.findByRole('menuitem', { name: new RegExp(`^${H.retire}`) })
  expect(retire.getAttribute('aria-disabled')).toBe('true')
  fireEvent.click(screen.getByRole('menuitem', { name: U.withdraw }))
  await screen.findByRole('dialog')
  submit(U.withdraw)
  await closed()
  expect(writes()[0]!.body).toEqual({ reason: U.giveBackReason })
})

it('归还时登记已经变了：说明原因，不拿旧登记再提交', async () => {
  const { writes, answer } = mount(
    { activeRequest: use },
    { 'POST /hosts/h1/requests/r1/return': () => refuse(409, M.returned) },
  )
  await more(U.giveBack)
  answer('/hosts/h1', { ...host, activeRequest: { ...use, id: 'r2' } })
  submit(U.giveBack)
  expect(await dialog().findByText(M.returnConflict)).toBeTruthy()
  expect(await dialog().findByText(M.changed)).toBeTruthy()
  expect(writes()).toHaveLength(1)
})

it('收回权限、换主机时，开着的表单一起撤掉', async () => {
  const { grant, go, answer } = mount()
  await open(H.edit)
  grant(['cmdb.asset:read'])
  await closed()
  expect(screen.queryByRole('button', { name: H.edit })).toBeNull()
  grant(WRITE)
  await open(H.edit)
  answer('/hosts/h2', { ...host, id: 'h2', hostName: 'db_02' })
  await go('assets/hosts/h2/overview')
  await closed()
  expect(await screen.findByText('db_02', { selector: 'h1,h2,h3,span,div' })).toBeTruthy()
})

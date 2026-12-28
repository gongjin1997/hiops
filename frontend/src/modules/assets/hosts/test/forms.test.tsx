// 添加、编辑、登记使用、归还：校验、服务端报错对到字段、别人先改了怎么办
import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import { expect, it } from 'vitest'
import { msg } from '@/i18n'
import { list, refuse } from '@/testing/env'
import { expectFieldFocus, fieldEl } from '@/testing/field'
import { hostOf } from '@/testing/hosts'
import { mountAssets, READ } from '../../testing/tree'

const H = msg.assets.hosts
const U = msg.assets.hostDetail.usage
const WRITE = [...READ, 'cmdb.asset:write', 'cmdb.use:write']
const host = hostOf('h1', {
  hostName: 'api_01',
  address: '192.0.2.11',
  revision: 3,
  topologyNodeId: 'l',
  topologyNodeName: '模块',
  labels: { env: 'prod' },
})
const use = {
  id: 'r1',
  userId: 'u2',
  userName: '经办人',
  purpose: '联调验证',
  startedAt: '2026-10-01T08:00:00Z',
}

const mount = (own: Partial<typeof host> = {}, routes = {}, perms = WRITE, at = 'hosts/h1/usage') =>
  mountAssets(at, perms, { '/hosts/h1': { ...host, ...own }, ...routes })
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

it('添加主机：名称和地址先在页面上核对，服务端的报错对到字段', async () => {
  const why = '已有在用的主机用着它'
  const { writes, answer } = mount(
    {},
    { 'POST /hosts': () => refuse(422, why, { hostName: why }) },
    WRITE,
    'hosts',
  )
  await open(H.add)
  type('hostName', '应用 01')
  type('address', '300.1.1.1')
  submit(H.add)
  expect(await dialog().findByText(H.form.invalidIp)).toBeTruthy()
  expect(field('hostName').getAttribute('aria-invalid')).toBe('true')
  expect(writes()).toEqual([])
  type('hostName', 'test_01')
  type('address', ' 192.0.2.25 ')
  type('labels', 'env=prod\nrole=web')
  submit(H.add)
  await expectFieldFocus('hostName')
  expect(dialog().getByText(why)).toBeTruthy()
  answer('POST /hosts', { ...host, hostName: 'test_02' })
  type('hostName', 'test_02')
  submit(H.add)
  await closed()
  expect(await screen.findByText(H.addDone('test_02'))).toBeTruthy()
  expect(writes().at(-1)!.body).toEqual({
    hostName: 'test_02',
    address: '192.0.2.25',
    lifecycleStatus: 'active',
    labels: { env: 'prod', role: 'web' },
  })
})

it('编辑只提交改了的字段，清空的写空串；没改就关掉，不发请求', async () => {
  const { writes } = mount({ description: '网关' }, { 'PUT /hosts/h1': host })
  await open(msg.common.edit)
  submit(msg.common.save)
  await closed()
  expect(writes()).toEqual([])
  await open(msg.common.edit)
  expect(field('labels').value).toBe('env=prod')
  type('description', '')
  submit(msg.common.save)
  await closed()
  expect(writes()).toEqual([
    { method: 'PUT', path: '/hosts/h1', body: { description: '', revision: 3 } },
  ])
})

it('接入了 hiops-agent 的主机，名称和地址不能改，其他照样能改', async () => {
  mount({ nodeId: 'n1' })
  await open(msg.common.edit)
  expect(field('hostName').disabled).toBe(true)
  expect(field('address').disabled).toBe(true)
  expect(field('description').disabled).toBe(false)
  expect(dialog().getByText(H.form.locked)).toBeTruthy()
})

it('别人先改了：保存被拒时写明原因，填的内容留着，主机重新读过', async () => {
  const why = '主机修订已变化，请刷新后重试'
  const { writes, reads } = mount({}, { 'PUT /hosts/h1': () => refuse(409, why) })
  await open(msg.common.edit)
  type('description', '网关')
  const before = reads('/hosts/h1')
  submit(msg.common.save)
  expect(await dialog().findByText(why)).toBeTruthy()
  expect(field('description').value).toBe('网关')
  expect(writes()).toHaveLength(1)
  await waitFor(() => expect(reads('/hosts/h1')).toBe(before + 1))
})

it('退役的主机只能恢复使用或删除，恢复时可以写原因', async () => {
  const { writes } = mount(
    { lifecycleStatus: 'retired' },
    { 'POST /hosts/batch-lifecycle': { changed: 1 } },
  )
  await open(H.restore)
  fireEvent.change(dialog().getByRole('textbox', { name: H.reason }), {
    target: { value: '重新启用' },
  })
  submit(H.setActive)
  await closed()
  expect(writes()[0]!.body).toEqual({ ids: ['h1'], status: 'active', reason: '重新启用' })
  fireEvent.click(await screen.findByRole('button', { name: msg.common.more }))
  const items = await screen.findAllByRole('menuitem')
  expect(items.map((i) => i.textContent)).toEqual([msg.common.delete])
})

it('登记使用：用途必填；登记以后详情写明谁在用，可以归还', async () => {
  const { writes, answer } = mount({}, { 'POST /hosts/h1/uses': use })
  expect(await screen.findByText(U.empty)).toBeTruthy()
  await more(U.register)
  submit(U.register)
  expect(await dialog().findByText(U.purposeRequired)).toBeTruthy()
  type('purpose', ' 联调验证 ')
  answer('/hosts/h1', { ...host, activeUse: use })
  answer('/hosts/h1/uses', list([use]))
  submit(U.register)
  await closed()
  expect(writes()[0]).toEqual({
    method: 'POST',
    path: '/hosts/h1/uses',
    body: { purpose: '联调验证' },
  })
  // 左栏的摘要和右栏的记录各写一次
  expect(await screen.findAllByText('经办人')).toHaveLength(2)
  expect(screen.getAllByText(msg.status.hostUse.using).length).toBeGreaterThan(0)
  const done = { ...use, returnedAt: '2026-10-02T08:00:00Z', returnNote: '用完了' }
  answer('POST /hosts/h1/uses/r1/return', done)
  answer('/hosts/h1', host)
  answer('/hosts/h1/uses', list([done]))
  await more(U.giveBack)
  expect(dialog().getByText(U.giveBackBody('经办人', '联调验证'))).toBeTruthy()
  fireEvent.change(dialog().getByRole('textbox', { name: U.note }), { target: { value: '用完了' } })
  submit(U.giveBack)
  await closed()
  expect(writes()[1]).toEqual({
    method: 'POST',
    path: '/hosts/h1/uses/r1/return',
    body: { note: '用完了' },
  })
  const row = await screen.findByRole('row', { name: /用完了/ })
  expect(within(row).getByText(msg.status.hostUse.returned)).toBeTruthy()
})

it('只能登记使用的成员：看得到登记，看不到编辑、退役和删除', async () => {
  mount({}, {}, [...READ, 'cmdb.use:write'])
  expect(await screen.findByRole('button', { name: U.register })).toBeTruthy()
  expect(screen.queryByRole('button', { name: msg.common.more })).toBeNull()
  expect(screen.queryByRole('button', { name: msg.common.edit })).toBeNull()
})

it('收回权限、换主机时，开着的表单一起撤掉', async () => {
  const { grant, go, answer } = mount()
  await open(msg.common.edit)
  grant(READ)
  await closed()
  expect(screen.queryByRole('button', { name: msg.common.edit })).toBeNull()
  grant(WRITE)
  await open(msg.common.edit)
  answer('/hosts/h2', hostOf('h2', { hostName: 'db_02' }))
  await go('assets/hosts/h2/overview')
  await closed()
  expect((await screen.findAllByText('db_02')).length).toBeGreaterThan(0)
})

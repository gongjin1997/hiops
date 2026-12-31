// 添加、编辑、改状态、登记使用、归还：校验、服务端报错对到字段、别人先改了怎么办
import { hostOf } from '@/testing/hosts'
import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import { expect, it } from 'vitest'
import { msg } from '@/i18n'
import { list, mountEnv, refuse } from '@/testing/env'
import { expectFieldFocus, fieldEl } from '@/testing/field'
import { master, nodes, READ, WRITE as EDIT } from '../../testing/tree'
import { Component } from '../../routes'

const H = msg.assets.hosts
const U = msg.assets.hostDetail.usage
const WRITE = [...EDIT, 'cmdb.use:write']
const host = hostOf('h1', {
  hostName: 'api_01',
  address: '192.0.2.11',
  revision: 3,
  topologyNodeId: 'l',
  labels: { env: 'prod' },
})
const use = {
  id: 'r1',
  userId: 'u1',
  userName: '经办人',
  purpose: '联调验证',
  startedAt: '2026-01-01T00:00:00Z',
}

function mount(own: object = {}, routes = {}, env = {}, at = 'hosts/h1/usage') {
  const row = { ...host, ...own }
  const uses = row.activeUse ? [row.activeUse] : []
  return mountEnv({
    page: Component,
    at: `assets/${at}`,
    perms: WRITE,
    env,
    routes: {
      '/hosts': list([row]),
      '/hosts/h1': row,
      '/hosts/h1/uses': list(uses),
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
  submit(msg.common.add)
  expect(await dialog().findByText(H.form.nameError)).toBeTruthy()
  expect(dialog().getByText(H.form.invalidIp)).toBeTruthy()
  expect(writes()).toEqual([])
  type('hostName', 'test_01')
  type('address', ' 192.0.2.25 ')
  type('labels', 'env=prod\nrole=web')
  submit(msg.common.add)
  await expectFieldFocus('hostName')
  expect(dialog().getByText(H.form.invalid)).toBeTruthy()
  expect(document.body.innerHTML).not.toContain(secret)
  answer('POST /hosts', host)
  type('hostName', 'test_02')
  fireEvent.mouseDown(dialog().getByRole('combobox', { name: msg.assets.places.node }))
  fireEvent.click(await screen.findByRole('option', { name: 'Beta业务' }))
  submit(msg.common.add)
  await closed()
  expect(writes().at(-1)!.body).toEqual({
    hostName: 'test_02',
    topologyNodeId: 'b',
    address: '192.0.2.25',
    lifecycleStatus: 'active',
    labels: { env: 'prod', role: 'web' },
  })
})

it('添加完主机，从成功提示就能接着接入，名称和地址已经带上；不能接入的人只看到提示', async () => {
  const added = hostOf('h9', { hostName: 'test_09', address: '192.0.2.99' })
  const { grant, answer } = mount({}, {}, {}, 'hosts')
  const add = async (row: typeof added) => {
    answer('POST /hosts', row)
    await open(H.add)
    type('hostName', row.hostName)
    type('address', row.address)
    submit(msg.common.add)
    await closed()
    await screen.findByText(H.addDone(row.hostName))
  }
  await add(hostOf('h8', { hostName: 'test_08', address: '192.0.2.98' }))
  expect(screen.queryByRole('button', { name: H.enrollOne })).toBeNull()
  grant([...WRITE, 'node.agent:read', 'node.agent:write'])
  await add(added)
  const toasts = await screen.findByRole('region', { name: new RegExp(msg.common.toastRegion) })
  fireEvent.click(await within(toasts).findByRole('button', { name: H.enrollOne }))
  expect(await screen.findByRole('dialog', { name: msg.assets.enroll.title })).toBeTruthy()
  expect(field('name').value).toBe(added.hostName)
  expect(field('address').value).toBe(added.address)
})

it('部署规划中的主机和已占用的 IP 提示具体原因，不误报格式', async () => {
  mount(
    {},
    {
      'PUT /hosts/h1': () =>
        refuse(422, '请核对', {
          hostName: '主机写在部署规划里，请先在规划里换掉再改名',
          address: '已有在用的主机用着它',
        }),
    },
  )
  await open(msg.common.edit)
  type('hostName', 'server-03')
  type('address', '192.0.2.53')
  submit(msg.common.save)
  expect(await dialog().findByText(H.form.planned)).toBeTruthy()
  expect(dialog().getByText(H.form.taken)).toBeTruthy()
  expect(dialog().queryByText(H.form.invalidIp)).toBeNull()
  expect(dialog().queryByText(H.form.nameError)).toBeNull()
})

it('编辑只提交改了的字段；没改就关掉，不发请求', async () => {
  const { writes } = mount({}, { 'PUT /hosts/h1': host })
  await open(msg.common.edit)
  submit(msg.common.save)
  await closed()
  expect(writes()).toEqual([])
  await open(msg.common.edit)
  expect(field('labels').value).toBe('env=prod')
  type('description', '网关')
  submit(msg.common.save)
  await closed()
  expect(writes()).toEqual([
    { method: 'PUT', path: '/hosts/h1', body: { description: '网关', revision: 3 } },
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

it('别人先改了：保存被拒后重新读一遍，写明原因，旧内容不能再提交', async () => {
  const why = '主机已被别人修改，请重新打开'
  const { writes, reads, answer } = mount({}, { 'PUT /hosts/h1': () => refuse(409, why) })
  await open(msg.common.edit)
  type('description', '网关')
  answer('/hosts/h1', { ...host, revision: 4 })
  const before = reads('/hosts/h1')
  submit(msg.common.save)
  expect(await dialog().findByText(why)).toBeTruthy()
  expect(reads('/hosts/h1')).toBe(before + 1)
  expect(await dialog().findByText(H.form.changed)).toBeTruthy()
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
  await open(msg.common.edit)
  type('description', '网关')
  broken = true
  submit(msg.common.save)
  expect(await dialog().findByText(H.form.readError)).toBeTruthy()
  expect(field('description').value).toBe('网关')
  broken = false
  fireEvent.click(dialog().getByRole('button', { name: msg.common.retry }))
  await waitFor(() => expect(dialog().queryByText(H.form.readError)).toBeNull())
  submit(msg.common.save)
  await waitFor(() => expect(writes()).toHaveLength(2))
})

it('恢复退役的主机，复用状态接口并提交原因', async () => {
  const { writes } = mount(
    { lifecycleStatus: 'retired' },
    { 'POST /hosts/batch-lifecycle': { changed: 1 } },
  )
  await open(H.restore)
  fireEvent.change(dialog().getByPlaceholderText(H.reasonPlaceholder), {
    target: { value: '重新启用' },
  })
  submit(H.setActive)
  await closed()
  expect(writes()[0]).toEqual({
    method: 'POST',
    path: '/hosts/batch-lifecycle',
    body: { hosts: [{ id: 'h1', revision: 3 }], status: 'active', reason: '重新启用' },
  })
})

it('生产环境退役一台要输入主机名', async () => {
  const { writes } = mount(
    {},
    { 'POST /hosts/batch-lifecycle': { changed: 1 } },
    { class: 'production', name: '生产' },
  )
  await more(H.retire)
  expect(dialog().getByText(msg.common.productionTarget('生产'))).toBeTruthy()
  const ok = dialog().getByRole<HTMLButtonElement>('button', { name: H.retire })
  expect(ok.disabled).toBe(true)
  fireEvent.change(dialog().getByRole('textbox', { name: /api_01/ }), {
    target: { value: 'api_01' },
  })
  await waitFor(() => expect(ok.disabled).toBe(false))
  submit(H.retire)
  await closed()
  expect(writes()[0]!.body).toEqual({
    hosts: [{ id: 'h1', revision: 3 }],
    status: 'retired',
    reason: '',
  })
})

it('登记使用：用途必填；登记以后详情写明谁在用，可以归还', async () => {
  const { writes, answer } = mount({}, { 'POST /hosts/h1/uses': use })
  await more(U.register)
  submit(U.register)
  expect(await dialog().findByText(U.purposeRequired)).toBeTruthy()
  type('purpose', '联调验证')
  answer('/hosts/h1', { ...host, activeUse: use })
  answer('/hosts/h1/uses', list([use]))
  submit(U.register)
  await closed()
  expect(writes()[0]!.body).toEqual({ purpose: '联调验证' })
  expect((await screen.findAllByText('经办人')).length).toBeGreaterThan(1)
  answer('POST /hosts/h1/uses/r1/return', { ...use, state: 'returned' })
  await more(U.giveBack)
  expect(dialog().getByText(U.giveBackBody(use.userName, use.purpose))).toBeTruthy()
  submit(U.giveBack)
  await closed()
  expect(writes()[1]).toEqual({
    method: 'POST',
    path: '/hosts/h1/uses/r1/return',
    body: { note: '' },
  })
})

it('主机有登记时只能归还，不能退役', async () => {
  mount({ activeUse: use })
  fireEvent.click(await screen.findByRole('button', { name: msg.common.more }))
  const retire = await screen.findByRole('menuitem', { name: new RegExp(`^${H.retire}`) })
  expect(retire.getAttribute('aria-disabled')).toBe('true')
  expect(screen.getByRole('menuitem', { name: /^删除/ }).getAttribute('aria-disabled')).toBe('true')
  expect(screen.getByRole('menuitem', { name: U.giveBack })).toBeTruthy()
})

it('归还时登记已经变了：说明原因，不拿旧登记再提交', async () => {
  const { writes, answer } = mount(
    { activeUse: use },
    { 'POST /hosts/h1/uses/r1/return': () => refuse(409) },
  )
  await more(U.giveBack)
  answer('/hosts/h1', { ...host, activeUse: { ...use, id: 'r2' } })
  submit(U.giveBack)
  expect(await dialog().findByText(U.changed)).toBeTruthy()
  submit(U.giveBack)
  await waitFor(() =>
    expect(dialog().getByRole<HTMLButtonElement>('button', { name: U.giveBack }).disabled).toBe(
      false,
    ),
  )
  expect(writes()).toHaveLength(1)
})

it('登记使用和主机编辑是独立权限', async () => {
  const { grant } = mount()
  grant(EDIT)
  fireEvent.click(await screen.findByRole('button', { name: msg.common.more }))
  expect(await screen.findByRole('menuitem', { name: H.retire })).toBeTruthy()
  expect(screen.queryByRole('menuitem', { name: U.register })).toBeNull()
  fireEvent.keyDown(screen.getByRole('menu'), { key: 'Escape' })
  grant([...READ, 'cmdb.use:write'])
  await open(U.register)
  expect(screen.queryByRole('button', { name: msg.common.edit })).toBeNull()
  grant(READ)
  await closed()
  grant([...READ, 'cmdb.use:write'])
  expect(await screen.findByRole('button', { name: U.register })).toBeTruthy()
  expect(screen.queryByRole('dialog')).toBeNull()
})

it('收回权限、换主机时，开着的表单一起撤掉', async () => {
  const { grant, go, answer } = mount()
  await open(msg.common.edit)
  grant(['cmdb.asset:read'])
  await closed()
  expect(screen.queryByRole('button', { name: msg.common.edit })).toBeNull()
  grant(WRITE)
  await open(msg.common.edit)
  answer('/hosts/h2', { ...host, id: 'h2', hostName: 'db_02' })
  await go('assets/hosts/h2/overview')
  await closed()
  expect(await screen.findByText('db_02', { selector: 'h1,h2,h3,span,div' })).toBeTruthy()
})

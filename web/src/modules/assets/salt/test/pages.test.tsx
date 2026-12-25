// Salt 通道的三个分区（页面设计「执行节点」）：谁能改、表单校验、归属和受管文件的名称
import { expect, it } from 'vitest'
import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import { msg } from '@/i18n'
import { list, mountEnv, refuse } from '@/testing/env'
import { expectFieldFocus, fieldEl } from '@/testing/field'
import { Component } from '../../routes'

const S = msg.assets.nodes.salt
const READ = ['node.agent:read']
const ADMIN = [...READ, 'node.salt:write', 'cmdb.asset:read']
const ORPHAN = 'a1b2c3d4e5f60718293a4b5c6d7e8f90'
const master = {
  id: 101,
  endpoint: 'https://salt.invalid:8443',
  address: '192.0.2.101',
  username: 'saltproof',
  status: 'ok',
  running: 'ok',
  updatedAt: '2026-12-20T01:00:00Z',
}
const file = (assetId: string, name: string) => ({
  assetId,
  source: `salt://file/${name}`,
  destination: `/opt/hiops/files/${name}`,
  sha256: '1'.repeat(64),
  ruleVersion: 'v1',
})
const host = (id: string, hostName: string, extra: object = {}) => ({
  id,
  hostName,
  address: '192.0.2.12',
  lifecycleStatus: 'active',
  ...extra,
})
const routes = {
  '/salt/masters': list([master]),
  '/salt/bindings': list([
    {
      assetId: 'bound',
      hostName: 'bound-01',
      hostIp: '192.0.2.11',
      masterId: 101,
      masterIp: master.address,
      minionId: 'minion-01',
      updatedAt: '2026-12-20T01:00:00Z',
    },
  ]),
  '/salt/managed-files': list([file('bound', 'app.conf'), file(ORPHAN, 'orphan.conf')]),
  '/hosts': list([
    host('bound', 'bound-01'),
    host('free', 'free-02'),
    host('agent', 'agent-only', { goNodeId: 'node-1' }),
    host('gone', 'retired-host', { lifecycleStatus: 'retired' }),
  ]),
}
const mount = (section: string, perms: string[], more = {}) =>
  mountEnv({
    page: Component,
    at: `assets/nodes/salt/${section}`,
    perms,
    routes: { ...routes, ...more },
  })
const button = (name: string) => screen.queryByRole('button', { name })
const link = (name: string) => screen.getByRole('link', { name: new RegExp(name) })
const open = async (name: string) => {
  fireEvent.click(await screen.findByRole('button', { name }))
  return within(await screen.findByRole('dialog'))
}
const type = (name: string, value: string) =>
  fireEvent.change(fieldEl(name)!, { target: { value } })
const pick = async (form: ReturnType<typeof within>, option: RegExp) => {
  fireEvent.mouseDown(form.getAllByRole('combobox')[0]!)
  fireEvent.click(await screen.findByRole('option', { name: option }))
}

it('没有 node.salt:write 时三个分区都只能看，也不去读主机清单', async () => {
  const { reads, at } = mount('masters', [
    ...READ,
    'node.agent:write',
    'cmdb.asset:read',
    'cmdb.asset:write',
  ])
  await screen.findByText(master.endpoint)
  expect(button(S.masters.add)).toBeNull()
  expect(screen.queryByText(S.masters.cols.actions)).toBeNull()
  fireEvent.click(link(S.sections.bindings))
  await screen.findByText('minion-01')
  expect(at()).toBe('assets/nodes/salt/bindings')
  expect(button(S.bindings.add)).toBeNull()
  fireEvent.click(link(S.sections.files))
  await screen.findByText('/opt/hiops/files/app.conf')
  expect(button(S.files.add)).toBeNull()
  // 对不上归属的主机写明原因，不露出内部编号
  expect(screen.getByText(S.files.unmatchedHost)).toBeTruthy()
  expect(document.body.textContent).not.toContain(ORPHAN)
  expect(reads('/hosts')).toBe(0)
})

it('撤掉写权限时表单关闭、按钮消失；撤掉读权限后整页不可见', async () => {
  const { grant } = mount('masters', ADMIN)
  await open(S.masters.add)
  grant(READ)
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(button(S.masters.add)).toBeNull()
  expect(screen.getByText(master.endpoint)).toBeTruthy()
  grant([])
  await waitFor(() => expect(screen.queryByText(master.endpoint)).toBeNull())
})

it('确认删除时重新核对本环境的权限，已经失效就不提交', async () => {
  const { grant, writes } = mount('masters', ADMIN)
  await screen.findByText(master.endpoint)
  fireEvent.click(screen.getByRole('button', { name: /更多/ }))
  fireEvent.click(await screen.findByRole('menuitem', { name: S.masters.remove }))
  const ask = within(await screen.findByRole('dialog'))
  grant(READ, ADMIN)
  await waitFor(() => expect(button(S.masters.add)).toBeNull())
  fireEvent.click(ask.getByRole('button', { name: S.masters.remove }))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(writes()).toEqual([])
})

it('登记主控：服务端指出的字段标在输入框下，其他内容保留', async () => {
  const why = 'Salt 主控地址必须以 https:// 开头'
  const { writes } = mount('masters', ADMIN, {
    'POST /salt/masters': () => refuse(422, '主控地址不合法', { endpoint: why }),
  })
  const form = await open(S.masters.add)
  type('endpoint', 'http://salt.invalid:8000')
  type('address', '10.0.0.8')
  type('username', 'saltops')
  type('password', 'test-secret-123')
  fireEvent.click(form.getByRole('button', { name: S.masters.add }))
  expect(await form.findByText(why)).toBeTruthy()
  await expectFieldFocus('endpoint')
  expect(fieldEl('address')!.value).toBe('10.0.0.8')
  expect(writes()).toHaveLength(1)
})

it('登记归属只列还没归属的在用主机，Minion ID 不接受通配', async () => {
  const { writes } = mount('bindings', ADMIN)
  await screen.findByText('minion-01')
  const form = await open(S.bindings.add)
  fireEvent.mouseDown(form.getAllByRole('combobox')[0]!)
  await screen.findByRole('listbox')
  expect(screen.getAllByRole('option').map((o) => o.textContent)).toEqual(['free-02 (192.0.2.12)'])
  fireEvent.click(screen.getByRole('option'))
  type('minionId', 'prod-*')
  fireEvent.click(form.getByRole('button', { name: msg.common.save }))
  expect(await form.findByText(S.bindings.invalidMinion)).toBeTruthy()
  expect(writes()).toEqual([])
  type('minionId', 'minion-exact-02')
  fireEvent.click(form.getByRole('button', { name: msg.common.save }))
  await waitFor(() =>
    expect(writes()).toEqual([
      {
        method: 'PUT',
        path: '/salt/bindings',
        body: {
          assetId: 'free',
          hostName: 'free-02',
          hostIp: '192.0.2.12',
          masterId: 101,
          minionId: 'minion-exact-02',
        },
      },
    ]),
  )
})

it('登记归属要先能看主机', async () => {
  mount('bindings', [...READ, 'node.salt:write'])
  await screen.findByText('minion-01')
  expect(button(S.bindings.add)).toBeNull()
})

it('受管文件：来源和目标路径先在本地核对，SHA-256 统一成小写', async () => {
  const { writes } = mount('files', ADMIN)
  await screen.findByText('/opt/hiops/files/app.conf')
  const form = await open(S.files.add)
  await pick(form, /bound-01/)
  type('source', 'salt://app.conf')
  type('destination', '/opt/hiops/files/../etc/passwd')
  type('sha256', 'A'.repeat(64))
  fireEvent.click(form.getByRole('button', { name: msg.common.save }))
  expect(await form.findByText(S.files.invalidSource)).toBeTruthy()
  expect(form.getByText(S.files.invalidPath)).toBeTruthy()
  expect(writes()).toEqual([])
  type('source', 'salt://file/new.conf')
  type('destination', '/opt/hiops/files/new.conf')
  fireEvent.click(form.getByRole('button', { name: msg.common.save }))
  await waitFor(() => expect(writes()).toHaveLength(1))
  expect(writes()[0]!.body).toEqual({
    assetId: 'bound',
    source: 'salt://file/new.conf',
    destination: '/opt/hiops/files/new.conf',
    sha256: 'a'.repeat(64),
  })
})

it('搜索没有命中时可以一键清除', async () => {
  mount('bindings?q=nothing', ADMIN)
  expect(await screen.findByText(S.bindings.noMatch)).toBeTruthy()
  fireEvent.click(screen.getAllByRole('button', { name: msg.common.clearFilters }).at(-1)!)
  expect(await screen.findByText('minion-01')).toBeTruthy()
})

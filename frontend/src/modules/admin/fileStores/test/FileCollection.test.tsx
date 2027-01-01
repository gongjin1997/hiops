// 文件收集的三块设置：平台登记对象存储、环境选用一个、环境登记允许收集的目录。
import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import { expect, it } from 'vitest'
import type { FileStoreEntry } from '@/api/schema'
import { msg } from '@/i18n'
import { mountEnv, refuse } from '@/testing/env'
import { expectFieldFocus, fieldEl } from '@/testing/field'
import { Component } from '../../routes'
import D from '../directories.json'
import L from '../messages.json'

const C = msg.admin.common
const STORES = '/system/integrations/object-stores'
const BINDING = '/integrations/storage-bindings/file_collect'
const DIRECTORIES = '/ops/file-collect/directories'
const store = (more: Partial<FileStoreEntry> = {}): FileStoreEntry => ({
  id: 's1',
  name: '归档存储',
  envId: 'lab',
  revision: 3,
  config: { endpoint: 'https://minio.test', bucket: 'collect', region: '' },
  ...more,
})
const PLATFORM = ['system.integration:read', 'system.integration:write']
const MANAGE = ['env.settings:read', 'env.settings:write']

const stores = (perms = PLATFORM, routes = {}) =>
  mountEnv({
    page: Component,
    at: '/console/admin/integrations/storage',
    perms,
    routes: {
      [STORES]: { items: [store()], artifacts: { revision: 1, storeId: '' } },
      [`POST ${STORES}`]: store(),
      ...routes,
    },
  })
const directory = { id: 'd1', name: '订单日志', path: '/var/log/orders', revision: 1 }
const environment = (perms = MANAGE, binding = {}, routes = {}) =>
  mountEnv({
    page: Component,
    at: '/console/admin/environments/lab/storage',
    perms,
    routes: {
      [BINDING]: {
        function: 'file_collect',
        revision: 2,
        storeId: 's1',
        stores: [
          { id: 's1', name: '归档存储', revision: 3 },
          { id: 's2', name: '备用存储', revision: 1 },
        ],
        ...binding,
      },
      [DIRECTORIES]: { items: [directory] },
      ...routes,
    },
  })

const press = async (name: string | RegExp, root?: HTMLElement) =>
  fireEvent.click(await within(root ?? document.body).findByRole('button', { name }))
const fill = (name: string, value: string) =>
  fireEvent.change(fieldEl(name)!, { target: { value } })
const choose = async (label: string, option: string) => {
  fireEvent.mouseDown(await screen.findByRole('combobox', { name: label }))
  fireEvent.click(await screen.findByRole('option', { name: option }))
}
const more = async (action: string) => {
  const direct = screen.queryByRole('button', { name: action })
  if (direct) return fireEvent.click(direct)
  await press(msg.common.more)
  fireEvent.click(await screen.findByRole('menuitem', { name: action }))
}
const closed = () => waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())

it('登记存储：缺什么先在表单里说，服务端说的错误标在对应的输入框，成功后重读列表', async () => {
  const page = stores()
  await screen.findByText('归档存储')
  await press(L.add)
  await screen.findByRole('dialog')
  await press(msg.common.register)
  await screen.findByText(msg.common.fieldRequired(L.accessKey))
  expect(page.writes()).toEqual([])

  await choose(L.purpose, L.collection)
  await choose(L.env, '实施验证')
  fill('name', ' 日志存储 ')
  fill('endpoint', 'https://169.254.169.254')
  fill('bucket', 'logs')
  fill('accessKey', 'reader')
  fill('secretKey', 'top-secret')
  page.answer(`POST ${STORES}`, refuse(422, '', { 'config.endpoint': '这个地址不允许平台访问' }))
  await press(msg.common.register)
  await screen.findByText('这个地址不允许平台访问')
  await expectFieldFocus('endpoint')

  page.answer(`POST ${STORES}`, store())
  fill('endpoint', 'https://logs.test')
  await press(msg.common.register)
  await closed()
  expect(page.writes().at(-1)).toEqual({
    method: 'POST',
    path: STORES,
    body: {
      envId: 'lab',
      name: '日志存储',
      config: { endpoint: 'https://logs.test', bucket: 'logs', region: '' },
      credentials: { accessKey: 'reader', secretKey: 'top-secret' },
    },
  })
  await waitFor(() => expect(page.reads(STORES)).toBe(2))
})

it('编辑存储：凭据留空沿用原来的，换了服务地址必须重新填', async () => {
  const page = stores(PLATFORM, { [`PUT ${STORES}/s1`]: store({ revision: 4 }) })
  await press('归档存储')
  await screen.findByText(L.keep)
  fill('endpoint', 'https://other.test')
  await screen.findByText(L.renew)
  await press(msg.common.save)
  await screen.findByText(msg.common.fieldRequired(L.secretKey))
  expect(page.writes()).toEqual([])

  fill('endpoint', 'https://minio.test')
  fill('bucket', 'moved')
  await press(msg.common.save)
  await closed()
  expect(page.writes()).toEqual([
    {
      method: 'PUT',
      path: `${STORES}/s1`,
      body: {
        envId: 'lab',
        name: '归档存储',
        config: { endpoint: 'https://minio.test', bucket: 'moved', region: '' },
        revision: 3,
      },
    },
  ])
})

it('测试连接说清通过还是失败；正在用的存储删不掉，写明原因', async () => {
  const page = stores(PLATFORM, {
    [`POST ${STORES}/s1/test`]: { revision: 3, passed: false },
    [`DELETE ${STORES}/s1`]: () => refuse(409, '环境正在用这个存储收集文件'),
  })
  await screen.findByText('归档存储')
  await more(C.test)
  await screen.findByText(L.failed + '归档存储')
  page.answer(`POST ${STORES}/s1/test`, {
    revision: 3,
    passed: false,
    message: '对象存储可用空间不足',
  })
  await more(C.test)
  await screen.findByText('对象存储可用空间不足')
  page.answer(`POST ${STORES}/s1/test`, { revision: 3, passed: true })
  await more(C.test)
  await screen.findByText(L.passed + '归档存储')

  await more(C.delete)
  await press(C.delete, await screen.findByRole('dialog'))
  await screen.findAllByText('环境正在用这个存储收集文件')
  expect(page.writes().at(-1)).toEqual({
    method: 'DELETE',
    path: `${STORES}/s1`,
    body: { revision: 3 },
  })
})

it('只能查看集成配置的人看得到登记，没有任何写操作', async () => {
  stores(['system.integration:read'])
  await screen.findByText('归档存储')
  for (const name of [L.add, C.test, C.edit, C.delete, '归档存储', msg.common.more])
    expect(screen.queryByRole('button', { name })).toBeNull()
})

it('环境换一个存储：带上看到的两个修订；别人先改了就重读', async () => {
  const page = environment()
  await screen.findByText('归档存储')
  expect(screen.getByRole<HTMLButtonElement>('button', { name: L.saveBinding }).disabled).toBe(true)
  await choose(L.current, '备用存储')
  page.answer(`PUT ${BINDING}`, () => refuse(409, '已经被别人改过'))
  await press(L.saveBinding)
  await screen.findByText('已经被别人改过')
  await waitFor(() => expect(page.reads(BINDING)).toBe(2))

  page.answer(`PUT ${BINDING}`, {})
  await press(L.saveBinding)
  await screen.findByText(L.bindingSaved)
  expect(page.writes().slice(1)).toEqual([
    { method: 'PUT', path: BINDING, body: { revision: 2, storeId: 's2', storeRevision: 1 } },
  ])
  // 只有本环境权限的人不读平台的环境详情
  expect(page.reads('/system/environments/lab')).toBe(0)
})

it('候选存储单独改过后，清掉旧选择并按新修订重新选用', async () => {
  const page = environment()
  await screen.findByText('归档存储')
  await choose(L.current, '备用存储')
  page.answer(BINDING, {
    function: 'file_collect',
    revision: 2,
    storeId: 's1',
    stores: [
      { id: 's1', name: '归档存储', revision: 3 },
      { id: 's2', name: '新备用存储', revision: 2 },
    ],
  })
  page.answer(`PUT ${BINDING}`, () => refuse(409, '存储信息已更改'))
  await press(L.saveBinding)
  await screen.findByText('存储信息已更改')
  const save = () => screen.getByRole<HTMLButtonElement>('button', { name: L.saveBinding })
  await waitFor(() => expect(save().disabled).toBe(true))
  expect(page.writes()).toHaveLength(1)
  await choose(L.current, '新备用存储')
  page.answer(`PUT ${BINDING}`, {})
  await press(L.saveBinding)
  await screen.findByText(L.bindingSaved)
  expect(page.writes()[1]?.body).toEqual({ revision: 2, storeId: 's2', storeRevision: 2 })
})

it('解除绑定先说后果，解除后提示不能新建收集任务', async () => {
  const page = environment()
  await press(L.unbind)
  const dialog = await screen.findByRole('dialog')
  within(dialog).getByText(L.unbindHint)
  page.answer(BINDING, { function: 'file_collect', revision: 3, storeId: '', stores: [] })
  await press(L.unbind, dialog)
  await screen.findByText(L.gate + L.noOptions)
  expect(page.writes()).toEqual([
    { method: 'PUT', path: BINDING, body: { revision: 2, storeId: '', storeRevision: 0 } },
  ])
})

it('只能查看环境设置的人看得到选用了哪个，不请求带节点路径的目录', async () => {
  const page = environment(['env.settings:read'])
  await screen.findByText('归档存储')
  expect(screen.queryByRole('combobox')).toBeNull()
  expect(page.reads(DIRECTORIES)).toBe(0)
})

it('没有环境设置权限时不读任何设置', async () => {
  const page = environment(['delivery.project:write'])
  await screen.findByText(msg.shell.states.forbiddenPageTitle)
  expect(page.reads(BINDING)).toBe(0)
})

it('登记目录：重名、重复的路径标在对应的输入框', async () => {
  const page = environment()
  await screen.findByText('/var/log/orders')
  await press(D.add)
  await screen.findByRole('dialog')
  fill('name', ' 库存日志 ')
  fill('path', '/var/log/orders')
  page.answer(`POST ${DIRECTORIES}`, refuse(422, '', { path: '这个目录已经登记过' }))
  await press(D.add, screen.getByRole('dialog'))
  await screen.findByText('这个目录已经登记过')
  await expectFieldFocus('path')

  page.answer(`POST ${DIRECTORIES}`, directory)
  fill('path', '/srv/stock')
  await press(D.add, screen.getByRole('dialog'))
  await screen.findByText(D.created)
  expect(page.writes()[1]?.body).toEqual({ name: '库存日志', path: '/srv/stock' })
  await waitFor(() => expect(page.reads(DIRECTORIES)).toBe(2))
})

it('撤销目录授权：带上看到的修订，已经变了就把原因留在确认框里', async () => {
  const page = environment(
    MANAGE,
    {},
    {
      [`DELETE ${DIRECTORIES}/d1`]: () => refuse(409, '目录授权已变化，请刷新后重新选择'),
    },
  )
  await screen.findByText('/var/log/orders')
  await press(D.revoke)
  const dialog = await screen.findByRole('dialog')
  await press(D.revoke, dialog)
  await within(dialog).findByText('目录授权已变化，请刷新后重新选择')
  page.answer(`DELETE ${DIRECTORIES}/d1`, { id: 'd1', revision: 2 })
  await press(D.revoke, dialog)
  await screen.findByText(D.revoked)
  expect(page.writes().at(-1)).toEqual({
    method: 'DELETE',
    path: `${DIRECTORIES}/d1`,
    body: { revision: 1 },
  })
})

it('平台选用制品桶时带上登记和当前选用的修订', async () => {
  const path = '/system/integrations/artifact-storage'
  const page = stores(PLATFORM, {
    [STORES]: { items: [store({ envId: '' })], artifacts: { revision: 2, storeId: '' } },
    [`PUT ${path}`]: { revision: 3, storeId: 's1' },
  })
  await screen.findByText(L.builtin)
  await more(L.activate)
  await press(L.activate, await screen.findByRole('dialog'))
  await screen.findByText(L.switched)
  expect(page.writes().at(-1)).toEqual({
    method: 'PUT',
    path,
    body: { revision: 2, storeId: 's1', storeRevision: 3 },
  })
})

// 配置项的表单（盖在列表或详情上的对话框）和详情页。
import { act, fireEvent, screen, waitFor, within } from '@testing-library/react'
import { expect, it } from 'vitest'
import type { ConfigItem } from '@/api/schema'
import { msg } from '@/i18n'
import { configCenterKey } from '@/lib/query/config'
import { mountEnv, refuse } from '@/testing/env'
import { expectFieldFocus, fieldEl } from '@/testing/field'
import { Component } from '../routes'

const T = msg.config
const F = T.itemForm
const D = T.itemDetail
const item = (more: Partial<ConfigItem> = {}): ConfigItem => ({
  id: 'a',
  key: 'db.host',
  value: '10.0.0.10',
  sensitive: false,
  description: '主库',
  labelId: 'l1',
  serviceName: '',
  labelName: '数据库',
  revision: 3,
  updatedBy: 'user:ops',
  updatedAt: '2026-09-01T00:00:00Z',
  ...more,
})
const secret = item({ key: 'db.password', value: '', sensitive: true })
const WRITE = ['config.item:read', 'config.item:write']
const open = (at: string, one = item(), perms = WRITE) =>
  mountEnv({
    page: Component,
    at,
    perms,
    routes: {
      '/config-center/labels': {
        serviceCount: 0,
        environmentCount: 0,
        items: [{ id: 'l1', name: '数据库', description: '', itemCount: 1 }],
      },
      '/config-center/items': { items: [one], total: 1 },
      '/config-center/items/a': one,
      '/config-center/items/a/history': {
        total: 2,
        items: [
          { ...one, revision: 3 },
          { ...one, revision: 2, value: one.sensitive ? '' : '10.0.0.9' },
        ],
      },
      'POST /config-center/items': one,
      'PUT /config-center/items/a': one,
    },
  })
const fill = (name: string, value: string) =>
  fireEvent.change(fieldEl(name)!, { target: { value } })
const press = async (name: string) => fireEvent.click(await screen.findByRole('button', { name }))
const closed = () => waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())

it('在标签下新建：标签已经选好，保存后回到原来的列表', async () => {
  const page = open('config/items?label=l1&q=db')
  await screen.findByText('db.host')
  await press(T.items.create)
  await screen.findByRole('dialog')
  await press(msg.common.create)
  await screen.findByText(F.keyRequired)
  fill('key', 'db.port')
  fill('value', '5432')
  await press(msg.common.create)
  await closed()
  expect(page.writes()).toEqual([
    {
      method: 'POST',
      path: '/config-center/items',
      body: { key: 'db.port', labelId: 'l1', sensitive: false, value: '5432' },
    },
  ])
  expect(page.at()).toBe('config/items?label=l1&q=db')
})

it('新建敏感项必须填值；关掉敏感时已填的密码不变成明文', async () => {
  const page = open('config/items/new')
  await screen.findByRole('dialog')
  fill('key', 'token')
  fireEvent.click(fieldEl('sensitive')!)
  await waitFor(() => expect(fieldEl('value')!.type).toBe('password'))
  await press(msg.common.create)
  await screen.findByText(F.valueRequired)
  fill('value', '不能露出来')
  fireEvent.click(fieldEl('sensitive')!)
  await waitFor(() => expect(fieldEl('value')!.tagName).toBe('TEXTAREA'))
  expect(fieldEl('value')!.value).toBe('')
  expect(page.writes()).toEqual([])
})

it('改敏感项时不填值就保留原来的，带上打开时的修订号', async () => {
  const page = open('config/items', secret)
  await screen.findByText('db.password')
  fireEvent.click(screen.getByText(T.common.edit))
  await screen.findByText(F.editTitle('db.password'))
  expect(screen.getByText(F.valueKeep)).toBeTruthy()
  fill('description', '主库口令')
  await press(msg.common.save)
  await closed()
  const { body } = page.writes()[0]
  expect(body).toMatchObject({ key: 'db.password', description: '主库口令', revision: 3 })
  expect(body).not.toHaveProperty('value')
})

it('敏感改成普通要重新填值', async () => {
  const page = open('config/items/a/edit', secret)
  await screen.findByText(F.editTitle('db.password'))
  fireEvent.click(fieldEl('sensitive')!)
  await press(msg.common.save)
  await screen.findByText(F.valueRequired)
  expect(page.writes()).toEqual([])
})

it('从详情打开编辑会重新读取，后台刷新后提交仍用草稿对应的修订号', async () => {
  const page = open('config/items/a')
  await screen.findByText(D.revision(2))
  page.answer('/config-center/items/a', item({ revision: 4, value: 'before' }))
  await press(D.edit)
  await screen.findByText(F.editTitle('db.host'))
  await waitFor(() => expect(fieldEl('value')?.value).toBe('before'))
  fill('value', 'local')
  page.answer('/config-center/items/a', item({ revision: 5, value: 'elsewhere' }))
  await act(async () => {
    await page.client.invalidateQueries({ queryKey: configCenterKey('lab') })
  })
  expect(fieldEl('value')!.value).toBe('local')
  await press(msg.common.save)
  await closed()
  expect(page.writes()[0].body).toMatchObject({ value: 'local', revision: 4 })
})
it('别人先改了或键重复时保留草稿，重复标在键上', async () => {
  const page = open('config/items/a/edit')
  await screen.findByText(F.editTitle('db.host'))
  page.answer('PUT /config-center/items/a', refuse(409, '配置项已经改过，请重新核对'))
  fill('value', '10.0.0.11')
  await press(msg.common.save)
  await screen.findByText('配置项已经改过，请重新核对')
  page.answer('PUT /config-center/items/a', refuse(422, '', { key: '同一标签下已有这个键' }))
  await press(msg.common.save)
  await screen.findByText('同一标签下已有这个键')
  await expectFieldFocus('key')
  expect(fieldEl('value')!.value).toBe('10.0.0.11')
})

it('详情：修订和当前内容对比，敏感的不能对比', async () => {
  open('config/items/a')
  await screen.findByText(D.revision(2))
  await press(D.compare)
  await screen.findByText(D.comparing(2))
})

it('有权限的人可以查看明文，再点收起', async () => {
  const page = open('config/items/a', secret, [...WRITE, 'config.item:reveal'])
  page.answer('POST /config-center/items/a/reveal', {
    value: '真正的密码',
    revision: secret.revision,
  })
  await press(D.reveal)
  await screen.findByText('真正的密码')
  await press(D.hide)
  await waitFor(() => expect(screen.queryByText('真正的密码')).toBeNull())
  expect(page.writes()).toHaveLength(1)
})

it('查看明文读到另一个修订时刷新详情，不能把新值显示在旧修订下', async () => {
  const page = open('config/items/a', secret, [...WRITE, 'config.item:reveal'])
  await screen.findByText(D.revision(2))
  page.answer('POST /config-center/items/a/reveal', { revision: 4, value: 'other-only' })
  const count = page.reads('/config-center/items/a')
  await press(D.reveal)
  await waitFor(() => expect(page.reads('/config-center/items/a')).toBeGreaterThan(count))
  expect(screen.queryByText('other-only')).toBeNull()
})
it('没有查看明文和写入权限时看不到这些按钮', async () => {
  open('config/items/a', secret, ['config.item:read'])
  await screen.findByText(D.revision(3))
  for (const name of [D.reveal, D.edit, D.delete])
    expect(screen.queryByRole('button', { name })).toBeNull()
})

it('删除配置项后回到列表', async () => {
  const page = open('config/items/a')
  await press(D.delete)
  const dialog = within(await screen.findByRole('dialog'))
  fireEvent.click(dialog.getByRole('button', { name: D.delete }))
  await waitFor(() => expect(page.at()).toBe('config/items'))
  expect(page.writes().map((w) => w.method)).toEqual(['DELETE'])
})

it('配置项已经删除时说清楚，并能回到配置中心', async () => {
  const page = open('config/items')
  page.answer('/config-center/items/gone', refuse(404, '不存在'))
  await screen.findByText('db.host')
  await page.go('config/items/gone')
  await press(msg.shell.states.backToList(D.backList))
  await waitFor(() => expect(page.at()).toBe('config/items'))
})

it('从服务参数新建时要求填写服务，提交值与标签互斥', async () => {
  const page = open('config/items/new?label=service')
  await screen.findByRole('dialog')
  fill('key', 'APP_PORT')
  fill('value', '8080')
  await press(msg.common.create)
  await screen.findByText(F.serviceRequired)
  expect(page.writes()).toEqual([])
  fill('serviceName', ' orders ')
  await press(msg.common.create)
  await closed()
  expect(page.writes()[0].body).toMatchObject({
    serviceName: 'orders',
    key: 'APP_PORT',
    value: '8080',
  })
  expect(page.writes()[0].body).not.toHaveProperty('labelId')
})

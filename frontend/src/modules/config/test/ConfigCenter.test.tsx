// 配置中心列表：标签、搜索分页、批量粘贴。
import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import { expect, it } from 'vitest'
import type { ConfigItem, ConfigItemBatchRequest } from '@/api/schema'
import { msg } from '@/i18n'
import { type Call, mountEnv, refuse } from '@/testing/env'
import { fieldEl } from '@/testing/field'
import { stubTableWidth } from '@/testing/table'
import { Component } from '../routes'

const T = msg.config
const labels = {
  serviceCount: 0,
  environmentCount: 2,
  items: [{ id: 'l1', name: '数据库', description: '库地址', itemCount: 30 }],
}
const row = (id: string, more: Partial<ConfigItem> = {}): ConfigItem => ({
  id,
  key: 'key.' + id,
  value: '值-' + id,
  sensitive: false,
  description: '',
  labelId: 'l1',
  serviceName: '',
  labelName: '数据库',
  revision: 3,
  updatedBy: 'user:ops',
  updatedAt: '2026-09-01T00:00:00Z',
  ...more,
})
const open = (at = 'config/items', perms = ['config.item:read', 'config.item:write']) =>
  mountEnv({
    page: Component,
    at,
    perms,
    routes: {
      '/config-center/labels': labels,
      '/config-center/items': {
        items: [row('a'), row('b', { sensitive: true, value: '' })],
        total: 32,
      },
    },
  })
const side = () => within(screen.getByRole('list', { name: T.items.group }).parentElement!)
const press = async (name: string | RegExp) =>
  fireEvent.click(await screen.findByRole('button', { name }))

it('标签、搜索和翻页都交给服务端，敏感值不显示', async () => {
  const page = open()
  await screen.findByText('key.a')
  expect(screen.getByText(T.items.encrypted)).toBeTruthy()
  expect(side().getByText('32')).toBeTruthy()

  fireEvent.click(screen.getByRole('button', { name: '第 2 页' }))
  await waitFor(() => expect(page.lastQuery('/config-center/items').page).toBe('2'))
  fireEvent.click(side().getByText('数据库'))
  await waitFor(() =>
    expect(page.lastQuery('/config-center/items')).toEqual({
      labelId: 'l1',
      page: '1',
      pageSize: '20',
    }),
  )
  // 已经选了标签，就不再单列一列标签
  expect(screen.queryByRole('columnheader', { name: T.items.cols.group })).toBeNull()
  fireEvent.change(screen.getByRole('searchbox'), { target: { value: 'pool' } })
  expect(page.lastQuery('/config-center/items')).not.toHaveProperty('q')
  fireEvent.click(screen.getByRole('button', { name: msg.common.query }))
  await waitFor(() =>
    expect(page.lastQuery('/config-center/items')).toMatchObject({ q: 'pool', labelId: 'l1' }),
  )
})

it('空配置列表只有一个新建配置项按钮，1280 宽度下默认列放得下', async () => {
  const pane = 733
  stubTableWidth(pane)
  mountEnv({
    page: Component,
    at: 'config/items',
    perms: ['config.item:read', 'config.item:write'],
    routes: {
      '/config-center/labels': { environmentCount: 0, serviceCount: 0, items: [] },
      '/config-center/items': { items: [], total: 0 },
    },
  })
  await screen.findByText(T.items.emptyTitle)
  expect(screen.getAllByRole('button', { name: T.items.create })).toHaveLength(1)
  expect(parseFloat(screen.getByRole('table').style.minWidth)).toBeLessThanOrEqual(pane)
})

it('只能查看的人没有任何写入口', async () => {
  open('config/items', ['config.item:read'])
  await screen.findByText('key.a')
  expect(screen.queryByRole('columnheader', { name: T.items.cols.actions })).toBeNull()
  for (const name of [T.items.create, T.paste.action, T.groups.create])
    expect(screen.queryByRole('button', { name })).toBeNull()
})

it('新建标签时重名标在名称上，改好再保存', async () => {
  const page = open()
  page.answer('POST /config-center/labels', (call: Call) =>
    call.body.name === '数据库' ? refuse(422, '', { name: '已有同名标签' }) : { id: 'l2' },
  )
  await press(T.groups.create)
  await press(msg.common.create)
  await screen.findByText(T.groups.nameRequired)
  expect(page.writes()).toEqual([])
  fireEvent.change(fieldEl('name')!, { target: { value: '数据库' } })
  await press(msg.common.create)
  await screen.findByText('已有同名标签')
  fireEvent.change(fieldEl('name')!, { target: { value: '缓存' } })
  await press(msg.common.create)
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(page.writes().at(-1)?.body).toMatchObject({ name: '缓存' })
})

it('删除正在看的标签后回到全部标签', async () => {
  const page = open('config/items?label=l1')
  await screen.findByText('key.a')
  const more = side().getByRole('button', { name: /数据库/, expanded: false })
  fireEvent.keyDown(more, { key: 'Enter' })
  fireEvent.click(await screen.findByRole('menuitem', { name: T.groups.deleteLabel }))
  const dialog = within(await screen.findByRole('dialog'))
  expect(dialog.getByText(T.groups.deleteBody)).toBeTruthy()
  fireEvent.click(dialog.getByRole('button', { name: T.common.delete }))
  await waitFor(() => expect(page.at()).not.toContain('label='))
  expect(page.writes()).toEqual([
    { method: 'DELETE', path: '/config-center/labels/l1', body: undefined },
  ])
})

const paste = async (text: string) => {
  fireEvent.change(await screen.findByLabelText(T.paste.action), { target: { value: text } })
  await press(T.paste.preview)
}

it('批量粘贴先看改动再整批保存，带上预览的编号', async () => {
  const page = open('config/items?label=l1')
  page.answer('POST /config-center/items/batch', ({ body }: { body: ConfigItemBatchRequest }) => ({
    previewId: 'p1',
    saved: !!body.previewId,
    items: [
      { key: 'host', action: 'update', before: '旧地址' },
      { key: 'token', action: 'replaceSecret', before: '' },
      { key: 'port', action: 'same', before: '1' },
    ],
  }))
  // 标签列表尚未返回时禁止提交，避免把用户选定的标签退回到环境范围。
  await waitFor(() =>
    expect(screen.getByRole('button', { name: T.paste.action }).hasAttribute('disabled')).toBe(
      false,
    ),
  )
  await press(T.paste.action)
  await press(T.paste.preview)
  await screen.findByText(T.paste.required)
  await paste('host=新地址\n没有等号')
  await screen.findByText(T.paste.badLines('2'))
  expect(page.writes()).toEqual([])

  await paste('host=新地址\n# 说明\ntoken=x\nport=1')
  await screen.findByText('旧地址')
  expect(screen.getByText(T.paste.secrets(1))).toBeTruthy()
  // 敏感项的新值不在预览里显示
  expect(screen.queryByText('x')).toBeNull()
  await press(T.paste.save(2))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  const items = [
    { key: 'host', value: '新地址' },
    { key: 'token', value: 'x' },
    { key: 'port', value: '1' },
  ]
  expect(page.writes().map((w) => w.body)).toEqual([
    { labelId: 'l1', items },
    { labelId: 'l1', items, previewId: 'p1' },
  ])
})

it('预览后被人改过就不保存，字段错误换算成原文的行号', async () => {
  const page = open()
  page.answer('POST /config-center/items/batch', ({ body }: { body: ConfigItemBatchRequest }) =>
    body.previewId
      ? refuse(409, '预览之后配置项有变化，请重新核对')
      : body.items[1]
        ? refuse(422, '', { 'items[1].key': '键不能超过 256 个字符' })
        : { previewId: 'p', saved: false, items: [{ key: 'a', action: 'create', before: '' }] },
  )
  await press(T.paste.action)
  await paste('a=1\n\nlong=2')
  await screen.findByText(T.paste.lineError(3, '键不能超过 256 个字符'))
  await paste('a=1')
  await press(T.paste.save(1))
  await screen.findByText('预览之后配置项有变化，请重新核对')
  await press(T.paste.back)
  expect(screen.getByLabelText<HTMLTextAreaElement>(T.paste.action).value).toBe('a=1')
})

it('粘贴的内容和现在一样时没有保存按钮', async () => {
  const page = open()
  page.answer('POST /config-center/items/batch', {
    previewId: 'p',
    saved: false,
    items: [{ key: 'a', action: 'same', before: '1' }],
  })
  await press(T.paste.action)
  await paste('a=1')
  await screen.findByText(T.paste.same)
  expect(screen.queryByRole('button', { name: /保存/ })).toBeNull()
})

it('按参数范围查询，服务批量预览和确认必须使用同一服务', async () => {
  const page = open('config/items?label=service')
  await screen.findByText('key.a')
  expect(page.lastQuery('/config-center/items')).toMatchObject({ scope: 'service' })
  page.answer('POST /config-center/items/batch', ({ body }: Call) => ({
    previewId: 'svc',
    saved: !!body.previewId,
    items: [{ key: 'PORT', action: 'create', before: '' }],
  }))
  await press(T.paste.action)
  await paste('PORT=9000')
  await screen.findByText(T.itemForm.serviceRequired)
  expect(page.writes()).toEqual([])
  fireEvent.change(screen.getByLabelText(new RegExp(T.itemForm.service)), {
    target: { value: 'orders' },
  })
  await press(T.paste.preview)
  await press(T.paste.save(1))
  await waitFor(() => expect(page.writes()).toHaveLength(2))
  expect(page.writes().map((w) => w.body.serviceName)).toEqual(['orders', 'orders'])
})

// 部署模板和组合模板的列表。
import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import { expect, it } from 'vitest'

import { msg } from '@/i18n'
import { mountEnv, refuse, type Call } from '@/testing/env'
import { NARROW_TABLE, stubTableWidth } from '@/testing/table'
import V from '../../versions/messages.json'
import { Component } from '../../routes'

const T = msg.apps.templates
const C = msg.common
const template = (i: number) => ({
  id: 't' + i,
  name: '模板' + i,
  description: '模板说明' + i,
  version: 'v' + i,
  revision: 'r' + i,
  stepCount: 3,
  parameterCount: 2,
  runnable: true,
  deployCount: i,
  updatedAt: '2026-12-01T00:00:00Z',
  updatedByName: '林小明',
})
const group = (i: number) => ({
  id: 'g' + i,
  name: '组合模板' + i,
  version: 'v1',
  revision: 'r' + i,
  memberCount: 1,
})
const count = 45
const pageOf =
  (make: (i: number) => { name: string }) =>
  ({ query }: Call) => {
    const all = Array.from({ length: count }, (_, i) => make(i + 1))
    const [page, size] = [Number(query.get('page')), Number(query.get('pageSize'))]
    const found = all.filter((row) => row.name.includes(query.get('q') ?? ''))
    const items = found.slice((page - 1) * size, page * size)
    return { items, total: found.length, tabTotal: count, page, pageSize: size }
  }
const mount = (at: string, o: { perms?: string[]; routes?: Record<string, unknown> } = {}) =>
  mountEnv({
    page: Component,
    at,
    perms: o.perms ?? ['deploy.template:read'],
    routes: {
      '/deploy/templates': pageOf(template),
      '/deploy/run-groups': pageOf(group),
      ...o.routes,
    },
  })
const cells = async (name: string) =>
  within((await screen.findByText(name)).closest('tr')!)
    .getAllByRole('cell')
    .map((cell) => cell.textContent)
const refresh = () => fireEvent.click(screen.getByRole('button', { name: C.refresh }))

it.each([
  { at: 'apps/templates', path: '/deploy/templates', name: '模板', none: T.noMatch },
  {
    at: 'apps/templates/groups',
    path: '/deploy/run-groups',
    name: '组合模板',
    none: T.groupNoMatch,
  },
])('$name 列表：搜索分页在服务端，搜索时光标不丢，页码超出时回到最后一页', async (o) => {
  const { at, lastQuery } = mount(o.at + '?page=9')
  await waitFor(() => expect(at()).toBe(o.at + '?page=3'))
  await screen.findByText(o.name + count)
  expect(lastQuery(o.path)).toMatchObject({ page: '3' })
  const box = screen.getByRole<HTMLInputElement>('searchbox')
  box.focus()
  fireEvent.change(box, { target: { value: '没有这个' } })
  expect(at()).toBe(o.at + '?page=3')
  fireEvent.keyDown(box, { key: 'Enter' })
  await screen.findByText(o.none)
  expect(document.activeElement).toBe(box)
  expect(lastQuery(o.path)).toMatchObject({
    q: '没有这个',
    page: '1',
  })
  fireEvent.click(screen.getByRole('button', { name: C.clearFilters }))
  await screen.findByText(o.name + '1')
  expect(at()).toBe(o.at)
})

it('一行写清版本、部署次数和更新时间，窄屏时不显示最后更新人', async () => {
  stubTableWidth(NARROW_TABLE)
  mount('apps/templates')
  expect(await cells('模板7')).toEqual(expect.arrayContaining(['模板7', 'v7', T.sourceLocal, '7']))
  expect(screen.queryByRole('columnheader', { name: V.by })).toBeNull()
  fireEvent.click(screen.getByRole('button', { name: C.columnSettings }))
  const columns = within(await screen.findByRole('list', { name: C.columnSettings }))
  fireEvent.click(columns.getByRole('checkbox', { name: V.by }))
  expect(await cells('模板7')).toContain('林小明')
})

it('刷新时旧数据留着，失败写明；没有权限了就不再显示', async () => {
  const { answer } = mount('apps/templates')
  await screen.findByText('模板1')
  answer('/deploy/templates', () => refuse(500, '数据库连不上'))
  refresh()
  await screen.findByText(C.staleRows)
  expect(screen.getByText('模板1')).toBeTruthy()
  answer('/deploy/templates', () => refuse(403, '没有权限'))
  refresh()
  await waitFor(() => expect(screen.queryByText('模板1')).toBeNull())
})

it('有执行权限才能从列表部署，有写权限才能另存；没有启用步骤的不能部署', async () => {
  const off = { ...template(2), runnable: false }
  mount('apps/templates', {
    perms: ['deploy.template:read', 'deploy.template:write', 'deploy.stack:execute'],
    routes: { '/deploy/templates': { items: [template(1), off], total: 2 } },
  })
  const first = within((await screen.findByText('模板1')).closest('tr')!)
  const second = within(screen.getByText('模板2').closest('tr')!)
  expect(first.getByRole('button', { name: T.deploy })).toBeTruthy()
  expect(first.getByRole('button', { name: T.saveAs })).toBeTruthy()
  expect(second.queryByRole('button', { name: T.deploy })).toBeNull()
})

it('另存为：名称要换，带上所选版本和修订，成功后进新模板', async () => {
  const { at, calls, writes } = mount('apps/templates', {
    perms: ['deploy.template:read', 'deploy.template:write'],
    routes: {
      'POST /deploy/templates/t1/save-as': { id: 'copy' },
      '/deploy/templates/copy': {
        id: 'copy',
        name: '模板1-copy',
        version: 'v1',
        revision: 'r1',
        steps: [{ key: 'a', name: '开始', type: 'startStep' }],
        parameters: [],
      },
      '/deploy/templates/copy/versions': { items: [], currentVersion: 'v1', revision: 'r1' },
    },
  })
  const row = within((await screen.findByText('模板1')).closest('tr')!)
  fireEvent.click(row.getByRole('button', { name: T.saveAs }))
  const dialog = within(await screen.findByRole('dialog'))
  const name = dialog.getByLabelText<HTMLInputElement>(new RegExp(T.saveAsName))
  expect(name.value).toBe('模板1-copy')
  expect(dialog.getByDisplayValue('模板说明1')).toBeTruthy()
  fireEvent.change(name, { target: { value: '模板1' } })
  fireEvent.click(dialog.getByRole('button', { name: T.saveAs }))
  await dialog.findByText(V.nameRequired)
  expect(writes()).toEqual([])
  fireEvent.change(name, { target: { value: '新模板' } })
  fireEvent.click(dialog.getByRole('button', { name: T.saveAs }))
  await waitFor(() => expect(at()).toBe('apps/templates/copy/edit'))
  expect(writes()[0].body).toEqual({ name: '新模板', version: 'v1', description: '模板说明1' })
  expect(Object.fromEntries(calls.find((c) => c.method === 'POST')!.query)).toEqual({
    version: 'v1',
    revision: 'r1',
  })
})

it('没有模板读取权限时不读列表', async () => {
  const { calls } = mount('apps/templates', { perms: [] })
  await screen.findByRole('button', { name: '回到运维总览' })
  expect(calls).toEqual([])
})

it('同一个模板管理页按需加载三个页签，读取权限不显示编辑动作', async () => {
  const { at, reads } = mount('apps/templates', {
    routes: { '/deploy/components': { items: [], total: 0 } },
  })
  expect(await screen.findByRole('tab', { name: '部署模板', selected: true })).toBeTruthy()
  expect(screen.queryByRole('button', { name: T.add })).toBeNull()
  expect(reads('/deploy/run-groups')).toBe(0)
  expect(reads('/deploy/components')).toBe(0)
  fireEvent.mouseDown(screen.getByRole('tab', { name: '组合模板' }), { button: 0 })
  expect(await screen.findByText('组合模板1')).toBeTruthy()
  expect(at()).toBe('apps/templates/groups')
  expect(screen.queryByRole('button', { name: T.addGroup })).toBeNull()
  fireEvent.mouseDown(screen.getByRole('tab', { name: '步骤组件' }), { button: 0 })
  expect(await screen.findByRole('tab', { name: '步骤组件', selected: true })).toBeTruthy()
  expect(at()).toBe('apps/templates/components')
  await waitFor(() => expect(reads('/deploy/components')).toBe(1))
  expect(reads('/deploy/run-groups')).toBe(1)
})

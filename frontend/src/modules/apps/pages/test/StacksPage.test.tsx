import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import { expect, it } from 'vitest'

import { msg } from '@/i18n'
import { formatActorName } from '@/lib/format'
import { mountEnv } from '@/testing/env'
import { Component } from '../../routes'

const S = msg.apps.stacks
const stack = (id: string, name: string, status: string, more = {}) => ({
  id,
  name,
  status,
  templateId: 'tpl-1',
  templateName: 'redis-native',
  templateVersion: '1.0.0',
  templateRevision: 'a'.repeat(32),
  serviceName: 'redis',
  createdBy: 'initial-admin',
  createdAt: '2026-12-17T08:00:00Z',
  ...more,
})
const items = [
  stack('failed', '失败的', 'failed'),
  stack('warned', '带警告的', 'succeeded_with_warnings'),
  stack('running', '执行中的', 'running'),
  stack('done', '成功的', 'succeeded'),
]
const all = ['deploy.stack:read', 'deploy.stack:execute', 'deploy.template:read']
const mount = (o: { perms?: string[]; prod?: boolean; at?: string } = {}) =>
  mountEnv({
    page: Component,
    at: o.at ?? 'apps/stacks',
    perms: o.perms ?? all,
    env: o.prod ? { class: 'production', name: '华东生产' } : undefined,
    routes: { '/deploy/stacks': { items } },
  })
const row = async (name: string) =>
  within((await screen.findByRole('link', { name })).closest('tr')!)
const buttons = (r: { queryAllByRole: (role: string) => HTMLElement[] }) =>
  r.queryAllByRole('button').map((b) => b.textContent || b.getAttribute('aria-label'))

it('模板绑定一行写完，服务名和创建人默认不显示；打开创建人列时内置账号写中文', async () => {
  mount()
  await row('失败的')
  expect(screen.getAllByRole('link', { name: 'redis-native · 1.0.0' })).toHaveLength(items.length)
  for (const name of [S.cols.service, S.cols.creator])
    expect(screen.queryByRole('columnheader', { name })).toBeNull()
  fireEvent.click(screen.getByRole('button', { name: msg.common.columnSettings }))
  const columns = await screen.findByRole('list', { name: msg.common.columnSettings })
  fireEvent.click(within(columns).getByRole('checkbox', { name: S.cols.creator }))
  expect((await screen.findAllByText(formatActorName('initial-admin'))).length).toBe(items.length)
  expect(document.body.textContent).not.toContain('initial-admin')
})

it('类型和状态都由服务端筛选，换条件从第一页读', async () => {
  const { lastQuery, at } = mount({ at: 'apps/stacks?kind=template&before=x' })
  await row('失败的')
  const read = () => lastQuery('/deploy/stacks')
  expect(read()).toMatchObject({ kind: 'template', before: 'x' })
  fireEvent.mouseDown(screen.getByRole('combobox', { name: S.cols.status }))
  fireEvent.click(await screen.findByRole('option', { name: msg.apps.status.failed }))
  await waitFor(() => expect(read()).toMatchObject({ kind: 'template', status: 'failed' }))
  expect(read().before).toBeUndefined()
  expect(at()).toContain('status=failed')
})

it('能重试的直接显示重试，执行中的终止收在“更多”里', async () => {
  const { writes } = mount()
  expect(buttons(await row('失败的'))).toEqual([S.deployAgain, S.retry])
  expect(buttons(await row('成功的'))).toEqual([S.deployAgain])
  const running = await row('执行中的')
  expect(running.queryByRole('button', { name: S.retry })).toBeNull()
  fireEvent.click(running.getByRole('button', { name: msg.common.more }))
  await screen.findByRole('menuitem', { name: S.cancel })

  fireEvent.click((await row('带警告的')).getByRole('button', { name: S.retryWarned }))
  await waitFor(() =>
    expect(writes()).toEqual([
      { method: 'POST', path: '/deploy/stacks/warned/actions/retry', body: {} },
    ]),
  )
})

it('生产环境重试要输入环境名', async () => {
  const { writes } = mount({ prod: true })
  fireEvent.click((await row('失败的')).getByRole('button', { name: S.retry }))
  const ask = within(await screen.findByRole('dialog'))
  const ok = ask.getByRole<HTMLButtonElement>('button', { name: S.retry })
  expect(ok.disabled).toBe(true)
  fireEvent.change(ask.getByRole('textbox'), { target: { value: '华东生产' } })
  fireEvent.click(ok)
  await waitFor(() =>
    expect(writes()).toEqual([
      {
        method: 'POST',
        path: '/deploy/stacks/failed/actions/retry',
        body: { confirmEnvironment: '华东生产' },
      },
    ]),
  )
})

it('再次部署带着原来的模板和版本去新建页', async () => {
  const { at } = mount()
  fireEvent.click((await row('成功的')).getByRole('button', { name: S.deployAgain }))
  await waitFor(() => expect(at()).toBe('apps/stacks/new?templateId=tpl-1&templateVersion=1.0.0'))
})
it('只有执行权限时没有再次部署', async () => {
  mount({ perms: all.slice(0, 2) })
  expect(buttons(await row('失败的'))).toEqual([S.retry])
})
it('只读成员没有操作列', async () => {
  mount({ perms: ['deploy.stack:read'] })
  expect(buttons(await row('失败的'))).toEqual([])
  expect(screen.queryByRole('columnheader', { name: S.cols.actions })).toBeNull()
})

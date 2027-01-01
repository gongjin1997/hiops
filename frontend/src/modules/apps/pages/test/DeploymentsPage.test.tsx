import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import { expect, it } from 'vitest'

import { msg } from '@/i18n'
import { formatActorName } from '@/lib/format'
import { mountEnv } from '@/testing/env'
import { NARROW_TABLE, stubTableWidth } from '@/testing/table'
import { Component } from '../../routes'
import { appsKeys } from '../../api'

const S = msg.apps.stacks
const stack = (id: string, name: string, status: string, more = {}) => ({
  id,
  name,
  status,
  executionRunId: 'run-' + id,
  canRetry: ['failed', 'succeeded_with_warnings'].includes(status),
  memberCount: 0,
  envId: 'lab',
  kind: 'template',
  sourceId: 'tpl-1',
  sourceName: 'redis-native',
  sourceVersion: '1.0.0',
  sourceRevision: 'a'.repeat(32),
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
const all = ['deploy.record:read', 'deploy.stack:execute', 'deploy.template:read']
const mount = (o: { perms?: string[]; prod?: boolean; at?: string; rows?: typeof items } = {}) =>
  mountEnv({
    page: Component,
    at: o.at ?? 'apps/records',
    perms: o.perms ?? all,
    env: o.prod ? { class: 'production', name: '华东生产' } : undefined,
    routes: { '/deploy/records': { items: o.rows ?? items } },
  })
const row = async (name: string) =>
  within((await screen.findByRole('link', { name })).closest('tr')!)
const buttons = (r: { queryAllByRole: (role: string) => HTMLElement[] }) =>
  r.queryAllByRole('button').map((b) => b.textContent || b.getAttribute('aria-label'))

it('模板绑定一行写完，窄屏时不显示服务名和创建人；打开创建人列时内置账号写中文', async () => {
  stubTableWidth(NARROW_TABLE)
  mount()
  await row('失败的')
  expect(screen.getAllByRole('link', { name: 'redis-native · 1.0.0' })).toHaveLength(items.length)
  for (const name of [S.cols.service, S.cols.creator])
    expect(screen.queryByRole('columnheader', { name })).toBeNull()
  fireEvent.click(screen.getByRole('button', { name: msg.common.tableSettings }))
  const columns = await screen.findByRole('list', { name: msg.common.columnSettings })
  fireEvent.click(within(columns).getByRole('checkbox', { name: S.cols.creator }))
  expect((await screen.findAllByText(formatActorName('initial-admin'))).length).toBe(items.length)
  expect(document.body.textContent).not.toContain('initial-admin')
})

it('类型和状态都由服务端筛选，换条件从第一页读', async () => {
  const { lastQuery, at } = mount({ at: 'apps/records?kind=template&before=x' })
  await row('失败的')
  const read = () => lastQuery('/deploy/records')
  expect(read()).toMatchObject({ kind: 'template', before: 'x' })
  fireEvent.mouseDown(screen.getByRole('combobox', { name: S.cols.status }))
  fireEvent.click(await screen.findByRole('option', { name: msg.apps.status.failed }))
  expect(read()).toMatchObject({ kind: 'template', before: 'x' })
  expect(at()).not.toContain('status=failed')
  fireEvent.click(screen.getByRole('button', { name: msg.common.query }))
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

it('基础软件记录返回实例列表，不能直接套用普通模板重装', async () => {
  const { at } = mount({
    rows: [stack('old', '上次检查', 'succeeded', { foundationState: 'history' })],
  })
  const old = await row('上次检查')
  expect(old.queryByRole('button', { name: S.deployAgain })).toBeNull()
  fireEvent.click(old.getByRole('button', { name: msg.apps.sections.software }))
  await waitFor(() => expect(at()).toBe('apps/templates/software?view=instances'))
})

it('再次部署带着原来的模板和版本去新建页', async () => {
  const { at } = mount()
  fireEvent.click((await row('成功的')).getByRole('button', { name: S.deployAgain }))
  await waitFor(() =>
    expect(at()).toBe(
      'apps/records/new?templateId=tpl-1&templateVersion=1.0.0&sourceRevision=' +
        'a'.repeat(32) +
        '&serviceName=redis',
    ),
  )
})
it('再次部署组合时预选原组合及版本，交给新建部署重新核对', async () => {
  const { at } = mount({
    rows: [
      stack('g', '准备', 'succeeded', { kind: 'run-group', sourceId: 'g1', sourceVersion: 'v1' }),
    ],
  })
  fireEvent.click((await row('准备')).getByRole('button', { name: S.deployAgain }))
  await waitFor(() =>
    expect(at()).toBe(
      'apps/records/new?templateId=g1&templateVersion=v1&templateKind=group&serviceName=redis',
    ),
  )
})
it('只有执行权限时没有再次部署', async () => {
  mount({ perms: all.slice(0, 2) })
  expect(buttons(await row('失败的'))).toEqual([S.retry])
})
it('只读成员没有操作列', async () => {
  mount({ perms: ['deploy.record:read'] })
  expect(buttons(await row('失败的'))).toEqual([])
  expect(screen.queryByRole('columnheader', { name: S.cols.actions })).toBeNull()
})

it('按服务端的可重试标记展示操作，不可用的堆栈不跳详情', async () => {
  mount({
    rows: [
      stack('manual', '需要处理', 'manual_intervention', { canRetry: true }),
      stack('blocked', '回执待确认', 'failed', { canRetry: false }),
      stack('lost', '缺少执行', 'unavailable', { executionRunId: '' }),
      stack('group', '批量部署', 'succeeded', {
        kind: 'run-group',
        sourceId: 'group',
        sourceName: '缓存部署',
        sourceVersion: '2.0',
        memberCount: 9,
      }),
    ],
  })
  expect(buttons(await row('需要处理'))).toEqual([S.deployAgain, S.retry])
  expect(buttons(await row('回执待确认'))).toEqual([S.deployAgain])
  expect(screen.queryByRole('link', { name: '缺少执行' })).toBeNull()
  const lost = within(screen.getByText('缺少执行').closest('tr')!)
  expect(buttons(lost)).toEqual([])
  expect(lost.getByText(msg.status.execution.unavailable)).toBeTruthy()
  const group = await row('批量部署')
  expect(group.getByText('缓存部署')).toBeTruthy()
  expect(group.getByText(S.memberCount(9), { exact: false })).toBeTruthy()
  expect(buttons(group)).toEqual([S.deployAgain])
})

it('生产确认期间刷新发现步骤已不可重试就收起对话框', async () => {
  const { answer, client, writes } = mount({ prod: true })
  fireEvent.click((await row('失败的')).getByRole('button', { name: S.retry }))
  await screen.findByRole('dialog')
  answer('/deploy/records', { items: [stack('failed', '失败的', 'failed', { canRetry: false })] })
  await client.invalidateQueries({ queryKey: appsKeys.records('lab') })
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(buttons(await row('失败的'))).toEqual([S.deployAgain])
  expect(writes()).toEqual([])
})

it('同编号的软件发布和堆栈共享列表，详情按来源打开', async () => {
  const publish = {
    ...stack('same', '付款服务发布', 'succeeded'),
    kind: 'release',
    application: 'billing',
    operation: 'deploy',
    nodeCount: 1,
    sourceName: 'payment',
    sourceVersion: 'v2',
    executionRunId: '',
  }
  mount({ rows: [stack('same', '付款服务部署', 'succeeded'), publish] })
  const stackRow = await row('付款服务部署')
  const releaseRow = await row('付款服务发布')
  expect(stackRow.getByRole('link', { name: '付款服务部署' }).getAttribute('href')).toBe(
    '/console/env/lab/apps/records/stacks/same',
  )
  expect(releaseRow.getByRole('link', { name: '付款服务发布' }).getAttribute('href')).toBe(
    '/console/env/lab/apps/records/releases/same',
  )
  expect(buttons(stackRow)).toContain(S.deployAgain)
  expect(buttons(releaseRow)).toEqual([])
})

it('待核对的软件发布允许终止，不允许重试和回滚', async () => {
  const release = {
    ...stack('reconcile', '安装订单服务', 'unconfirmed'),
    kind: 'release',
    application: 'sample',
    nodeCount: 2,
    operation: 'deploy',
    executionRunId: '',
  }
  mount({ rows: [release], perms: [...all, 'release.release:execute', 'release.release:rollback'] })
  const publish = await row('安装订单服务')
  expect(publish.getByText('待核对')).toBeTruthy()
  expect(buttons(publish)).toEqual([msg.release.releases.cancel])
})

it('部分失败发布只提供本次实际可以处理的操作', async () => {
  const publish = (name: string, canRetry: boolean, canRollback: boolean) => ({
    ...stack(name, name, 'failed'),
    kind: 'release',
    application: 'sample',
    nodeCount: 2,
    operation: 'deploy',
    executionRunId: '',
    canRetry,
    canRollback,
  })
  mount({
    rows: [
      publish('均可处理', true, true),
      publish('后续已换版', false, false),
      publish('只回滚', false, true),
    ],
    perms: [...all, 'release.release:execute', 'release.release:rollback'],
  })
  const R = msg.release.releases
  const mixed = await row('均可处理')
  expect(buttons(mixed)).toEqual([R.retry, msg.common.more])
  expect(buttons(await row('只回滚'))).toEqual([R.rollback])
  expect(buttons(await row('后续已换版'))).toEqual([])
  fireEvent.click(mixed.getByRole('button', { name: msg.common.more }))
  await screen.findByRole('menuitem', { name: R.rollback })
})

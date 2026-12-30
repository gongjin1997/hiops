import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { msg } from '@/i18n'
import { authKeys } from '@/lib/auth'
import { ApiError } from '@/lib/request/errors'
import { monitorKeys, type Incident } from '../api'
import { allowsIncidentAction, incidentProblem, incidentReasonError } from '../incident'
import T from '../incidentMessages.json'
import { AlertsPage } from '../pages/AlertsPage'

const A = msg.monitor.alerts
const id = 'req_31415926abcdefabcdefabcd'
const path = '/api/v1/environments/a/incidents'
const event: Incident = {
  id: 7,
  kind: 'node',
  name: '演示告警',
  sourceId: 'demo',
  state: 'open',
  revision: 3,
  firstSeen: '2026-08-05T10:00:00Z',
  lastSeen: '2026-08-05T10:02:00Z',
}
const assigned = { ...event, state: 'acknowledged', revision: 4 }
const fail = (status: number, details = {}) =>
  Response.json(
    {
      error: {
        code: status === 422 ? 'VALIDATION_FAILED' : 'ERROR',
        message: 'private-value',
        details,
      },
    },
    { status },
  )
const fields = (...keys: string[]) =>
  fail(422, { fields: keys.map((field) => ({ field, message: 'private-value' })) })
const nav = (environmentId: string, write = true) => ({
  environmentId,
  permissions: write ? ['observe.metric:read', 'observe.alert:handle'] : ['observe.metric:read'],
})

let client: QueryClient
const unexpected: string[] = []
beforeEach(() => {
  client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } })
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  client.clear()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
  expect(unexpected.splice(0)).toEqual([])
})

function mount(
  responses: (Response | Promise<Response>)[] = [],
  reads: Response[] = [],
  access = nav('a'),
  detail?: Response,
) {
  client.setQueryData(authKeys.me, { user: { id: 'demo', subjectType: 'user' } })
  client.setQueryData(authKeys.bootstrap, { site: { timezone: 'Asia/Shanghai' } })
  client.setQueryData(authKeys.navigation('a'), access)
  client.setQueryData(authKeys.navigation('b'), nav('b'))
  const writes: unknown[] = []
  const lists: string[] = []
  vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
    if (init.method === 'GET' && url === path + '/7' && detail) return detail
    if (init.method === 'GET' && (url === path || url === '/api/v1/environments/b/incidents')) {
      lists.push(url)
      if (url !== path) return Response.json([{ ...event, name: '新环境告警' }])
      return lists.length === 1 ? Response.json([event]) : (reads.shift() ?? Response.json([event]))
    }
    if (init.method === 'POST' && url === path + '/7/actions' && responses.length) {
      writes.push(JSON.parse(String(init.body)))
      return responses.shift()
    }
    unexpected.push(init.method + ' ' + url)
    return fail(400)
  })
  const router = createMemoryRouter([{ path: '/:env', element: <AlertsPage /> }], {
    initialEntries: ['/a'],
  })
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </TestShell>,
  )
  return { router, writes, lists }
}

const submitOf = (label: string) => (label === A.ack ? A.ackSubmit : A.closeSubmit)

async function open(label = A.ack) {
  fireEvent.click(await screen.findByText(label))
  const modal = within(await screen.findByRole('dialog'))
  const input = modal.getByRole('textbox') as HTMLTextAreaElement
  const fill = (value: string) => fireEvent.change(input, { target: { value } })
  const send = () => fireEvent.click(modal.getByText(submitOf(label)))
  return { modal, input, fill, send }
}

it.each([
  ['空白选填', '\n\u0085\u3000', undefined],
  ['两字节', '\u0085é ', undefined],
  ['空', '', undefined],
  ['空字符', 'abc\0', T.nul],
  ['首尾计入上限', ' ' + '汉'.repeat(800), T.long],
  ['超过上限', 'a'.repeat(2401), T.long],
  ['单汉字', ' 汉 ', undefined],
  ['三个字节', 'abc', undefined],
  ['四字节', '😀', undefined],
  ['字节顺序标记', '\ufeff', undefined],
  ['中文上限', '汉'.repeat(800), undefined],
  ['英文上限', 'a'.repeat(2400), undefined],
  ['组合上限', '  ' + '😀'.repeat(599) + 'é', undefined],
] as const)('原串 UTF-8 边界 %s', (_, value, expected) => {
  expect(incidentReasonError(value)).toBe(expected)
})

it('只允许有效编号、修订和状态对应的动作', () => {
  expect(allowsIncidentAction(assigned, 'ack')).toBe(false)
  expect(allowsIncidentAction(assigned, 'close')).toBe(true)
  for (const row of [
    { id: 0 },
    { revision: 0 },
    { revision: 1.5 },
    { revision: 2147483648 },
    { state: 'closed' },
    { state: 'resolved' },
  ]) {
    expect(allowsIncidentAction({ ...event, ...row }, 'ack')).toBe(false)
    expect(allowsIncidentAction({ ...event, ...row }, 'close')).toBe(false)
  }
})

it('本地校验拦截超长和空字符，保留输入', async () => {
  const { writes } = mount()
  const { modal, fill, input, send } = await open()
  for (const [value, error] of [
    ['a'.repeat(2401), T.long],
    ['abc\0', T.nul],
  ]) {
    fill(value)
    send()
    await modal.findByText(error)
    expect(input.value).toBe(value)
    expect(input.getAttribute('aria-invalid')).toBe('true')
  }
  expect(writes).toEqual([])
})

it.each(['ack', 'close'] as const)(
  '%s 只落可见字段、焦点回到说明，改后原文提交并失效详情',
  async (action) => {
    const ok = { id: 7, state: action === 'ack' ? 'acknowledged' : 'closed', revision: 4 }
    client.setQueryData(monitorKeys.incident('a', 7), { incident: event, history: [] })
    const { writes, lists } = mount(
      [fields('action', 'reason', 'private-name'), Response.json(ok)],
      [Response.json([{ ...event, ...ok }])],
    )
    const { modal, input, fill, send } = await open(A[action])
    const reason = '  汉 \n'
    fill(reason)
    send()
    await modal.findByText(T.reason)
    await modal.findByText(T.action)
    await waitFor(() => expect(document.activeElement === input).toBe(true))
    expect(input.value).toBe(reason)
    expect(input.getAttribute('aria-invalid')).toBe('true')
    expect(document.body.textContent).not.toContain('private-')
    const next = '汉'.repeat(800)
    fill(next)
    send()
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(writes).toEqual([
      { action, reason, revision: 3 },
      { action, reason: next, revision: 3 },
    ])
    expect(lists).toEqual([path, path])
    expect(client.getQueryState(monitorKeys.incident('a', 7))?.isInvalidated).toBe(true)
  },
)

it('无输入框对应的错误安全提示，修订校验后重新读取不发送写请求', async () => {
  const { writes, lists } = mount([fields('private-name'), fields('revision')])
  const { fill, send, modal, input } = await open()
  fill('处置说明')
  send()
  await modal.findByText(T.invalid)
  expect(document.body.textContent).not.toContain('private-')
  expect(input.hasAttribute('aria-invalid')).toBe(false)
  send()
  await modal.findByText(T.revision)
  fireEvent.click(modal.getByText(T.reread))
  await modal.findByText(A.ackSubmit)
  expect(input.value).toBe('处置说明')
  expect(writes).toHaveLength(2)
  expect(lists).toHaveLength(2)
})

it('E02 同短号换号，键盘复制完整编号，失败可手动复制，重开清空', async () => {
  const user = userEvent.setup()
  const copy = vi.fn().mockResolvedValueOnce(undefined).mockRejectedValueOnce(new Error())
  vi.spyOn(navigator, 'clipboard', 'get').mockReturnValue({
    writeText: copy,
  } as unknown as Clipboard)
  const second = 'req_314159260000000000000000'
  const { writes } = mount([fail(500, { requestId: id }), fail(500, { requestId: second })])
  const { modal, input, fill } = await open(A.close)
  fill('保留说明')
  for (const expected of [id, second]) {
    await user.click(modal.getByText(A.closeSubmit))
    const button = await modal.findByRole('button', { name: msg.common.errors.copyRequestId })
    await waitFor(() =>
      expect(document.activeElement === button.closest("[tabindex='-1']")).toBe(true),
    )
    expect(modal.getByRole('alert').textContent).toContain('31415926')
    expect(document.body.textContent).not.toContain('private-value')
    await user.tab()
    expect(document.activeElement === button).toBe(true)
    await user.keyboard('{Enter}')
    await waitFor(() => expect(copy).toHaveBeenLastCalledWith(expected))
  }
  const manual = (await modal.findByLabelText(msg.common.errors.fullRequestId)) as HTMLInputElement
  expect(manual.value).toBe(second)
  expect(input.value).toBe('保留说明')
  expect(writes).toHaveLength(2)
  fireEvent.click(modal.getByText(msg.common.cancel))
  fireEvent.click(await screen.findByText(msg.common.leave))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect((await open()).input.value).toBe('')
  expect(screen.queryByText(msg.common.errors.copyRequestId)).toBeNull()
})

it('无号、非法编号和未知字段均不回显原值', () => {
  expect(incidentProblem(new ApiError(500, 'private'))).toEqual({
    notice: msg.common.errors.internal,
  })
  expect(incidentProblem(new ApiError(500, 'private', '', { requestId: '\nprivate' }))).toEqual({
    notice: msg.common.errors.invalidRequestId,
  })
  expect(incidentProblem(new ApiError(422, 'private', '', { fields: [null] }))).toEqual({
    notice: T.invalid,
  })
})

it('关闭遇 409，仍是旧版只能回读，显示新状态和修订后手动重提', async () => {
  const closed = { ...assigned, state: 'closed', revision: 5 }
  const { writes, lists } = mount(
    [fail(409), Response.json(closed)],
    [Response.json([event]), Response.json([assigned]), Response.json([closed])],
  )
  const { input, fill, send, modal } = await open(A.close)
  fill('说明')
  send()
  await modal.findByText(T.conflict)
  await waitFor(() => expect(input.disabled).toBe(false))
  fireEvent.click(modal.getByText(T.reread))
  await modal.findByText(T.changed)
  expect(modal.getByRole('alert').textContent).toContain('处理中 · 版本 4')
  expect(writes).toHaveLength(1)
  expect(lists).toHaveLength(3)
  expect(input.value).toBe('说明')
  send()
  await screen.findByText(A.closed)
  expect(writes).toEqual([3, 4].map((revision) => ({ action: 'close', reason: '说明', revision })))
})

it('冲突读取失败可再读，已接手后不允许再次接手', async () => {
  const { writes } = mount([fail(409)], [fail(500, { requestId: id }), Response.json([assigned])])
  const { modal, input, send, fill } = await open()
  fill('说明')
  send()
  await modal.findByText(T.readFailed)
  await modal.findByText(msg.common.errors.copyRequestId)
  fireEvent.click(modal.getByText(T.reread))
  await modal.findByText(T.blocked)
  expect(input.readOnly).toBe(true)
  expect(input.value).toBe('说明')
  expect(modal.queryByText(A.ackSubmit)).toBeNull()
  expect(writes).toHaveLength(1)
})

it.each([{ rows: [] }, { rows: [{ ...event, sourceId: 'other', revision: 4 }] }])(
  '回读缺少原事件或同编号来源改变，不能沿用原稿提交 %#',
  async ({ rows }) => {
    const { writes } = mount([fail(409)], [Response.json(rows)])
    const { modal, fill, send, input } = await open(A.close)
    fill('保留说明')
    send()
    await modal.findByText(T.unavailable)
    expect(input.value).toBe('保留说明')
    expect(input.readOnly).toBe(true)
    expect(modal.queryByText(A.closeSubmit)).toBeNull()
    expect(modal.getByText(T.back)).toBeTruthy()
    expect(writes).toHaveLength(1)
  },
)

it.each([nav('a', false), nav('b')])('只读或权限归属不符不出写入口 %#', async (access) => {
  mount([], [], access)
  await screen.findByText(event.name)
  expect(screen.queryByText(A.ack)).toBeNull()
  expect(screen.queryByText(A.close)).toBeNull()
  expect(screen.getByRole('button', { name: event.name })).toBeTruthy()
  expect(screen.queryByRole('columnheader', { name: '操作' })).toBeNull()
})

it.each([403, 404, 200])('拒绝、消失或错误回执 %i 均保稿停写', async (status) => {
  const { writes } = mount([status === 200 ? Response.json({ ...assigned, id: 8 }) : fail(status)])
  const { modal, input, fill, send } = await open()
  fill('保留说明')
  send()
  await modal.findByText(status === 403 ? T.denied : status === 404 ? T.unavailable : T.unknown)
  expect(input.value).toBe('保留说明')
  expect(input.readOnly).toBe(true)
  expect(modal.queryByText(A.ackSubmit)).toBeNull()
  expect(screen.queryByText(A.acked)).toBeNull()
  expect(writes).toHaveLength(1)
})

it.each(['换环境', '失权', '换人'] as const)(
  '%s 时销毁旧稿，迟到回执不能干扰当前界面',
  async (scene) => {
    let finish!: (r: Response) => void
    const { router, writes, lists } = mount([
      new Promise<Response>((resolve) => {
        finish = resolve
      }),
    ])
    const { fill, send } = await open()
    fill('旧说明')
    send()
    await waitFor(() => expect(writes).toHaveLength(1))
    send()
    await act(async () => {
      if (scene === '换环境') await router.navigate('/b')
      else if (scene === '失权') client.setQueryData(authKeys.navigation('a'), nav('a', false))
      else client.setQueryData(authKeys.me, { user: { id: 'next' } })
    })
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    if (scene === '换环境') await screen.findByText('新环境告警')
    if (scene === '失权') expect(screen.queryByText(A.ack)).toBeNull()
    const fresh = scene === '失权' ? null : await open()
    fresh?.fill('新说明')
    await act(async () => {
      finish(scene === '换环境' ? fields('reason') : Response.json(assigned))
    })
    expect(writes).toHaveLength(1)
    expect(lists.filter((url) => url === path)).toHaveLength(1)
    expect(screen.queryByText(A.acked)).toBeNull()
    expect(screen.queryByText(T.reason)).toBeNull()
    if (fresh) expect(fresh.input.value).toBe('新说明')
  },
)

it('抽屉按本次事件展示发生、接手和恢复，不重复补恢复记录', async () => {
  const resolved = {
    ...assigned,
    state: 'resolved',
    revision: 5,
    handler: '值班员',
    sourceResolvedAt: '2026-08-05T10:03:01Z',
  }
  mount(
    [],
    [],
    nav('a', false),
    Response.json({
      incident: resolved,
      history: [
        { revision: 4, action: 'ack', actor: '值班员', reason: '检查链路', at: event.lastSeen },
        {
          revision: 5,
          action: 'resolve',
          actor: 'worker',
          reason: '心跳恢复',
          at: resolved.sourceResolvedAt,
        },
      ],
    }),
  )
  fireEvent.click(await screen.findByRole('button', { name: event.name }))
  const drawer = within(await screen.findByRole('dialog'))
  expect(await drawer.findAllByText(T.start)).toHaveLength(2)
  expect(drawer.getByText(/接手处理.*检查链路/)).toBeTruthy()
  expect(drawer.getByText(/系统检测到恢复.*心跳恢复/)).toBeTruthy()
  expect(drawer.getByText('3 分 1 秒')).toBeTruthy()
  expect(drawer.queryByText(T.recovered)).toBeNull()
  expect(drawer.queryByRole('link')).toBeNull()
})

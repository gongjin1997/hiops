import { utf8Bytes } from '@/lib/utf8'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { PHONE_QUERY } from '@/lib/compat/useMedia'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { setUnauthenticatedHandler } from '@/lib/request/client'
import { msg } from '@/i18n'
import { Component } from '../../routes'
import type { FlowRunDetail } from '../api'
import { confirmed, currentChoice, reasonError, waiting, type Choice } from '../checkpoint/rules'
import L from '../checkpoint/messages.json'
import { ConfirmProvider } from '@/kit'

const read = 'flow.workflow:read'
const execute = 'flow.workflow:execute'
const nav = (id = 'a', permissions = [read, execute, 'deploy.record:read']) => ({
  environmentId: id,
  permissions,
  envPermissions: permissions,
})
const actor = (id = 'me') => ({ user: { id, subjectType: 'user' } })
const endpoint = '/api/v1/environments/a/workflows/runs/run-1'
const route = '/console/env/a/apps/workflows/runs/run-1'
const stamp = '2026-12-16T12:00:00Z'
const step = (
  key: string,
  kind: FlowRunDetail['steps'][number]['kind'] = 'checkpoint',
  state = 'waiting',
) => ({
  key,
  kind,
  state,
  reason: '等待',
})
const data = (): FlowRunDetail => {
  const steps = [
    step('first'),
    step('second'),
    { ...step('scheduled', 'wait_acceptance'), deliveryProjectId: 'proj-X' },
    step('old', 'checkpoint', 'failed'),
  ]
  return {
    run: {
      id: 'run-1',
      template: 'sample',
      owner: 'me',
      state: 'running',
      revision: 2,
      createdAt: stamp,
      spec: { name: '核对', steps: steps.map(({ key, kind }) => ({ key, kind, after: [] })) },
    },
    steps,
    events: [{ seq: 1, step: '', action: 'start', actor: 'me', reason: '初始', at: stamp }],
  }
}
const choice: Choice = { key: 'second', action: 'approve', revision: 2, since: 0 }
const decided = (action: string, reason: string) => {
  const result = data()
  result.steps[1].state = action === 'approve' ? 'succeeded' : 'failed'
  result.steps[1].reason = reason
  result.events.push({ seq: 2, step: 'second', action, actor: '测试用户', reason, at: stamp })
  return result
}
type Call = { path: string; method: string; signal?: AbortSignal | null; body?: unknown }
const calls: Call[] = []
const posts = () => calls.filter((c) => c.method === 'POST')
const response = () => Response.json({ id: 'run-1' })
const fail = (status: number) =>
  Response.json({ error: { message: 'private-diagnostic' } }, { status })

function mount(serve?: (call: Call) => Response | Promise<Response> | undefined, access = nav()) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.me, actor())
  client.setQueryData(authKeys.navigation('a'), access)
  client.setQueryData(authKeys.navigation('b'), nav('b', [read]))
  client.setQueryData(envKeys.list, [
    { id: 'a', name: '甲' },
    { id: 'b', name: '乙' },
  ])
  vi.stubGlobal('fetch', async (path: string, init: RequestInit) => {
    const call = {
      method: init.method!,
      path,
      signal: init.signal,
      body: init.body && JSON.parse(String(init.body)),
    }
    calls.push(call)
    const custom = serve?.(call)
    if (custom) return custom
    if (init.method === 'GET') return Response.json(data())
    return fail(500)
  })
  const router = createMemoryRouter(
    [
      { path: '/console/env/:env/apps/*', element: <Component /> },
      { path: '/leave', element: <div /> },
    ],
    { initialEntries: [route] },
  )
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <ConfirmProvider>
          <RouterProvider router={router} />
        </ConfirmProvider>
      </QueryClientProvider>
    </TestShell>,
  )
  return { client, router }
}

const pick = async (action = L.approve) => {
  const row = await screen.findByRole('group', { name: '等人确认：second' })
  fireEvent.click(within(row).getByRole('button', { name: action }))
  await screen.findByRole('dialog')
}
const submit = (reason: string, action = L.approve) => {
  const dialog = within(screen.getByRole('dialog'))
  fireEvent.change(dialog.getByRole('textbox'), { target: { value: reason } })
  fireEvent.click(dialog.getByRole('button', { name: action }))
}
beforeEach(() => {
  // 后台每三秒轮询一次，提交和冲突后的主动回读仍用真实异步请求。
  vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
  calls.length = 0
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  vi.useRealTimers()
  setUnauthenticatedHandler(null)
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
  for (const call of calls) {
    if (call.method === 'POST') expect(call.path).toMatch(/\/actions\/(approve|reject)$/)
    else {
      expect(call.method).toBe('GET')
      expect([endpoint, endpoint.replace('/a/', '/b/')]).toContain(call.path)
    }
  }
})

it.each(['a\0bc', '好'.repeat(800) + ' ', 'x'.repeat(2401)])(
  'ChangeReason 拒绝空字符或原文超限 %#',
  (s) => expect(reasonError(s)).toBeTruthy(),
)
it.each(['', '  ', 'ab', 'é', '准', 'abc', ' 😄 ', '好'.repeat(800), 'x'.repeat(2400)])(
  '按 UTF-8 字节数通过 %#',
  (s) => {
    expect(reasonError(s)).toBeUndefined()
    expect(utf8Bytes(s)).toBe(new TextEncoder().encode(s).length)
  },
)

it.each([true, false])('等待验收只能打开对应交付工程，不能人工放行，手机模式 %s', async (phone) => {
  if (phone)
    vi.stubGlobal('matchMedia', (query: string) => ({
      matches: query === PHONE_QUERY,
      media: query,
    }))

  mount(undefined, nav('a', [read, execute, 'delivery.project:read']))
  const row = within((await screen.findByText('scheduled')).closest(phone ? 'li' : 'tr')!)
  const entry = row.getByRole('link', { name: '打开交付工程' })
  expect(entry.getAttribute('href')).toBe('/console/env/a/delivery/projects/proj-X')
  expect(waiting(data(), 'scheduled')).toBe(false)
})
it('不具备工程读取权限时不显示工程入口', async () => {
  mount()
  await screen.findByText('scheduled')
  expect(screen.queryByRole('link', { name: '打开交付工程' })).toBeNull()
})

it('没有部署记录查看权限时保留发布编号，隐藏详情入口', async () => {
  const detail = data()
  detail.steps[2] = { ...step('scheduled', 'deploy', 'failed'), releaseId: 'release-1' }
  detail.run.spec.steps[2].kind = 'deploy'
  mount(() => Response.json(detail), nav('a', [read, execute]))
  expect((await screen.findByText('release-1')).closest('a')).toBeNull()
})

it('手机直接显示关联发布、操作依据和时间，查看和审批无需先展开卡片', async () => {
  vi.stubGlobal('matchMedia', (query: string) => ({ matches: query === PHONE_QUERY, media: query }))
  const detail = data()
  detail.steps[2] = {
    ...step('scheduled', 'deploy', 'failed'),
    releaseId: 'release-1',
    reason: '节点核对失败',
    startedAt: '2026-12-16T12:00:01Z',
    endedAt: '2026-12-16T12:00:08Z',
  }
  detail.run.spec.steps[2].kind = 'deploy'
  mount(() => Response.json(detail))
  const deployment = within((await screen.findByText('scheduled')).closest('li')!)
  expect(deployment.getByRole('link', { name: 'release-1' }).getAttribute('href')).toBe(
    '/console/env/a/apps/records/releases/release-1',
  )
  expect(deployment.getByText('软件发布')).toBeTruthy()
  expect(deployment.getByText('节点核对失败')).toBeTruthy()
  expect(deployment.getByText('开始时间')).toBeTruthy()
  expect(deployment.getByText('7 秒')).toBeTruthy()
  expect(deployment.queryByRole('button', { name: /另有/ })).toBeNull()
  const checkpoint = within(screen.getByRole('group', { name: '等人确认：first' }))
  expect(checkpoint.getByRole('button', { name: L.approve })).toBeTruthy()
  expect(checkpoint.getByRole('button', { name: L.reject })).toBeTruthy()
})

it('编排步骤展示本次开始时间和耗时，没有开始的步骤不计时', async () => {
  const detail = data()
  detail.steps[0] = { ...detail.steps[0], startedAt: '2026-12-16T12:00:23Z' }
  detail.steps[3] = {
    ...detail.steps[3],
    startedAt: '2026-12-16T12:00:01Z',
    endedAt: '2026-12-16T12:00:08Z',
  }
  vi.spyOn(Date, 'now').mockReturnValue(Date.parse('2026-12-16T12:01:00Z'))
  mount(() => Response.json(detail))
  await screen.findByText('37 秒')
  expect(screen.getByRole('row', { name: /first/ }).textContent).toContain('37 秒')
  expect(screen.getByRole('row', { name: /old/ }).textContent).toContain('7 秒')
  expect(screen.getByRole('row', { name: /scheduled/ }).textContent).not.toContain('秒')
  expect(screen.getByRole('columnheader', { name: '开始时间' })).toBeTruthy()
})

it('步骤按固定修订和原键检查，先前事件不能当作新决定', () => {
  const d = data()
  expect(d.steps.map((row) => waiting(d, row.key))).toEqual([true, true, false, false])
  expect(currentChoice(d, choice)).toBe(true)
  d.run.spec.steps[1].kind = 'deploy'
  expect(currentChoice(d, choice)).toBe(false)
  const result = decided('approve', '通过依据')
  expect(confirmed(result, choice, '通过依据')).toBe(true)
  expect(confirmed(result, { ...choice, since: 2 }, '通过依据')).toBe(false)
  expect(confirmed(result, { ...choice, revision: 3 }, '通过依据')).toBe(false)
  expect(confirmed(result, choice, '其他')).toBe(false)
})

it.each(['approve', 'reject'] as const)(
  '发起人只决定第二个等待项 %s，确认同号步骤、理由与事件',
  async (action) => {
    const why = ' 复核 ' + (action === 'approve' ? '通过' : '未通过')
    mount((c) =>
      c.method === 'POST'
        ? response()
        : Response.json(posts().length ? decided(action, why) : data()),
    )
    await pick(L[action])
    submit(why, L[action])
    await screen.findByText((action === 'approve' ? L.approved : L.rejected) + ' second')
    expect(posts().map((c) => c.path)).toEqual([endpoint + '/actions/' + action])
    expect(posts().map((c) => c.body)).toEqual([{ key: 'second', reason: why }])
    expect(calls.map((c) => c.method)).toEqual(['GET', 'POST', 'GET'])
    expect(screen.getAllByRole('button', { name: L.approve })).toHaveLength(1)
    expect(document.body.textContent).toContain(why)
  },
)

it.each([nav('b'), nav('a', [read]), { ...nav(), envPermissions: [read] }, nav('a', [execute])])(
  '错环境、只读或缺权限不显示决定 %#',
  async (grants) => {
    mount(undefined, grants)
    await waitFor(() =>
      expect(
        !!screen.queryByText(L.denied) ||
          !!screen.queryByText('first') ||
          !!screen.queryByText(msg.shell.states.forbiddenPageTitle),
      ).toBe(true),
    )
    expect(screen.queryByText(L.approve)).toBeNull()
    expect(screen.queryByText(L.reject)).toBeNull()
    expect(posts()).toHaveLength(0)
  },
)

it('对话框打开时按三秒轮询，看到他人决定后不能提交旧决定', async () => {
  let current = data()
  mount(() => Response.json(current))
  await pick()
  current = decided('reject', '他人决定')
  await act(() => vi.advanceTimersByTimeAsync(2_999))
  expect(calls.map((c) => c.method)).toEqual(['GET'])
  await act(() => vi.advanceTimersByTimeAsync(1))
  await screen.findByText(L.old)
  expect(calls.map((c) => c.method)).toEqual(['GET', 'GET'])
  expect(within(screen.getByRole('dialog')).queryByText(L.approve)).toBeNull()
  expect(posts()).toHaveLength(0)
})

it('冲突先 GET，等待重读期间不能重发，随后手动再决定', async () => {
  let finish!: () => void
  const slow = new Promise<void>((r) => {
    finish = r
  })
  mount((c) => {
    if (c.method === 'POST') return posts().length === 1 ? fail(409) : response()
    if (posts().length === 1) return slow.then(() => Response.json(data()))
    return Response.json(posts().length ? decided('approve', '重提') : data())
  })
  await pick()
  submit('首次')
  await waitFor(() => expect(calls.length).toBe(3))
  await act(() => vi.advanceTimersByTimeAsync(6_000))
  expect(calls.map((c) => c.method)).toEqual(['GET', 'POST', 'GET'])
  expect(posts()).toHaveLength(1)
  expect(
    screen
      .getAllByRole('button', { name: L.approve })
      .every((button) => button.hasAttribute('disabled')),
  ).toBe(true)
  await act(async () => {
    finish()
    await slow
  })
  await screen.findByText(L.changed)
  await pick()
  submit('重提')
  await screen.findByText(L.approved + ' second')
  expect(calls.map((c) => c.method)).toEqual(['GET', 'POST', 'GET', 'POST', 'GET'])
})

it.each(['环境', '主体', '降权', '离开'])(
  '请求期间切换%s，中断在途、拦重复点击和迟回',
  async (change) => {
    let finish!: (reply: Response) => void
    const pending = new Promise<Response>((r) => {
      finish = r
    })
    const { client, router } = mount((c) => (c.method === 'POST' ? pending : undefined))
    const redirect = vi.fn()
    setUnauthenticatedHandler(redirect)
    await pick()
    const target = within(screen.getByRole('dialog')).getByRole('button', { name: L.approve })
    submit('等待处理')
    fireEvent.click(target)
    await waitFor(() => expect(posts()).toHaveLength(1))
    if (change === '主体')
      act(() => {
        client.setQueryData(authKeys.me, actor('next'))
      })
    if (change === '降权')
      act(() => {
        client.setQueryData(authKeys.navigation('a'), nav('a', [read]))
      })
    if (change === '离开') await act(() => router.navigate('/leave'))
    if (change === '环境') await act(() => router.navigate(route.replace('/a/', '/b/')))
    await waitFor(() => expect(posts()[0].signal?.aborted).toBe(true))
    await act(async () => {
      finish(change === '主体' || change === '离开' ? fail(401) : response())
      await pending
    })
    expect(posts()).toHaveLength(1)
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(screen.queryByText(L.approved + ' second')).toBeNull()
    expect(redirect).not.toHaveBeenCalled()
  },
)

it.each(['编号', '状态', '事件', '回读', '网络'])(
  '决定后%s不明不报成功且不自动重发',
  async (mode) => {
    mount((c) => {
      if (c.method === 'POST') {
        if (mode === '网络') throw new Error('private-diagnostic')
        return mode === '编号' ? Response.json({ id: 'wrong' }) : response()
      }
      if (!posts().length) return Response.json(data())
      if (mode === '回读') return fail(500)
      const result = decided('approve', '核对')
      if (mode === '事件') result.events[1].step = 'first'
      if (mode === '状态') result.steps[1].state = 'waiting'
      return Response.json(result)
    })
    await pick()
    submit('核对')
    await screen.findByText(L.unknown)
    expect(posts()).toHaveLength(1)
    expect(screen.queryByText(L.approved + ' second')).toBeNull()
    expect(document.body.innerHTML).not.toContain('private-diagnostic')
  },
)

it('检查点理由选填（F-13）：留空可直接通过并回读确认，提示不再要求至少 3 字节', async () => {
  mount((c) =>
    c.method === 'POST'
      ? response()
      : Response.json(posts().length ? decided('approve', '') : data()),
  )
  await pick(L.approve)
  const dialog = within(screen.getByRole('dialog'))
  expect(dialog.getByText(L.reasonHint)).toBeTruthy()
  expect(dialog.queryByText(/至少 3 字节/)).toBeNull()
  fireEvent.click(dialog.getByRole('button', { name: L.approve }))
  await screen.findByText(L.approved + ' second')
  expect(posts().map((c) => c.path)).toEqual([endpoint + '/actions/approve'])
  expect(posts().map((c) => c.body)).toEqual([{ key: 'second', reason: '' }])
})

it('无失败/跳过步骤时不显示重试与续跑，终止中隐藏终止按钮，32 位关联发布编号截断显示并保留完整链接', async () => {
  vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockReturnValue({
    width: 722,
  } as DOMRect)
  const fullReleaseId = '3ddc83e7f1df97ec49fbb8a42f234177'
  const cleanRunning = (): FlowRunDetail => ({
    run: {
      id: 'run-1',
      template: 'sample',
      owner: 'initial-admin',
      state: 'running',
      revision: 2,
      createdAt: stamp,
      spec: {
        name: '正常执行中',
        steps: [
          { key: 'deploy-a', kind: 'deploy', after: [] },
          { key: 'gate', kind: 'checkpoint', after: ['deploy-a'] },
        ],
      },
    },
    steps: [
      {
        key: 'deploy-a',
        kind: 'deploy',
        state: 'running',
        releaseId: fullReleaseId,
        reason: '已受理节点发布',
      },
      { key: 'gate', kind: 'checkpoint', state: 'waiting', reason: '等待复核' },
    ],
    events: [
      {
        seq: 1,
        step: '',
        action: 'submit',
        actor: 'initial-admin',
        reason: '已固定模板版本',
        at: stamp,
      },
    ],
  })
  mount(() => Response.json(cleanRunning()))
  expect(await screen.findByText('初始管理员')).toBeTruthy()
  expect(screen.queryByRole('button', { name: '重试失败步骤' })).toBeNull()
  expect(screen.queryByRole('button', { name: '从失败处续跑' })).toBeNull()
  expect(screen.getByRole('button', { name: '终止运行' })).toBeTruthy()
  const relLink = screen.getByRole('link', { name: '3ddc83e7…4177' })
  expect(relLink.getAttribute('href')).toBe(`/console/env/a/apps/records/releases/${fullReleaseId}`)
  expect(document.body.textContent).not.toContain('workflow/submit')
  expect(document.body.textContent).toContain('[编排 · 提交运行]')
  // 总列宽不超 1280 右栏 722px；“通过”“拒绝”在顶部提示里，表格不再为它们留列
  const cols = Array.from(document.querySelectorAll('colgroup col')).map((el) =>
    Number.parseInt((el as HTMLElement).style.width || '0', 10),
  )
  expect(screen.queryByRole('columnheader', { name: '开始时间' })).toBeNull()
  expect(screen.getByRole('columnheader', { name: '耗时' })).toBeTruthy()
  expect(screen.getByText('deploy-a').closest('[title]')?.getAttribute('title')).toContain(
    '软件发布',
  )
  expect(cols.reduce((sum, w) => sum + (w || 160), 0)).toBeLessThanOrEqual(722)

  cleanup()
  const cancelling = cleanRunning()
  cancelling.run.state = 'cancelling'
  mount(() => Response.json(cancelling))
  expect(await screen.findByText('deploy-a')).toBeTruthy()
  expect(screen.queryByRole('button', { name: '终止运行' })).toBeNull()
  expect(screen.queryByRole('button', { name: '重试失败步骤' })).toBeNull()
})

it.each([true, false])(
  '基础软件保留实际操作、主机和实例，仅授权成员可打开原堆栈 %s',
  async (allowed) => {
    const detail = data()
    detail.run.spec.steps[2] = {
      key: 'scheduled',
      kind: 'foundation',
      after: [],
      foundation: { action: 'reuse', instance: 'orders-cache', template: 'Redis', version: '7.4' },
    }
    detail.steps[2] = {
      ...step('scheduled', 'foundation', 'succeeded'),
      stackId: 'one-stack',
      reason: '节点检查通过',
      target: {
        host: 'node-02',
        planId: 'cache',
        revision: '1',
        nodeId: 'two',
        environmentClass: 'test',
        environmentName: '甲',
        localOnly: true,
        maintenance: false,
        user: 'agent',
        action: 'recheck',
        parameters: {},
      },
    }
    mount(() => Response.json(detail), allowed ? nav() : nav('a', [read]))
    expect((await screen.findByText(/重新检查.*orders-cache.*node-02/)).getAttribute('title')).toBe(
      '节点检查通过',
    )
    const link = screen.queryByRole('link', { name: '部署记录' })
    if (allowed)
      expect(link?.getAttribute('href')).toBe('/console/env/a/apps/records/stacks/one-stack')
    else expect(link).toBeNull()
  },
)

// 执行记录详情（DESIGN.md「页面模式」的执行详情）：左栏是摘要和目标，右栏是进度、所选目标的事实和它的输出；类型显示中文名称。
// 待核对的处理按钮在右栏的提示条里，左栏的目标表没有操作列。
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { stubPhone } from '@/testing/phone'
import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import type { KernelRun } from '../api'
import { Component } from '../routes'
import { ConfirmProvider } from '@/kit'

const base = '/api/v1/environments/lab'

function run(status: KernelRun['status'], targetStatus: string = status): KernelRun {
  const updatedAt = new Date().toISOString()
  return {
    id: 'r',
    envId: 'lab',
    name: '分发配置',
    createdAt: updatedAt,
    updatedAt,
    errorCount: 0,
    policy: {},
    kind: 'ops_job',
    actor: 'owner',
    actorType: 'user',
    status,
    steps: [
      {
        id: 's',
        position: 0,
        policy: {},
        updatedAt,
        stepKey: 'dispatch',
        executorType: 'sendFile',
        runId: 'r',
        status,
        name: '分发',
        input: { hosts: ['node-1'] },
        targets: [
          {
            id: 't',
            batchIndex: 0,
            ordinal: 0,
            updatedAt,
            runId: 'r',
            stepId: 's',
            status: targetStatus,
            targetKind: 'host',
            targetKey: 'node-1',
            attemptCount: 1,
            maxAttempts: 1,
            errorMessage:
              targetStatus === 'failed' ? '目标路径里的链接指向不存在的位置' : undefined,
          },
        ],
      },
    ],
  }
}

function mount(
  detail: KernelRun,
  control = 'deploy.stack:execute',
  envClass = 'staging',
  access: string[] = [],
  search = '',
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(envKeys.list, [{ id: 'lab', name: '甲区', class: envClass }])
  client.setQueryData(authKeys.me, { user: { id: 'owner', subjectType: 'user' } })
  client.setQueryData(authKeys.navigation('lab'), {
    permissions: ['ops.record:read', control, ...access],
  })
  const reads: RequestInit[] = []
  const posts: string[] = []
  const bodies: unknown[] = []
  vi.stubGlobal('fetch', async (input: string, init: RequestInit) => {
    if (input === base + '/executions/r') {
      reads.push(init)
      return Response.json(detail)
    }
    if (init.method === 'POST') {
      posts.push(input)
      bodies.push(JSON.parse(String(init.body)))
      return Response.json({})
    }
    throw new Error(input)
  })
  const router = createMemoryRouter([{ path: '/console/env/:env/ops/*', element: <Component /> }], {
    initialEntries: ['/console/env/lab/ops/runs/r' + search],
  })
  const view = render(
    <TestShell>
      <QueryClientProvider client={client}>
        <ConfirmProvider>
          <RouterProvider router={router} />
        </ConfirmProvider>
      </QueryClientProvider>
    </TestShell>,
  )
  return { ...view, reads, posts, bodies, client, router }
}

afterEach(() => {
  cleanup()
  vi.useRealTimers()
  vi.unstubAllGlobals()
})

it('成功的作业：类型写中文，卡片头没有按钮，左栏目标表只有目标和状态', async () => {
  const { container } = mount(run('succeeded'))
  expect(await screen.findByText('文件分发', { selector: '[data-tag] *' })).toBeTruthy()
  const summary = screen.getByRole('heading', { name: '分发配置' }).parentElement!
  expect(summary.querySelector('[data-tone="success"] svg')).toBeTruthy()
  expect(screen.queryByText('ops_job')).toBeNull()
  expect(screen.queryByText('host')).toBeNull()
  expect(
    screen.getByRole('heading', { name: '执行进度' }).parentElement!.querySelector('button'),
  ).toBeNull()
  // 右栏的描述列表也有 th，只看左栏的目标表
  expect(
    [...container.querySelectorAll('[data-table-frame] thead th')].map((h) => h.textContent),
  ).toEqual(['目标', '状态'])
})

it('执行记录用可读连接名选择目标，仍可核对完整标识', async () => {
  const detail = run('succeeded')
  Object.assign(detail.steps![0]!.targets![0]!, {
    targetKind: 'database',
    targetKey: 'database:shop/inventory',
  })
  mount(detail)
  expect(
    (await screen.findByRole('button', { name: '数据库 · inventory' })).getAttribute(
      'aria-pressed',
    ),
  ).toBe('true')
  expect(screen.getByTitle('database:shop/inventory')).toBeTruthy()
})

it('失败的作业：重试在卡片头，默认选中失败目标，右栏写失败原因', async () => {
  mount(run('failed'))
  expect(await screen.findByRole('button', { name: '重试失败项' })).toBeTruthy()
  expect(screen.getByRole('button', { name: 'node-1' }).getAttribute('aria-pressed')).toBe('true')
  // 原因只在失败提示里写一次
  expect(screen.getAllByText('目标路径里的链接指向不存在的位置')).toHaveLength(1)
  expect(screen.queryByText('重新核对结果')).toBeNull()
})

it('手机执行详情先显示失败提示，目标列表可展开', async () => {
  stubPhone()
  const { posts } = mount(run('failed'))
  const toggle = await screen.findByRole('button', {
    name: '执行信息与目标 · 失败',
    expanded: false,
  })
  expect(screen.getByRole('alert').textContent).toContain('node-1')
  expect(screen.queryByRole('button', { name: 'node-1' })).toBeNull()
  fireEvent.click(toggle)
  expect(screen.getByRole('button', { name: 'node-1' })).toBeTruthy()
  expect(posts).toEqual([])
})

it('失败提示按全部目标统计，只列三项；选择失败项不会发起重试', async () => {
  const detail = run('failed')
  const row = detail.steps![0]!.targets![0]!
  detail.steps![0]!.targets = Array.from({ length: 5 }, (_, i) => ({
    ...row,
    id: 'target-' + i,
    targetKey: 'worker-' + i,
    status: i === 0 ? 'succeeded' : 'failed',
    errorMessage: i === 0 ? undefined : '数据目录无效 ' + i,
  }))
  const { posts } = mount(detail)
  const notice = await screen.findByRole('alert')
  expect(notice.textContent).toContain('失败 4 项，显示前 3 项')
  expect(notice.textContent).not.toContain('worker-0')
  expect(notice.textContent).not.toContain('worker-4')
  fireEvent.click(screen.getByRole('button', { name: /查看 worker-2 · 数据目录无效 2/ }))
  expect(screen.getByRole('button', { name: 'worker-2' }).getAttribute('aria-pressed')).toBe('true')
  expect(within(notice).getByText('数据目录无效 2')).toBeTruthy()
  expect(posts).toHaveLength(0)
})

it('待核对的目标：处理按钮在右栏的提示条里', async () => {
  mount(run('unconfirmed'))
  expect(await screen.findByRole('button', { name: '重新核对结果' })).toBeTruthy()
  expect(screen.queryByRole('columnheader', { name: '操作' })).toBeNull()
  expect(screen.queryByRole('button', { name: '重试失败项' })).toBeNull()
})

it('仍有目标需核对时优先打开它，禁止夹带重试，用户选择优先', async () => {
  const detail = run('running', 'failed')
  const targets = detail.steps![0]!.targets!
  targets.push({ ...targets[0]!, id: 't2', targetKey: 'node-2', status: 'manual_intervention' })
  mount(detail)
  expect((await screen.findByRole('button', { name: 'node-2' })).getAttribute('aria-pressed')).toBe(
    'true',
  )
  expect(screen.getByRole('button', { name: '重新核对结果' })).toBeTruthy()
  fireEvent.click(screen.getByRole('button', { name: 'node-1' }))
  expect(screen.queryByRole('button', { name: '重新核对结果' })).toBeNull()
  expect(screen.queryByRole('button', { name: '重试失败项' })).toBeNull()
})

it.each(['manual_intervention', 'failed', 'cancelled'] as const)(
  '整体状态为 %s 且仍有待核对目标，不提供内核会拒绝的整次重试',
  async (status) => {
    mount(run(status, 'unconfirmed'))
    await screen.findByRole('button', { name: 'node-1' })
    expect(screen.queryByRole('button', { name: '重试失败项' })).toBeNull()
  },
)

it.each([
  ['manual_intervention', '需人工处理'],
  ['dependency_failed', '因依赖失败跳过'],
  ['succeeded_with_warnings', '有告警的成功'],
])('目标栏为完整状态 %s 留出文字、圆点和两侧间距', async (status, label) => {
  mount(run('failed', status))
  const link = await screen.findByRole('button', { name: 'node-1' })
  const table = link.closest('table')!
  const cell = within(table).getByRole('cell', { name: label })
  const column = table.querySelectorAll('col')[cell.closest('td')!.cellIndex]!
  // 14px 的中文、圆点和间隔各 8px，末列左右各有 12px 和 20px 内边距。
  expect(parseFloat(column.style.width)).toBeGreaterThanOrEqual(14 * label.length + 16 + 32)
})

it('进度逐状态计数，告警成功、人工处理和待核对各自显示', async () => {
  const detail = run('unconfirmed')
  const first = detail.steps![0]!.targets![0]!
  detail.steps![0]!.targets = [
    'succeeded_with_warnings',
    'manual_intervention',
    'succeeded_with_warnings',
    'unconfirmed',
    'skipped',
    'cancelled',
    'pending',
    'failed',
    'succeeded',
    'running',
  ].map((status, index) => ({ ...first, id: String(index), targetKey: 'node-' + index, status }))
  mount(detail)
  const progress = await screen.findByRole('img', { name: /待核对/ })
  const parts = progress.getAttribute('aria-label')!.split('、')
  expect(parts.sort()).toEqual(
    [
      '成功 1',
      '执行中 1',
      '有告警的成功 2',
      '需人工处理 1',
      '待核对 1',
      '失败 1',
      '已跳过 1',
      '已取消 1',
      '待执行 1',
    ].sort(),
  )
  expect(screen.getByRole('button', { name: 'node-1' }).getAttribute('aria-pressed')).toBe('true')
  fireEvent.click(screen.getByRole('button', { name: 'node-7' }))
  expect(screen.getByRole('button', { name: 'node-7' }).getAttribute('aria-pressed')).toBe('true')
})

it('主机操作需要真实回执，保留核对和放弃，不能人工确认成功', async () => {
  const detail = run('manual_intervention')
  detail.steps![0]!.executorType = 'copyFile'
  mount(detail)
  expect(await screen.findByRole('button', { name: '重新核对结果' })).toBeTruthy()
  expect(screen.getByRole('button', { name: '人工标记放弃' })).toBeTruthy()
  expect(screen.queryByRole('button', { name: '人工确认为成功' })).toBeNull()
})

it('有命令发起权限但未获执行控制权限时只能查看', async () => {
  mount(run('failed'), 'ops.command:execute')
  await screen.findByRole('button', { name: 'node-1' })
  expect(screen.queryByRole('button', { name: '重试失败项' })).toBeNull()
})

it('重试同时刷新详情和当前环境各筛选下的执行列表', async () => {
  const { posts, reads, bodies, client } = mount(run('failed'))
  const list = (env: string) => [env, 'ops', 'executions', { q: 'a' }, 'Asia/Shanghai']
  client.setQueryData(list('lab'), { items: [] })
  client.setQueryData(list('other'), { items: [] })
  fireEvent.click(await screen.findByRole('button', { name: '重试失败项' }))
  await waitFor(() => expect(reads).toHaveLength(2))
  expect(posts).toEqual([base + '/executions/r/actions/retry'])
  expect(bodies).toEqual([{}])
  expect(client.getQueryState(list('lab'))?.isInvalidated).toBe(true)
  expect(client.getQueryState(list('other'))?.isInvalidated).toBe(false)
})

it('待核对时每三秒刷新，迟到回执撤下人工操作和已开的确认框，终态停止', async () => {
  vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
  const detail = run('unconfirmed')
  const { reads, posts } = mount(detail)
  fireEvent.click(await screen.findByRole('button', { name: '人工确认为成功' }))
  await screen.findByRole('dialog')
  Object.assign(detail, run('succeeded'))
  await act(() => vi.advanceTimersByTimeAsync(2999))
  expect(reads).toHaveLength(1)
  await act(() => vi.advanceTimersByTimeAsync(1))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(screen.queryByRole('button', { name: '人工确认为成功' })).toBeNull()
  await act(() => vi.advanceTimersByTimeAsync(12_000))
  expect(reads).toHaveLength(2)
  expect(reads.every((r) => r.signal)).toBe(true)
  expect(posts).toEqual([])
})

it('同一主机两个步骤的日志按链接定位，切换目标保留其余查询条件', async () => {
  const detail = run('failed')
  const step = detail.steps![0]!
  const first = step.targets![0]!
  first.output = { message: '下发日志' }
  detail.steps!.push({
    ...step,
    id: 's2',
    position: 1,
    name: '安装',
    stepKey: 'install',
    status: 'succeeded',
    targets: [
      {
        ...first,
        id: 't:2',
        stepId: 's2',
        status: 'succeeded',
        errorMessage: undefined,
        output: { message: '安装日志' },
      },
    ],
  })
  const { router, posts } = mount(detail, undefined, undefined, [], '?trace=1&target=t%3A2')
  expect(await screen.findByText('安装日志')).toBeTruthy()
  expect(screen.queryByText('下发日志')).toBeNull()
  const buttons = screen.getAllByRole('button', { name: 'node-1' })
  expect(buttons[1]!.getAttribute('aria-pressed')).toBe('true')
  fireEvent.click(buttons[0]!)
  expect(await screen.findByText('下发日志')).toBeTruthy()
  expect(router.state.location.search).toBe('?trace=1&target=t')
  expect(router.state.historyAction).toBe('REPLACE')
  expect(posts).toEqual([])
})

it('目标失效时不展示另一条回执，明确选择整次执行才恢复默认目标', async () => {
  const detail = run('succeeded')
  detail.steps![0]!.targets![0]!.output = { message: '默认目标日志' }
  const { router } = mount(detail, undefined, undefined, [], '?target=missing')
  const action = await screen.findByRole('button', { name: '查看整次执行' })
  expect(screen.queryByText('默认目标日志')).toBeNull()
  fireEvent.click(action)
  expect(await screen.findByText('默认目标日志')).toBeTruthy()
  expect(router.state.location.search).toBe('')
})

it.each([
  '?target=',
  '?target=t&target=t',
  '?target=t&source=ops_job',
  '?target=..',
  '?target=a%2Fb',
])('不读取含糊的执行地址 %s', async (search) => {
  const { reads } = mount(run('failed'), undefined, undefined, [], search)
  await act(async () => {})
  expect(reads).toEqual([])
})

it('点左栏的目标，右栏换成它的事实和输出；输出按终端颜色显示', async () => {
  const detail = run('succeeded')
  const [first] = detail.steps![0]!.targets!
  detail.steps![0]!.targets = [
    { ...first!, output: { message: '第一台', exitCode: 0 } },
    {
      ...first!,
      id: 't2',
      targetKey: 'node-2',
      output: { message: '\u001b[31m第二台\u001b[0m', exitCode: 3 },
    },
  ]
  mount(detail)
  expect(await screen.findByText('第一台')).toBeTruthy()
  fireEvent.click(screen.getByRole('button', { name: 'node-2' }))
  const text = await screen.findByText('第二台')
  expect(text.style.color).not.toBe('')
  expect(screen.queryByText('第一台')).toBeNull()
  expect(screen.getByText('退出码 3')).toBeTruthy()
})

it('生产重试先确认环境名称，空白或其他环境不能发送，仅提交一次', async () => {
  const { posts, bodies } = mount(run('failed'), 'deploy.stack:execute', 'production')
  fireEvent.click(await screen.findByRole('button', { name: '重试失败项' }))
  const dialog = within(await screen.findByRole('dialog'))
  const ok = dialog.getByRole<HTMLButtonElement>('button', { name: '重试失败项' })
  expect(ok.disabled).toBe(true)
  fireEvent.change(dialog.getByRole('textbox'), { target: { value: '乙区' } })
  expect(ok.disabled).toBe(true)
  expect(posts).toEqual([])
  fireEvent.change(dialog.getByRole('textbox'), { target: { value: '甲区' } })
  expect(ok.disabled).toBe(false)
  fireEvent.click(ok)
  await waitFor(() => expect(posts).toEqual([base + '/executions/r/actions/retry']))
  expect(bodies).toEqual([{ confirmEnvironment: '甲区' }])
})

it('有警告的步骤保留内核支持的重试入口，未决目标仍需先核对', async () => {
  mount(run('succeeded_with_warnings'))
  expect(await screen.findByRole('button', { name: '重新执行带警告的步骤' })).toBeTruthy()
  cleanup()
  mount(run('succeeded_with_warnings', 'manual_intervention'))
  await screen.findByRole('button', { name: 'node-1' })
  expect(screen.queryByRole('button', { name: '重新执行带警告的步骤' })).toBeNull()
})

it('没有可重试步骤时不提供无效重试，隔离的失败步骤仍可重试', async () => {
  const empty = run('failed')
  empty.steps = []
  mount(empty)
  await screen.findByText('这次执行还没有目标')
  expect(screen.queryByRole('button', { name: '重试失败项' })).toBeNull()
  cleanup()
  const isolated = run('manual_intervention', 'failed')
  isolated.steps![0]!.status = 'failed'
  mount(isolated)
  expect(await screen.findByRole('button', { name: '重试失败项' })).toBeTruthy()
})

it('回执未变但目标已换成下一次尝试时，不能沿用上次的人工依据', async () => {
  vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
  const detail = run('unconfirmed')
  const { posts } = mount(detail)
  fireEvent.click(await screen.findByRole('button', { name: '人工标记放弃' }))
  await screen.findByRole('dialog')
  detail.steps![0]!.targets![0]!.attemptCount++
  await act(() => vi.advanceTimersByTimeAsync(3000))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(screen.getByRole('button', { name: '人工标记放弃' })).toBeTruthy()
  expect(posts).toEqual([])
})

it('刷新遇到权限错误后不再用旧状态轮询或保留执行按钮', async () => {
  vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
  mount(run('running'))
  await screen.findByRole('button', { name: '终止' })
  const refresh = vi.fn(async () =>
    Response.json({ error: { message: '没有权限' } }, { status: 403 }),
  )
  vi.stubGlobal('fetch', refresh)
  await act(() => vi.advanceTimersByTimeAsync(3000))
  await waitFor(() => expect(screen.queryByRole('button', { name: '终止' })).toBeNull())
  await act(() => vi.advanceTimersByTimeAsync(15_000))
  expect(refresh).toHaveBeenCalledTimes(1)
})

it.each([
  [
    'template',
    'stack',
    'deploy.record:read',
    '打开部署堆栈',
    'apps/records/stacks/object',
    'failed',
  ],
  [
    'delivery_plan',
    'project',
    'delivery.project:read',
    '打开交付工程',
    'delivery/projects/object',
    'unconfirmed',
  ],
  [
    'delivery_verify',
    'project',
    'delivery.project:read',
    '打开交付工程',
    'delivery/projects/object',
    'running',
  ],
] as const)(
  '从 %s 查看执行日志时只允许在原任务处理',
  async (kind, owner, permission, label, path, status) => {
    const detail = run(status)
    detail.kind = kind
    detail.sourceRef = kind === 'template' ? 'tpl' : 'object'
    detail.owner = { kind: owner, id: 'object' }
    const { posts } = mount(detail, 'deploy.stack:execute', 'staging', [permission])
    expect((await screen.findByRole('link', { name: label })).getAttribute('href')).toBe(
      '/console/env/lab/' + path,
    )
    expect(
      screen.queryByRole('button', {
        name: /终止|重试失败项|重新核对结果|人工确认为成功|人工标记放弃/,
      }),
    ).toBeNull()
    expect(screen.getByRole('button', { name: 'node-1' }).getAttribute('aria-pressed')).toBe('true')
    expect(posts).toEqual([])
  },
)

it.each([
  ['s', []],
  ['', ['deploy.record:read']],
  ['../s', ['deploy.record:read']],
] as const)('堆栈链接无法核对或无权限时保留只读日志 %#', async (id, access) => {
  const detail = run('failed')
  detail.kind = 'template'
  detail.sourceRef = 'tpl'
  detail.owner = { kind: 'stack', id }
  mount(detail, 'deploy.stack:execute', 'staging', [...access])
  expect((await screen.findByRole('button', { name: 'node-1' })).getAttribute('aria-pressed')).toBe(
    'true',
  )
  expect(screen.queryByRole('link', { name: /打开部署堆栈/ })).toBeNull()
  expect(screen.queryByRole('button', { name: '重试失败项' })).toBeNull()
})

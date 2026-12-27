// DEF-FE-03 回归测试：终态发布停 SSE 但保留历史与节点筛选、非终态按最新 seq 续读且转终态自动断开、日志本地化与去框套框。
import { afterEach, describe, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryRouter, RouterProvider } from '@/lib/router'

import { stubPhone } from '@/testing/phone'
import { msg } from '@/i18n'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import * as streamMod from '@/lib/request/stream'
import { releaseKeys } from '../api'
import { ReleaseDetailPage } from '../pages/ReleaseDetailPage'
import L from '../catalog/messages.json'

const PERMS = [
  'env.settings:read',
  'release.release:read',
  'release.release:execute',
  'ops.record:read',
  'config.file:read',
  'node.agent:read',
]
const NODE_ID = '2cb87f83367740119999000011112222'
const TASK_ID = '88887777666655554444333322221111'

function releaseData(status: string, extraEvents: object[] = []) {
  return {
    id: 'rel-1',
    projectId: 'lab',
    name: '订单服务回滚',
    application: 'orders',
    artifactName: 'orders',
    artifactVersion: '1.0.0',
    configVersionId: 'c'.repeat(32),
    operation: 'rollback',
    nodeCount: 1,
    status,
    createdAt: '2026-12-17T08:00:00Z',
    nodes: [
      {
        id: TASK_ID,
        releaseId: 'rel-1',
        projectId: 'lab',
        nodeId: NODE_ID,
        nodeName: 'impl-ecs-02',
        status: status === 'succeeded' ? 'succeeded' : 'running',
        progress: status === 'succeeded' ? 100 : 40,
        attempt: 1,
        updatedAt: '2026-12-17T08:01:00Z',
      },
    ],
    events: [
      {
        seq: '1',
        kind: 'rollback',
        status: 'queued',
        progress: 0,
        message: '发布已进入节点队列',
        createdAt: '2026-12-17T08:00:01Z',
      },
      {
        seq: '2',
        taskId: TASK_ID,
        nodeId: NODE_ID,
        kind: 'task.claimed',
        status: 'running',
        progress: 0,
        message: '节点已领取任务',
        createdAt: '2026-12-17T08:00:05Z',
      },
      ...extraEvents,
    ],
  }
}

const emitProgress = (stream: streamMod.StreamOptions, seq: number) =>
  act(() => {
    stream.onEvent({
      type: 'progress',
      id: String(seq),
      data: {
        seq: String(seq),
        kind: 'task.running',
        message: '进度 ' + seq,
        status: 'running',
        releaseId: 'rel-1',
        projectId: 'lab',
      },
    })
  })

const tick = (ms: number) =>
  act(async () => {
    await vi.advanceTimersByTimeAsync(ms)
  })

function detailReads() {
  return vi
    .mocked(fetch)
    .mock.calls.filter(([u]) =>
      new URL(String(u), 'http://localhost').pathname.endsWith('/releases/rel-1'),
    ).length
}

function mount(status: string) {
  let current = releaseData(status)
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: string) => {
      const url = new URL(input, 'http://localhost')
      if (url.pathname.endsWith('/releases/rel-1')) return Response.json(current)
      return Response.json({ items: [] })
    }),
  )
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(authKeys.me, {
    user: { id: 'u1', name: '管理员', username: 'admin', isAdmin: true, subjectType: 'user' },
    platformPermissions: PERMS,
    envPermissions: PERMS,
    security: {
      mustChangePassword: false,
      passwordExpired: false,
      passwordExpiringSoon: false,
      passwordExpiresInDays: 90,
      mfaEnabled: false,
      mfaEnrollmentRequired: false,
    },
  })
  client.setQueryData(envKeys.list, [
    {
      id: 'lab',
      appId: 'app-lab',
      name: '实施验证',
      class: 'staging',
      role: 'admin',
      defaultTarget: 'east',
      selected: true,
    },
  ])
  client.setQueryData(authKeys.navigation('lab'), {
    environmentId: 'lab',
    items: [],
    platformPermissions: PERMS,
    envPermissions: PERMS,
    permissions: PERMS,
  })
  const router = createMemoryRouter(
    [{ path: '/console/env/:env/release/releases/:id', element: <ReleaseDetailPage /> }],
    {
      initialEntries: ['/console/env/lab/release/releases/rel-1'],
    },
  )
  const rendered = render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  )
  return {
    ...rendered,
    client,
    setStatus: (nextStatus: string, extraEvents: object[] = []) => {
      current = releaseData(nextStatus, extraEvents)
      return client.invalidateQueries({ queryKey: releaseKeys.release('lab', 'rel-1') })
    },
  }
}

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

describe('DEF-FE-03：发布详情终态停 SSE、续读游标、节点标识与日志本地化', () => {
  it('手机发布详情默认收起节点，保留总状态与日志入口', async () => {
    stubPhone()
    mount('succeeded')
    const toggle = await screen.findByRole('button', {
      name: '发布信息与节点 · 成功',
      expanded: false,
    })
    expect(screen.queryByRole('button', { name: 'impl-ecs-02' })).toBeNull()
    expect(screen.getByText('发布事件日志')).toBeTruthy()
    fireEvent.click(toggle)
    expect(screen.getByRole('button', { name: 'impl-ecs-02' })).toBeTruthy()
  })

  it('终态发布不建立 SSE 连接，保留历史日志本地化展示、节点筛选与去框套框', async () => {
    const openSpy = vi.spyOn(streamMod, 'openStream').mockImplementation(() => () => {})
    const { container } = mount('succeeded')

    expect(await screen.findByText('订单服务回滚')).toBeTruthy()
    // 终态不发起 SSE，也不显示“正在接收事件”
    expect(openSpy).not.toHaveBeenCalled()
    expect(screen.queryByText(L.live)).toBeNull()

    // 日志已本地化且用节点名替代 32 位 ID，不出现英文码与 32 位十六进制 ID
    const logRegion = screen.getByRole('log')
    expect(logRegion.textContent).toContain('回滚 · 排队中')
    expect(logRegion.textContent).toContain('节点领取 · 执行中')
    expect(logRegion.textContent).toContain('(impl-ecs-02)')
    expect(logRegion.textContent).not.toContain('rollback/queued')
    expect(logRegion.textContent).not.toContain(NODE_ID)

    // LogViewer 在 Panel 内不带 bordered 类（去框套框 D39）
    expect(logRegion.parentElement?.className ?? '').not.toContain('bordered')
    // 左栏 272：节点表只有节点名和状态两列，都是单行省略，不会横向溢出；日志工具条在 1280 宽下不折行
    expect(
      (container.querySelector('[data-split-pane=side]') as HTMLElement | null)?.style.width,
    ).toBe('272px')
    expect(
      [...container.querySelectorAll('[data-table-frame] thead th')].map((h) => h.textContent),
    ).toEqual(['节点', '状态'])
    expect(container.querySelector('tbody td .truncate')).toBeTruthy()
    const widths = [...container.querySelectorAll('[data-table-frame] colgroup col')].map(
      (c) => parseFloat((c as HTMLElement).style.width) || 0,
    )
    expect(widths.reduce((sum, w) => sum + w, 0)).toBeLessThanOrEqual(272)

    // 节点表格仅显示可读节点名，点节点按节点筛选事件；再点一次高亮的节点回到全部节点
    fireEvent.click(screen.getByRole('button', { name: 'impl-ecs-02' }))
    await waitFor(() =>
      expect(screen.getByRole('log').textContent).not.toContain('发布已进入节点队列'),
    )
    expect(screen.getByRole('log').textContent).toContain('节点已领取任务')
    fireEvent.click(screen.getByRole('button', { name: 'impl-ecs-02', pressed: true }))
    await waitFor(() => expect(screen.getByRole('log').textContent).toContain('发布已进入节点队列'))
  })

  it('非终态发布从快照最大 seq 续读 SSE，收到实时事件并在转为终态后自动关闭流且保留历史', async () => {
    const closeSpy = vi.fn()
    let capturedOpts: Parameters<typeof streamMod.openStream>[1] | undefined
    const openSpy = vi.spyOn(streamMod, 'openStream').mockImplementation((_path, opts) => {
      capturedOpts = opts
      return closeSpy
    })

    const { setStatus } = mount('running')
    expect(await screen.findByText('订单服务回滚')).toBeTruthy()

    await waitFor(() => expect(openSpy).toHaveBeenCalledTimes(1))
    // 必须从快照最大 seq="2" 续读，而不是从 "0" 重拉
    expect(capturedOpts?.query).toEqual({ stream: 1, after: '2' })
    const before = detailReads()

    act(() => {
      capturedOpts?.onOpen?.()
      capturedOpts?.onEvent?.({
        type: 'progress',
        id: '3',
        data: {
          seq: '3',
          releaseId: 'rel-1',
          projectId: 'lab',
          taskId: TASK_ID,
          nodeId: NODE_ID,
          kind: 'task.succeeded',
          status: 'succeeded',
          progress: 100,
          message: '节点安装完成',
          createdAt: '2026-12-17T08:02:00Z',
        },
      })
    })

    expect(await screen.findByText(L.live)).toBeTruthy()
    expect(screen.getByRole('log').textContent).toContain('节点完成 · 成功 100%')
    expect(screen.getByRole('log').textContent).toContain('节点安装完成')
    await waitFor(() => expect(detailReads()).toBe(before + 1))

    // 转为终态 succeeded 后，自动断开 SSE、清除“正在接收事件”，且已收流事件继续保留
    await act(async () => {
      await setStatus('succeeded')
    })
    await waitFor(() => expect(closeSpy).toHaveBeenCalledTimes(1))
    await waitFor(() => expect(screen.queryByText(L.live)).toBeNull())
    expect(screen.getByRole('log').textContent).toContain('节点安装完成')
    expect(openSpy).toHaveBeenCalledTimes(1)
  })

  it('密集事件在首个窗口内刷新，详情读取途中只排一次后续刷新', async () => {
    let stream!: streamMod.StreamOptions
    vi.spyOn(streamMod, 'openStream').mockImplementation((_path, opts) => {
      stream = opts
      return vi.fn()
    })
    mount('running')
    await waitFor(() => expect(stream).toBeTruthy())
    act(() => stream.onOpen?.())
    await screen.findByText(L.live)
    const before = detailReads()
    let finish!: (response: Response) => void
    const slow = new Promise<Response>((resolve) => {
      finish = resolve
    })
    vi.mocked(fetch).mockReturnValueOnce(slow)
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval'] })
    try {
      emitProgress(stream, 3)
      await tick(100)
      emitProgress(stream, 4)
      await tick(100)
      emitProgress(stream, 5)
      expect(detailReads()).toBe(before)
      await tick(100)
      expect(detailReads()).toBe(before + 1)
      emitProgress(stream, 6)
      emitProgress(stream, 7)
      await tick(600)
      expect(detailReads()).toBe(before + 1)
      await act(async () => {
        finish(Response.json(releaseData('running')))
        await vi.advanceTimersByTimeAsync(10)
      })
      await tick(300)
      expect(detailReads()).toBe(before + 2)
      await tick(600)
      expect(detailReads()).toBe(before + 2)
    } finally {
      vi.useRealTimers()
    }
  })

  it('切到后台延后进度刷新，重新显示后补读，撤权时丢弃未完成的窗口', async () => {
    let stream!: streamMod.StreamOptions
    vi.spyOn(streamMod, 'openStream').mockImplementation((_path, opts) => {
      stream = opts
      return vi.fn()
    })
    mount('running')
    await waitFor(() => expect(stream).toBeTruthy())
    act(() => stream.onOpen?.())
    await screen.findByText(L.live)
    const before = detailReads()
    const hidden = vi.spyOn(document, 'hidden', 'get')
    const visibility = (value: boolean) => {
      hidden.mockReturnValue(value)
      act(() => {
        document.dispatchEvent(new Event('visibilitychange'))
      })
    }
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval'] })
    try {
      emitProgress(stream, 3)
      visibility(true)
      await tick(600)
      expect(detailReads()).toBe(before)
      visibility(false)
      act(() => stream.onOpen?.())
      await tick(310)
      expect(detailReads()).toBe(before + 1)
      emitProgress(stream, 4)
      act(() => stream.onEvent({ type: 'revoked', id: '5', data: {} }))
      await tick(3_300)
      expect(detailReads()).toBe(before + 1)
      expect(screen.getByText(L.denied)).toBeTruthy()
    } finally {
      vi.useRealTimers()
    }
  })

  it('超 500 条事件的终态发布不连 SSE，仅早期有记录的节点可按需分批回看且不做无界自动回拉', async () => {
    const EARLY_NODE = '11111111222222223333333344444444'
    const EARLY_TASK = '55555555666666667777777788888888'
    const allEvents = Array.from({ length: 650 }, (_, idx) => {
      const seq = String(idx + 1)
      const isEarly = idx < 20
      return {
        seq,
        releaseId: 'rel-1',
        projectId: 'lab',
        taskId: isEarly ? EARLY_TASK : TASK_ID,
        nodeId: isEarly ? EARLY_NODE : NODE_ID,
        kind: isEarly ? 'task.claimed' : 'task.running',
        status: 'running',
        progress: isEarly ? 5 : 50,
        message: isEarly ? `早期节点日志-#${seq}#` : `后期节点日志-#${seq}#`,
        createdAt: '2026-12-17T08:00:01Z',
      }
    })
    const snapshot = {
      ...releaseData('succeeded'),
      nodeCount: 2,
      nodes: [
        {
          id: EARLY_TASK,
          releaseId: 'rel-1',
          projectId: 'lab',
          nodeId: EARLY_NODE,
          nodeName: 'early-node-01',
          status: 'succeeded',
          progress: 100,
          attempt: 1,
          updatedAt: '2026-12-17T08:00:30Z',
        },
        ...releaseData('succeeded').nodes,
      ],
      events: allEvents.slice(150), // 模拟 loadReleaseEvents 只返最近 500 条（seq 151..650）
    }
    const batchCalls: string[] = []
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: string) => {
        const url = new URL(input, 'http://localhost')
        if (url.pathname.endsWith('/releases/rel-1')) return Response.json(snapshot)
        if (url.pathname.endsWith('/releases/rel-1/events')) {
          const after = Number(url.searchParams.get('after') ?? '0')
          batchCalls.push(`${url.searchParams.get('stream') ?? ''}:${after}`)
          const batch = allEvents.filter((e) => Number(e.seq) > after).slice(0, 100)
          const next = batch.length ? batch[batch.length - 1]!.seq : String(after)
          return Response.json({ items: batch, next, latest: '650', hasMore: Number(next) < 650 })
        }
        return Response.json({ items: [] })
      }),
    )
    const openSpy = vi.spyOn(streamMod, 'openStream').mockImplementation(() => () => {})

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    client.setQueryData(authKeys.me, {
      user: { id: 'u1', name: '管理员', username: 'admin', isAdmin: true, subjectType: 'user' },
      platformPermissions: PERMS,
      envPermissions: PERMS,
      security: {
        mustChangePassword: false,
        passwordExpired: false,
        passwordExpiringSoon: false,
        passwordExpiresInDays: 90,
        mfaEnabled: false,
        mfaEnrollmentRequired: false,
      },
    })
    client.setQueryData(envKeys.list, [
      {
        id: 'lab',
        appId: 'app-lab',
        name: '实施验证',
        class: 'staging',
        role: 'admin',
        defaultTarget: 'east',
        selected: true,
      },
    ])
    client.setQueryData(authKeys.navigation('lab'), {
      environmentId: 'lab',
      items: [],
      platformPermissions: PERMS,
      envPermissions: PERMS,
      permissions: PERMS,
    })
    const router = createMemoryRouter(
      [{ path: '/console/env/:env/release/releases/:id', element: <ReleaseDetailPage /> }],
      {
        initialEntries: ['/console/env/lab/release/releases/rel-1'],
      },
    )
    render(
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    )

    expect(await screen.findByText('订单服务回滚')).toBeTruthy()
    // 终态不连 SSE，也不自动回拉 /events
    expect(openSpy).not.toHaveBeenCalled()
    expect(batchCalls).toEqual([])

    // 切到仅早期有记录的节点，空态提示快照 500 上限并提供按需加载入口
    fireEvent.click(screen.getByRole('button', { name: 'early-node-01' }))
    expect(await screen.findByText(L.earlierHint)).toBeTruthy()

    // 显式点击一次，只发 1 批（after=0，100 条），不自动继续翻页
    const loadBtns = screen.getAllByRole('button', { name: L.loadEarlier })
    fireEvent.click(loadBtns[0]!)
    await waitFor(() => expect(batchCalls).toEqual([':0']))
    await waitFor(() => expect(screen.getByRole('log').textContent).toContain('早期节点日志-#1#'))
    expect(screen.getByRole('log').textContent).toContain('早期节点日志-#20#')

    // 仍有 101..150 缺口，按钮切为“继续加载早期事件”；再点一次高亮的节点回到全部节点，点击第二次桥接至 151 后结束回看
    fireEvent.click(screen.getByRole('button', { name: 'early-node-01', pressed: true }))
    fireEvent.click(screen.getByRole('button', { name: L.loadMoreEarlier }))
    await waitFor(() => expect(batchCalls).toEqual([':0', ':100']))
    expect(await screen.findByText(L.earlierLoaded)).toBeTruthy()
    expect(screen.queryByRole('button', { name: L.loadMoreEarlier })).toBeNull()
    // LogViewer 按可视窗口虚拟渲染，通过内置日志搜索逐段核对早期(1)、缺口中段(150)与快照末尾(650)均已无重合并（唯一命中 1 / 1）
    const search = screen.getByRole('textbox', { name: msg.common.logSearch })
    for (const needle of ['早期节点日志-#1#', '后期节点日志-#150#', '后期节点日志-#650#']) {
      fireEvent.change(search, { target: { value: needle } })
      expect(await screen.findByText('1 / 1')).toBeTruthy()
      if (needle === '早期节点日志-#1#') {
        expect(screen.getByRole('log').textContent).toContain('早期节点日志-#1#')
      }
    }
    expect(openSpy).not.toHaveBeenCalled()
  })

  it('超 500 条事件的进行中发布：断线重开保住实时游标，按需回看互不串号，403 失权时清理已加载早期事件', async () => {
    const allEvents = Array.from({ length: 650 }, (_, idx) => {
      const seq = String(idx + 1)
      return {
        seq,
        releaseId: 'rel-1',
        projectId: 'lab',
        taskId: TASK_ID,
        nodeId: NODE_ID,
        kind: 'task.running',
        status: 'running',
        progress: 50,
        message: `运行事件-${seq}`,
        createdAt: '2026-12-17T08:00:01Z',
      }
    })
    const snapshot = { ...releaseData('running'), events: allEvents.slice(150) }
    let revokeSecondBatch = false
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: string) => {
        const url = new URL(input, 'http://localhost')
        if (url.pathname.endsWith('/releases/rel-1')) return Response.json(snapshot)
        if (url.pathname.endsWith('/releases/rel-1/events')) {
          if (revokeSecondBatch)
            return Response.json({ error: { message: 'forbidden' } }, { status: 403 })
          const after = Number(url.searchParams.get('after') ?? '0')
          const batch = allEvents.filter((e) => Number(e.seq) > after).slice(0, 100)
          const next = batch.length ? batch[batch.length - 1]!.seq : String(after)
          return Response.json({ items: batch, next, latest: '650', hasMore: Number(next) < 650 })
        }
        return Response.json({ items: [] })
      }),
    )
    const openCalls: Array<{
      query?: Record<string, unknown>
      opts: Parameters<typeof streamMod.openStream>[1]
    }> = []
    vi.spyOn(streamMod, 'openStream').mockImplementation((_path, opts) => {
      openCalls.push({ query: opts.query as Record<string, unknown>, opts })
      return () => {}
    })

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    client.setQueryData(authKeys.me, {
      user: { id: 'u1', name: '管理员', username: 'admin', isAdmin: true, subjectType: 'user' },
      platformPermissions: PERMS,
      envPermissions: PERMS,
      security: {
        mustChangePassword: false,
        passwordExpired: false,
        passwordExpiringSoon: false,
        passwordExpiresInDays: 90,
        mfaEnabled: false,
        mfaEnrollmentRequired: false,
      },
    })
    client.setQueryData(envKeys.list, [
      {
        id: 'lab',
        appId: 'app-lab',
        name: '实施验证',
        class: 'staging',
        role: 'admin',
        defaultTarget: 'east',
        selected: true,
      },
    ])
    client.setQueryData(authKeys.navigation('lab'), {
      environmentId: 'lab',
      items: [],
      platformPermissions: PERMS,
      envPermissions: PERMS,
      permissions: PERMS,
    })
    const router = createMemoryRouter(
      [{ path: '/console/env/:env/release/releases/:id', element: <ReleaseDetailPage /> }],
      {
        initialEntries: ['/console/env/lab/release/releases/rel-1'],
      },
    )
    render(
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    )

    expect(await screen.findByText('订单服务回滚')).toBeTruthy()
    await waitFor(() => expect(openCalls).toHaveLength(1))
    expect(openCalls[0]?.query).toEqual({ stream: 1, after: '650' })

    // 收到 651 后模拟切后台/回前台断线重开，游标必须保持在 651
    act(() => {
      openCalls[0]?.opts.onOpen?.()
      openCalls[0]?.opts.onEvent?.({
        type: 'progress',
        id: '651',
        data: {
          seq: '651',
          releaseId: 'rel-1',
          projectId: 'lab',
          taskId: TASK_ID,
          nodeId: NODE_ID,
          kind: 'task.running',
          status: 'running',
          progress: 80,
          message: '实时事件-651',
          createdAt: '2026-12-17T08:02:00Z',
        },
      })
    })
    act(() => {
      document.dispatchEvent(new Event('visibilitychange'))
    })
    await waitFor(() => expect(openCalls).toHaveLength(2))
    expect(openCalls[1]?.query).toEqual({ stream: 1, after: '651' })

    // 按需加载第一批早期事件，不重置 SSE 游标，早/中/实时三段合并展示
    fireEvent.click(screen.getByRole('button', { name: L.loadEarlier }))
    expect(await screen.findByRole('button', { name: L.loadMoreEarlier })).toBeTruthy()
    expect(screen.getByRole('log').textContent).toContain('实时事件-651')
    const search = screen.getByRole('textbox', { name: msg.common.logSearch })
    fireEvent.change(search, { target: { value: '运行事件-1' } })
    await waitFor(() => expect(screen.getByRole('log').textContent).toContain('运行事件-1'))
    expect(openCalls).toHaveLength(2)

    // 下一批回看遭遇 403 失权：立即切失权错误态并清空早期事件展示
    revokeSecondBatch = true
    fireEvent.click(screen.getByRole('button', { name: L.loadMoreEarlier }))
    const alert = await screen.findByRole('alert')
    expect(alert.textContent).toContain(L.denied)
    expect(screen.queryByRole('log')).toBeNull()
    expect(document.body.textContent).not.toContain('运行事件-1')
  })

  it('R-11：局部失败发布中文化展示跳过节点事件，支持全选/挑节点重试与仅对已成功节点发起回滚', async () => {
    const NODE_2 = '3cb87f83367740119999000011112222'
    const NODE_3 = '4cb87f83367740119999000011112222'
    const posts: { path: string; body: unknown }[] = []
    const partial = {
      ...releaseData('failed'),
      name: '订单局部失败发布',
      operation: 'deploy',
      nodeCount: 3,
      nodes: [
        {
          id: 't-ok',
          releaseId: 'rel-1',
          projectId: 'lab',
          nodeId: NODE_ID,
          nodeName: 'app-ok-01',
          status: 'succeeded',
          progress: 100,
          attempt: 1,
          updatedAt: '2026-12-17T08:01:00Z',
        },
        {
          id: 't-fail-1',
          releaseId: 'rel-1',
          projectId: 'lab',
          nodeId: NODE_2,
          nodeName: 'app-fail-02',
          status: 'failed',
          message: '应用目录无法写入',
          progress: 40,
          attempt: 1,
          updatedAt: '2026-12-17T08:01:00Z',
        },
        {
          id: 't-fail-2',
          releaseId: 'rel-1',
          projectId: 'lab',
          nodeId: NODE_3,
          nodeName: 'app-fail-03',
          maintenance: true,
          status: 'cancelled',
          progress: 0,
          attempt: 1,
          updatedAt: '2026-12-17T08:01:00Z',
        },
      ],
      events: [
        {
          seq: '1',
          kind: 'release.targets_skipped',
          status: 'queued',
          progress: 0,
          message: '已跳过 1 个节点：app-off（已停用）',
          createdAt: '2026-12-17T08:00:01Z',
        },
      ],
    }
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: string, init?: RequestInit) => {
        const url = new URL(input, 'http://localhost')
        if (init?.method === 'POST') {
          posts.push({ path: url.pathname, body: JSON.parse(String(init.body || '{}')) })
          return Response.json({ ...partial, id: 'rel-derived' }, { status: 201 })
        }
        if (url.pathname.endsWith('/releases/rel-1')) return Response.json(partial)
        return Response.json({ items: [] })
      }),
    )
    vi.spyOn(streamMod, 'openStream').mockImplementation(() => () => {})

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    client.setQueryData(authKeys.me, {
      user: { id: 'u1', name: '管理员', username: 'admin', isAdmin: true, subjectType: 'user' },
      platformPermissions: PERMS,
      envPermissions: PERMS,
      security: {
        mustChangePassword: false,
        passwordExpired: false,
        passwordExpiringSoon: false,
        passwordExpiresInDays: 90,
        mfaEnabled: false,
        mfaEnrollmentRequired: false,
      },
    })
    client.setQueryData(envKeys.list, [
      {
        id: 'lab',
        appId: 'app-lab',
        name: '实施验证',
        class: 'staging',
        role: 'admin',
        defaultTarget: 'east',
        selected: true,
      },
    ])
    client.setQueryData(authKeys.navigation('lab'), {
      environmentId: 'lab',
      items: [],
      platformPermissions: PERMS,
      envPermissions: PERMS,
      permissions: PERMS,
    })
    const router = createMemoryRouter(
      [{ path: '/console/env/:env/release/releases/:id', element: <ReleaseDetailPage /> }],
      { initialEntries: ['/console/env/lab/release/releases/rel-1'] },
    )
    render(
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    )

    expect(await screen.findByText('订单局部失败发布')).toBeTruthy()
    // 默认定位到失败节点；发布级跳过事件在切回“全部节点”后出现。
    const node = screen.getByRole('button', { name: 'app-fail-02', pressed: true })
    expect(screen.getByRole('alert').textContent).toContain('app-fail-02 · 应用目录无法写入')
    expect(screen.getByRole('log').textContent).not.toContain('跳过节点 · 排队中')
    fireEvent.click(node)
    await waitFor(() => expect(screen.getByRole('log').textContent).toContain('跳过节点 · 排队中'))
    expect(node.getAttribute('aria-pressed')).toBe('false')
    // 跳过节点事件本地化为中文，不露出 release.targets_skipped 原码
    const log = screen.getByRole('log')
    expect(log.textContent).toContain('跳过节点 · 排队中')
    expect(log.textContent).not.toContain('release.targets_skipped')

    fireEvent.click(screen.getByRole('button', { name: /查看 app-fail-02 · 应用目录无法写入/ }))
    expect(screen.getByRole('button', { name: 'app-fail-02', pressed: true })).toBeTruthy()
    expect(posts).toHaveLength(0)
    // 局部失败发布存在已成功节点 app-ok-01，应提供回滚入口且保持重试为唯一主按钮
    expect(screen.getByRole('button', { name: '回滚' })).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: '重试' }))
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByLabelText('全选（2 / 2）')).toBeTruthy()

    expect(within(dialog).getByText(/app-fail-03正在维护/)).toBeTruthy()

    // 取消全选后校验阻断，不发出请求
    fireEvent.click(within(dialog).getByLabelText('全选（2 / 2）'))
    expect(within(dialog).getByText(msg.release.releases.pickNodesRequired)).toBeTruthy()
    expect(within(dialog).queryByText(/正在维护/)).toBeNull()
    fireEvent.click(within(dialog).getByRole('button', { name: '重试' }))
    await waitFor(() =>
      expect(
        within(dialog).getAllByText(msg.release.releases.pickNodesRequired).length,
      ).toBeGreaterThanOrEqual(2),
    )
    expect(posts).toHaveLength(0)

    // 只选一个失败节点 app-fail-02 提交，请求体只携带该节点 ID
    fireEvent.click(within(dialog).getByLabelText('app-fail-02'))
    expect(within(dialog).getByLabelText('全选（1 / 2）')).toBeTruthy()
    fireEvent.click(within(dialog).getByRole('button', { name: '重试' }))
    await waitFor(() => expect(posts).toHaveLength(1))
    expect(posts[0]).toEqual({
      path: '/api/v1/environments/lab/releases/rel-1/retry',
      body: { nodeIds: [NODE_2] },
    })
  })

  it('R-11：全部失败无成功节点的发布不显示回滚按钮', async () => {
    const allFailed = {
      ...releaseData('failed'),
      name: '全部失败发布单',
      nodes: [
        {
          id: TASK_ID,
          releaseId: 'rel-1',
          projectId: 'lab',
          nodeId: NODE_ID,
          nodeName: 'impl-ecs-02',
          status: 'failed',
          progress: 10,
          attempt: 1,
          updatedAt: '2026-12-17T08:01:00Z',
        },
      ],
    }
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: string) => {
        const url = new URL(input, 'http://localhost')
        if (url.pathname.endsWith('/releases/rel-1')) return Response.json(allFailed)
        return Response.json({ items: [] })
      }),
    )
    vi.spyOn(streamMod, 'openStream').mockImplementation(() => () => {})
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    client.setQueryData(authKeys.me, {
      user: { id: 'u1', name: '管理员', username: 'admin', isAdmin: true, subjectType: 'user' },
      platformPermissions: PERMS,
      envPermissions: PERMS,
      security: {
        mustChangePassword: false,
        passwordExpired: false,
        passwordExpiringSoon: false,
        passwordExpiresInDays: 90,
        mfaEnabled: false,
        mfaEnrollmentRequired: false,
      },
    })
    client.setQueryData(envKeys.list, [
      {
        id: 'lab',
        appId: 'app-lab',
        name: '实施验证',
        class: 'staging',
        role: 'admin',
        defaultTarget: 'east',
        selected: true,
      },
    ])
    client.setQueryData(authKeys.navigation('lab'), {
      environmentId: 'lab',
      items: [],
      platformPermissions: PERMS,
      envPermissions: PERMS,
      permissions: PERMS,
    })
    const router = createMemoryRouter(
      [{ path: '/console/env/:env/release/releases/:id', element: <ReleaseDetailPage /> }],
      {
        initialEntries: ['/console/env/lab/release/releases/rel-1'],
      },
    )
    render(
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    )
    expect(await screen.findByText('全部失败发布单')).toBeTruthy()
    expect(screen.getByRole('button', { name: '重试' })).toBeTruthy()
    expect(screen.queryByRole('button', { name: '回滚' })).toBeNull()
  })
})

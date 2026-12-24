// DEF-FE-05 / P7-02 回归测试：历史变更详情严格只读、孤立旧批保留原批号、核实后直达发布详情、结果待确认不裁切与 404 统一不存在。
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryRouter, RouterProvider } from '@/lib/router'

import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { msg } from '@/i18n'
import { statusOf } from '@/lib/status'
import { ChangeDetailPage } from '../pages/ChangeDetailPage'
import M from '../changeHistory/messages.json'

const PERMS = [
  'env.settings:read',
  'release.release:read',
  'release.release:execute',
  'release.change:read',
]
const CHANGE_ID = 'c1111111222222223333333344444444'
const ARTIFACT_ID = 'a1111111222222223333333344444444'
const CONFIG_ID = 'f1111111222222223333333344444444'
const RELEASE_ID = 'r1111111222222223333333344444444'
const RELEASE_ID_2 = 'r2222222333333334444444455555555'
const NODE_ID_1 = 'n1111111222222223333333344444444'
const NODE_ID_2 = 'n2222222333333334444444455555555'
const NODE_ID_3 = 'n3333333444444445555555566666666'
const TASK_ID_1 = 't1111111222222223333333344444444'
const TASK_ID_2 = 't2222222333333334444444455555555'

const detailFixture = {
  projectId: 'lab',
  plan: {
    id: CHANGE_ID,
    projectId: 'lab',
    requester: 'u-1',
    requesterName: '王五',
    state: 'accepted',
    revision: 3,
    nextBatch: 2,
    planKind: 'release',
    createdAt: '2026-12-17T08:00:00Z',
    spec: {
      name: '订单服务十二月变更',
      application: 'orders',
      environment: 'production',
      artifactId: ARTIFACT_ID,
      configVersionId: CONFIG_ID,
      rationale: '修复结账并发超时',
      acceptance: '错误率低于万分之一',
      batches: [[NODE_ID_1, NODE_ID_2], [NODE_ID_3]],
    },
  },
  batches: [{ index: 0, releaseId: RELEASE_ID, state: 'failed', projectId: 'lab' }],
  history: [
    {
      action: 'submit',
      revision: 1,
      actor: '王五',
      reason: '提交计划',
      at: '2026-12-17T08:01:00Z',
      projectId: 'lab',
    },
    {
      action: 'approve',
      revision: 2,
      actor: '赵六',
      reason: '核对通过',
      at: '2026-12-17T08:05:00Z',
      projectId: 'lab',
    },
  ],
}

const releaseFixture = {
  id: RELEASE_ID,
  projectId: 'lab',
  application: 'orders',
  environment: 'production',
  artifactId: ARTIFACT_ID,
  configVersionId: CONFIG_ID,
  status: 'failed',
  createdAt: '2026-12-17T08:10:00Z',
  nodes: [
    {
      id: TASK_ID_1,
      releaseId: RELEASE_ID,
      projectId: 'lab',
      nodeId: NODE_ID_1,
      nodeName: 'app-01',
      status: 'succeeded',
      updatedAt: '2026-12-17T08:12:00Z',
      message: '安装成功',
    },
    {
      id: TASK_ID_2,
      releaseId: RELEASE_ID,
      projectId: 'lab',
      nodeId: NODE_ID_2,
      nodeName: 'app-02',
      status: 'failed',
      resultUncertain: true,
      updatedAt: '2026-12-17T08:13:00Z',
      message: '上报超时',
    },
  ],
  events: [
    {
      seq: '1',
      releaseId: RELEASE_ID,
      projectId: 'lab',
      taskId: TASK_ID_1,
      nodeId: NODE_ID_1,
      kind: 'task.succeeded',
      status: 'succeeded',
      message: '完成安装',
      createdAt: '2026-12-17T08:12:00Z',
    },
  ],
}

function mount(
  stage = '',
  options: {
    detail?: () => Response
    release?: (id: string) => Response
    changeId?: string
    perms?: string[]
  } = {},
) {
  const changeId = options.changeId ?? CHANGE_ID
  const perms = options.perms ?? PERMS
  const fetchSpy = vi.fn(async (input: string, _init?: RequestInit) => {
    void _init
    const url = new URL(input, 'http://localhost')
    if (url.pathname.endsWith(`/changes/${changeId}`)) {
      return options.detail ? options.detail() : Response.json(detailFixture)
    }
    const relMatch = url.pathname.match(/\/releases\/([^/]+)$/)
    if (relMatch) {
      return options.release ? options.release(relMatch[1]) : Response.json(releaseFixture)
    }
    return Response.json({ items: [] })
  })
  vi.stubGlobal('fetch', fetchSpy)
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(authKeys.me, {
    user: { id: 'u1', name: '管理员', username: 'admin', isAdmin: true, subjectType: 'user' },
    platformPermissions: perms,
    envPermissions: perms,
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
      legacyDelivery: false,
      selected: true,
    },
  ])
  client.setQueryData(authKeys.navigation('lab'), {
    environmentId: 'lab',
    items: [],
    platformPermissions: perms,
    envPermissions: perms,
    permissions: perms,
  })
  const suffix = stage ? `?stage=${stage}` : ''
  const router = createMemoryRouter(
    [
      { path: '/console/env/:env/release/changes/:id', element: <ChangeDetailPage /> },
      {
        path: '/console/env/:env/release/changes',
        element: <div data-testid="changes-list">变更管理列表</div>,
      },
      {
        path: '/console/env/:env/release/releases/:id',
        element: <div data-testid="release-detail">发布详情页</div>,
      },
    ],
    { initialEntries: [`/console/env/lab/release/changes/${changeId}${suffix}`] },
  )
  return {
    fetchSpy,
    router,
    ...render(
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    ),
  }
}

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

describe('DEF-FE-05 / P7-02：历史变更详情只读、孤立批次合并、核实跳转与 404 处理', () => {
  it('提交阶段中文显示计划类型、按 DESIGN.md「状态与进度」显示历史状态、短显 32 位编号且保持严格只读', async () => {
    const { container } = mount('', {
      detail: () =>
        Response.json({
          ...detailFixture,
          plan: { ...detailFixture.plan, state: 'paused' },
        }),
    })

    expect(await screen.findByText(M.planKinds.release)).toBeTruthy()
    expect(screen.getByText(statusOf('change', 'paused').label)).toBeTruthy()
    expect(container.textContent).not.toContain(CHANGE_ID)
    expect(container.textContent).not.toContain(ARTIFACT_ID)
    expect(container.textContent).not.toContain(CONFIG_ID)
    const buttons = Array.from(container.querySelectorAll('button'))
    expect(
      buttons.every((b) => !/(批准|驳回|退回|审批|取消|执行|新建|回滚)/.test(b.textContent ?? '')),
    ).toBe(true)
  })

  it('核实环境、发布编号与权限后展示同环境发布详情链接并保留复制，且状态列宽度足以免裁切结果待确认', async () => {
    const first = mount('batch-1')
    expect(await screen.findByText('app-01')).toBeTruthy()
    expect(screen.getByText(statusOf('release', 'uncertain').label)).toBeTruthy()
    expect(first.container.querySelector('[role="log"]')).toBeNull()
    expect(first.container.textContent).not.toContain(RELEASE_ID)
    expect(first.container.textContent).not.toContain(NODE_ID_1)
    expect(first.container.textContent).not.toContain(TASK_ID_1)

    // 核实通过后提供直达本环境同号发布详情链接，并保留 CopyText
    const jumpLink = screen.getByRole('link', { name: msg.release.changes.detailPage.openRelease })
    expect(jumpLink.getAttribute('href')).toBe(`/console/env/lab/release/releases/${RELEASE_ID}`)
    // 状态列宽度 >= 136px，确保“结果待确认”在双核下不被截断
    const cols = [...first.container.querySelectorAll('colgroup col')].map((c) =>
      parseFloat((c as HTMLElement).style.width || '0'),
    )
    expect(cols.some((w) => w >= 136 && w <= 160)).toBe(true)

    // 点击“查看发布”可真实跳转至同环境同号发布详情路由
    fireEvent.click(jumpLink)
    expect(await screen.findByTestId('release-detail')).toBeTruthy()
    expect(first.router.state.location.pathname).toBe(
      `/console/env/lab/release/releases/${RELEASE_ID}`,
    )

    cleanup()
    const second = mount('batch-2')
    expect(await screen.findByText(M.none)).toBeTruthy()
    expect(second.container.textContent).not.toContain(NODE_ID_3)
    expect(
      screen.queryByRole('link', { name: msg.release.changes.detailPage.openRelease }),
    ).toBeNull()
  })

  it('index=1 孤立旧批在 spec.batches 为空时保留第 2 批原批号、不凭空补第 1 批、明确提示无计划且零请求零跳转', async () => {
    const { fetchSpy } = mount('batch-2', {
      detail: () =>
        Response.json({
          ...detailFixture,
          plan: { ...detailFixture.plan, spec: { ...detailFixture.plan.spec, batches: [] } },
          batches: [{ index: 1, releaseId: RELEASE_ID_2, state: 'succeeded', projectId: 'lab' }],
        }),
    })

    expect(await screen.findByText(M.issueUnplanned)).toBeTruthy()
    // StepTree 保留第 2 批节点，且不凭空补第 1 批节点
    expect(screen.getByRole('link', { name: msg.release.changes.batchLabel(1) })).toBeTruthy()
    expect(screen.queryByRole('link', { name: msg.release.changes.batchLabel(0) })).toBeNull()
    // 不访问未核实发布接口，不提供跳转链接，也不推断“成功”
    const calledPaths = fetchSpy.mock.calls.map(
      ([u]) => new URL(String(u), 'http://localhost').pathname,
    )
    expect(calledPaths.some((p) => p.includes('/releases/'))).toBe(false)
    expect(
      screen.queryByRole('link', { name: msg.release.changes.detailPage.openRelease }),
    ).toBeNull()
    expect(screen.queryByText(statusOf('release', 'succeeded').label)).toBeNull()
  })

  it('混合环境与重复关联按批分别提示并阻断未核实请求，本环境合规批仍可核实并跳转', async () => {
    const mixedDetail = {
      ...detailFixture,
      plan: {
        ...detailFixture.plan,
        spec: { ...detailFixture.plan.spec, batches: [[NODE_ID_1], [NODE_ID_2]] },
      },
      batches: [
        { index: 0, releaseId: RELEASE_ID_2, state: 'failed', projectId: 'other' },
        { index: 1, releaseId: RELEASE_ID, state: 'succeeded', projectId: 'lab' },
      ],
    }
    const first = mount('batch-1', { detail: () => Response.json(mixedDetail) })
    expect(await screen.findByText(M.issueScope)).toBeTruthy()
    expect(first.fetchSpy.mock.calls.some(([u]) => String(u).includes('/releases/'))).toBe(false)
    expect(
      screen.queryByRole('link', { name: msg.release.changes.detailPage.openRelease }),
    ).toBeNull()

    cleanup()
    // 同一混合环境变更单上的本环境合规第 2 批仍可核实并跳转（含只读成员）
    const localBatch2 = mount('batch-2', {
      perms: ['release.release:read'],
      detail: () => Response.json(mixedDetail),
      release: () =>
        Response.json({
          ...releaseFixture,
          nodes: [releaseFixture.nodes[1]],
          events: [],
        }),
    })
    expect(await screen.findByText('app-02')).toBeTruthy()
    expect(
      screen
        .getByRole('link', { name: msg.release.changes.detailPage.openRelease })
        .getAttribute('href'),
    ).toBe(`/console/env/lab/release/releases/${RELEASE_ID}`)
    const roButtons = Array.from(localBatch2.container.querySelectorAll('button'))
    expect(
      roButtons.every(
        (b) => !/(批准|驳回|退回|审批|取消|执行|新建|回滚)/.test(b.textContent ?? ''),
      ),
    ).toBe(true)
    expect(
      localBatch2.fetchSpy.mock.calls.every(([, init]) => {
        const method = (init as RequestInit | undefined)?.method
        return !method || method.toUpperCase() === 'GET'
      }),
    ).toBe(true)

    cleanup()
    // 发布编号无效时明确提示未知且零发布请求零跳转
    const badId = mount('batch-1', {
      detail: () =>
        Response.json({
          ...detailFixture,
          batches: [{ index: 0, releaseId: '../other', state: 'failed', projectId: 'lab' }],
        }),
    })
    expect(await screen.findByText(M.issueUnknown)).toBeTruthy()
    expect(badId.fetchSpy.mock.calls.some(([u]) => String(u).includes('/releases/'))).toBe(false)
    expect(
      screen.queryByRole('link', { name: msg.release.changes.detailPage.openRelease }),
    ).toBeNull()

    cleanup()
    // 同一批重复关联记录明确提示重复，不发发布请求也不跳转
    const dup = mount('batch-1', {
      detail: () =>
        Response.json({
          ...detailFixture,
          batches: [
            { index: 0, releaseId: RELEASE_ID, state: 'failed', projectId: 'lab' },
            { index: 0, releaseId: RELEASE_ID_2, state: 'succeeded', projectId: 'lab' },
          ],
        }),
    })
    expect(await screen.findByText(M.issueDuplicate)).toBeTruthy()
    expect(dup.fetchSpy.mock.calls.some(([u]) => String(u).includes('/releases/'))).toBe(false)
    expect(
      screen.queryByRole('link', { name: msg.release.changes.detailPage.openRelease }),
    ).toBeNull()

    cleanup()
    // 服务端返回异属环境的发布详情时，核验拦截并阻断跳转与节点渲染
    const crossed = mount('batch-1', {
      release: () => Response.json({ ...releaseFixture, projectId: 'other' }),
    })
    expect(await screen.findByText(M.issueScope)).toBeTruthy()
    expect(crossed.container.querySelector('[data-table-frame]')).toBeNull()
    expect(screen.queryByText('app-01')).toBeNull()
    expect(
      screen.queryByRole('link', { name: msg.release.changes.detailPage.openRelease }),
    ).toBeNull()

    cleanup()
    // 关联发布在本环境 404 时，提示未找到并禁止跳转
    mount('batch-1', {
      release: () =>
        Response.json({ error: { code: 'not_found', message: 'not found' } }, { status: 404 }),
    })
    expect(await screen.findByText(M.releaseMissing)).toBeTruthy()
    expect(
      screen.queryByRole('link', { name: msg.release.changes.detailPage.openRelease }),
    ).toBeNull()
  })

  it('详情 404 使用统一 ObjectGone 页面、不泄漏归属信息并可返回变更管理列表', async () => {
    const missingId = '99999999888888887777777766666666'
    const { container, router } = mount('', {
      changeId: missingId,
      detail: () =>
        Response.json(
          { error: { code: 'not_found', message: '记录不存在或超出环境范围' } },
          { status: 404 },
        ),
    })

    expect(
      await screen.findByText(msg.shell.states.objectGone(msg.release.changes.detailPage.gone)),
    ).toBeTruthy()
    expect(container.textContent).not.toContain('超出环境范围')
    expect(container.textContent).not.toContain(missingId)

    const backBtn = screen.getByRole('button', {
      name: msg.shell.states.backToList(msg.release.changes.detailPage.backList),
    })
    fireEvent.click(backBtn)
    expect(await screen.findByTestId('changes-list')).toBeTruthy()
    expect(router.state.location.pathname).toBe('/console/env/lab/release/changes')
  })
})

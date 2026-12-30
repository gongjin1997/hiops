// P5-22 断网恢复重试确认回归：对照后端 RetryFailed 统计计划项，覆盖全取消、混合状态、待核对、计划项不全、生产二次确认一致与保留原参数选项。
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { MemoryRouter, Route, Routes } from '@/lib/router'
import { msg } from '@/i18n'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import type { ProjectSummary } from '@/api/schema'
import { deliveryKeys, type DeliveryProject, type PlanItem } from '../../api'
import { executionPlan, retryConfirmMessage } from '../../util'
import { ProjectDetailPage } from '../ProjectDetailPage'

const DT = msg.delivery.detail
const perms = ['delivery.project:read', 'delivery.project:execute', 'delivery.project:write']

function planItem(seq: number, overrides: Partial<PlanItem> = {}): PlanItem {
  return {
    id: `item-${seq}`,
    projectId: 'p1',
    envId: 'lab',
    seq,
    serviceName: `svc-${seq}`,
    targetKey: `node-${seq}`,
    targetKind: 'host',
    tier: 'M1',
    action: 'install',
    replicas: 1,
    waived: false,
    attemptCount: 1,
    durationMs: 0,
    executionStatus: 'cancelled',
    checkStatus: 'pending',
    toVersionId: 'v1',
    toVersion: '1.0.0',
    ...overrides,
  }
}

function makeSummary(overrides: Partial<ProjectSummary> = {}): ProjectSummary {
  return {
    totalItems: 6,
    executableItems: 6,
    skippedItems: 0,
    succeededItems: 0,
    failedItems: 0,
    cancelledItems: 0,
    runningItems: 0,
    unconfirmedItems: 0,
    waivedItems: 0,
    checksPassed: 0,
    checksFailed: 0,
    checksPending: 6,
    checksUnconfigured: 0,
    checksSkipped: 0,
    checksWaived: 0,
    canAccept: false,
    ...overrides,
  }
}

function makeProject(overrides: Partial<DeliveryProject> = {}): DeliveryProject {
  const defaultItems = [1, 2, 3, 4, 5, 6].map((n) => planItem(n, { executionStatus: 'cancelled' }))
  return {
    id: 'p1',
    envId: 'lab',
    name: '断网恢复验证工程',
    product: 'sample-erp',
    scenario: 'deploy',
    scenarioLabel: '全新部署',
    stageCount: 4,
    stageNumber: 3,
    stageLabel: '部署与调测',
    targetVersionId: 'v1',
    targetVersion: '1.0.0',
    status: 'stopped',
    currentStep: 'deploy_run',
    createdBy: 'tester',
    createdAt: '2026-12-18T01:00:00Z',
    updatedAt: '2026-12-18T01:05:00Z',
    readOnly: false,
    planFrozen: true,
    planDigest: 'digest-1',
    executionRunId: 'run-orig-1',
    paramSnapshotId: 'snap-1',
    allowedActions: ['retry', 'replan'],
    summary: makeSummary({ cancelledItems: 6 }),
    planItems: defaultItems,
    stepTree: ['scene_confirm', 'prepare', 'deploy_run', 'verify', 'accept'].map((key) => ({
      key,
      label: key,
      description: '',
      status: key === 'deploy_run' ? 'failed' : 'done',
      gateSatisfied: true,
    })),
    ...overrides,
  }
}

function mount(data: DeliveryProject, prod = false) {
  const qc = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity, retry: false } } })
  qc.setQueryData(
    envKeys.list,
    prod
      ? [{ id: 'lab', name: '生产环境', class: 'production' }]
      : [{ id: 'lab', name: '测试环境', class: 'testing' }],
  )
  qc.setQueryData(authKeys.navigation('lab'), {
    environmentId: 'lab',
    permissions: perms,
    envPermissions: perms,
    platformPermissions: [],
  })
  qc.setQueryData(deliveryKeys.project('lab', 'p1'), data)
  const posts: { url: string; body: Record<string, unknown> }[] = []
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: string, init?: RequestInit) => {
      const url = new URL(input, 'http://localhost')
      if (init?.method === 'POST') {
        posts.push({
          url: url.pathname,
          body: JSON.parse(String(init.body ?? '{}')) as Record<string, unknown>,
        })
        return Response.json(data)
      }
      return Response.json(data)
    }),
  )
  render(
    <TestShell>
      <QueryClientProvider client={qc}>
        <MemoryRouter initialEntries={['/console/env/lab/delivery/projects/p1/deploy_run']}>
          <Routes>
            <Route
              path="/console/env/:env/delivery/projects/:id/:step?"
              element={<ProjectDetailPage />}
            />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>
    </TestShell>,
  )
  return { posts }
}

beforeEach(() => {
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
  vi.stubGlobal(
    'EventSource',
    class extends EventTarget {
      close() {}
    },
  )
})

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

describe('P5-22 重试确认计划项统计与界面回归', () => {
  it('重试可修改策略，保留上次冻结参数。生产确认和最终请求展示同一组数值', async () => {
    const { posts } = mount(makeProject(), true)
    expect(screen.queryByRole('button', { name: DT.actions.start })).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: DT.actions.retry }))
    const dialog = within(await screen.findByRole('dialog'))
    fireEvent.click(dialog.getByRole('button', { name: DT.strategy }))
    const inputs = dialog.getAllByRole('spinbutton')
    ;['1', '3', '0', '300'].forEach((value, i) =>
      fireEvent.change(inputs[i]!, { target: { value } }),
    )
    fireEvent.click(dialog.getByRole('button', { name: DT.actions.retry }))
    const prod = (await screen.findByText(DT.retryFrozen)).closest<HTMLElement>('[role="dialog"]')!
    expect(within(prod).getByText(DT.dispatchOptions(300, 1, 3, 0))).toBeTruthy()
    fireEvent.change(within(prod).getByRole('textbox'), { target: { value: '生产环境' } })
    fireEvent.click(within(prod).getByRole('button', { name: DT.actions.retry }))
    await waitFor(() =>
      expect(posts).toEqual([
        {
          url: '/api/v1/environments/lab/delivery/projects/p1/actions/retry',
          body: {
            useLatestParams: false,
            batchSize: 1,
            maxConcurrency: 3,
            failureTolerancePercent: 0,
            overallTimeoutSeconds: 300,
            confirmEnvironment: '生产环境',
          },
        },
      ]),
    )
  })

  it('全取消 6 项且 summary.failedItems 为 0 时显示 6 个已取消计划项，并保留默认沿用原参数快照选项', async () => {
    const { posts } = mount(makeProject())
    const summary = screen.getByRole('heading', { name: '断网恢复验证工程' }).parentElement!
    expect(summary.querySelector('[data-tone="warning"] svg')).toBeTruthy()

    fireEvent.click(screen.getByRole('button', { name: DT.actions.retry }))
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByText('将重新执行 6 个计划项（已取消 6 项）。')).toBeTruthy()
    expect(dialog.textContent).not.toContain('0 个失败')

    // 默认不勾选“使用最新现场参数重新生成快照”，保留原参数快照
    const latestBox = within(dialog).getByRole('checkbox', {
      name: DT.retryUseLatestParams,
    }) as HTMLInputElement
    expect(latestBox.checked).toBe(false)
    expect(within(dialog).getByText(DT.retryUseLatestParamsHelp)).toBeTruthy()

    fireEvent.click(within(dialog).getByRole('button', { name: DT.actions.retry }))
    await waitFor(() => expect(posts).toHaveLength(1))
    expect(posts[0]).toEqual({
      url: '/api/v1/environments/lab/delivery/projects/p1/actions/retry',
      body: { useLatestParams: false },
    })

    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    // 勾选最新参数后取消并重新打开应重置为默认沿用原参数，再次勾选提交发送 true
    fireEvent.click(screen.getByRole('button', { name: DT.actions.retry }))
    const dialog2 = await screen.findByRole('dialog')
    const box2 = within(dialog2).getByRole('checkbox', {
      name: DT.retryUseLatestParams,
    }) as HTMLInputElement
    fireEvent.click(box2)
    expect(box2.checked).toBe(true)
    fireEvent.click(within(dialog2).getByRole('button', { name: msg.common.cancel }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())

    fireEvent.click(screen.getByRole('button', { name: DT.actions.retry }))
    const dialog3 = await screen.findByRole('dialog')
    const box3 = within(dialog3).getByRole('checkbox', {
      name: DT.retryUseLatestParams,
    }) as HTMLInputElement
    expect(box3.checked).toBe(false)
    fireEvent.click(box3)
    fireEvent.click(within(dialog3).getByRole('button', { name: DT.actions.retry }))
    await waitFor(() => expect(posts).toHaveLength(2))
    expect(posts[1]!.body).toEqual({ useLatestParams: true })
  })

  it('混合状态排除 skip、check、waived 与非目标状态，且主弹窗与生产二次确认提示完全一致', async () => {
    const mixedItems: PlanItem[] = [
      planItem(1, { serviceName: 'cfg-core', executionStatus: 'failed' }),
      planItem(2, { serviceName: 'order-api', targetKey: 'node-2', executionStatus: 'cancelled' }),
      planItem(3, { serviceName: 'order-api', targetKey: 'node-3', executionStatus: 'cancelled' }),
      planItem(4, { serviceName: 'report-worker', executionStatus: 'pending' }),
      planItem(5, { serviceName: 'auth-svc', executionStatus: 'succeeded' }),
      planItem(6, { serviceName: 'unchanged-svc', action: 'skip', executionStatus: 'failed' }),
      planItem(7, { serviceName: 'check-only', action: 'check', executionStatus: 'failed' }),
      planItem(8, { serviceName: 'waived-svc', waived: true, executionStatus: 'failed' }),
      planItem(9, {
        serviceName: 'old-inst',
        action: 'remove',
        executionStatus: 'pending_manual_confirm',
      }),
    ]
    const proj = makeProject({
      status: 'failed',
      planItems: mixedItems,
      summary: makeSummary({
        totalItems: mixedItems.length,
        executableItems: 7,
        skippedItems: 1,
        succeededItems: 1,
        failedItems: 1,
        cancelledItems: 2,
        waivedItems: 1,
      }),
    })
    const expectedText = '将重新执行 4 个计划项（失败 1 项、已取消 2 项、待执行 1 项）。'
    const { posts } = mount(proj, true)

    fireEvent.click(screen.getByRole('button', { name: DT.actions.retry }))
    const firstModal = await screen.findByRole('dialog')
    expect(within(firstModal).getByText(expectedText)).toBeTruthy()

    fireEvent.click(within(firstModal).getByRole('checkbox', { name: DT.retryUseLatestParams }))
    fireEvent.click(within(firstModal).getByRole('button', { name: DT.actions.retry }))

    const prodConfirm = (await screen.findByText('生产 · 生产环境')).closest<HTMLElement>(
      '[role="dialog"]',
    )!
    expect(within(prodConfirm).getByText(expectedText)).toBeTruthy()
    fireEvent.change(within(prodConfirm).getByRole('textbox'), { target: { value: '生产环境' } })
    fireEvent.click(within(prodConfirm).getByRole('button', { name: DT.actions.retry }))

    await waitFor(() => expect(posts).toHaveLength(1))
    expect(posts[0]!.body).toEqual({ useLatestParams: true, confirmEnvironment: '生产环境' })
  })

  it('明细缺失、跨环境或重复时不能断定只剩人工下线，也不推算重试数量', () => {
    const row = planItem(1, { action: 'remove', executionStatus: 'pending_manual_confirm' })
    const summary = makeSummary({ totalItems: 2, executableItems: 2 })
    const full = makeProject({ planItems: [row, { ...row, id: 'item-2' }], summary })
    expect(executionPlan(full)).toMatchObject({ manualOnly: true, remaining: 2 })
    for (const planItems of [[row], [row, { ...row, id: 'item-2', envId: 'other' }], [row, row]]) {
      const stale = { ...full, planItems }
      expect(executionPlan(stale)).toMatchObject({ manualOnly: false, remaining: undefined })
      expect(retryConfirmMessage(stale)).toBe(DT.retryIncomplete)
    }
  })

  it('存在待核对项时不误导为可重试，计划项不全时不编造数量', async () => {
    // 1. 完整计划项含 unconfirmed / manual_intervention（同时排除已豁免的 unconfirmed）
    const unconfirmedProj = makeProject({
      planItems: [
        planItem(1, { executionStatus: 'unconfirmed' }),
        planItem(2, { executionStatus: 'cancelled' }),
        planItem(3, { executionStatus: 'cancelled' }),
        planItem(4, { executionStatus: 'unconfirmed', waived: true }),
      ],
      summary: makeSummary({
        totalItems: 4,
        executableItems: 4,
        unconfirmedItems: 1,
        cancelledItems: 2,
        waivedItems: 1,
      }),
    })
    expect(retryConfirmMessage(unconfirmedProj)).toBe(
      '存在 1 个待核对计划项，请先完成核对、确认成功或放弃后再重试。',
    )
    expect(retryConfirmMessage(unconfirmedProj)).not.toContain('将重新执行')

    const manualProj = makeProject({
      planItems: [
        planItem(1, { executionStatus: 'manual_intervention' }),
        planItem(2, { executionStatus: 'failed' }),
      ],
      summary: makeSummary({
        totalItems: 2,
        executableItems: 2,
        unconfirmedItems: 1,
        failedItems: 1,
      }),
    })
    expect(retryConfirmMessage(manualProj)).toBe(
      '存在 1 个待核对计划项，请先完成核对、确认成功或放弃后再重试。',
    )

    // 2. 计划项不全（缺失、条数少于 summary.totalItems、含错属项）不编造数量
    const missingItemsProj = makeProject({
      planItems: undefined,
      summary: makeSummary({ totalItems: 6, executableItems: 6, failedItems: 2 }),
    })
    expect(executionPlan(missingItemsProj).retryKnown).toBe(false)
    expect(retryConfirmMessage(missingItemsProj)).toBe(DT.retryIncomplete)
    expect(retryConfirmMessage(missingItemsProj)).not.toMatch(/\d/)

    const partialItemsProj = makeProject({
      planItems: [
        planItem(1, { executionStatus: 'cancelled' }),
        planItem(2, { executionStatus: 'cancelled' }),
      ],
      summary: makeSummary({ totalItems: 6, executableItems: 6, failedItems: 0 }),
    })
    expect(retryConfirmMessage(partialItemsProj)).toBe(DT.retryIncomplete)
    expect(retryConfirmMessage(partialItemsProj)).not.toMatch(/\d/)

    // 数量相同但执行结果已漂移，也不能声称确定了重试范围。
    const staleSummary = makeProject({
      summary: makeSummary({ failedItems: 1, cancelledItems: 5 }),
    })
    expect(retryConfirmMessage(staleSummary)).toBe(DT.retryIncomplete)
    expect(retryConfirmMessage(staleSummary)).not.toMatch(/\d/)

    const foreignItemsProj = makeProject({
      planItems: [planItem(1, { projectId: 'other-project', executionStatus: 'failed' })],
      summary: makeSummary({ totalItems: 1, executableItems: 1, failedItems: 1 }),
    })
    expect(retryConfirmMessage(foreignItemsProj)).toBe(DT.retryIncomplete)

    // 计划项不全但 summary 标明有待核对项：不误导可重试，也不编造数量
    const partialUnconfirmedProj = makeProject({
      planItems: [],
      summary: makeSummary({ totalItems: 6, executableItems: 6, unconfirmedItems: 1 }),
    })
    expect(retryConfirmMessage(partialUnconfirmedProj)).toBe(
      '存在待核对计划项，请先完成核对、确认成功或放弃后再重试。',
    )

    // 3. 完整计划项中确实无任何可重试项
    const emptyRetryableProj = makeProject({
      planItems: [
        planItem(1, { executionStatus: 'succeeded' }),
        planItem(2, { action: 'skip', executionStatus: 'failed' }),
        planItem(3, { waived: true, executionStatus: 'cancelled' }),
      ],
      summary: makeSummary({
        totalItems: 3,
        executableItems: 2,
        skippedItems: 1,
        succeededItems: 1,
        waivedItems: 1,
      }),
    })
    expect(retryConfirmMessage(emptyRetryableProj)).toBe(DT.retryEmpty)

    // 4. 在真实页面与生产二次确认中验证计划项不全文案一致
    mount(partialItemsProj, true)
    fireEvent.click(screen.getByRole('button', { name: DT.actions.retry }))
    const firstModal = await screen.findByRole('dialog')
    expect(within(firstModal).getByText(DT.retryIncomplete)).toBeTruthy()
    fireEvent.click(within(firstModal).getByRole('button', { name: DT.actions.retry }))
    const prodConfirm = (await screen.findByText('生产 · 生产环境')).closest<HTMLElement>(
      '[role="dialog"]',
    )!
    expect(within(prodConfirm).getByText(DT.retryIncomplete)).toBeTruthy()
  })
})

import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { msg } from '@/i18n'
import { TestShell } from '@/testing/shell'
import { Link, MemoryRouter, Route, Routes } from '@/lib/router'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import {
  deliveryKeys,
  type DeliveryProject,
  type PlanItem,
  type PrecheckItem,
  type PrecheckRun,
} from '../api'
import { ProjectDetailPage } from '../pages/ProjectDetailPage'
import { projectPrechecks } from '../util'
import { descValue } from '@/testing/descriptions'

const prefix = '/api/v1/environments/lab'
const checks = prefix + '/site/prechecks'
const detail = prefix + '/delivery/projects/p1'
// D-05：工程页按工程读预检，只查本工程涉及的服务。
const latest = (id: string) =>
  checks + '/latest?versionId=' + encodeURIComponent(id) + '&projectId=p1'
const versionA = 'release-a'
const versionB = 'release-b'
const permissions = ['delivery.project:read', 'delivery.project:execute', 'delivery.project:write']
const error = (status: number, message: string, code = '', details = {}) =>
  Response.json({ error: { message, code, details } }, { status })
const noCheck = () => error(404, '还没有做部署前检查', 'NOT_FOUND')

function planItem(seq: number, versionId: string, options: Partial<PlanItem> = {}): PlanItem {
  return {
    id: 'item-' + seq,
    projectId: 'p1',
    envId: 'lab',
    seq,
    serviceName: 'web',
    targetKey: 'host-' + seq,
    targetKind: 'host',
    tier: 'M2',
    action: 'rollback',
    replicas: 1,
    waived: false,
    attemptCount: 0,
    durationMs: 0,
    executionStatus: 'pending',
    checkStatus: 'pending',
    fromVersion: '1.2',
    toVersionId: versionId,
    toVersion: versionId === versionA ? '1.0' : '1.1',
    ...options,
  }
}
const items = [planItem(1, versionA), planItem(2, versionA), planItem(3, versionB)]
const summary = {
  totalItems: 3,
  executableItems: 3,
  skippedItems: 0,
  succeededItems: 0,
  failedItems: 0,
  cancelledItems: 0,
  runningItems: 0,
  unconfirmedItems: 0,
  waivedItems: 0,
  checksPassed: 0,
  checksFailed: 0,
  checksPending: 3,
  checksUnconfigured: 0,
  checksSkipped: 0,
  checksWaived: 0,
  canAccept: false,
}
function project(options: Partial<DeliveryProject> = {}): DeliveryProject {
  return {
    id: 'p1',
    envId: 'lab',
    name: '示例回滚',
    product: 'demo',
    scenario: 'rollback',
    scenarioLabel: '回滚',
    stageCount: 4,
    stageNumber: 2,
    stageLabel: '回滚前检查',
    status: 'planned',
    targetVersion: '',
    targetVersionId: '',
    currentStep: 'precheck',
    createdBy: 'tester',
    createdAt: '',
    updatedAt: '',
    readOnly: false,
    planFrozen: false,
    planDigest: 'digest',
    summary,
    planItems: items,
    allowedActions: ['plan', 'replan'],
    stepTree: ['scene_confirm', 'precheck', 'deploy_run', 'verify', 'accept'].map((key) => ({
      key,
      label: key,
      description: '',
      status: 'active',
      gateSatisfied: false,
    })),
    ...options,
  }
}

function run(versionId: string, items: PrecheckItem[] = []): PrecheckRun {
  const failedCount = items.filter((item) => item.status === 'failed').length
  return {
    id: 'run-' + versionId,
    envId: 'lab',
    versionId,
    product: 'demo',
    status: failedCount ? 'failed' : 'passed',
    gateSatisfied: !failedCount,
    passedCount: failedCount ? 0 : 1,
    failedCount,
    waivedCount: 0,
    warningCount: items.filter((item) => item.status === 'warning').length,
    createdAt: '2026-12-12T12:00:00Z',
    actor: 'tester',
    items,
  }
}
function failure(category: string, options: Partial<PrecheckItem> = {}): PrecheckItem {
  return {
    id: category,
    runId: 'run-' + versionB,
    category,
    checkName: '检查' + category,
    status: 'failed',
    waivable: true,
    checkedAt: '2026-12-12T12:00:00Z',
    message: '异常' + category,
    ...options,
  }
}

function mount(data: DeliveryProject, step = 'precheck', perms = permissions, prod = false) {
  const client = new QueryClient({
    defaultOptions: { queries: { staleTime: Infinity, retry: false } },
  })
  client.setQueryData(
    envKeys.list,
    prod ? [{ id: 'lab', name: '演示环境', class: 'production' }] : [],
  )
  for (const env of ['lab', 'second'])
    client.setQueryData(authKeys.navigation(env), { permissions: perms })
  client.setQueryData(deliveryKeys.project('lab', 'p1'), data)
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={['/console/env/lab/delivery/projects/p1/' + step]}>
          <Link to="/console/env/lab/delivery/projects/p2/precheck">切工程</Link>
          <Link to="/console/env/second/delivery/projects/p2/precheck">切环境</Link>
          <Routes>
            <Route path="/console/env/:env/delivery/projects/:id" element={<ProjectDetailPage />} />
            <Route
              path="/console/env/:env/delivery/projects/:id/:step"
              element={<ProjectDetailPage />}
            />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>
    </TestShell>,
  )
  return client
}

const button = (name: string) => screen.getByRole('button', { name })
const panel = (name: RegExp) => within(screen.getByRole('region', { name }))
const calls = (method: string) =>
  vi
    .mocked(fetch)
    .mock.calls.filter(([, init]) => init?.method === method)
    .map(([url]) => url)
const errors = vi.fn()
beforeEach(() => {
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
  vi.stubGlobal('fetch', vi.fn())
  vi.stubGlobal(
    'EventSource',
    class extends EventTarget {
      close() {}
    },
  )
  window.addEventListener('error', errors)
  window.addEventListener('unhandledrejection', errors)
})
afterEach(() => {
  cleanup()
  window.removeEventListener('error', errors)
  window.removeEventListener('unhandledrejection', errors)
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
  expect(errors).not.toHaveBeenCalled()
})

describe('工作台按版本检查', () => {
  it.each(['host', 'container', 'database'] as const)(
    '仅主机操作说明端口冲突和机器资源检查的边界 %s',
    async (targetKind) => {
      vi.mocked(fetch).mockImplementation(async () => noCheck())
      mount(project({ planItems: [planItem(1, versionA, { targetKind })] }))
      await screen.findByText('还没有执行部署前检查')
      expect(!!screen.queryByText(/实际端口占用/)).toBe(targetKind === 'host')
      expect(screen.queryByText(/规划中）/)).toBeNull()
    },
  )

  it('按计划顺序、当前工程与环境、有效动作筛选，版本同名也分别检查', () => {
    const selected = projectPrechecks(
      project({
        planItems: [
          planItem(2, versionB, { toVersion: '1.0' }),
          planItem(1, versionA),
          planItem(3, versionB),
          planItem(4, versionA),
          planItem(5, 'other-project', { projectId: 'p2' }),
          planItem(6, 'other-env', { envId: 'second' }),
          planItem(7, 'skip', { action: 'skip' }),
          planItem(8, 'check', { action: 'check' }),
          planItem(9, '', { waived: true }),
          ...['succeeded', 'succeeded_with_warnings', 'skipped'].map((executionStatus, i) =>
            planItem(10 + i, '', { executionStatus }),
          ),
        ],
      }),
    )
    expect(selected).toEqual({
      targets: [
        { versionId: versionA, version: '1.0' },
        { versionId: versionB, version: '1.0' },
      ],
      missing: [],
    })
  })

  it('没过的检查给出去哪里改：规划里的事回到规划步骤，节点带着主机名去节点列表', async () => {
    const failed = run(versionA, [
      failure('params_valid', { message: 'MQ_ADDR 还没有填', waivable: false }),
      failure('node_online', { targetHost: 'host-1' }),
      failure('connectivity_db'),
    ])
    vi.mocked(fetch).mockImplementation(async () => Response.json(failed))
    const planned = project({
      scenario: 'deploy',
      targetVersionId: versionA,
      targetVersion: '1.0',
      planItems: [planItem(1, versionA)],
      stepTree: ['site_plan_params', 'precheck'].map((key) => ({
        key,
        label: key,
        description: '',
        status: 'active',
        gateSatisfied: false,
      })),
    })
    mount(planned, 'precheck', [...permissions, 'node.agent:read'])
    const F = msg.delivery.precheck.fix
    const plan = await screen.findByRole('link', { name: F.plan })
    expect(plan.getAttribute('href')).toBe('/console/env/lab/delivery/projects/p1/site_plan_params')
    expect(screen.getByRole('link', { name: F.node }).getAttribute('href')).toBe(
      '/console/env/lab/assets/nodes?q=host-1',
    )
    expect(screen.queryByRole('link', { name: F.cert })).toBeNull()
  })

  it('生成计划后每一版自动检查一次，来回切步骤不重跑', async () => {
    const planned: string[] = []
    vi.mocked(fetch).mockImplementation(async (url, init) => {
      if (url === checks) {
        const id = JSON.parse(String(init?.body)).versionId
        planned.push(id)
        return Response.json(run(id), { status: 201 })
      }
      if (String(url).includes('/precheck'))
        return planned.some((id) => String(url).includes(id))
          ? Response.json(run(planned.find((id) => String(url).includes(id))!))
          : noCheck()
      return Response.json(project({ updatedAt: 'later' }))
    })
    mount(project(), 'scene_confirm')
    expect(planned).toEqual([])
    fireEvent.click(button('生成计划'))
    await waitFor(() => expect([...planned].sort()).toEqual([versionA, versionB].sort()))
    const passed = () =>
      waitFor(() => expect(screen.getAllByRole('img', { name: /通过 1/ })).toHaveLength(2))
    await passed()
    fireEvent.click(screen.getByRole('link', { name: /^deploy_run/ }))
    fireEvent.click(screen.getByRole('link', { name: /^precheck/ }))
    await passed()
    expect(planned).toHaveLength(2)
  })

  it('仅一版通过时没有启动入口，补查另一版后重读工程，单独重跑第一版', async () => {
    let second = false
    let firstCount = 1
    const data = project()
    data.stepTree![1].gateReason = '回滚版本 1.1（release-b）：尚未执行当前版本的部署前预检'
    vi.mocked(fetch).mockImplementation(async (url, init) => {
      if (url === latest(versionA))
        return Response.json({ ...run(versionA), passedCount: firstCount })
      if (url === latest(versionB)) return second ? Response.json(run(versionB)) : noCheck()
      if (url === checks) {
        const id = JSON.parse(String(init?.body)).versionId
        if (id === versionB) second = true
        if (id === versionA) firstCount++
        return Response.json(run(id), { status: 201 })
      }
      return Response.json(project({ allowedActions: ['start', 'replan'] }))
    })
    mount(data)
    expect(await panel(/1\.0/).findByRole('img', { name: /通过 1/ })).toBeTruthy()
    expect(await panel(/1\.1/).findByText('还没有执行部署前检查')).toBeTruthy()
    expect(calls('GET')).toEqual([latest(versionA), latest(versionB)])
    expect(screen.queryByRole('button', { name: '开始执行' })).toBeNull()
    const reason = data.stepTree![1].gateReason!
    const trigger = button(reason)
    expect(trigger.title).toBe(reason)
    fireEvent.click(trigger)
    const details = await screen.findByRole('dialog')
    expect(details.textContent).toBe(reason)
    fireEvent.keyDown(details, { key: 'Escape' })
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    const check = panel(/1\.1/).getByRole('button', { name: '执行检查' })
    fireEvent.click(check)
    fireEvent.click(check)
    await screen.findByRole('button', { name: '开始执行' })
    await panel(/1\.1/).findByRole('img', { name: /通过 1/ })
    expect(calls('POST')).toEqual([checks])
    expect(calls('GET').slice(2).sort()).toEqual([detail, latest(versionB)].sort())
    expect(screen.queryByText(/尚未执行当前版本/)).toBeNull()
    fireEvent.click(panel(/1\.0/).getByRole('button', { name: '重新检查' }))
    await panel(/1\.0/).findByRole('img', { name: /通过 2/ })
    expect(
      vi
        .mocked(fetch)
        .mock.calls.filter(([url]) => url === checks)
        .map(([, req]) => req?.body),
    ).toEqual([
      JSON.stringify({ versionId: versionB, projectId: 'p1' }),
      JSON.stringify({ versionId: versionA, projectId: 'p1' }),
    ])
    expect(calls('GET').slice(4).sort()).toEqual([detail, latest(versionA)].sort())
  })

  it.each([
    { label: '未调整', batch: '', timeout: '', expected: {} },
    { label: '改批次', batch: '1', timeout: '', expected: { batchSize: 1 } },
    {
      label: '明确覆盖',
      batch: '2',
      timeout: '6600',
      expected: { overallTimeoutSeconds: 6600, batchSize: 2 },
    },
    { label: '清空还原自动计算', batch: '3', timeout: 'clear', expected: { batchSize: 3 } },
  ])('启动超时只提交用户指定的上限，$label', async ({ batch, timeout, expected }) => {
    const data = project({ allowedActions: ['start'], suggestedTimeoutSeconds: 5850 })
    vi.mocked(fetch)
      .mockResolvedValueOnce(Response.json({}))
      .mockResolvedValueOnce(
        Response.json({ ...data, status: 'running', allowedActions: ['stop'] }),
      )
    mount(data, 'deploy_run')
    fireEvent.click(button('开始执行'))
    const dialog = within(await screen.findByRole('dialog'))
    // 执行策略平时收着
    expect(dialog.queryByRole('spinbutton')).toBeNull()
    fireEvent.click(dialog.getByRole('button', { name: msg.delivery.detail.strategy }))
    const [hosts, , , seconds] = dialog.getAllByRole('spinbutton') as HTMLInputElement[]
    expect(seconds.value).toBe('')
    expect(seconds.placeholder).toContain('5850')
    if (batch) {
      fireEvent.change(hosts, { target: { value: batch } })
      expect(seconds.placeholder).not.toContain('5850')
      expect(
        dialog.getByText(/按分批估算。含主机制品传输的计划默认只限制执行步骤，不设总时限/),
      ).toBeTruthy()
    }
    if (timeout) {
      fireEvent.change(seconds, { target: { value: timeout === 'clear' ? '7200' : timeout } })
      if (timeout === 'clear') fireEvent.change(seconds, { target: { value: '' } })
    }
    fireEvent.click(dialog.getByRole('button', { name: '开始执行' }))
    await waitFor(() => expect(calls('POST')).toEqual([detail + '/actions/start']))
    const call = vi.mocked(fetch).mock.calls.find(([, req]) => req?.method === 'POST')!
    expect(JSON.parse(String(call[1]?.body))).toEqual(expected)
  })

  it('全跳过没有空预检，按服务端许可保留原启动路径', async () => {
    const data = project({
      summary: { ...summary, totalItems: 1, executableItems: 0, skippedItems: 1, checksPending: 0 },
      planItems: [planItem(1, '', { action: 'skip', executionStatus: 'skipped' })],
      allowedActions: ['start'],
    })
    vi.mocked(fetch)
      .mockResolvedValueOnce(Response.json({}))
      .mockResolvedValueOnce(
        Response.json({ ...data, status: 'pending_acceptance', allowedActions: ['accept'] }),
      )
    mount(data)
    expect(
      screen
        .queryAllByRole('region')
        .filter((el) => !el.getAttribute('aria-label')?.startsWith('提示消息')),
    ).toEqual([])
    expect(fetch).not.toHaveBeenCalled()
    fireEvent.click(button('开始执行'))
    const confirm = within(await screen.findByRole('dialog'))
    expect(confirm.getByText(/本次没有需要执行的计划项/)).toBeTruthy()
    fireEvent.click(confirm.getByRole('button', { name: '开始执行' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(calls('POST')).toEqual([detail + '/actions/start'])
    expect(calls('GET')).toEqual([detail])
  })

  it('显式回滚仅查询计划中与工程一致的版本，缺少显示名称也只使用编号', async () => {
    const data = project({
      targetVersionId: versionB,
      targetVersion: '1.1',
      planItems: [
        planItem(1, versionB, { toVersion: undefined }),
        planItem(2, versionB),
        planItem(3, versionA, { action: 'skip' }),
      ],
    })
    vi.mocked(fetch).mockResolvedValueOnce(noCheck())
    mount(data)
    await panel(/检查结果/).findByRole('button', { name: '执行检查' })
    expect(calls('GET')).toEqual([latest(versionB)])
  })

  it.each(['', '   ', undefined, 'unexpected'])(
    '即使有显式目标，实际回滚项编号为空或不一致时阻止操作并要求重新规划 %s',
    (toVersionId) => {
      mount(
        project({
          targetVersionId: versionA,
          targetVersion: '1.0',
          planItems: [planItem(1, versionA, { toVersionId })],
          allowedActions: ['start', 'replan', 'retry'],
        }),
      )
      expect(screen.getByRole('alert').textContent).toMatch(/web.*host-1.*版本编号.*重新规划/)
      expect(button('重新规划')).toBeTruthy()
      expect(
        screen.queryByRole('button', { name: /开始执行|重试未完成项|执行检查|重新检查/ }),
      ).toBeNull()
      expect(fetch).not.toHaveBeenCalled()
    },
  )

  it.each(['deploy', 'upgrade', 'scaleOut'])(
    '%s 混版缩容只预检工程目标，卸载脚本保持主机来源',
    async (scenario) => {
      const data = project({
        scenario,
        targetVersionId: 'target-id',
        targetVersion: '2.0',
        planItems: [versionA, versionB].map((id, i) =>
          planItem(i, id, { action: 'remove', fromVersion: '1.' + i, scriptName: 'clean-' + i }),
        ),
      })
      vi.mocked(fetch)
        .mockResolvedValueOnce(noCheck())
        .mockResolvedValueOnce(Response.json(run('target-id')))
        .mockResolvedValueOnce(Response.json(run('target-id')))
        .mockResolvedValueOnce(Response.json(data))
      mount(data)
      fireEvent.click(await screen.findByRole('button', { name: '执行检查' }))
      await screen.findByRole('button', { name: '重新检查' })
      expect(calls('GET')).toEqual([latest('target-id'), latest('target-id'), detail])
      expect(fetch).toHaveBeenCalledWith(
        checks,
        expect.objectContaining({
          method: 'POST',
          body: JSON.stringify({ versionId: 'target-id', projectId: 'p1' }),
        }),
      )
      expect(screen.getByRole('row', { name: /host-0/ }).textContent).toMatch(/1\.0.*clean-0/)
      expect(screen.getByRole('row', { name: /host-1/ }).textContent).toMatch(/1\.1.*clean-1/)
    },
  )
})

describe('限定服务的版本部署', () => {
  it('多服务只汇总数量，查看其他工程的失败记录不能替它豁免', async () => {
    const last = { ...run(versionB, [failure('port')]), projectId: 'p0' }
    vi.mocked(fetch).mockResolvedValueOnce(Response.json(last))
    const selectedServices = ['api', 'web', 'worker']
    mount(
      project({
        scenario: 'deploy',
        scenarioLabel: '版本部署',
        targetVersionId: versionB,
        targetVersion: '1.1',
        selectedServices,
        planItems: selectedServices.map((serviceName, i) =>
          planItem(i + 1, versionB, { action: 'install', serviceName }),
        ),
        precheckPassed: { [versionB]: false },
      }),
      `precheck?versionId=${versionB}&precheckId=${last.id}`,
    )
    expect(await screen.findByText('异常port')).toBeTruthy()
    expect(screen.getByText('已选 3 个服务')).toBeTruthy()
    expect(screen.getByText(/来自同版本的其他工程/)).toBeTruthy()
    expect(screen.queryByRole('button', { name: '豁免' })).toBeNull()
  })

  it.each([
    { passed: false, inspect: false, visible: false },
    { passed: true, inspect: false, visible: true },
    { passed: false, inspect: true, visible: true },
  ])('复用其他工程预检 $passed，按原记录查看 $inspect', async ({ passed, inspect, visible }) => {
    const last = { ...run(versionA), projectId: 'p0' }
    vi.mocked(fetch).mockResolvedValueOnce(Response.json(last))
    mount(
      project({
        scenario: 'deploy',
        scenarioLabel: '版本部署',
        targetVersionId: versionA,
        targetVersion: '1.0',
        selectedServices: ['web'],
        planItems: [planItem(1, versionA, { action: 'install' })],
        precheckPassed: { [versionA]: passed },
      }),
      inspect ? `precheck?versionId=${versionA}&precheckId=${last.id}` : 'precheck',
    )
    expect(
      await screen.findByRole('button', { name: visible ? '重新检查' : '执行检查' }),
    ).toBeTruthy()
    expect(screen.getByText('版本部署')).toBeTruthy()
    expect(screen.getByText('已选 web')).toBeTruthy()
    expect(!!screen.queryByText(/来自同版本的其他工程/)).toBe(visible)
    expect(!!screen.queryByText('上次结果未满足当前执行条件')).toBe(visible && !passed)
    expect(!!screen.queryByRole('img', { name: /通过 1/ })).toBe(visible)
  })
})

describe('预检的独立状态和豁免', () => {
  it('等待第一版时第二版可操作，读取失败保留原因，仅重读失败版本', async () => {
    let failed!: (res: Response) => void
    const pending = new Promise<Response>((resolve) => {
      failed = resolve
    })
    vi.mocked(fetch)
      .mockReturnValueOnce(pending)
      .mockResolvedValueOnce(noCheck())
      .mockResolvedValueOnce(Response.json(run(versionA)))
    mount(project())
    const a = panel(/1\.0/)
    const b = panel(/1\.1/)
    expect((await b.findByRole('button', { name: '执行检查' })).hasAttribute('disabled')).toBe(
      false,
    )
    expect(a.queryByText('还没有执行部署前检查')).toBeNull()
    expect(a.queryByRole('button')).toBeNull()
    failed(error(503, '读取记录暂时不可用'))
    expect(await a.findByText('读取记录暂时不可用')).toBeTruthy()
    expect(a.queryByText('还没有执行部署前检查')).toBeNull()
    fireEvent.click(a.getByRole('button', { name: '重试' }))
    await a.findByRole('button', { name: '重新检查' })
    expect(calls('GET')).toEqual([latest(versionA), latest(versionB), latest(versionA)])
  })

  it('权限不足或已不允许准备时可看结果，不能重查或豁免', async () => {
    vi.mocked(fetch).mockImplementation(async () =>
      Response.json(run(versionB, [failure('port_check')])),
    )
    const data = project({ planItems: [items[2]] })
    const client = mount(data, 'precheck', ['delivery.project:read'])
    await screen.findByText('异常port_check')
    expect(
      screen.queryByRole('button', { name: /豁免|执行检查|重新检查|生成计划|重新规划/ }),
    ).toBeNull()
    await act(async () => {
      client.setQueryData(deliveryKeys.project('lab', 'p1'), { ...data, allowedActions: [] })
      client.setQueryData(authKeys.navigation('lab'), { permissions })
    })
    expect(
      screen.queryByRole('button', { name: /豁免|执行检查|重新检查|生成计划|重新规划/ }),
    ).toBeNull()
  })

  it('预检蜂窝的豁免保留实际结论并单独计数', async () => {
    const records = [
      failure('port_check', { status: 'waived', targetHost: 'waived-host' }),
      failure('node_online', { status: 'passed', targetHost: 'passed-host' }),
    ]
    vi.mocked(fetch)
      .mockResolvedValueOnce(Response.json(run(versionA)))
      .mockResolvedValueOnce(Response.json(run(versionB, records)))
    mount(project())
    const b = panel(/1\.1/)
    fireEvent.click(await b.findByRole('radio', { name: '蜂窝视图' }))
    expect(b.getByRole('gridcell', { name: /waived-host，已豁免/ })).toBeTruthy()
    expect(b.getByRole('button', { name: /^通过\s*1/ })).toBeTruthy()
    expect(b.getByRole('button', { name: /已豁免\s*1/ })).toBeTruthy()
  })

  it('预检点击蜂窝里的成功项，离开仅异常筛选并定位到该记录所在页', async () => {
    const passed = Array.from({ length: 22 }, (_, i) =>
      failure('port_check', {
        id: 'pass-' + i,
        status: 'passed',
        message: '通过记录' + i,
        targetHost: 'probe-' + i,
      }),
    )
    vi.mocked(fetch)
      .mockResolvedValueOnce(Response.json(run(versionA)))
      .mockResolvedValueOnce(Response.json(run(versionB, [failure('port_check'), ...passed])))
    mount(project())
    const b = panel(/1\.1/)
    await b.findByText('异常port_check')
    expect(b.queryByText('通过记录21')).toBeNull()
    fireEvent.click(b.getByRole('radio', { name: '蜂窝视图' }))
    fireEvent.click(b.getByRole('gridcell', { name: /probe-21，/ }))
    const active = (await b.findByText('通过记录21')).closest('tr')
    expect(active?.getAttribute('aria-current')).toBe('true')
    expect(document.activeElement).toBe(active)
    expect(b.queryByText('通过记录0')).toBeNull()
  })

  it('主机制品暂存目录不可写时展示原因和重新检查入口，不给豁免', async () => {
    const data = project()
    const blocked = failure('artifact_stage', {
      waivable: false,
      targetHost: 'erp-02',
      serviceName: 'cfg-core',
      message: '节点程序账号无法写入制品暂存根目录',
    })
    vi.mocked(fetch)
      .mockResolvedValueOnce(Response.json(run(versionA)))
      .mockResolvedValueOnce(Response.json(run(versionB, [blocked])))
    mount(data)
    const b = panel(/1\.1/)
    expect(await b.findByText('制品暂存')).toBeTruthy()
    expect(b.getByText('节点程序账号无法写入制品暂存根目录')).toBeTruthy()
    expect(b.queryByRole('button', { name: '豁免' })).toBeNull()
    expect(b.getByRole('button', { name: '重新检查' })).toBeTruthy()
    expect(panel(/1\.0/).queryByText('制品暂存')).toBeNull()
  })

  it('维护提醒只出现在对应版本，显示目标主机并保留重新检查入口，不要求豁免', async () => {
    const data = project()
    const warning = failure('node_maintenance', {
      waivable: false,
      targetHost: 'erp-02',
      serviceName: 'cfg-core',
      status: 'warning',
      message: '核对维护安排后可以继续',
    })
    vi.mocked(fetch)
      .mockResolvedValueOnce(Response.json(run(versionA)))
      .mockResolvedValueOnce(Response.json(run(versionB, [warning])))
    mount(data)
    const b = panel(/1\.1/)
    expect(await b.findByText(/erp-02正在维护/)).toBeTruthy()
    expect(b.getByText('主机维护')).toBeTruthy()
    expect(b.queryByRole('button', { name: '豁免' })).toBeNull()
    expect(b.getByRole('button', { name: '重新检查' })).toBeTruthy()
    expect(panel(/1\.0/).queryByText(/正在维护/)).toBeNull()
    expect(calls('POST')).toHaveLength(0)
  })

  it('只允许当前检查记录的四类失败项豁免（含节点在线），理由选填，重读对应版本和详情', async () => {
    const failures = [
      failure('port_check'),
      failure('certificate_expiry'),
      failure('connectivity_db'),
      failure('node_online'),
      failure('port_check', { id: 'blocked', waivable: false }),
      failure('port_check', { id: 'stale', runId: 'other-run' }),
      failure('port_check', { id: 'ok', status: 'passed' }),
    ]
    const data = project()
    vi.mocked(fetch)
      .mockResolvedValueOnce(Response.json(run(versionA)))
      .mockResolvedValueOnce(Response.json(run(versionB, failures)))
      .mockResolvedValueOnce(Response.json(run(versionB)))
      .mockResolvedValueOnce(Response.json({ ...run(versionB), waivedCount: 1 }))
      .mockResolvedValueOnce(Response.json(data))
    mount(data)
    const b = panel(/1\.1/)
    expect(await b.findAllByRole('button', { name: '豁免' })).toHaveLength(4)
    expect(b.getAllByText('不能豁免，修好后重新检查')).toHaveLength(1)
    fireEvent.click(b.getAllByRole('button', { name: '豁免' })[0])
    const dialog = within(await screen.findByRole('dialog'))
    expect(dialog.getByText(/目标版本 1\.1/)).toBeTruthy()
    expect(dialog.getByPlaceholderText('可以不填；填了会记进审计日志')).toBeTruthy()
    expect(calls('POST')).toEqual([])
    fireEvent.change(dialog.getByRole('textbox'), { target: { value: '  已人工核对端口  ' } })
    fireEvent.click(dialog.getByRole('button', { name: '豁免' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(calls('POST')).toEqual([checks + '/run-release-b/items/port_check/waive'])
    expect(fetch).toHaveBeenCalledWith(
      checks + '/run-release-b/items/port_check/waive',
      expect.objectContaining({
        body: JSON.stringify({ reason: '已人工核对端口' }),
      }),
    )
    expect(calls('GET')).toEqual([latest(versionA), latest(versionB), latest(versionB), detail])
    expect(b.getByRole('img', { name: /已豁免 1/ })).toBeTruthy()
  })

  it('另一人重查后收起过期豁免弹窗，不借用新记录提交', async () => {
    const first = run(versionB, [failure('port_check')])
    vi.mocked(fetch).mockResolvedValueOnce(Response.json(first))
    const client = mount(project({ planItems: [items[2]] }))
    fireEvent.click(await screen.findByRole('button', { name: '豁免' }))
    await screen.findByRole('dialog')
    client.setQueryData(deliveryKeys.precheck('lab', 'p1', versionB), {
      ...first,
      id: 'new-run',
      items: [failure('port_check', { runId: 'new-run' })],
    })
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(calls('POST')).toEqual([])
  })

  it('同版切工程再切环境，迟到的结果与之前的操作不会进入新页面', async () => {
    let resolve!: (res: Response) => void
    const previous = new Promise<Response>((done) => {
      resolve = done
    })
    const first = run(versionB, [failure('port_check')])
    vi.mocked(fetch)
      .mockResolvedValueOnce(Response.json(first))
      .mockReturnValueOnce(previous)
      .mockResolvedValueOnce(noCheck())
      .mockResolvedValueOnce(Response.json({ ...run(versionB), envId: 'second', passedCount: 8 }))
    const data = project({ planItems: [items[2]] })
    const client = mount(data)
    for (const envId of ['lab', 'second']) {
      client.setQueryData(deliveryKeys.project(envId, 'p2'), {
        ...data,
        id: 'p2',
        envId,
        planItems: [{ ...items[2], projectId: 'p2', envId }],
      })
    }
    fireEvent.click(await screen.findByRole('button', { name: '重新检查' }))
    await waitFor(() => expect(calls('POST')).toHaveLength(1))
    fireEvent.click(screen.getByText('切工程'))
    expect(await screen.findByRole('button', { name: '执行检查' })).toBeTruthy()
    expect(screen.queryByText(/异常port_check/)).toBeNull()
    fireEvent.click(screen.getByText('切环境'))
    await screen.findByRole('img', { name: /通过 8/ })
    await act(async () => {
      resolve(Response.json(first))
      await previous
    })
    const p2 = latest(versionB).replace('projectId=p1', 'projectId=p2')
    expect(calls('GET')).toEqual([latest(versionB), p2, p2.replace('/lab/', '/second/')])
    expect(screen.getByRole('img', { name: /通过 8/ })).toBeTruthy()
    expect(screen.queryByRole('button', { name: '豁免' })).toBeNull()
    expect(calls('POST')).toEqual([checks])
  })

  it('收到不属于该环境或版本的记录时不展示结果或开放豁免', async () => {
    const foreign = run(versionB, [failure('port_check')])
    vi.mocked(fetch)
      .mockResolvedValueOnce(Response.json(foreign))
      .mockResolvedValueOnce(Response.json({ ...foreign, envId: 'other' }))
    mount(project())
    await waitFor(() =>
      expect(screen.getAllByText(/检查记录与当前环境或目标版本不符/)).toHaveLength(2),
    )
    expect(screen.queryByText(/异常port_check/)).toBeNull()
    expect(screen.queryByRole('button', { name: /执行检查|重新检查|豁免/ })).toBeNull()
  })
})

describe('工程命令拒绝与服务端状态', () => {
  it.each([
    { status: 409, action: 'start', name: '开始执行', reason: '计划项已变化，请重新规划' },
    { status: 422, action: 'start', name: '开始执行', reason: '预检结果已超过有效期，请重新预检' },
    { status: 409, action: 'retry', name: '重试未完成项', reason: '现场版本已变更' },
    { status: 422, action: 'retry', name: '重试未完成项', reason: '请先修正超时上限' },
  ])(
    '$action 被拒绝 $status 时显示具体原因、重读详情且无未处理拒绝',
    async ({ status, action, name, reason }) => {
      const details =
        action === 'retry' && status === 422
          ? { fields: [{ field: 'overallTimeoutSeconds', message: reason }] }
          : { violations: [{ gate: 'precheck', target: versionB, message: reason }] }
      vi.mocked(fetch)
        .mockResolvedValueOnce(error(status, '操作被拒绝', 'GATE_UNSATISFIED', details))
        .mockResolvedValueOnce(
          Response.json(project({ name: '已更新工程', allowedActions: ['replan'] })),
        )
      mount(project({ allowedActions: [action] }), 'deploy_run')
      fireEvent.click(button(name))
      fireEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name }))
      await screen.findByText('已更新工程')
      expect((await screen.findByRole('alert')).textContent).toContain(reason)
      expect(screen.queryByRole('button', { name })).toBeNull()
      expect(calls('GET')).toEqual([detail])
      expect(calls('POST')).toEqual([detail + '/actions/' + action])
    },
  )

  it.each([
    { name: '开始执行', action: 'start' },
    { name: '重试未完成项', action: 'retry' },
  ])('$action 带上工程详情的执行版本，重读变化后须重新确认', async ({ name, action }) => {
    const data = project({ allowedActions: [action], executionRevision: 'revision-a' })
    const client = mount(data, 'deploy_run')
    fireEvent.click(button(name))
    await screen.findByRole('dialog')
    client.setQueryData(deliveryKeys.project('lab', 'p1'), {
      ...data,
      executionRevision: 'revision-b',
    })
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    await screen.findByText(/计划或执行结果已更新/)
    expect(calls('POST')).toEqual([])
    vi.mocked(fetch)
      .mockResolvedValueOnce(Response.json({}))
      .mockResolvedValueOnce(
        Response.json({ ...data, status: 'running', allowedActions: ['stop'] }),
      )
    fireEvent.click(button(name))
    fireEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name }))
    await waitFor(() => expect(calls('POST')).toEqual([detail + '/actions/' + action]))
    const call = vi.mocked(fetch).mock.calls.find(([, req]) => req?.method === 'POST')!
    expect(JSON.parse(String(call[1]?.body))).toEqual({
      expectedExecutionRevision: 'revision-b',
      ...(action === 'retry' && { useLatestParams: false }),
    })
  })

  it('生产二次确认期间同一执行重试并失败，旧弹窗失效且不能自动重开', async () => {
    const data = project({
      status: 'failed',
      allowedActions: ['retry'],
      executionRunId: 'same-run',
      executionRevision: 'revision-a',
    })
    const client = mount(data, 'deploy_run', permissions, true)
    const name = '重试未完成项'
    fireEvent.click(button(name))
    fireEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name }))
    await screen.findByText('生产 · 演示环境')
    client.setQueryData(deliveryKeys.project('lab', 'p1'), {
      ...data,
      executionRevision: 'revision-b',
    })
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    client.setQueryData(deliveryKeys.project('lab', 'p1'), data)
    await screen.findByText(/计划或执行结果已更新/)
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(calls('POST')).toEqual([])
  })

  it('生产确认的 422 留在二次确认框，切工程时彻底清除旧操作', async () => {
    const data = project({ allowedActions: ['start'], executionRevision: 'revision-a' })
    vi.mocked(fetch)
      .mockResolvedValueOnce(error(422, '环境名称已变化', 'production_confirm_required'))
      .mockResolvedValueOnce(Response.json({ ...data, name: '已刷新' }))
    const client = mount(data, 'deploy_run', permissions, true)
    client.setQueryData(
      deliveryKeys.project('lab', 'p2'),
      project({ id: 'p2', name: '新工程', planItems: [] }),
    )
    fireEvent.click(button('开始执行'))
    const dialog = within(await screen.findByRole('dialog'))
    fireEvent.click(dialog.getByRole('button', { name: msg.delivery.detail.strategy }))
    const fields = dialog.getAllByRole('spinbutton')
    fireEvent.change(fields[0], { target: { value: '3' } })
    fireEvent.change(fields[2], { target: { value: '0' } })
    fireEvent.click(
      within(await screen.findByRole('dialog')).getByRole('button', { name: '开始执行' }),
    )
    const confirm = within(
      (await screen.findByText('生产 · 演示环境')).closest<HTMLElement>('[role="dialog"]')!,
    )
    expect(confirm.getByText(/整体超时自动估算，每批 3 台，失败容忍比例 0%/)).toBeTruthy()
    expect(confirm.getByRole('button', { name: '开始执行' }).hasAttribute('disabled')).toBe(true)
    fireEvent.change(confirm.getByRole('textbox'), { target: { value: '演示环境' } })
    fireEvent.click(confirm.getByRole('button', { name: '开始执行' }))
    await confirm.findByText('环境名称已变化')
    await screen.findByText('已刷新')
    expect(JSON.parse(String(vi.mocked(fetch).mock.calls[0][1]?.body))).toEqual({
      batchSize: 3,
      failureTolerancePercent: 0,
      expectedExecutionRevision: 'revision-a',
      confirmEnvironment: '演示环境',
    })
    fireEvent.click(screen.getByText('切工程'))
    await screen.findByText('新工程')
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(calls('POST')).toEqual([detail + '/actions/start'])
  })

  it('一版预检过期重查遇到 422，不影响另一版，保留服务端门控原因', async () => {
    const data = project()
    data.precheckPassed = { [versionA]: true, [versionB]: false }
    data.stepTree![1].gateReason = '预检结果已超过有效期，请重新预检'
    const rejected = error(422, '检查未完成', 'VALIDATION_FAILED', {
      violations: [{ message: '本版部署规划已变化' }],
    })
    vi.mocked(fetch)
      .mockResolvedValueOnce(Response.json(run(versionA)))
      .mockResolvedValueOnce(Response.json(run(versionB)))
      .mockResolvedValueOnce(rejected)
      .mockResolvedValueOnce(Response.json(run(versionB)))
      .mockResolvedValueOnce(Response.json(data))
    mount(data)
    expect(screen.getByText(/预检结果已超过有效期/)).toBeTruthy()
    expect(await panel(/1\.1/).findByText('上次结果未满足当前执行条件')).toBeTruthy()
    expect(panel(/1\.0/).queryByText('上次结果未满足当前执行条件')).toBeNull()
    fireEvent.click(await panel(/1\.1/).findByRole('button', { name: '重新检查' }))
    expect((await panel(/1\.1/).findByRole('alert')).textContent).toContain('本版部署规划已变化')
    expect(panel(/1\.0/).queryByRole('alert')).toBeNull()
    expect(calls('GET')).toEqual([latest(versionA), latest(versionB), latest(versionB), detail])
    expect(screen.queryByRole('button', { name: '开始执行' })).toBeNull()
  })

  it('豁免被拒时保留理由，提示真实原因并刷新工程和该版结果', async () => {
    const data = project({ planItems: [items[2]] })
    const failed = run(versionB, [failure('port_check')])
    vi.mocked(fetch)
      .mockResolvedValueOnce(Response.json(failed))
      .mockResolvedValueOnce(error(422, '该项不能豁免'))
      .mockResolvedValueOnce(Response.json(failed))
      .mockResolvedValueOnce(Response.json(data))
    mount(data)
    fireEvent.click(await screen.findByRole('button', { name: '豁免' }))
    const dialog = within(await screen.findByRole('dialog'))
    fireEvent.change(dialog.getByRole('textbox'), { target: { value: '已核对端口' } })
    fireEvent.click(dialog.getByRole('button', { name: '豁免' }))
    expect(await dialog.findByText('该项不能豁免')).toBeTruthy()
    expect(dialog.getByDisplayValue('已核对端口')).toBeTruthy()
    expect(calls('GET')).toEqual([latest(versionB), latest(versionB), detail])
  })

  it('旧目标失效后只显示一次生成计划，不让旧计划启动', () => {
    mount(
      project({ needsReplan: true, allowedActions: ['plan', 'replan', 'start'], planItems: [] }),
    )
    expect(screen.getByText(/部署目标、规格或生效清单已变化/)).toBeTruthy()
    expect(button('生成计划')).toBeTruthy()
    expect(screen.queryByRole('button', { name: /开始执行|重新规划/ })).toBeNull()
  })

  it('生成计划冲突时展示原因并重读详情', async () => {
    vi.mocked(fetch)
      .mockResolvedValueOnce(error(409, '计划已冻结，请重新规划'))
      .mockResolvedValueOnce(
        Response.json(project({ planFrozen: true, planItems: [], allowedActions: ['replan'] })),
      )
    mount(project({ planItems: [], allowedActions: ['plan'] }))
    fireEvent.click(button('生成计划'))
    await screen.findByText('计划已冻结，请重新规划')
    await screen.findByRole('button', { name: '重新规划' })
    expect(calls('GET')).toEqual([detail])
    expect(calls('POST')).toEqual([detail + '/plan'])
  })

  it('纯人工下线仅开放受限确认，父子步骤沿用服务端进行中，409 后关闭过时入口', async () => {
    const manual = planItem(4, versionA, {
      action: 'remove',
      executionStatus: 'pending_manual_confirm',
      allowedActions: ['confirm-removed'],
    })
    const reason = '仍有服务待人工确认下线'
    const data = project({
      scenario: 'upgrade',
      status: 'running',
      currentStep: 'deploy_run',
      planFrozen: true,
      summary: {
        ...summary,
        totalItems: 2,
        executableItems: 1,
        skippedItems: 1,
        checksPending: 1,
        checksSkipped: 1,
        acceptBlocker: reason,
      },
      allowedActions: ['stop'],
      planItems: [planItem(1, '', { action: 'skip', executionStatus: 'skipped' }), manual],
    })
    const child = { ...data.stepTree![2], gateReason: reason }
    data.stepTree = [{ ...child, key: 'execute', label: '执行', children: [child] }]
    vi.mocked(fetch)
      .mockResolvedValueOnce(error(409, '其他操作员已确认下线'))
      .mockResolvedValueOnce(
        Response.json({
          ...data,
          status: 'pending_acceptance',
          allowedActions: ['accept'],
          planItems: [{ ...manual, executionStatus: 'succeeded', allowedActions: [] }],
        }),
      )
    mount(data, 'deploy_run')
    expect(screen.getByRole('link', { name: /执行.*进行中/ })).toBeTruthy()
    expect(screen.getByRole('link', { name: /deploy_run.*进行中/ })).toBeTruthy()
    expect(document.body.textContent).not.toMatch(/失败|重试|待核对/)
    fireEvent.click(screen.getByRole('radio', { name: '蜂窝视图' }))
    expect(document.body.textContent).not.toMatch(/失败|重试|待核对/)
    fireEvent.click(screen.getByRole('radio', { name: '表格视图' }))
    fireEvent.click(button('确认已下线'))
    const dialog = within(await screen.findByRole('dialog'))
    fireEvent.change(dialog.getByRole('textbox'), { target: { value: '已核对该主机' } })
    fireEvent.click(dialog.getByRole('button', { name: '确认已下线' }))
    await screen.findByText('其他操作员已确认下线')
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(screen.queryByRole('button', { name: '确认已下线' })).toBeNull()
    expect(calls('GET')).toEqual([detail])
  })
})

describe('已验收回滚和封存报告', () => {
  const report = {
    id: 'report-id',
    planDigest: 'digest',
    projectId: 'p1',
    envId: 'lab',
    version: '1.0.0',
    snapshot: { version: '1.0.0' },
    reportDigest: 'sealed-digest',
    acceptedBy: 'tester',
    acceptedAt: '2026-12-12T12:00:00Z',
  }
  const sealed = project({
    status: 'accepted',
    readOnly: true,
    acceptanceReportId: report.id,
    allowedActions: [],
    planItems: [planItem(1, versionA, { executionStatus: 'succeeded', checkStatus: 'passed' })],
    stepTree: project().stepTree!.map((step) => ({ ...step, status: 'done', gateSatisfied: true })),
  })
  const reportURL = detail + '/acceptance-report'
  const checkClosed = () => {
    expect(screen.getByRole('link', { name: /precheck.*已完成/ })).toBeTruthy()
    expect(
      screen.queryByRole('button', {
        name: /执行检查|重新检查|重试|重新规划|生成计划|开始执行|^验收$/,
      }),
    ).toBeNull()
    expect(screen.queryByText(/执行检查后|先按部署规划|预检尚未通过/)).toBeNull()
  }

  it('验收成功后关闭确认框并重读，重新打开验收区只用已封存版本，不借用后来台账', async () => {
    const data = project({
      status: 'pending_acceptance',
      allowedActions: ['accept'],
      summary: { ...summary, canAccept: true },
    })
    vi.mocked(fetch).mockImplementation(async (url) =>
      Response.json(url === detail ? sealed : report),
    )
    const client = mount(data, 'accept')
    client.setQueryData(deliveryKeys.inventory('lab', 'demo'), [{ version: '9.9.9' }])
    fireEvent.click(button('验收'))
    fireEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: '验收' }))
    await screen.findByText(report.version)
    expect(screen.queryByRole('dialog')).toBeNull()
    checkClosed()
    expect(calls('POST')).toEqual([detail + '/actions/accept'])
    expect(calls('GET')).toEqual([detail, reportURL])
    cleanup()
    const reloaded = mount(sealed, 'precheck')
    reloaded.setQueryData(deliveryKeys.inventory('lab', 'demo'), [{ version: '9.9.9' }])
    checkClosed()
    fireEvent.click(screen.getByRole('link', { name: /accept/ }))
    await screen.findByText('1.0.0')
    expect(document.body.textContent).not.toContain('9.9.9')
    expect(calls('GET')).toEqual([detail, reportURL, reportURL])
  })

  it.each([
    {
      version: '',
      snapshot: {
        rollbackVersions: [
          { versionId: 'a', version: '1.0.1' },
          { versionId: 'b', version: '1.0.2' },
        ],
      },
      expected: '1.0.1、1.0.2',
    },
    { version: '', snapshot: { version: '1.0.1' }, expected: '1.0.1' },
    { version: '1.0.2', snapshot: undefined, expected: '1.0.2' },
    { version: undefined, snapshot: undefined, expected: '—' },
  ])(
    '历史验收版本显示 $expected，缺失也不从工程或当前台账补猜',
    async ({ version, snapshot, expected }) => {
      vi.mocked(fetch).mockResolvedValueOnce(Response.json({ ...report, version, snapshot }))
      mount({ ...sealed, targetVersion: '2.0' }, 'accept')
      await screen.findByText('验收版本')
      expect(descValue('验收版本')).toBe(expected)
      expect(calls('GET')).toEqual([reportURL])
    },
  )

  it('验收后被服务端标为跳过的步骤保留跳过语义', () => {
    const stepTree = sealed.stepTree!.map((step) =>
      step.key === 'precheck' ? { ...step, status: 'skipped' } : step,
    )
    mount({ ...sealed, stepTree })
    expect(screen.getByRole('link', { name: /precheck.*已跳过/ })).toBeTruthy()
    expect(screen.queryByRole('link', { name: /precheck.*已完成/ })).toBeNull()
    expect(fetch).not.toHaveBeenCalled()
  })

  it('已验收工程切到部署层级和场景确认时不提示重试或查询当前台账', async () => {
    mount(
      {
        ...sealed,
        planItems: [
          ...sealed.planItems!,
          planItem(2, versionB, {
            tier: 'M1',
            executionStatus: 'succeeded',
            checkStatus: 'passed',
          }),
        ],
      },
      'deploy_run',
    )
    fireEvent.click(screen.getAllByRole('link', { name: /^M2 核心/ })[0])
    expect(screen.queryByRole('row', { name: /host-2/ })).toBeNull()
    expect(document.body.textContent).not.toContain('重试')
    fireEvent.click(screen.getByRole('link', { name: /scene_confirm/ }))
    await screen.findByRole('columnheader', { name: '回滚到' })
    expect(screen.getByRole('row', { name: /host-1/ }).textContent).toContain('1.0')
    expect(fetch).not.toHaveBeenCalled()
  })

  it.each([
    { status: 'accepted', readOnly: false },
    { status: 'planned', readOnly: true },
  ])('只读时不伪造步骤结果或显示操作提示 $status', (overrides) => {
    const data = project({
      ...overrides,
      allowedActions: ['start', 'plan', 'retry', 'verify', 'accept', 'replan'],
    })
    data.stepTree![1].gateReason = '预检尚未通过'
    mount(data)
    expect(screen.getByRole('link', { name: /precheck.*进行中/ })).toBeTruthy()
    expect(document.body.textContent).not.toMatch(
      /执行检查|重新检查|重试|预检尚未通过|先按部署规划/,
    )
    expect(screen.queryByRole('button', { name: /重新规划|生成计划|开始执行/ })).toBeNull()
    expect(fetch).not.toHaveBeenCalled()
  })
})

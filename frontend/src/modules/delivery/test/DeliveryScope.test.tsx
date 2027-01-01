import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Route, Routes } from '@/lib/router'

import type { UpdateProjectConfigRequest } from '@/api/schema'
import { TestShell } from '@/testing/shell'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import {
  deliveryKeys,
  generateProjectPlan,
  executeProjectAction,
  type DeliveryProject,
  type PlanItem,
} from '../api'
import { ProjectDetailPage } from '../pages/ProjectDetailPage'
import { selectionMatches } from '../projectScope'
import L from '../planMessages.json'

const services = [
  { name: 'a-view', tier: 'M2', dependsOn: ['z-core'] },
  { name: 'z-core', tier: 'M2', dependsOn: ['root'] },
  { name: 'p-report', tier: 'M3', dependsOn: ['a-view'] },
  { name: 'root', tier: 'M1' },
]
const writes: { method: string; body: UpdateProjectConfigRequest }[] = []
function item(name: string, dep?: string, env = 'lab'): PlanItem {
  return {
    id: name + env,
    envId: env,
    projectId: 'test',
    serviceName: name,
    tier: 'M2',
    seq: 1,
    targetKey: 't',
    targetKind: 'host',
    action: 'deploy',
    replicas: 1,
    executionStatus: 'pending',
    checkStatus: 'pending',
    attemptCount: 0,
    waived: false,
    durationMs: 0,
    dependsOn: dep ? [dep] : [],
  }
}
function mount(
  options: Partial<DeliveryProject> = {},
  mismatch = false,
  reject?: Promise<Response>,
  attention = false,
  inventory: unknown[] = [],
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  const project: DeliveryProject = {
    id: 'test',
    envId: 'lab',
    name: '合成',
    product: 'qa',
    scenario: 'deploy',
    scenarioLabel: '全量',
    stageCount: 2,
    stageNumber: 1,
    stageLabel: '部署规划',
    targetVersionId: 'v',
    targetVersion: '1',
    status: 'draft',
    currentStep: 'site_plan_params',
    planFrozen: false,
    readOnly: false,
    createdBy: 'test',
    createdAt: '',
    updatedAt: '',
    allowedActions: ['plan', 'start'],
    stepTree: ['site_plan_params', 'precheck'].map((key) => ({
      key,
      label: key,
      description: '',
      status: 'active',
      gateSatisfied: true,
    })),
    ...options,
  }
  client.setQueryData(envKeys.list, [])
  const access = {
    environmentId: 'lab',
    permissions: ['delivery.project:read', 'delivery.project:write', 'delivery.project:execute'],
  }
  client.setQueryData(authKeys.navigation('lab'), access)
  client.setQueryData(deliveryKeys.project('lab', 'test'), project)
  client.setQueryData(deliveryKeys.inventory('lab', 'qa'), inventory)
  client.setQueryData(deliveryKeys.version('v'), { id: 'v', services })
  let saved = project
  vi.stubGlobal('fetch', async (path: string, init: RequestInit) => {
    const method = init.method ?? 'GET'
    if (method !== 'GET') {
      const body = JSON.parse(String(init.body))
      if (method === 'POST') expect(path).toMatch(/\/delivery\/projects\/test\/plan$/)
      writes.push({ method, body })
      if (method === 'PATCH' && reject) return reject
      if (method === 'PATCH')
        saved = { ...project, ...body, updatedAt: project.updatedAt ? nextRevision : '' }
      return Response.json(saved)
    }
    if (path.includes('/me/navigation')) return Response.json(access)
    if (path.endsWith('/projects/test')) return Response.json(mismatch ? project : saved)
    return Response.json({ error: { code: 'NOT_FOUND', message: '无结果' } }, { status: 404 })
  })
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <MemoryRouter
          initialEntries={[
            '/console/env/lab/delivery/projects/test/' +
              (attention ? 'deploy_run?item=gone' : project.currentStep),
          ]}
        >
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
  return client
}
const btn = (name: string) => screen.getByRole<HTMLButtonElement>('button', { name })
const click = (name: string) => fireEvent.click(btn(name))
const check = (name: string) => screen.getByRole<HTMLInputElement>('checkbox', { name })
beforeEach(() => {
  writes.length = 0
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

it('生成计划只核对已保存范围的工程版本，重试保留显式零容错与生产确认，每次都有幂等键', async () => {
  const calls: Array<{ path: string; body: unknown; key: string | null }> = []
  vi.stubGlobal('fetch', async (path: string, init: RequestInit) => {
    calls.push({
      path,
      body: JSON.parse(String(init.body)),
      key: new Headers(init.headers).get('Idempotency-Key'),
    })
    return Response.json({})
  })
  await generateProjectPlan('lab', 'p1', { expectedProjectUpdatedAt: firstRevision })
  await generateProjectPlan('lab', 'p1')
  const retry = {
    useLatestParams: false,
    confirmEnvironment: '生产验证区',
    overallTimeoutSeconds: 60,
    maxConcurrency: 1,
    batchSize: 2,
    failureTolerancePercent: 0,
  }
  await executeProjectAction('lab', 'p1', 'retry', retry)
  const base = '/api/v1/environments/lab/delivery/projects/p1'
  expect(calls.map(({ path, body }) => ({ path, body }))).toEqual([
    { path: base + '/plan', body: { expectedProjectUpdatedAt: firstRevision } },
    { path: base + '/plan', body: {} },
    { path: base + '/actions/retry', body: retry },
  ])
  expect(calls.every((c) => c.key)).toBe(true)
  expect(new Set(calls.map((c) => c.key)).size).toBe(3)
})

it.each([{ selectedServices: undefined }, { selectedServices: [] }])(
  '未指定和历史空列表默认全选，解释范围且不主动写入 %j',
  ({ selectedServices }) => {
    mount({ selectedServices })
    expect(document.body.textContent).toContain(L.defaultScope)
    expect(services.every((s) => check(s.name).checked)).toBe(true)
    expect(btn('生成计划').disabled).toBe(false)
    expect(writes).toHaveLength(0)
  },
)

it('明确清空后不保存，不可从场景、预览或重新规划绕过，返回后仍为空', async () => {
  mount()
  click(L.clearAll)
  expect(screen.getByText(L.emptySelection)).toBeTruthy()
  expect(screen.queryByText(/将为 0 个服务/)).toBeNull()
  expect(screen.queryByRole('button', { name: '重新规划' })).toBeNull()
  for (const label of ['生成计划', '保存选择']) {
    expect(btn(label).disabled).toBe(true)
    click(label)
  }
  expect(screen.queryByRole('button', { name: '开始执行' })).toBeNull()
  click('下一步')
  await screen.findByText('计划预览')
  expect(btn('生成计划').disabled).toBe(true)
  click('生成计划')
  click('上一步')
  await screen.findByText(L.emptySelection)
  expect(check('a-view').checked).toBe(false)
  click(L.restore)
  expect(check('a-view').checked).toBe(true)
  expect(writes).toHaveLength(0)
})

it('逐项取消最后一项也不能保存或规划，恢复后保留原部分范围', () => {
  mount({ selectedServices: ['root'] })
  fireEvent.click(check('root'))
  expect(btn('保存选择').disabled && btn('生成计划').disabled).toBe(true)
  click(L.restore)
  expect(check('root').checked && !check('a-view').checked).toBe(true)
  expect(writes).toHaveLength(0)
})

it('部分选择未保存时不能按旧范围生成，保存与回读匹配后允许生成', async () => {
  mount()
  fireEvent.click(check('z-core'))
  expect(btn('生成计划').disabled).toBe(true)
  expect(screen.getByText('a-view 依赖 z-core')).toBeTruthy()
  click('保存选择')
  await waitFor(() => expect(btn('生成计划').disabled).toBe(false))
  expect(writes).toEqual([
    { method: 'PATCH', body: { selectedServices: ['a-view', 'p-report', 'root'] } },
  ])
  click('生成计划')
  await waitFor(() => expect(writes[1]?.method).toBe('POST'))
})

const firstRevision = '2026-12-27T14:00:00.123456Z'
const nextRevision = '2026-12-27T14:00:00.123457Z'

it.each([false, true])(
  '服务范围按当前入口回读，生成计划携带最新版本。待办入口 %s',
  async (attention) => {
    mount({ updatedAt: firstRevision, selectedServices: ['root'] }, false, undefined, attention)
    await screen.findByRole('checkbox', { name: 'z-core' })
    fireEvent.click(check('z-core'))
    click('保存选择')
    await waitFor(() => expect(writes).toHaveLength(1))
    await waitFor(() => expect(btn('生成计划').disabled).toBe(false))
    click('生成计划')
    await waitFor(() => expect(writes).toHaveLength(2))
    expect(writes).toEqual([
      {
        method: 'PATCH',
        body: { selectedServices: ['root', 'z-core'], expectedProjectUpdatedAt: firstRevision },
      },
      { method: 'POST', body: { expectedProjectUpdatedAt: nextRevision } },
    ])
  },
)

it('刷新后保留原草稿并阻止覆盖他人刚保存的范围，重新核对后用新版本', async () => {
  const client = mount({ updatedAt: firstRevision, selectedServices: ['root'] })
  fireEvent.click(check('z-core'))
  act(() => {
    client.setQueryData<DeliveryProject>(
      deliveryKeys.project('lab', 'test'),
      (p) => p && { ...p, updatedAt: nextRevision, selectedServices: ['root', 'z-core', 'a-view'] },
    )
  })
  await screen.findByText('工程已更新，请加载最新范围后重新选择。')
  expect(check('a-view').checked).toBe(false)
  expect(btn('保存选择').disabled && btn('生成计划').disabled).toBe(true)
  click('保存选择')
  expect(writes).toHaveLength(0)
  click('加载最新范围')
  expect(check('a-view').checked).toBe(true)
  fireEvent.click(check('p-report'))
  click('保存选择')
  await waitFor(() => expect(writes[0]?.body.expectedProjectUpdatedAt).toEqual(nextRevision))
})

it('重新规划按打开确认框时的工程版本提交', async () => {
  mount({ updatedAt: firstRevision, planFrozen: true, allowedActions: ['replan'] })
  expect(screen.queryByRole('button', { name: '生成计划' })).toBeNull()
  click('重新规划')
  const modal = await screen.findByRole('dialog')
  fireEvent.click(within(modal).getByRole('button', { name: '重新规划' }))
  await waitFor(() =>
    expect(writes).toEqual([{ method: 'POST', body: { expectedProjectUpdatedAt: firstRevision } }]),
  )
})

const forceBox = () => screen.getByRole<HTMLInputElement>('combobox', { name: '强制重装服务' })

it('补丁升级只从已选服务中指定重装，保存后重新读取，取消后再选不会复活旧重装', async () => {
  const selectedServices = ['z-core', 'root']
  mount({ scenario: 'upgrade', selectedServices })
  fireEvent.keyDown(forceBox(), { key: 'ArrowDown' })
  const service = await screen.findByRole('option', { name: 'z-core' })
  expect(screen.queryByRole('option', { name: 'a-view' })).toBeNull()
  fireEvent.click(service)
  fireEvent.keyDown(forceBox(), { key: 'Escape' })
  expect(btn('生成计划').disabled).toBe(true)
  expect(screen.queryByRole('button', { name: '重新规划' })).toBeNull()
  click('保存选择')
  await waitFor(() => expect(btn('生成计划').disabled).toBe(false))
  expect(writes).toEqual([
    { method: 'PATCH', body: { selectedServices, forceReinstallServices: ['z-core'] } },
  ])
  expect(screen.getByRole('button', { name: /z-core$/ })).toBeTruthy()
  fireEvent.click(check('z-core'))
  fireEvent.click(check('z-core'))
  expect(screen.queryByRole('button', { name: /z-core$/ })).toBeNull()
  click('保存选择')
  await waitFor(() => expect(btn('生成计划').disabled).toBe(false))
  expect(writes[1]).toEqual({
    method: 'PATCH',
    body: { selectedServices: ['root', 'z-core'], forceReinstallServices: [] },
  })
  click('生成计划')
  await waitFor(() => expect(writes[2]).toEqual({ method: 'POST', body: {} }))
})

it('补丁升级清空重装后仍读到旧值，保留草稿并允许恢复', async () => {
  mount({ scenario: 'upgrade', selectedServices: ['root'], forceReinstallServices: ['root'] }, true)
  fireEvent.keyDown(forceBox(), { key: 'Backspace' })
  click('保存选择')
  await screen.findByText(L.mismatch)
  expect(btn('生成计划').disabled).toBe(true)
  expect(writes[0].body.forceReinstallServices).toEqual([])
  expect(screen.queryByRole('button', { name: /root$/ })).toBeNull()
  click(L.restore)
  expect(screen.getByRole('button', { name: /root$/ })).toBeTruthy()
  expect(btn('生成计划').disabled).toBe(false)
})

it.each([{ allowedActions: ['replan'] }])(
  '补丁升级无法改计划时只显示已保存重装范围 %j',
  (overrides) => {
    mount({
      scenario: 'upgrade',
      selectedServices: ['root'],
      forceReinstallServices: ['root'],
      ...overrides,
    })
    expect(forceBox().disabled && check('root').disabled).toBe(true)
    expect(screen.queryByRole('button', { name: /保存选择|生成计划/ })).toBeNull()
    expect(writes).toHaveLength(0)
  },
)

it.each([{ planFrozen: true }, { readOnly: true }])(
  '已冻结或关闭的工程显示计划目标，不回到当前服务清单 %j',
  (state) => {
    mount({
      ...state,
      scenario: 'upgrade',
      planItems: [item('archived-service')],
      allowedActions: [],
    })
    expect(screen.getByText(L.frozenPlan)).toBeTruthy()
    expect(screen.getByText('archived-service')).toBeTruthy()
    expect(screen.queryByRole('combobox', { name: '强制重装服务' })).toBeNull()
    expect(screen.queryByRole('checkbox', { name: 'root' })).toBeNull()
    expect(writes).toHaveLength(0)
  },
)

it('仅补丁升级提供重装选择', () => {
  mount()
  expect(screen.queryByRole('combobox', { name: '强制重装服务' })).toBeNull()
})

it('PATCH 之后回读不一致仍保留选择并阻止计划', async () => {
  mount({}, true)
  fireEvent.click(check('z-core'))
  click('保存选择')
  await screen.findByText(L.mismatch)
  expect(check('z-core').checked).toBe(false)
  expect(btn('生成计划').disabled).toBe(true)
  expect(writes.length).toBe(1)
})

it('只补齐草稿缺少的多层依赖，遇到本产品现网服务停止，保存前不写入', async () => {
  const base = {
    envId: 'lab',
    product: 'qa',
    runningReplicas: 1,
    versionId: 'prev',
    version: '0.9',
  }
  mount({ selectedServices: ['p-report'] }, false, undefined, false, [
    { ...base, serviceName: 'a-view', envId: 'other' },
    { ...base, serviceName: 'a-view', product: 'other' },
    { ...base, serviceName: 'a-view', versionId: '' },
    { ...base, serviceName: 'a-view', runningReplicas: 0 },
    { ...base, serviceName: 'root' },
  ])
  expect(screen.getByText('p-report 依赖 a-view')).toBeTruthy()
  click(L.completeScope)
  expect(check('a-view').checked && check('z-core').checked).toBe(true)
  expect(check('root').checked).toBe(false)
  expect(screen.getByText(L.useExisting)).toBeTruthy()
  expect(screen.queryByText(L.missingTitle)).toBeNull()
  expect(writes).toHaveLength(0)
  click('保存选择')
  await waitFor(() => expect(btn('生成计划').disabled).toBe(false))
  expect(writes).toEqual([
    { method: 'PATCH', body: { selectedServices: ['p-report', 'a-view', 'z-core'] } },
  ])
})

const outside = { serviceName: 'z-core', requiredBy: ['a-view'], inInventory: false }
it('交付计划提示缺失的前置服务，按工程详情的可用操作阻止执行', () => {
  mount({
    currentStep: 'precheck',
    planItems: [item('a-view', 'z-core'), item('z-core', undefined, 'outside')],
    outsideDependencies: [outside],
    allowedActions: ['plan'],
  })
  expect(screen.getByText(L.missingTitle)).toBeTruthy()
  expect(screen.getByText('a-view 依赖 z-core')).toBeTruthy()
  // 前置依赖写在计划行展开后的明细里
  fireEvent.click(screen.getAllByRole('button', { name: /展开计划明细/ })[0])
  expect(screen.getAllByText(L.dependency).length).toBeGreaterThan(0)
  expect(screen.queryByRole('button', { name: '开始执行' })).toBeNull()
  expect(screen.queryByRole('button', { name: '重试未完成项' })).toBeNull()
})

it('部署范围以外的前置服务有现网版本时按服务端结果允许开始', () => {
  mount({
    currentStep: 'precheck',
    planItems: [item('a-view', 'z-core')],
    outsideDependencies: [{ ...outside, inInventory: true }],
  })
  expect(screen.getByText(L.useExisting)).toBeTruthy()
  expect(btn('开始执行')).toBeTruthy()
  expect(screen.queryByText(L.missingTitle)).toBeNull()
})

it('完整前置与跨层顺序不误报，计划数据原样保留', () => {
  const items = [item('a-view', 'z-core'), item('z-core', 'root'), item('root')]
  mount({ currentStep: 'precheck', planItems: items })
  expect(screen.queryByText(L.missingTitle)).toBeNull()
  expect(btn('开始执行')).toBeTruthy()
  expect(selectionMatches(['a', 'b'], ['b', 'a'])).toBe(true)
  expect(selectionMatches(['a', 'b'], ['a', 'a'])).toBe(false)
  expect(selectionMatches([], [])).toBe(false)
})

it('只读计划保留警示，不开放编辑或执行', () => {
  mount({
    currentStep: 'precheck',
    readOnly: true,
    planItems: [item('a-view', 'z-core')],
    outsideDependencies: [outside],
  })
  expect(screen.getByText(L.missingTitle)).toBeTruthy()
  expect(screen.queryByRole('button', { name: '生成计划' })).toBeNull()
  expect(writes).toHaveLength(0)
})

it('保存中及保存被拒后保留草稿，不可用原范围生成', async () => {
  let finish!: (response: Response) => void
  const delayed = new Promise<Response>((done) => {
    finish = done
  })
  mount({}, false, delayed)
  fireEvent.click(check('z-core'))
  click('保存选择')
  await screen.findByText(L.checking)
  expect(btn('生成计划').disabled && check('root').disabled).toBe(true)
  finish(
    Response.json(
      {
        error: {
          message: '保存未通过',
          details: {
            fields: [{ field: 'selectedServices', message: '请核对服务选择' }],
          },
        },
      },
      { status: 422 },
    ),
  )
  await screen.findByText(/请核对服务选择/)
  expect(check('z-core').checked).toBe(false)
  expect(btn('生成计划').disabled).toBe(true)
  expect(screen.queryByRole('button', { name: '重新规划' })).toBeNull()
  click('生成计划')
  expect(writes.length).toBe(1)
})

it.each([
  { saved: ['root'], planned: ['root', 'z-core'] },
  { saved: ['root', 'z-core'], planned: ['root'] },
])('刷新后所选服务和预览不一致时提示并保留重新生成入口 %j', ({ saved, planned }) => {
  mount({
    currentStep: 'precheck',
    selectedServices: saved,
    planDigest: 'old',
    planItems: planned.map((name) => item(name)),
  })
  expect(screen.getByText(L.planChanged)).toBeTruthy()
  expect(btn('生成计划').disabled).toBe(false)
  expect(screen.queryByRole('button', { name: '开始执行' })).toBeNull()
})

it('目录外服务提示行不充当前置，也不改变选中范围', () => {
  mount({
    currentStep: 'precheck',
    planDigest: 'new',
    selectedServices: ['a-view'],
    outsideDependencies: [outside],
    allowedActions: ['plan'],
    planItems: [
      item('a-view', 'z-core'),
      {
        ...item('z-core'),
        action: 'skip',
        targetKind: 'external',
        targetKey: 'service:z-core',
        warning: true,
      },
    ],
  })
  expect(screen.getByText(L.missingTitle)).toBeTruthy()
  expect(screen.queryByText(L.planChanged)).toBeNull()
})

it('独立调测只从当前环境现网台账选服务，同名多实例只选择一次', async () => {
  const data = { envId: 'lab', product: 'qa', serviceName: 'orders' }
  mount(
    {
      scenario: 'dialingTest',
      targetVersionId: undefined,
      targetVersion: undefined,
      currentStep: 'scene_confirm',
      stepTree: ['scene_confirm', 'execute', 'accept'].map((key) => ({
        key,
        label: key,
        description: '',
        status: 'pending',
        gateSatisfied: false,
      })),
    },
    false,
    undefined,
    false,
    [
      { ...data, targetKey: 'app-1' },
      { ...data, targetKey: 'app-2' },
      { ...data, serviceName: 'stock' },
      { ...data, serviceName: 'other', envId: 'outside' },
      { ...data, serviceName: 'hidden', product: 'other' },
    ],
  )
  expect(screen.getAllByRole('checkbox')).toHaveLength(2)
  expect(check('orders').checked).toBe(true)
  expect(screen.queryByRole('button', { name: '保存选择' })).toBeNull()
  fireEvent.click(check('stock'))
  click('保存选择')
  await waitFor(() =>
    expect(writes).toEqual([{ method: 'PATCH', body: { selectedServices: ['orders'] } }]),
  )
  await waitFor(() => expect(btn('生成计划').disabled).toBe(false))
})
it('计划未变化时，预检页只提示开始执行，不重复要求生成计划', () => {
  mount({ currentStep: 'precheck', planItems: [item('root')], planDigest: 'reviewed' })
  expect(btn('开始执行')).toBeTruthy()
  expect(screen.queryByRole('button', { name: '生成计划' })).toBeNull()
})

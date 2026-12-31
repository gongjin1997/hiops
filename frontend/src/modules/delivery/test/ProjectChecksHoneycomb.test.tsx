import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { MemoryRouter, Route, Routes } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import type { DeliveryProject, PlanItem } from '../api'
import { useProjectScope } from '../projectScope'
import { ProjectStepBody } from '../sections/ProjectStepBody'

beforeEach(() => {
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

function item(i: number): PlanItem {
  return {
    id: 'i' + i,
    projectId: 'p',
    envId: 'lab',
    seq: i,
    serviceName: 'svc-' + (i % 20),
    targetKind: 'host',
    targetKey: 'node-' + i,
    action: 'check',
    tier: 'M3',
    replicas: 1,
    executionStatus: 'succeeded',
    checkStatus: 'passed',
    waived: false,
    attemptCount: 0,
    durationMs: 0,
  }
}

function mount(n: number, stepKey = 'verify', changes: Partial<PlanItem>[] = []) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.navigation('lab'), { permissions: ['delivery.project:read'] })
  const items = Array.from({ length: n }, (_, i) => ({ ...item(i), ...changes[i] }))
  const project: DeliveryProject = {
    id: 'p',
    envId: 'lab',
    product: 'demo',
    name: '工程',
    scenario: stepKey === 'execute' ? 'dialingTest' : 'deploy',
    scenarioLabel: '示例',
    targetVersion: '',
    targetVersionId: '',
    stageCount: stepKey === 'execute' ? 3 : 4,
    stageNumber: stepKey === 'execute' ? 2 : 3,
    stageLabel: stepKey === 'execute' ? '服务调测' : '部署与调测',
    status: 'failed',
    currentStep: stepKey,
    createdBy: 'tester',
    createdAt: '',
    updatedAt: '',
    planFrozen: true,
    readOnly: true,
    allowedActions: [],
    planItems: [...items, { ...item(9001), envId: 'other' }, { ...item(9002), projectId: 'other' }],
  }
  function CheckStep() {
    const scope = useProjectScope(project.envId, project.id)
    return (
      <ProjectStepBody
        prechecks={{ targets: [], missing: [] }}
        scope={scope}
        env={project.envId}
        project={project}
        stepKey={stepKey}
        canExec={false}
        canWrite={false}
      />
    )
  }
  vi.stubGlobal(
    'fetch',
    vi.fn(() => Promise.reject(new Error('unexpected request'))),
  )
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <MemoryRouter
          initialEntries={['/console/env/lab/delivery/projects/p/' + stepKey + '?view=hex']}
        >
          <Routes>
            <Route path="/console/env/:env/delivery/projects/:id/:step" element={<CheckStep />} />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>
    </TestShell>,
  )
}

it.each(['verify', 'execute'])('%s 不足 20 项仅显示结果，排除跨环境和跨工程目标', (step) => {
  mount(19, step)
  expect(screen.queryByRole('checkbox')).toBeNull()
  expect(screen.queryByText(/勾选只用于/)).toBeNull()
  expect(screen.queryByRole('radio', { name: '蜂窝视图' })).toBeNull()
  expect(screen.getByText('node-18')).toBeTruthy()
  expect(screen.queryByText('node-9002')).toBeNull()
  expect(screen.queryByText('node-9001')).toBeNull()
})

it('按检查状态着色，跳过、下线、未配置检查、豁免和未知均不计通过', () => {
  mount(20, 'verify', [
    { action: 'skip' },
    { action: 'remove' },
    { checkStatus: 'unconfigured' },
    { waived: true, checkStatus: 'waived' },
    { checkStatus: 'new' },
    { checkStatus: 'warning' },
    { checkStatus: 'failed' },
    { checkStatus: 'running' },
    { action: 'install', executionStatus: 'failed', waived: true, checkStatus: 'failed' },
    { action: 'upgrade', executionStatus: 'failed', waived: true, checkStatus: 'passed' },
    { action: 'upgrade', executionStatus: 'failed', waived: true, checkStatus: 'waived' },
    { waived: true, checkStatus: 'failed' },
    { waived: true, checkStatus: 'passed' },
    { checkStatus: 'pending' },
    { checkStatus: 'skipped' },
  ])
  expect(screen.getAllByRole('gridcell', { name: /未检查/ })).toHaveLength(3)
  expect(screen.getAllByRole('gridcell', { name: /已豁免/ })).toHaveLength(2)
  expect(screen.getByRole('gridcell', { name: /node-2，未配置检查/ })).toBeTruthy()
  expect(screen.getByRole('gridcell', { name: /node-7，检查中/ })).toBeTruthy()
  expect(screen.getByRole('gridcell', { name: /node-13，未调测/ })).toBeTruthy()
  expect(screen.getByRole('gridcell', { name: /node-14，已跳过/ })).toBeTruthy()
  expect(screen.getByRole('gridcell', { name: /node-5，警告/ })).toBeTruthy()
  expect(screen.getByRole('gridcell', { name: /node-6，不通过/ })).toBeTruthy()
  expect(screen.getByRole('gridcell', { name: /node-8，不通过/ })).toBeTruthy()
  expect(screen.getByRole('gridcell', { name: /node-9，通过/ })).toBeTruthy()
  expect(screen.getByRole('gridcell', { name: /node-11，不通过/ })).toBeTruthy()
  expect(screen.getByRole('gridcell', { name: /node-12，通过/ })).toBeTruthy()
  expect(screen.queryByText('执行调测')).toBeNull()
})

it.each(['verify', 'execute'])('%s 的调测条目按服务聚合，保留原目标与表格选中', async (step) => {
  const changes: Partial<PlanItem>[] = []
  changes[20] = {
    checkStatus: 'failed',
    checkDetails: {
      checks: [
        {
          checkIndex: 0,
          execution: 'agent',
          kind: 'process',
          name: '进程样例',
          passed: false,
          latencyMs: 12,
          target: 'not-for-display',
          message: 'not-for-display',
        },
        // @ts-expect-error 模拟接口返回缺失的检查项。
        null,
      ],
    },
  }
  mount(5001, step, changes)
  const first = screen.getByRole('gridcell', { name: /^svc-0、不通过、共 251 条/ })
  expect(first.getAttribute('aria-label')).toContain('不通过 1 条')
  expect(screen.getAllByRole('gridcell')).toHaveLength(20)
  expect(screen.getByText(/勾选只用于.*不改变调测范围/)).toBeTruthy()
  fireEvent.click(first)
  const grid = screen.getByRole('grid')
  fireEvent.keyDown(grid, { key: 'ArrowRight' })
  fireEvent.keyDown(grid, { key: ' ' })
  expect(grid.querySelector('[aria-selected=true]')?.getAttribute('aria-label')).toContain(
    'node-20',
  )
  fireEvent.keyDown(grid, { key: 'Enter' })
  const drawer = within(await screen.findByRole('dialog'))
  expect(drawer.getByText('进程样例')).toBeTruthy()
  expect(drawer.getByText('没有通过：进程样例')).toBeTruthy()
  expect(drawer.getByText('12 ms')).toBeTruthy()
  expect(drawer.queryByText('not-for-display')).toBeNull()
  fireEvent.click(drawer.getByText('关闭'))
  fireEvent.click(screen.getByRole('radio', { name: '表格视图' }))
  await waitFor(() =>
    expect(document.querySelector('tr[data-row-key=i20] [aria-checked=true]')).toBeTruthy(),
  )
  expect(fetch).not.toHaveBeenCalled()
})

it('未配置检查可回看实际状态，只有检查结果可计为通过', async () => {
  mount(20, 'verify', [{ checkStatus: 'unconfigured', toVersionId: 'v-1' }])
  expect(screen.getByText(/勾选只用于/)).toBeTruthy()
  fireEvent.click(screen.getByRole('gridcell', { name: /node-0，未配置检查/ }))
  const drawer = within(await screen.findByRole('dialog'))
  expect(drawer.getByText('未配置检查')).toBeTruthy()
  expect(drawer.queryByText('通过')).toBeNull()
  expect(drawer.getByRole('link', { name: '查看检查项' }).getAttribute('href')).toContain(
    '/lab/delivery/versions/v-1/checks?service=svc-0',
  )
})

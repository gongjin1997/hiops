// P7-01 第 3 条（DEF-P703-02 / DEF-P703-03）回归测试：多修订编排从菜单选定旧修订启动，以及编排审计动作中文映射。
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { formatAuditAction } from '@/lib/audit/format'
import { ConfirmProvider } from '@/kit'
import { WorkflowsPage } from '../pages/WorkflowsPage'

const PERMS = [
  'env.settings:read',
  'release.release:read',
  'release.release:execute',
  'ops.record:read',
  'config.file:read',
  'node.agent:read',
  'flow.workflow:read',
  'flow.workflow:write',
  'flow.workflow:execute',
]

const ART = {
  id: 'art-1',
  name: 'orders-pkg',
  version: '1.0.0',
  filename: 'orders-1.0.0.tar.gz',
  size: 16,
  sha256: 'a'.repeat(64),
  createdBy: 'op',
  createdAt: '2026-12-20T00:00:00Z',
}
const CFG = {
  id: 'cfg-1',
  versionId: 'cfg-v1',
  name: 'orders.conf',
  application: 'orders',
  version: 1,
  content: 'VER=1\n',
}
const NODE = {
  id: 'node-1',
  projectId: 'lab',
  name: 'p703-agent-1',
  address: '192.0.2.51',
  status: 'online',
  disabledAt: null,
}

const TPL_V2 = {
  id: 'tpl-multi',
  name: '多修订演练编排',
  revision: 2,
  createdAt: '2026-12-20T02:00:00Z',
  spec: {
    name: '多修订演练编排',
    steps: [
      {
        key: 'deploy_v2',
        kind: 'deploy',
        after: [],
        release: {
          name: '部署 v2',
          application: 'orders',
          artifactId: ART.id,
          configVersionId: CFG.versionId,
          nodeIds: [NODE.id],
        },
      },
      { key: 'gate_v2', kind: 'checkpoint', after: ['deploy_v2'] },
    ],
  },
}

const TPL_V1 = {
  id: 'tpl-multi',
  name: '多修订演练编排',
  revision: 1,
  createdAt: '2026-12-20T01:00:00Z',
  spec: {
    name: '多修订演练编排',
    steps: [
      {
        key: 'deploy_v1',
        kind: 'deploy',
        after: [],
        release: {
          name: '部署 v1',
          application: 'orders',
          artifactId: ART.id,
          configVersionId: CFG.versionId,
          nodeIds: [NODE.id],
        },
      },
    ],
  },
}

function mountWorkflows(onStart: (body: unknown) => void) {
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: string | URL, init?: RequestInit) => {
      const url = new URL(String(input), 'http://localhost')
      const method = (init?.method ?? 'GET').toUpperCase()
      if (method === 'POST' && url.pathname.endsWith('/workflows/runs')) {
        const body = init?.body ? JSON.parse(String(init.body)) : {}
        onStart(body)
        return Response.json({ id: 'run-started-1' }, { status: 201 })
      }
      if (url.pathname.endsWith('/workflows'))
        return Response.json({ templates: [TPL_V2, TPL_V1], runs: [] })
      if (url.pathname.endsWith('/artifacts')) return Response.json({ items: [ART] })
      if (url.pathname.endsWith('/configs')) return Response.json({ items: [CFG] })
      if (url.pathname.endsWith(`/configs/${CFG.id}/versions`))
        return Response.json({ items: [CFG] })
      if (url.pathname.endsWith('/nodes')) return Response.json({ items: [NODE] })
      return Response.json({ items: [] })
    }),
  )
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.me, {
    user: { id: 'op-1', username: 'p703-op', name: '编排操作员' },
  })
  client.setQueryData(authKeys.navigation('lab'), {
    environmentId: 'lab',
    permissions: PERMS,
    envPermissions: PERMS,
  })
  client.setQueryData(envKeys.list, [
    { id: 'lab', appId: 'app-lab', name: '实施验证', role: 'operate' },
  ])
  const router = createMemoryRouter(
    [
      { path: '/console/env/:env/release/workflows', element: <WorkflowsPage /> },
      { path: '/console/env/:env/release/workflows/runs/:id', element: <div>RUN_DETAIL_OK</div> },
    ],
    { initialEntries: ['/console/env/lab/release/workflows'] },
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
}

beforeEach(() => {
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

describe('P7-01 第 3 条：编排选版启动与审计动作语义', () => {
  it('DEF-P703-02：启动运行时可选历史修订 v1 并按选定修订提交运行', async () => {
    const submitted: unknown[] = []
    mountWorkflows((b) => submitted.push(b))
    expect(await screen.findByText('多修订演练编排')).toBeTruthy()

    fireEvent.click(screen.getByRole('button', { name: '启动运行' }))
    const dialog = within(await screen.findByRole('dialog'))
    const revCombo = dialog.getByRole('combobox', { name: '模板修订' })
    fireEvent.mouseDown(revCombo)
    const v1Opt = await screen.findByText('v1 · 1 步')
    fireEvent.click(v1Opt)
    fireEvent.click(dialog.getByRole('button', { name: '启动运行' }))

    await waitFor(() => expect(submitted).toHaveLength(1))
    expect(submitted[0]).toEqual({ template: 'tpl-multi', revision: 1 })
  })

  it('DEF-P703-02：带参数启动抽屉可切换至历史修订 v1 并按所选修订提交', async () => {
    const submitted: unknown[] = []
    mountWorkflows((b) => submitted.push(b))
    expect(await screen.findByText('多修订演练编排')).toBeTruthy()

    fireEvent.click(screen.getByRole('button', { name: '更多' }))
    fireEvent.click(await screen.findByRole('menuitem', { name: '带参数启动' }))
    const dialog = within(await screen.findByRole('dialog'))
    expect(dialog.getByText(/\(v2\)/)).toBeTruthy()

    const revCombo = dialog.getByRole('combobox', { name: '模板修订' })
    fireEvent.mouseDown(revCombo)
    fireEvent.click(await screen.findByText('v1 · 1 步'))
    await waitFor(() => expect(dialog.getByText(/\(v1\)/)).toBeTruthy())

    fireEvent.click(dialog.getByRole('button', { name: '启动运行' }))
    await waitFor(() => expect(submitted).toHaveLength(1))
    expect(submitted[0]).toEqual({ template: 'tpl-multi', revision: 1 })
  })

  it('DEF-P703-03：环境审计动作字典区分全部编排生命周期与检查点决定', () => {
    expect(formatAuditAction('workflow.version')).toBe('保存编排修订')
    expect(formatAuditAction('workflow.run')).toBe('启动编排运行')
    expect(formatAuditAction('workflow.approve')).toBe('通过编排检查点')
    expect(formatAuditAction('workflow.reject')).toBe('拒绝编排检查点')
    expect(formatAuditAction('workflow.cancel')).toBe('终止编排运行')
    expect(formatAuditAction('workflow.retry')).toBe('重试编排步骤')
    expect(formatAuditAction('workflow.resume')).toBe('续跑编排运行')
    expect(formatAuditAction('workflow.succeeded')).toBe('编排运行成功')
    expect(formatAuditAction('workflow.failed')).toBe('编排运行失败')
    expect(formatAuditAction('workflow.cancelled')).toBe('编排运行已终止')
  })
})

it('编排添加步骤后按 Escape 先问，继续编辑保留步骤，丢弃后再开恢复初始模板', async () => {
  mountWorkflows(vi.fn())
  const open = async () => {
    fireEvent.click(await screen.findByRole('button', { name: '新建编排模板' }))
    return within(await screen.findByRole('dialog'))
  }
  const d = await open()
  fireEvent.click(d.getByRole('button', { name: '添加步骤' }))
  expect(d.getByDisplayValue('step-2')).toBeTruthy()
  fireEvent.keyDown(document, { key: 'Escape', code: 'Escape' })
  fireEvent.click(await screen.findByRole('button', { name: '继续编辑' }))
  await waitFor(() => expect(screen.queryByText('离开此页？')).toBeNull())
  expect(d.getByDisplayValue('step-2')).toBeTruthy()
  fireEvent.click(d.getByRole('button', { name: '取消' }))
  fireEvent.click(await screen.findByRole('button', { name: '离开' }))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  const clean = await open()
  expect(clean.queryByDisplayValue('step-2')).toBeNull()
  fireEvent.click(clean.getByRole('button', { name: '取消' }))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
})

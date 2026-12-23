// W08 回归测试：登记概况里 Go Agent 节点状态统一从 @/lib/status 状态字典取色，并完整翻译全部状态与未知态。
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { msg } from '@/i18n'
import { authKeys } from '@/lib/auth'
import { NodesInspectionSection, NodesSaltSection } from '../NodesSaltInspectSection'
import I from '../inspection.json'
import H from '../../inspection/messages.json'

const INS = msg.assets.nodes.inspection

beforeEach(() => {
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

describe('W08 节点巡检在线状态字典回归', () => {
  it('登记概况的节点状态表按状态字典渲染状态点与译文，未知态不透出英文原码且不产生字典告警', async () => {
    const warn = vi.spyOn(console, 'warn').mockImplementation(() => {})
    const qc = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Infinity } },
    })
    const perms = ['node.agent:read', 'node.inspect:execute']
    qc.setQueryData(authKeys.me, { user: { id: 'u1', subjectType: 'user' } })
    qc.setQueryData(authKeys.navigation('lab'), {
      environmentId: 'lab',
      permissions: perms,
      envPermissions: perms,
    })

    const findings = [
      {
        nodeId: 'n1',
        name: 'node-online',
        address: '192.0.2.1',
        targetEnvironment: 'staging',
        status: 'online',
        detail: '心跳正常',
      },
      {
        nodeId: 'n2',
        name: 'node-offline',
        address: '192.0.2.2',
        targetEnvironment: 'staging',
        status: 'offline',
        detail: '心跳超时',
      },
      {
        nodeId: 'n3',
        name: 'node-disabled',
        address: '192.0.2.3',
        targetEnvironment: 'staging',
        status: 'disabled',
        detail: '节点已停用',
      },
      {
        nodeId: 'n4',
        name: 'node-retired',
        address: '192.0.2.4',
        targetEnvironment: 'staging',
        status: 'retired',
        detail: '节点已退服',
      },
      {
        nodeId: 'n5',
        name: 'node-weird',
        address: '192.0.2.5',
        targetEnvironment: 'staging',
        status: 'unexpected_raw_code',
        detail: '其他状态',
      },
    ]
    const masters = [
      {
        id: 1,
        endpoint: 'https://salt-ok.example.test',
        address: '192.0.2.11',
        status: 'ok',
        running: 'ok',
      },
      {
        id: 2,
        endpoint: 'https://salt-fail.example.test',
        address: '192.0.2.12',
        status: 'fail',
        running: 'fail',
      },
      {
        id: 3,
        endpoint: 'https://salt-new.example.test',
        address: '192.0.2.13',
        status: 'configured',
        running: 'unknown',
      },
      {
        id: 4,
        endpoint: 'https://salt-cfg.example.test',
        address: '192.0.2.14',
        status: 'configured',
        running: '',
      },
    ]

    vi.stubGlobal(
      'fetch',
      vi.fn(async () =>
        Response.json({
          envId: 'lab',
          totalNodes: findings.length,
          onlineNodes: 1,
          saltMasters: masters.length,
          saltBindings: 0,
          managedFiles: 0,
          inspectedAt: '2026-12-18T02:00:00Z',
          nodeFindings: findings,
          masterFindings: masters,
        }),
      ),
    )

    const router = createMemoryRouter([
      { path: '/', element: <NodesInspectionSection env="lab" /> },
    ])
    render(
      <TestShell>
        <QueryClientProvider client={qc}>
          <RouterProvider router={router} />
        </QueryClientProvider>
      </TestShell>,
    )

    // 登记概况在只读抽屉里：先打开抽屉，再显式发起
    fireEvent.click(await screen.findByRole('button', { name: H.overview }))
    const drawer = await screen.findByRole('dialog')
    fireEvent.click(within(drawer).getByRole('button', { name: INS.start }))
    await within(drawer).findByText('node-online')

    const checkRow = (name: string, expectedLabel: string, expectedTone: string) => {
      const row = within(drawer).getByText(name).closest('tr') as HTMLElement
      expect(row).toBeTruthy()
      expect(within(row).getByText(expectedLabel)).toBeTruthy()
      expect(row.querySelector(`[data-tone="${expectedTone}"]`)).toBeTruthy()
    }

    checkRow('node-online', INS.status.online!, 'success')
    checkRow('node-offline', INS.status.offline!, 'error')
    checkRow('node-disabled', INS.status.disabled!, 'neutral')
    checkRow('node-retired', INS.status.retired!, 'neutral')
    checkRow('node-weird', I.unknown, 'neutral')
    checkRow('https://salt-ok.example.test', msg.status.saltMaster.ok, 'success')
    checkRow('https://salt-fail.example.test', msg.status.saltMaster.fail, 'error')
    checkRow('https://salt-new.example.test', msg.status.saltMaster.unknown, 'neutral')
    checkRow('https://salt-cfg.example.test', msg.status.saltMaster.configured, 'neutral')
    expect(document.body.textContent).not.toContain('unexpected_raw_code')

    // 一行已写全名称、地址、部署目标、状态和说明，不再叠一层节点详情抽屉
    expect(screen.getAllByRole('dialog')).toHaveLength(1)
    expect(within(drawer).getByText('心跳超时')).toBeTruthy()

    const statusWarnings = warn.mock.calls.filter((args) => String(args[0]).includes('[status]'))
    expect(statusWarnings).toHaveLength(0)
  })

  it('Salt 主控列表按 saltMaster 状态字典展示 ok/fail/unknown/configured，未知值按中性降级并告警', async () => {
    const warn = vi.spyOn(console, 'warn').mockImplementation(() => {})
    const qc = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Infinity } },
    })
    const perms = ['node.agent:read']
    qc.setQueryData(authKeys.navigation('lab'), {
      environmentId: 'lab',
      permissions: perms,
      envPermissions: perms,
    })
    vi.stubGlobal(
      'fetch',
      vi.fn(async () =>
        Response.json({
          items: [
            {
              id: 1,
              endpoint: 'https://m-ok.example.test',
              address: '192.0.2.21',
              username: 'saltapi',
              status: 'ok',
              running: 'ok',
              updatedAt: '2026-12-18T02:00:00Z',
            },
            {
              id: 2,
              endpoint: 'https://m-fail.example.test',
              address: '192.0.2.22',
              username: 'saltapi',
              status: 'fail',
              running: 'fail',
              updatedAt: '2026-12-18T02:00:00Z',
            },
            {
              id: 3,
              endpoint: 'https://m-new.example.test',
              address: '192.0.2.23',
              username: 'saltapi',
              status: 'configured',
              running: 'unknown',
              updatedAt: '2026-12-18T02:00:00Z',
            },
            {
              id: 4,
              endpoint: 'https://m-raw.example.test',
              address: '192.0.2.24',
              username: 'saltapi',
              status: 'configured',
              running: 'custom_raw_state',
              updatedAt: '2026-12-18T02:00:00Z',
            },
          ],
          total: 4,
        }),
      ),
    )

    const router = createMemoryRouter([
      { path: '/', element: <NodesSaltSection env="lab" section="masters" /> },
    ])
    render(
      <TestShell>
        <QueryClientProvider client={qc}>
          <RouterProvider router={router} />
        </QueryClientProvider>
      </TestShell>,
    )

    await screen.findByText('https://m-ok.example.test')
    const checkRow = (ep: string, label: string, tone: string) => {
      const row = screen.getByText(ep).closest('tr') as HTMLElement
      expect(within(row).getByText(label)).toBeTruthy()
      expect(row.querySelector(`[data-tone="${tone}"]`)).toBeTruthy()
    }
    checkRow('https://m-ok.example.test', '正常', 'success')
    checkRow('https://m-fail.example.test', '异常', 'error')
    checkRow('https://m-new.example.test', '未知', 'neutral')
    checkRow('https://m-raw.example.test', 'custom_raw_state', 'neutral')

    const statusWarnings = warn.mock.calls.filter((args) => String(args[0]).includes('[status]'))
    expect(statusWarnings.length).toBeGreaterThanOrEqual(1)
    expect(
      statusWarnings.every(
        (args) =>
          String(args[0]).includes('status.saltMaster') &&
          String(args[0]).includes('custom_raw_state'),
      ),
    ).toBe(true)
  })
})

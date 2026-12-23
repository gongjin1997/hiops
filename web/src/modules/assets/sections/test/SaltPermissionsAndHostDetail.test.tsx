// P6-09 回归测试：Salt 通道精确按 node.salt:write 门控与失权、受管文件校验与未匹配主机回退、以及主机详情 Salt 通道门控与中性状态点。
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { fieldEl } from '@/testing/field'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'

import { TestShell } from '@/testing/shell'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryRouter, RouterProvider, useParams } from '@/lib/router'
import { msg } from '@/i18n'
import { authKeys } from '@/lib/auth'
import { ConfirmProvider } from '@/kit'
import { HostDetailPage } from '../../pages/HostDetailPage'
import { NodesSaltSection, type SaltSection } from '../NodesSaltInspectSection'
import I from '../inspection.json'

const S = msg.assets.nodes.salt
const CH = msg.assets.hostDetail.channels
const HEX_ASSET_ID = 'a1b2c3d4e5f60718293a4b5c6d7e8f90'

function SaltRoute() {
  const { section } = useParams()
  return <NodesSaltSection env="lab" section={section as SaltSection} />
}

beforeEach(() => {
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

function mountSalt(perms: string[], initialSection: SaltSection = 'masters') {
  const qc = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity }, mutations: { retry: false } },
  })
  qc.setQueryData(authKeys.navigation('lab'), {
    environmentId: 'lab',
    permissions: perms,
    envPermissions: perms,
  })
  const calls: { method: string; path: string; body?: Record<string, unknown> }[] = []

  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: string, init?: RequestInit) => {
      const url = new URL(input, 'http://localhost')
      const method = (init?.method ?? 'GET').toUpperCase()
      const body = init?.body ? JSON.parse(String(init.body)) : undefined
      calls.push({ method, path: url.pathname, body })

      if (url.pathname.endsWith('/salt/masters') && method === 'GET') {
        return Response.json({
          items: [
            {
              id: 101,
              endpoint: 'https://salt-101.invalid:8443',
              address: '192.0.2.101',
              username: 'saltproof',
              status: 'ok',
              running: 'ok',
              updatedAt: '2026-12-20T01:00:00Z',
            },
          ],
          total: 1,
        })
      }
      if (url.pathname.endsWith('/salt/bindings') && method === 'GET') {
        return Response.json({
          items: [
            {
              assetId: 'asset-p609-salt-01',
              hostName: 'p609-salt-01',
              hostIp: '192.0.2.11',
              masterId: 101,
              masterIp: '192.0.2.101',
              minionId: 'minion-p609-01',
              updatedAt: '2026-12-20T01:00:00Z',
            },
          ],
          total: 1,
        })
      }
      if (url.pathname.endsWith('/salt/managed-files') && method === 'GET') {
        return Response.json({
          items: [
            {
              assetId: 'asset-p609-salt-01',
              source: 'salt://file/p609/app.conf',
              destination: '/opt/hiops/files/p609/app.conf',
              sha256: '1'.repeat(64),
              ruleVersion: 'v1',
            },
            {
              assetId: HEX_ASSET_ID,
              source: 'salt://file/p609/orphan.conf',
              destination: '/opt/hiops/files/p609/orphan.conf',
              sha256: '2'.repeat(64),
              ruleVersion: 'v2',
            },
          ],
          total: 2,
        })
      }
      if (url.pathname.endsWith('/salt/managed-files') && method === 'PUT') {
        return Response.json({ ok: true })
      }
      if (url.pathname.endsWith('/hosts') && method === 'GET') {
        return Response.json({
          items: [
            {
              id: 'asset-p609-salt-01',
              hostName: 'p609-salt-01',
              address: '192.0.2.11',
              lifecycleStatus: 'active',
            },
            {
              id: 'other',
              hostName: 'agent-only',
              address: '192.0.2.12',
              lifecycleStatus: 'active',
              goNodeId: 'node-1',
            },
            {
              id: 'retired',
              hostName: 'retired-host',
              address: '192.0.2.13',
              lifecycleStatus: 'retired',
            },
          ],
          total: 3,
        })
      }
      return Response.json({ items: [], total: 0 })
    }),
  )

  const router = createMemoryRouter(
    [{ path: '/console/env/:env/assets/nodes/salt/:section', element: <SaltRoute /> }],
    { initialEntries: [`/console/env/lab/assets/nodes/salt/${initialSection}`] },
  )
  render(
    <TestShell>
      <QueryClientProvider client={qc}>
        <ConfirmProvider>
          <RouterProvider router={router} />
        </ConfirmProvider>
      </QueryClientProvider>
    </TestShell>,
  )
  return { qc, router, calls }
}

describe('P6-09 Salt 通道权限、失权与受管文件校验', () => {
  it('实施级（无 node.salt:write）即使拥有 cmdb.asset:write 和 node.agent:write，三分区均不展示写入与操作列，且不预拉 /hosts', async () => {
    const operatePerms = [
      'node.agent:read',
      'node.agent:write',
      'cmdb.asset:read',
      'cmdb.asset:write',
      'node.inspect:execute',
    ]
    const { calls } = mountSalt(operatePerms, 'masters')

    await screen.findByText('https://salt-101.invalid:8443')
    expect(screen.queryByRole('button', { name: S.masters.add })).toBeNull()
    expect(screen.queryByRole('button', { name: S.masters.remove })).toBeNull()
    expect(screen.queryByText(S.masters.cols.actions)).toBeNull()

    fireEvent.click(screen.getByRole('link', { name: new RegExp(S.sections.bindings) }))
    await screen.findByText('minion-p609-01')
    expect(screen.queryByRole('button', { name: S.bindings.add })).toBeNull()
    expect(screen.queryByRole('button', { name: S.bindings.edit })).toBeNull()
    expect(screen.queryByRole('button', { name: S.bindings.remove })).toBeNull()
    expect(calls.some((c) => c.path.endsWith('/hosts'))).toBe(false)

    fireEvent.click(screen.getByRole('link', { name: new RegExp(S.sections.files) }))
    await screen.findByText('/opt/hiops/files/p609/app.conf')
    expect(screen.queryByRole('button', { name: S.files.add })).toBeNull()
    expect(screen.queryByRole('button', { name: S.files.remove })).toBeNull()
    // 未命中绑定的 32 位十六进制资产编号不直接透出到主机列正文
    expect(screen.getByText(I.unmatchedHost)).toBeTruthy()
    expect(document.body.textContent).not.toContain(HEX_ASSET_ID)
  })

  it('管理级撤销 node.salt:write 后立即关闭新建抽屉并移除写入入口，撤销 node.agent:read 后切为无权状态', async () => {
    const managePerms = ['node.agent:read', 'node.salt:write', 'cmdb.asset:read']
    const { qc } = mountSalt(managePerms, 'masters')

    await screen.findByText('https://salt-101.invalid:8443')
    fireEvent.click(screen.getByRole('button', { name: S.masters.add }))
    await screen.findByRole('dialog')

    // 撤销写权限：抽屉立即关闭，写按钮和操作列消失，但仍可读列表
    act(() => {
      qc.setQueryData(authKeys.navigation('lab'), {
        environmentId: 'lab',
        permissions: ['node.agent:read'],
        envPermissions: ['node.agent:read'],
      })
    })
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(screen.queryByRole('button', { name: S.masters.add })).toBeNull()
    expect(screen.getByText('https://salt-101.invalid:8443')).toBeTruthy()

    // 撤销读权限：列表立即隐藏并展示无权状态
    act(() => {
      qc.setQueryData(authKeys.navigation('lab'), {
        environmentId: 'lab',
        permissions: [],
        envPermissions: [],
      })
    })
    await screen.findByText('没有权限查看')
    expect(screen.queryByText('https://salt-101.invalid:8443')).toBeNull()
  })

  it('确认删除前环境写权失效，即使总权限仍有同名项也不发出删除', async () => {
    const perms = ['node.agent:read', 'node.salt:write']
    const { qc, calls } = mountSalt(perms)
    await screen.findByText('https://salt-101.invalid:8443')
    fireEvent.click(screen.getByRole('button', { name: '更多' }))
    fireEvent.click(await screen.findByText(S.masters.remove))
    const dialog = await screen.findByRole('dialog')
    act(() => {
      qc.setQueryData(authKeys.navigation('lab'), {
        environmentId: 'lab',
        permissions: perms,
        envPermissions: ['node.agent:read'],
      })
    })
    await waitFor(() => expect(screen.queryByRole('button', { name: S.masters.add })).toBeNull())
    fireEvent.click(within(dialog).getByRole('button', { name: S.masters.remove }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(calls.some((c) => c.method === 'DELETE')).toBe(false)
  })

  it('新增归属需要资产查看权，略过退役与 Go 节点，拒绝通配 Minion ID', async () => {
    const perms = ['node.agent:read', 'node.salt:write']
    const { qc, calls } = mountSalt(perms, 'bindings')
    await screen.findByText('minion-p609-01')
    expect(screen.queryByRole('button', { name: S.bindings.add })).toBeNull()
    const grant = [...perms, 'cmdb.asset:read']
    act(() => {
      qc.setQueryData(authKeys.navigation('lab'), {
        environmentId: 'lab',
        permissions: grant,
        envPermissions: grant,
      })
    })
    fireEvent.click(await screen.findByRole('button', { name: S.bindings.add }))
    const drawer = await screen.findByRole('dialog')
    fireEvent.mouseDown(within(drawer).getAllByRole('combobox')[0])
    const host = await screen.findByText('p609-salt-01 (192.0.2.11)')
    expect(screen.queryByText(/agent-only|retired-host/)).toBeNull()
    fireEvent.click(host)
    const minion = fieldEl('minionId')!
    fireEvent.change(minion, { target: { value: 'prod-*' } })
    fireEvent.click(within(drawer).getByRole('button', { name: msg.common.save }))
    await screen.findByText(I.invalidMinion)
    expect(calls.some((c) => c.method === 'PUT')).toBe(false)
    fireEvent.change(minion, { target: { value: 'minion-exact-01' } })
    fireEvent.click(within(drawer).getByRole('button', { name: msg.common.save }))
    await waitFor(() =>
      expect(calls.find((c) => c.method === 'PUT')?.body).toEqual({
        assetId: 'asset-p609-salt-01',
        hostName: 'p609-salt-01',
        hostIp: '192.0.2.11',
        masterId: 101,
        minionId: 'minion-exact-01',
      }),
    )
  })

  it('受管文件新建表单前置校验 salt://file/ 与受管目标路径，合法提交自动转小写 SHA-256', async () => {
    const managePerms = ['node.agent:read', 'node.salt:write', 'cmdb.asset:read']
    const { calls } = mountSalt(managePerms, 'files')

    await screen.findByText('/opt/hiops/files/p609/app.conf')
    fireEvent.click(screen.getByRole('button', { name: S.files.add }))
    const drawer = await screen.findByRole('dialog')

    // 选择已绑定主机
    const selectInput = drawer.querySelector(
      ".ant-select-selector, .ant-select-content, input[role='combobox']",
    ) as HTMLElement
    fireEvent.mouseDown(selectInput)
    const opt = await screen.findByText('p609-salt-01 (minion-p609-01)')
    fireEvent.click(opt)

    const source = fieldEl('source') as HTMLInputElement
    const destination = fieldEl('destination') as HTMLInputElement
    const sha256 = fieldEl('sha256') as HTMLInputElement

    // 负例：缺少 salt://file/ 前缀与路径穿越
    fireEvent.change(source, { target: { value: 'salt://app.conf' } })
    fireEvent.change(destination, { target: { value: '/opt/hiops/files/../etc/passwd' } })
    fireEvent.change(sha256, { target: { value: 'A'.repeat(64) } })
    fireEvent.click(within(drawer).getByRole('button', { name: msg.common.save }))

    await screen.findByText(I.invalidSource)
    expect(screen.getByText(I.invalidManagedPath)).toBeTruthy()
    expect(calls.filter((c) => c.method === 'PUT')).toHaveLength(0)

    // 正例：改为合法路径，提交大写 SHA-256 应自动规范为小写
    fireEvent.change(source, { target: { value: 'salt://file/p609/new.conf' } })
    fireEvent.change(destination, { target: { value: '/opt/hiops/files/p609/new.conf' } })
    fireEvent.click(within(drawer).getByRole('button', { name: msg.common.save }))

    await waitFor(() => expect(calls.filter((c) => c.method === 'PUT')).toHaveLength(1))
    const put = calls.find((c) => c.method === 'PUT')!
    expect(put.body).toEqual({
      assetId: 'asset-p609-salt-01',
      source: 'salt://file/p609/new.conf',
      destination: '/opt/hiops/files/p609/new.conf',
      sha256: 'a'.repeat(64),
    })
  })
})

describe('P6-09 主机详情执行通道权限门控与 Salt 中性状态点', () => {
  function mountHostDetail(perms: string[]) {
    const qc = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Infinity } },
    })
    qc.setQueryData(authKeys.navigation('lab'), {
      environmentId: 'lab',
      permissions: perms,
      envPermissions: perms,
    })
    const paths: string[] = []

    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: string) => {
        const url = new URL(input, 'http://localhost')
        paths.push(url.pathname)
        if (url.pathname.endsWith('/hosts/h1')) {
          return Response.json({
            id: 'h1',
            hostName: 'p609-salt-01',
            address: '192.0.2.11',
            lifecycleStatus: 'active',
            channelType: 'salt',
          })
        }
        if (url.pathname.endsWith('/salt/bindings')) {
          return Response.json({
            items: [
              {
                assetId: 'h1',
                hostName: 'p609-salt-01',
                hostIp: '192.0.2.11',
                masterId: 101,
                masterIp: '192.0.2.101',
                minionId: 'minion-p609-01',
                updatedAt: '2026-12-20T01:00:00Z',
              },
            ],
            total: 1,
          })
        }
        if (url.pathname.endsWith('/nodes')) {
          return Response.json({ items: [], total: 0 })
        }
        return Response.json({ items: [], total: 0 })
      }),
    )

    const router = createMemoryRouter(
      [
        { path: '/console/env/:env/assets/hosts/:id/:section', element: <HostDetailPage /> },
        { path: '/console/env/:env/assets/nodes/inspection', element: <div>INSPECTION_PAGE</div> },
      ],
      { initialEntries: ['/console/env/lab/assets/hosts/h1/overview'] },
    )
    render(
      <TestShell>
        <QueryClientProvider client={qc}>
          <ConfirmProvider>
            <RouterProvider router={router} />
          </ConfirmProvider>
        </QueryClientProvider>
      </TestShell>,
    )
    return { paths, router }
  }

  it('仅 cmdb.asset:read 时不请求 /salt/bindings 和 /nodes，且不显示去巡检入口', async () => {
    const { paths } = mountHostDetail(['cmdb.asset:read'])
    await screen.findByText(CH.salt)
    expect(paths.some((p) => p.endsWith('/salt/bindings') || p.endsWith('/nodes'))).toBe(false)
    expect(screen.queryByRole('button', { name: CH.checkSalt })).toBeNull()
  })

  it('有 node.agent:read 无巡检权时展示中性状态点（非绿色）且隐藏去巡检；补齐巡检权后可进入巡检页', async () => {
    mountHostDetail(['cmdb.asset:read', 'node.agent:read'])
    await screen.findByText('minion-p609-01')
    const saltRow = screen.getByText(CH.salt).closest('tr') as HTMLElement
    expect(within(saltRow).getByText(CH.saltStatus)).toBeTruthy()
    expect(saltRow.querySelector('[data-tone=neutral]')).toBeTruthy()
    expect(saltRow.querySelector('[data-tone=success]')).toBeNull()
    expect(screen.queryByRole('button', { name: CH.checkSalt })).toBeNull()

    cleanup()
    const { router } = mountHostDetail([
      'cmdb.asset:read',
      'node.agent:read',
      'node.inspect:execute',
    ])
    await screen.findByText('minion-p609-01')
    const checkBtn = screen.getByRole('button', { name: CH.checkSalt })
    fireEvent.click(checkBtn)
    await screen.findByText('INSPECTION_PAGE')
    expect(router.state.location.pathname).toBe('/console/env/lab/assets/nodes/inspection')
  })
})

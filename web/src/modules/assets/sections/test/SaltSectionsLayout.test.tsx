// P5-26 回归测试（DEF-P5-26-NODES-SALT-HORIZ-01）：执行节点 › Salt 通道的主控、Minion 归属、受管文件三个分区（D54 改为子页）都用 bare 表格直接铺满右栏，没有 inset 负外边距，也不再多套一层容器。
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen } from '@testing-library/react'

import { TestShell } from '@/testing/shell'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryRouter, RouterProvider, useParams } from '@/lib/router'
import { msg } from '@/i18n'
import { authKeys } from '@/lib/auth'
import { NodesSaltSection, type SaltSection } from '../NodesSaltInspectSection'

const S = msg.assets.nodes.salt

function SaltRoute() {
  const { section } = useParams()
  return <NodesSaltSection env="lab" section={section as SaltSection} />
}

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

describe('P5-26 执行节点 Salt 通道三个分区布局回归', () => {
  it('主控、Minion 归属、受管文件都是右栏里唯一的 bare 表格，无 inset 负外边距；左栏分区导航切换地址', async () => {
    const qc = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Infinity } },
    })
    const perms = [
      'node.agent:read',
      'node.agent:write',
      'node.salt:write',
      'cmdb.asset:read',
      'cmdb.asset:write',
    ]
    qc.setQueryData(authKeys.navigation('lab'), {
      environmentId: 'lab',
      permissions: perms,
      envPermissions: perms,
    })

    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: string) => {
        const url = new URL(input, 'http://localhost')
        if (url.pathname.endsWith('/salt/masters')) {
          return Response.json({
            items: [
              {
                id: 1,
                endpoint: 'https://salt-ok.invalid:8000',
                address: '192.0.2.1',
                username: 'saltapi',
                status: 'ok',
                running: 'ok',
                updatedAt: '2026-12-18T02:00:00Z',
              },
            ],
            total: 1,
          })
        }
        if (url.pathname.endsWith('/salt/bindings')) {
          return Response.json({
            items: [
              {
                assetId: 'a1',
                hostName: 'app-01',
                hostIp: '192.0.2.10',
                masterId: 1,
                masterIp: '192.0.2.1',
                minionId: 'minion-01',
                updatedAt: '2026-12-18T02:00:00Z',
              },
            ],
            total: 1,
          })
        }
        if (url.pathname.endsWith('/salt/managed-files')) {
          return Response.json({
            items: [
              {
                assetId: 'a1',
                source: 'salt://file/app.conf',
                destination: '/opt/hiops/files/app.conf',
                sha256: 'a'.repeat(64),
                ruleVersion: 1,
              },
            ],
            total: 1,
          })
        }
        return Response.json({ items: [], total: 0 })
      }),
    )

    const router = createMemoryRouter(
      [{ path: '/console/env/:env/assets/nodes/salt/:section', element: <SaltRoute /> }],
      { initialEntries: ['/console/env/lab/assets/nodes/salt/masters'] },
    )
    render(
      <TestShell>
        <QueryClientProvider client={qc}>
          <RouterProvider router={router} />
        </QueryClientProvider>
      </TestShell>,
    )

    const assertBareLayout = async (markerText: string) => {
      const marker = await screen.findByText(markerText)
      // 表格直接铺在右栏里：不带边框，也没有为留白或撑高再包一层
      const frame = marker.closest('[data-table-frame]') as HTMLElement
      expect(frame.dataset.tableFrame).toBe('bare')
      expect(document.querySelectorAll('[data-table-frame]')).toHaveLength(1)
      expect(frame.className).toMatch(/(^| )flex-1/)
      expect(frame.closest('[data-split-pane=main]')).toBeTruthy()
    }
    const navLink = (label: string) => screen.getByRole('link', { name: new RegExp(label) })

    // 1. 主控（同时确认 W08 状态字典仍生效）
    await assertBareLayout('https://salt-ok.invalid:8000')
    expect(screen.getByText(msg.status.saltMaster.ok)).toBeTruthy()
    expect(navLink(S.sections.masters).getAttribute('aria-current')).toBe('page')

    // 2. Minion 归属
    fireEvent.click(navLink(S.sections.bindings))
    await assertBareLayout('minion-01')
    expect(router.state.location.pathname).toBe('/console/env/lab/assets/nodes/salt/bindings')

    // 3. 受管文件
    fireEvent.click(navLink(S.sections.files))
    await assertBareLayout('/opt/hiops/files/app.conf')
    expect(router.state.location.pathname).toBe('/console/env/lab/assets/nodes/salt/files')
    expect(screen.queryByRole('tab')).toBeNull()
  })
})

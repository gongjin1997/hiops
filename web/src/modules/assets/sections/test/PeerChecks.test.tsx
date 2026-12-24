import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { MemoryRouter, Route, Routes } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { ConfirmProvider } from '@/kit'
import { colWidths, DRAWER_TABLE_WIDTH } from '@/testing/columns'
import { NodesPage } from '../../pages/NodesPage'
import type { PeerProbePermitItem } from '../../api'

// 执行节点 › 节点间连通（页面设计「执行节点」，P6-09）：许可表、最近结果、授予与撤销、按许可检查并读结果。
const nodes = [
  {
    id: 'src',
    projectId: 'lab',
    name: '源节点',
    address: '10.0.0.1',
    environment: 'z',
    status: 'online',
  },
  {
    id: 'dst-a',
    projectId: 'lab',
    name: '甲节点',
    address: '10.0.0.2',
    environment: 'z',
    status: 'online',
  },
  {
    id: 'dst-b',
    projectId: 'lab',
    name: '乙节点',
    address: '10.0.0.3',
    environment: 'z',
    status: 'offline',
  },
  {
    id: 'off',
    projectId: 'lab',
    name: '停用节点',
    address: '10.0.0.4',
    environment: 'z',
    status: 'offline',
    disabledAt: '2026-01-01T00:00:00Z',
  },
  {
    id: 'bare',
    projectId: 'lab',
    name: '无地址节点',
    address: '',
    environment: 'z',
    status: 'registered',
  },
  {
    id: 'far',
    projectId: 'other',
    name: '别处节点',
    address: '10.9.0.1',
    environment: 'z',
    status: 'online',
  },
]
const permit = (
  target: string,
  name: string,
  address: string,
  port: number,
  extra: Partial<PeerProbePermitItem> = {},
): PeerProbePermitItem => ({
  targetNode: target,
  targetName: name,
  targetAddress: address,
  port,
  createdBy: 'admin',
  createdAt: '2026-12-19T01:00:00Z',
  ...extra,
})
type Call = { method: string; path: string; body: unknown }
let calls: Call[] = []
let permits: PeerProbePermitItem[] = []
let online = true
let probeReads = 0

function mount(write = true, reply?: (c: Call) => Response | undefined) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  const permissions = write ? ['node.agent:read', 'node.agent:write'] : ['node.agent:read']
  client.setQueryData(authKeys.navigation('lab'), {
    environmentId: 'lab',
    permissions,
    envPermissions: permissions,
  })
  vi.stubGlobal('fetch', async (input: string, init: RequestInit = {}) => {
    const path = new URL(input, 'http://localhost').pathname.replace('/api/v1/environments/lab', '')
    const call = {
      method: init.method ?? 'GET',
      path,
      body: init.body ? JSON.parse(String(init.body)) : undefined,
    }
    calls.push(call)
    const handled = reply?.(call)
    if (handled) return handled
    if (path === '/nodes') return Response.json({ items: nodes })
    if (path === '/nodes/src/peer-permits' && call.method === 'GET')
      return Response.json({ sourceNode: 'src', sourceOnline: online, items: permits })
    if (path === '/nodes/src/peer-permits')
      return Response.json({
        sourceNode: 'src',
        enabled: call.method === 'PUT',
        ...(call.body as object),
      })
    throw new Error(call.method + ' ' + path)
  })
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <ConfirmProvider>
          <MemoryRouter initialEntries={['/console/env/lab/assets/nodes']}>
            <Routes>
              <Route path="/console/env/:env/assets/nodes" element={<NodesPage />} />
            </Routes>
          </MemoryRouter>
        </ConfirmProvider>
      </QueryClientProvider>
    </TestShell>,
  )
}

async function openPeer(write = true) {
  const row = (await screen.findByText('源节点')).closest('tr')!
  if (write) {
    fireEvent.click(within(row).getByRole('button', { name: /更多/ }))
    fireEvent.click(await screen.findByRole('menuitem', { name: '节点间连通' }))
  } else fireEvent.click(within(row).getByRole('button', { name: '节点间连通' }))
  const title = await screen.findByText('节点间连通 · 源节点')
  const d = within(title.closest<HTMLElement>('[role="dialog"]')!)
  await d.findByText('乙节点')
  return d
}
const permitRow = (d: ReturnType<typeof within>, text: string) =>
  within(d.getByText(text).closest('tr')!)

beforeEach(() => {
  calls = []
  online = true
  probeReads = 0
  permits = [
    permit('dst-a', '甲节点', '10.0.0.2', 443, {
      lastProbeId: 'old',
      lastStatus: 'reachable',
      lastCheckedAt: '2026-12-19T02:00:00Z',
    }),
    permit('dst-b', '乙节点', '10.0.0.3', 22),
  ]
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

it('只读成员看得到许可和最近结果，没有检查、撤销和授予', async () => {
  mount(false)
  const d = await openPeer(false)
  expect(permitRow(d, '甲节点').getByText('可达')).toBeTruthy()
  expect(permitRow(d, '乙节点').getByText('未检查')).toBeTruthy()
  expect(d.queryByRole('button', { name: '检查' })).toBeNull()
  expect(d.queryByText('授予许可')).toBeNull()
  expect(calls.filter((c) => c.method !== 'GET')).toEqual([])
})

it('许可表的全部列放得进 720 宽的抽屉，检查时间和授予时间在展开行里', async () => {
  mount(true)
  const d = await openPeer(true)
  const dialog = d.getByText('甲节点').closest<HTMLElement>('[role="dialog"]')!
  expect(d.getAllByRole('columnheader').map((h) => h.textContent)).toEqual([
    '展开',
    '目标节点',
    '端口',
    '最近结果',
    '操作',
  ])
  expect(colWidths(dialog).reduce((a, b) => a + b, 0)).toBeLessThanOrEqual(DRAWER_TABLE_WIDTH)
  expect(d.queryByText('检查时间')).toBeNull()
  const expand = permitRow(d, '甲节点').getByRole('button', { name: '展开许可详情 · 甲节点:443' })
  fireEvent.click(expand)
  expect(await d.findByText('检查时间')).toBeTruthy()
  expect(d.getByText('授予时间')).toBeTruthy()
  expect(expand.getAttribute('aria-expanded')).toBe('true')
})

it('按许可发起检查，按探测编号读到结果后刷新许可表', async () => {
  mount(true, (c) => {
    if (c.method === 'POST' && c.path === '/nodes/src/peer-probes')
      return Response.json(
        { id: 'p1', sourceNode: 'src', targetNode: 'dst-b', port: 22, status: 'queued' },
        { status: 202 },
      )
    if (c.path === '/peer-probes/p1') {
      probeReads += 1
      const status = probeReads === 1 ? 'queued' : 'unreachable'
      if (status === 'unreachable')
        permits = [
          permits[0],
          {
            ...permits[1],
            lastProbeId: 'p1',
            lastStatus: 'unreachable',
            lastCheckedAt: '2026-12-19T03:00:00Z',
          },
        ]
      return Response.json({ id: 'p1', sourceNode: 'src', targetNode: 'dst-b', port: 22, status })
    }
  })
  const d = await openPeer()
  fireEvent.click(permitRow(d, '乙节点').getByRole('button', { name: '检查' }))
  expect(await permitRow(d, '乙节点').findByText('等待节点领取')).toBeTruthy()
  expect(calls.find((c) => c.method === 'POST')?.body).toEqual({ targetNode: 'dst-b', port: 22 })
  expect(await permitRow(d, '乙节点').findByText('不可达', {}, { timeout: 4000 })).toBeTruthy()
  await waitFor(() =>
    expect(
      calls.filter((c) => c.method === 'GET' && c.path === '/nodes/src/peer-permits').length,
    ).toBeGreaterThan(1),
  )
  expect(probeReads).toBe(2)
})

it('授予许可：目标只列同环境其他可用节点，提交端口；撤销要先确认', async () => {
  mount()
  const d = await openPeer()
  fireEvent.mouseDown(d.getByRole('combobox'))
  const listbox = await screen.findByRole('listbox')
  const options = [...document.querySelectorAll("[role='option']")].map((o) => o.textContent)
  expect(options).toEqual(['甲节点 · 10.0.0.2', '乙节点 · 10.0.0.3'])
  expect(listbox).toBeTruthy()
  fireEvent.click(screen.getByText('甲节点 · 10.0.0.2', { selector: "[role='option'] *" }))
  fireEvent.change(d.getByRole('spinbutton'), { target: { value: '8080' } })
  fireEvent.click(d.getByRole('button', { name: '授予许可' }))
  await waitFor(() =>
    expect(calls.find((c) => c.method === 'PUT')?.body).toEqual({
      targetNode: 'dst-a',
      port: 8080,
    }),
  )

  fireEvent.click(permitRow(d, '甲节点').getByRole('button', { name: /更多/ }))
  fireEvent.click(await screen.findByRole('menuitem', { name: '撤销许可' }))
  const ask = within(
    (await screen.findByText('撤销到 甲节点:443 的许可？')).closest<HTMLElement>(
      '[role="dialog"]',
    )!,
  )
  expect(calls.some((c) => c.method === 'DELETE')).toBe(false)
  fireEvent.click(ask.getByRole('button', { name: '撤销许可' }))
  await waitFor(() =>
    expect(calls.find((c) => c.method === 'DELETE')?.body).toEqual({
      targetNode: 'dst-a',
      port: 443,
    }),
  )
})

it('源节点不在线时提示；服务端拒绝检查时显示原因，不改结果', async () => {
  online = false
  mount(true, (c) =>
    c.method === 'POST'
      ? Response.json(
          { error: { message: '源节点不在线或没有可用地址，不能发起检查' } },
          { status: 409 },
        )
      : undefined,
  )
  const d = await openPeer()
  expect(await d.findByText(/这台节点不在线/)).toBeTruthy()
  fireEvent.click(permitRow(d, '乙节点').getByRole('button', { name: '检查' }))
  expect(await screen.findByText('源节点不在线或没有可用地址，不能发起检查')).toBeTruthy()
  expect(permitRow(d, '乙节点').getByText('未检查')).toBeTruthy()
})

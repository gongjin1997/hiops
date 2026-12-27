import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { setUnauthenticatedHandler } from '@/lib/request/client'
import { Component } from '../../routes'
import I from '../registry.json'
import L from '../messages.json'

const grants = ['node.agent:read', 'node.inspect:execute', 'cmdb.asset:read']
const nav = (envPermissions = grants) => ({
  environmentId: 'a',
  permissions: envPermissions,
  envPermissions,
})
const hosts = Array.from({ length: 33 }, (_, i) => ({
  assetId: 'host-' + i,
  hostName: 'test-' + i,
  hostIp: '192.0.2.' + (i + 1),
  nodeId: 'node-' + i,
  binding: 'a'.repeat(64),
}))
const page = (items: object[], total = items.length, nextCursor?: string) =>
  Response.json({ envId: 'a', inspectedAt: '2026-12-16T07:00:00Z', items, total, nextCursor })
const response = (items = hosts) =>
  page(items.map((h) => ({ ...h, status: 'timeout', fileStatus: 'unchecked' })))
const rejected = (status: number) =>
  Response.json({ error: { message: 'private-diagnostic' } }, { status })

type RecordedCall = {
  path: string
  method: string
  body?: Record<string, unknown>
  signal?: AbortSignal | null
}

function mount(
  reply: (n: number, call: RecordedCall) => Response | Promise<Response>,
  envPermissions = grants,
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(envKeys.list, [
    { id: 'a', name: '甲环境' },
    { id: 'b', name: '乙环境' },
  ])
  client.setQueryData(authKeys.me, { user: { id: 'first', subjectType: 'user' } })
  client.setQueryData(authKeys.navigation('a'), nav(envPermissions))
  const calls: RequestInit[] = []
  const log: RecordedCall[] = []
  vi.stubGlobal('fetch', async (path: string, init: RequestInit = {}) => {
    const method = (init.method ?? 'GET').toUpperCase()
    const body = init.body ? JSON.parse(String(init.body)) : undefined
    const entry: RecordedCall = { path, method, body, signal: init.signal }
    calls.push(init)
    log.push(entry)
    return reply(calls.length, entry)
  })
  const router = createMemoryRouter(
    [
      { path: '/console/env/:env/assets/*', element: <Component /> },
      { path: '/leave', element: <div /> },
    ],
    { initialEntries: ['/console/env/a/assets/nodes/inspection'] },
  )
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </TestShell>,
  )
  return { client, router, calls, log }
}

const click = async (name: string) => fireEvent.click(await screen.findByText(name))
beforeEach(() => {
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
  if (!Element.prototype.scrollTo) Element.prototype.scrollTo = vi.fn()
})
afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
  setUnauthenticatedHandler(null)
})

it.each(['换人', '撤权', '仅撤资产读权', '离开', '停止'])(
  '%s 时中断当前批次，不发第 33 台，迟回无跳转或覆盖',
  async (change) => {
    let finish!: (r: Response) => void
    const pending = new Promise<Response>((resolve) => {
      finish = resolve
    })
    const { calls, client, router } = mount((n) => (n === 1 ? page(hosts) : pending))
    const redirect = vi.fn()
    setUnauthenticatedHandler(redirect)
    await click(L.start)
    await click(L.submit)
    await waitFor(() => expect(calls.length).toBe(2))
    expect(JSON.parse(String(calls[1].body)).targets).toEqual(
      hosts.slice(0, 32).map(({ assetId, binding }) => ({ assetId, binding })),
    )
    if (change === '换人')
      act(() => {
        client.setQueryData(authKeys.me, { user: { id: 'second', subjectType: 'user' } })
      })
    if (change === '撤权')
      act(() => {
        client.setQueryData(authKeys.navigation('a'), nav([grants[0]]))
      })
    if (change === '仅撤资产读权')
      act(() => {
        client.setQueryData(
          authKeys.navigation('a'),
          nav(['node.agent:read', 'node.inspect:execute']),
        )
      })
    if (change === '离开') await act(() => router.navigate('/leave'))
    if (change === '停止') await click(L.stop)
    await waitFor(() => expect(calls[1].signal?.aborted).toBe(true))
    await act(async () => {
      finish(change === '换人' || change === '停止' ? response(hosts.slice(0, 32)) : rejected(401))
      await pending
    })
    expect(redirect).not.toHaveBeenCalled()
    expect(calls).toHaveLength(2)
    if (change === '停止') {
      expect(screen.getByText(L.stopped)).toBeTruthy()
      expect(screen.getByText('0 / 33 ' + L.complete)).toBeTruthy()
    } else {
      expect(screen.queryByText(hosts[0].hostName)).toBeNull()
      expect(screen.queryByText(L.export)).toBeNull()
    }
  },
)

it.each([403, 409])('单台复查拒绝 %i 同时清除已返回的其他主机和导出', async (status) => {
  const pair = hosts.slice(0, 2)
  const { calls } = mount((n) =>
    n === 1 ? page(pair) : n === 2 ? response(pair) : rejected(status),
  )
  await click(L.start)
  await click(L.submit)
  await screen.findByText(L.export)
  fireEvent.click(screen.getAllByText(L.recheck)[1])
  await screen.findByText(status === 403 ? L.lost : L.chooseAgain)
  expect(JSON.parse(String(calls[2].body))).toEqual({
    mode: 'check',
    targets: [{ assetId: pair[1].assetId, binding: pair[1].binding }],
  })
  expect(screen.queryByText(pair[0].hostName)).toBeNull()
  expect(screen.queryByText(L.export)).toBeNull()
  expect(document.body.innerHTML).not.toContain('private-diagnostic')
})

it('候选续页时撤权不沿用前一页，也不接受旧结果', async () => {
  let finish!: (r: Response) => void
  const pending = new Promise<Response>((resolve) => {
    finish = resolve
  })
  const { calls, client } = mount((n) =>
    n === 1
      ? Response.json({
          envId: 'a',
          inspectedAt: '2026-12-16T07:00:00Z',
          items: hosts.slice(0, 1),
          total: hosts.length,
          nextCursor: 'next',
        })
      : pending,
  )
  await click(L.start)
  await waitFor(() => expect(calls.length).toBe(2))
  expect(screen.queryByText(L.submit)).toBeNull()
  act(() => {
    client.setQueryData(authKeys.navigation('a'), nav([]))
  })
  await waitFor(() => expect(calls[1].signal?.aborted).toBe(true))
  await act(async () => {
    finish(page(hosts.slice(1)))
    await pending
  })
  expect(screen.queryByText(L.start)).toBeNull()
  expect(screen.queryByText(L.submit)).toBeNull()
  expect(calls).toHaveLength(2)
})

it('缺少 cmdb.asset:read 时仅保留登记概况入口，不提供按主机巡检且零 candidates 请求', async () => {
  const { calls } = mount(() => page([]), ['node.agent:read', 'node.inspect:execute'])
  await screen.findByRole('button', { name: L.overview })
  expect(screen.queryByRole('button', { name: L.start })).toBeNull()
  expect(screen.getByText(I.hostReadRequired)).toBeTruthy()
  expect(calls).toHaveLength(0)
})

it('选择主机：跨页勾选，归属未确认的不能选，不露出资产编号', async () => {
  const opaque = '11111111111111111111111111111101'
  const items = [
    { assetId: opaque, hostName: 'pick-01', hostIp: '192.0.2.11', binding: 'b'.repeat(64) },
    { assetId: 'blocked', hostName: 'pick-02', hostIp: '192.0.2.12', blockedReason: '归属冲突' },
    ...Array.from({ length: 22 }, (_, i) => ({
      assetId: 'asset-' + (i + 3),
      hostName: 'pick-' + String(i + 3).padStart(2, '0'),
      hostIp: '192.0.2.' + (i + 20),
      nodeId: 'node-' + (i + 3),
      binding: 'c'.repeat(64),
    })),
  ]
  mount(() => page(items))
  await click(L.start)
  const setup = await screen.findByRole('dialog')
  await within(setup).findByText(new RegExp(L.planCount))
  fireEvent.click(within(setup).getByText(L.selected))
  fireEvent.click(within(setup).getByRole('button', { name: new RegExp(L.choose) }))
  const dialogs = await screen.findAllByRole('dialog')
  const picker = within(dialogs[dialogs.length - 1])
  const row = async (name: string) =>
    within((await picker.findByText(name)).closest('tr') as HTMLElement)
  expect((await row('pick-01')).getByText(L.notJoined)).toBeTruthy()
  expect((await row('pick-03')).getByText(L.joined)).toBeTruthy()
  expect(dialogs[dialogs.length - 1].textContent).not.toContain(opaque)
  const blocked = (await row('pick-02')).getByRole<HTMLButtonElement>('checkbox')
  expect(blocked.disabled).toBe(true)
  fireEvent.click((await row('pick-01')).getByRole('checkbox'))
  fireEvent.click(picker.getByRole('button', { name: /Next Page|下一页/ }))
  fireEvent.click((await row('pick-24')).getByRole('checkbox'))
  fireEvent.click(picker.getByRole('button', { name: '取消' }))
  fireEvent.click(await screen.findByRole('button', { name: '继续编辑' }))
  expect(picker.getByText(/已选 2 台/)).toBeTruthy()
  fireEvent.click(picker.getByRole('button', { name: '确定' }))
  await waitFor(() => expect(screen.getAllByRole('dialog')).toHaveLength(1))
  expect(within(setup).getByText(`${L.planCount} 2 ${L.count}`)).toBeTruthy()
})

async function withFile(path = '/etc/app/app.conf', sha = '1'.repeat(64)) {
  await click(L.start)
  const setup = await screen.findByRole('dialog')
  await within(setup).findByText(new RegExp(L.planCount))
  fireEvent.click(within(setup).getByRole('checkbox', { name: L.digest }))
  fireEvent.change(within(setup).getByLabelText(L.filePath), { target: { value: path } })
  fireEvent.change(within(setup).getByLabelText(L.sha), { target: { value: sha } })
  fireEvent.click(within(setup).getByRole('button', { name: L.submit }))
  return setup
}

it('文件参数不对时不送检，并说明怎么填', async () => {
  const { log } = mount(() => page(hosts.slice(0, 1)))
  const setup = await withFile('etc/app.conf')
  expect(within(setup).getByText(L.pathError)).toBeTruthy()
  fireEvent.change(within(setup).getByLabelText(L.filePath), { target: { value: '/etc/a.conf' } })
  fireEvent.change(within(setup).getByLabelText(L.sha), { target: { value: '1234' } })
  fireEvent.click(within(setup).getByRole('button', { name: L.submit }))
  expect(within(setup).getByText(L.shaError)).toBeTruthy()
  expect(log.filter((c) => c.body?.mode === 'check')).toHaveLength(0)
})

it('66 台分三批核对文件：未核对与有差异分开，复查后恢复，导出含全部主机，蜂窝图图例一致', async () => {
  const opaque = '22222222222222222222222222222202'
  const list = Array.from({ length: 66 }, (_, i) => ({
    assetId: i === 1 ? opaque : 'asset-' + String(i + 1).padStart(2, '0'),
    hostName: 'lab-' + String(i + 1).padStart(2, '0'),
    hostIp: '192.0.2.' + (i + 11),
    nodeId: 'node-' + (i + 1),
    binding: 'b'.repeat(64),
  }))
  const blocked = [
    { assetId: 'blk-1', hostName: 'lab-blocked-1', hostIp: '', blockedReason: '节点归属有冲突' },
    {
      assetId: 'blk-2',
      hostName: 'lab-blocked-2',
      hostIp: '192.0.2.251',
      blockedReason: '资产未确认',
    },
  ]
  const byId = new Map(list.map((c) => [c.assetId, c]))
  let rechecks = 0
  const { log } = mount((_, call) => {
    const body = call.body ?? {}
    if (body.mode === 'candidates') return page([...list, ...blocked])
    const targets = body.targets as { assetId: string }[]
    if (targets.length === 1) {
      rechecks++
      return page([{ ...byId.get(opaque)!, status: 'ok', fileStatus: 'match' }])
    }
    return page(
      targets.map(({ assetId }) => {
        const base = byId.get(assetId)!
        const file = { [opaque]: 'mismatch', 'asset-03': 'missing' }[assetId]
        if (file) return { ...base, status: 'ok', fileStatus: file }
        if (assetId === 'asset-04')
          return { ...base, status: 'ok', fileStatus: 'unchecked', reason: '没有读取权限' }
        if (assetId === 'asset-05') return { ...base, status: 'timeout', fileStatus: 'unchecked' }
        return { ...base, status: 'ok', fileStatus: 'match' }
      }),
    )
  })

  let csv = ''
  const origCreate = URL.createObjectURL
  const origRevoke = URL.revokeObjectURL
  URL.createObjectURL = vi.fn((blob: Blob) => {
    void blob.arrayBuffer().then((buf) => {
      csv = new TextDecoder('utf-8', { ignoreBOM: true }).decode(buf)
    })
    return 'blob:test'
  }) as typeof URL.createObjectURL
  URL.revokeObjectURL = vi.fn()
  vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})
  try {
    await withFile()
    await screen.findByRole('button', { name: L.export })
    const sent = log.filter((c) => c.body?.mode === 'check').map((c) => c.body!)
    expect(sent.map((b) => (b.targets as unknown[]).length)).toEqual([32, 32, 2])
    for (const b of sent)
      expect(b.file).toEqual({ path: '/etc/app/app.conf', sha256: 'sha256:' + '1'.repeat(64) })
    expect(JSON.stringify(sent)).not.toContain('blk-')

    // 04 没核对成：不算完成，单独计数
    expect(screen.getByText('65 / 68 ' + L.complete)).toBeTruthy()
    expect(screen.getByText(`${L.fileResults} 1 ${L.count}`)).toBeTruthy()
    const different = screen.getByRole('button', { name: new RegExp(L.different) })
    expect(different.textContent).toContain('2')
    expect(different.textContent).toContain(L.fileText.missing + ' 1')

    fireEvent.click(screen.getByRole('button', { name: L.export }))
    await waitFor(() => expect(csv.length).toBeGreaterThan(0))
    expect(csv.startsWith('\uFEFF')).toBe(true)
    const lines = csv.slice(1).trimEnd().split('\r\n')
    expect(lines[0]).toBe(
      [L.asset, L.host, L.address, L.nodeId, L.status, L.file, L.tip, L.checkedAt].join(','),
    )
    expect(lines).toHaveLength(69)
    expect(lines.find((l) => l.startsWith(opaque + ','))).toContain(',正常,不一致,')
    expect(lines.find((l) => l.startsWith('asset-03,'))).toContain(',正常,文件不存在,')
    expect(lines.find((l) => l.startsWith('asset-04,'))).toContain(',正常,未核对,没有读取权限,')

    fireEvent.click(screen.getByText('蜂窝视图'))
    await screen.findByRole('grid')
    const legend = within(screen.getByRole('group', { name: '图例' }))
    const passed = () => legend.getByRole('button', { name: /^通过/ }).getAttribute('aria-pressed')
    expect(passed()).toBe('false')
    fireEvent.click(legend.getByRole('button', { name: /^通过/ }))
    await waitFor(() => expect(passed()).toBe('true'))
    fireEvent.click(screen.getByText('表格视图'))

    fireEvent.click(screen.getByRole('button', { name: new RegExp(L.different) }))
    const drift = (await screen.findByText('lab-02')).closest('tr') as HTMLElement
    fireEvent.click(within(drift).getByRole('button', { name: L.recheck }))
    await waitFor(() => expect(rechecks).toBe(1))
    const again = await screen.findByText(new RegExp(`${L.recheck} · lab-02 · 192\\.0\\.2\\.12`))
    expect(again.textContent).not.toContain(opaque)
    fireEvent.click(
      within(again.closest('[role="status"]') as HTMLElement).getByRole('button', {
        name: L.detail,
      }),
    )
    expect((await screen.findByRole('dialog')).querySelector('[data-copy-state]')).toBeTruthy()
  } finally {
    URL.createObjectURL = origCreate
    URL.revokeObjectURL = origRevoke
  }
})

it('第 2 批在途时停止：保留已回的，标出未返回和未检查，仍可导出', async () => {
  const all = Array.from({ length: 66 }, (_, i) => ({ ...hosts[0], assetId: 'h-' + i }))
  let finish!: (r: Response) => void
  const pending = new Promise<Response>((resolve) => {
    finish = resolve
  })
  const { log } = mount((n) => {
    if (n === 1) return page(all)
    if (n === 2)
      return page(all.slice(0, 32).map((h) => ({ ...h, status: 'ok', fileStatus: 'match' })))
    return pending
  })
  await withFile()
  await waitFor(() => expect(log).toHaveLength(3))
  await click(L.stop)
  await waitFor(() => expect(log[2].signal?.aborted).toBe(true))
  await act(async () => {
    finish(page(all.slice(32, 64).map((h) => ({ ...h, status: 'ok', fileStatus: 'match' }))))
    await pending
  })
  expect(log).toHaveLength(3)
  expect(screen.getByText(L.stopped)).toBeTruthy()
  expect(screen.getByText('32 / 66 ' + L.complete)).toBeTruthy()
  expect(screen.getByText(`${L.noReply} 32 ${L.count}`)).toBeTruthy()
  expect(screen.getByText(`${L.skipped} 2 ${L.count}`)).toBeTruthy()
  expect(screen.getByRole('button', { name: L.export })).toBeTruthy()
})

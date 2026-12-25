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
  channel: 'agent',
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

it('FE-S01/FE-S07：Picker 跨页勾选、阻断行禁用、不裸露 32 位资产编号、单台 200 条规则上限提示', async () => {
  const opaqueSalt1 = '11111111111111111111111111111101'
  const candidateItems = [
    {
      assetId: opaqueSalt1,
      hostName: 'p609-salt-01',
      hostIp: '192.0.2.11',
      channel: 'salt',
      masterId: 101,
      masterIp: '192.0.2.101',
      minionId: 'minion-p609-01',
      binding: 'b'.repeat(64),
    },
    {
      assetId: 'asset-p609-salt-03',
      hostName: 'p609-salt-03',
      hostIp: '192.0.2.13',
      channel: 'salt',
      masterId: 101,
      masterIp: '192.0.2.101',
      minionId: 'minion-p609-03',
      blockedReason: '主机缺少有效地址，无法确认归属',
    },
    ...Array.from({ length: 22 }, (_, i) => ({
      assetId: `asset-p609-salt-${String(i + 4).padStart(2, '0')}`,
      hostName: `p609-salt-${String(i + 4).padStart(2, '0')}`,
      hostIp: `192.0.2.${i + 20}`,
      channel: 'salt',
      masterId: 101,
      masterIp: '192.0.2.101',
      minionId: `minion-p609-${String(i + 4).padStart(2, '0')}`,
      binding: 'c'.repeat(64),
    })),
  ]
  const rules200 = Array.from({ length: 200 }, (_, i) => ({
    assetId: opaqueSalt1,
    ruleVersion: `22222222-2222-4222-8222-${String(i + 1).padStart(12, '0')}`,
    destination: `/opt/hiops/files/p609/app-${i + 1}.conf`,
    source: `salt://file/p609/app-${i + 1}.conf`,
    sha256: '1'.repeat(64),
  }))

  mount((_, call) => {
    if (call.path.includes('/salt/managed-files'))
      return Response.json({ items: rules200, total: 200 })
    return page(candidateItems)
  })

  await click(L.start)
  const setupDialog = await screen.findByRole('dialog')
  await within(setupDialog).findByText(new RegExp(L.planCount))
  fireEvent.click(within(setupDialog).getByText(L.selected))
  fireEvent.click(within(setupDialog).getByRole('button', { name: new RegExp(L.choose) }))

  const dialogs = await screen.findAllByRole('dialog')
  const picker = within(dialogs[dialogs.length - 1])
  await picker.findByText('p609-salt-01')
  // Picker 单元格正文不透出原始 32 位十六进制 assetId
  expect(dialogs[dialogs.length - 1].textContent).not.toContain(opaqueSalt1)
  // 阻断行（缺 pip 的 asset-p609-salt-03）复选框不可勾选
  const blockedRow = picker.getByText('p609-salt-03').closest('tr') as HTMLElement
  expect((blockedRow.querySelector('[role="checkbox"]') as HTMLButtonElement).disabled).toBe(true)

  // 第 1 页勾选 p609-salt-01，翻第 2 页勾选 p609-salt-24，再取消 p609-salt-24 留单台触发规则上限
  const salt1Row = picker.getByText('p609-salt-01').closest('tr') as HTMLElement
  fireEvent.click(salt1Row.querySelector('[role="checkbox"]') as HTMLButtonElement)
  fireEvent.click(picker.getByRole('button', { name: /Next Page|下一页/ }))
  const salt24Row = (await picker.findByText('p609-salt-24')).closest('tr') as HTMLElement
  fireEvent.click(salt24Row.querySelector('[role="checkbox"]') as HTMLButtonElement)
  expect(picker.getByText(/已选 2 台/)).toBeTruthy()
  fireEvent.click(salt24Row.querySelector('[role="checkbox"]') as HTMLButtonElement)
  expect(picker.getByText(/已选 1 台/)).toBeTruthy()

  fireEvent.click(picker.getByRole('button', { name: '确定' }))
  await waitFor(() => expect(screen.getAllByRole('dialog')).toHaveLength(1))

  // 勾选文件一致性 -> 切到受管文件规则 -> 不透出原始 32 位 assetId 且显示 200 条上限提示
  fireEvent.click(within(setupDialog).getByRole('checkbox', { name: L.digest }))
  fireEvent.click(within(setupDialog).getByText(L.rule))
  await within(setupDialog).findByText(L.limitRules)
  expect(setupDialog.textContent).not.toContain(opaqueSalt1)
})

it('FE-S02/S04/S05/S06/S08：32 台混批拆组、未核对与漂移区分、单台复查恢复、9 列 CSV 导出与蜂窝图例一致', async () => {
  const opaqueSalt2 = '22222222222222222222222222222202'
  const agentList = Array.from({ length: 31 }, (_, i) => ({
    assetId: `asset-agent-${String(i + 1).padStart(2, '0')}`,
    hostName: `p609-agent-${String(i + 1).padStart(2, '0')}`,
    hostIp: `192.0.2.${i + 101}`,
    channel: 'agent',
    nodeId: `node-p609-${String(i + 1).padStart(2, '0')}`,
    binding: 'a'.repeat(64),
  }))
  const saltList = Array.from({ length: 35 }, (_, i) => ({
    assetId: i === 1 ? opaqueSalt2 : `asset-salt-${String(i + 1).padStart(2, '0')}`,
    hostName: `p609-salt-${String(i + 1).padStart(2, '0')}`,
    hostIp: `192.0.2.${i + 11}`,
    channel: 'salt',
    masterId: i < 20 ? 101 : 102,
    masterIp: i < 20 ? '192.0.2.101' : '192.0.2.102',
    minionId: `minion-p609-${String(i + 1).padStart(2, '0')}`,
    binding: 'b'.repeat(64),
  }))
  const blockedList = [
    {
      assetId: 'asset-blocked-1',
      hostName: 'p609-blocked-1',
      hostIp: '192.0.2.250',
      channel: 'salt',
      masterId: 101,
      masterIp: '192.0.2.101',
      minionId: 'minion-blk-1',
      blockedReason: '缺少有效地址',
    },
    {
      assetId: 'asset-blocked-2',
      hostName: 'p609-agent-blocked-01',
      hostIp: '192.0.2.251',
      channel: 'agent',
      blockedReason: '资产未确认',
    },
  ]
  const allCandidates = [...agentList, ...saltList, ...blockedList]
  const byId = new Map(allCandidates.map((c) => [c.assetId, c]))

  let recheckHit = 0
  const { log } = mount((_, call) => {
    const body = call.body ?? {}
    if (body.mode === 'candidates') return page(allCandidates)
    if (body.mode === 'check') {
      const targets = (body.targets as { assetId: string }[]) ?? []
      if (targets.length === 1 && targets[0].assetId === opaqueSalt2) {
        recheckHit++
        return page([{ ...byId.get(opaqueSalt2)!, status: 'ok', fileStatus: 'match' }])
      }
      return page(
        targets.map(({ assetId }) => {
          const base = byId.get(assetId)!
          if (assetId === opaqueSalt2) return { ...base, status: 'ok', fileStatus: 'mismatch' }
          if (assetId === 'asset-salt-04')
            return { ...base, status: 'ok', fileStatus: 'unchecked', reason: '未取得文件核对依据' }
          if (assetId === 'asset-salt-05')
            return { ...base, status: 'timeout', fileStatus: 'unchecked' }
          if (base.channel === 'salt') return { ...base, status: 'ok', fileStatus: 'match' }
          return { ...base, status: 'ok', fileStatus: 'unchecked' }
        }),
      )
    }
    return page([])
  })

  // 捕获导出的 CSV Blob 原始字节（保留 UTF-8 BOM）
  let exportedCsv = ''
  const origCreate = URL.createObjectURL
  const origRevoke = URL.revokeObjectURL
  const blobSpy = vi.fn((blob: Blob) => {
    void blob.arrayBuffer().then((buf) => {
      exportedCsv = new TextDecoder('utf-8', { ignoreBOM: true }).decode(buf)
    })
    return 'blob:p609-test'
  })
  URL.createObjectURL = blobSpy as typeof URL.createObjectURL
  URL.revokeObjectURL = vi.fn()
  const anchorClick = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})

  try {
    await click(L.start)
    const setupDialog = await screen.findByRole('dialog')
    await within(setupDialog).findByText(new RegExp(L.planCount))
    fireEvent.click(within(setupDialog).getByRole('checkbox', { name: L.digest }))
    fireEvent.change(within(setupDialog).getByLabelText(L.filePath), {
      target: { value: '/opt/hiops/files/p609/app.conf' },
    })
    fireEvent.change(within(setupDialog).getByLabelText(L.sha), {
      target: { value: 'sha256:' + '1'.repeat(64) },
    })
    fireEvent.click(within(setupDialog).getByRole('button', { name: L.submit }))

    await screen.findByRole('button', { name: L.export })

    // 1. 验证 32 台串行拆组：Batch 1 (31 Agent 无 file), Batch 2 (32 Salt 带 file), Batch 3 (3 Salt 带 file)，2 台阻断未送检
    const checkBodies = log.filter((c) => c.body?.mode === 'check').map((c) => c.body!)
    expect(
      checkBodies.map((b) => ({
        size: (b.targets as unknown[]).length,
        hasFile: Boolean(b.file),
      })),
    ).toEqual([
      { size: 31, hasFile: false },
      { size: 32, hasFile: true },
      { size: 3, hasFile: true },
    ])
    const sentIds = checkBodies.flatMap((b) =>
      (b.targets as { assetId: string }[]).map((t) => t.assetId),
    )
    expect(sentIds).not.toContain('asset-blocked-1')
    expect(sentIds).not.toContain('asset-blocked-2')
    const longName = screen.getByRole('button', { name: 'p609-agent-blocked-01' })
    expect(longName.closest('[title]')?.getAttribute('title')).toContain(
      'p609-agent-blocked-01 192.0.2.251',
    )

    // 2. 验证未核对（salt-04 ok+unchecked）不计入已完成且展示“文件待核对 1 台”
    expect(screen.getByText('65 / 68 ' + L.complete)).toBeTruthy()
    expect(screen.getByText(`${L.fileResults} 1 ${L.count}`)).toBeTruthy()

    // 3. 验证 9 列 CSV 导出包含全部 68 行（含被 onlyBad 过滤的正常行）
    fireEvent.click(screen.getByRole('button', { name: L.export }))
    await waitFor(() => expect(exportedCsv.length).toBeGreaterThan(0))
    expect(exportedCsv.startsWith('\uFEFF')).toBe(true)
    const lines = exportedCsv.slice(1).trimEnd().split('\r\n')
    expect(lines[0]).toBe(
      [
        L.asset,
        L.host,
        L.address,
        L.channelName,
        L.minion,
        L.status,
        L.file,
        L.tip,
        L.checkedAt,
      ].join(','),
    )
    expect(lines).toHaveLength(69) // 1 header + 68 rows
    expect(lines.find((l) => l.startsWith('asset-agent-01,'))).toContain(',正常,—,')
    expect(lines.find((l) => l.startsWith(`${opaqueSalt2},`))).toContain(',正常,不一致,')
    expect(lines.find((l) => l.startsWith('asset-salt-04,'))).toContain(',正常,未核对,')
    expect(anchorClick).toHaveBeenCalledTimes(1)

    // 4. 验证蜂窝图与 onlyBad/图例联动一致
    fireEvent.click(screen.getByText('蜂窝视图'))
    await screen.findByRole('grid')
    const legend = within(screen.getByRole('group', { name: '图例' }))
    // 默认 onlyBad=true，图例“通过”按钮必须同步为未按下（aria-pressed="false"）
    expect(legend.getByRole('button', { name: /^通过/ }).getAttribute('aria-pressed')).toBe('false')
    // 点击“通过”图例后取消 onlyBad，变为 aria-pressed="true"
    fireEvent.click(legend.getByRole('button', { name: /^通过/ }))
    await waitFor(() =>
      expect(legend.getByRole('button', { name: /^通过/ }).getAttribute('aria-pressed')).toBe(
        'true',
      ),
    )
    fireEvent.click(screen.getByText('表格视图'))

    // 5. 点击“文件不一致”统计卡筛选出 p609-salt-02，单台复查恢复（mismatch -> match）：不裸露 32 位资产编号、统计更新、抽屉带 CopyText
    fireEvent.click(screen.getByRole('button', { name: new RegExp(L.different) }))
    const salt2Row = (await screen.findByText('p609-salt-02')).closest('tr') as HTMLElement
    fireEvent.click(within(salt2Row).getByRole('button', { name: L.recheck }))
    await waitFor(() => expect(recheckHit).toBe(1))
    const recheckStatus = await screen.findByText(
      new RegExp(`${L.recheck} · p609-salt-02 · 192\\.0\\.2\\.12`),
    )
    expect(recheckStatus.textContent).not.toContain(opaqueSalt2)
    // 点详情抽屉确认使用 CopyText（带复制按钮）
    fireEvent.click(
      within(recheckStatus.closest('[role="status"]') as HTMLElement).getByRole('button', {
        name: L.detail,
      }),
    )
    const detailDrawer = await screen.findByRole('dialog')
    expect(detailDrawer.querySelector('[data-copy-state]')).toBeTruthy()
  } finally {
    URL.createObjectURL = origCreate
    URL.revokeObjectURL = origRevoke
  }
})

it('FE-S03：第 1 批（31 台 Agent）完成后，第 2 批在途点击停止后续批次，保留已回并标未返回/未检查且允许导出', async () => {
  const agentList = Array.from({ length: 31 }, (_, i) => ({
    assetId: `ag-${i + 1}`,
    hostName: `ag-host-${i + 1}`,
    hostIp: `192.0.2.${i + 1}`,
    channel: 'agent',
    binding: 'a'.repeat(64),
  }))
  const saltList = Array.from({ length: 35 }, (_, i) => ({
    assetId: `sa-${i + 1}`,
    hostName: `sa-host-${i + 1}`,
    hostIp: `192.0.2.${i + 50}`,
    channel: 'salt',
    masterId: 101,
    masterIp: '192.0.2.101',
    minionId: `m-${i + 1}`,
    binding: 'b'.repeat(64),
  }))
  const all = [...agentList, ...saltList]

  let finishBatch2!: (r: Response) => void
  const batch2Pending = new Promise<Response>((resolve) => {
    finishBatch2 = resolve
  })
  const checkCalls: { size: number; hasFile: boolean; signal?: AbortSignal | null }[] = []

  mount((_, call) => {
    const body = call.body ?? {}
    if (body.mode === 'candidates') return page(all)
    const targets = (body.targets as { assetId: string }[]) ?? []
    checkCalls.push({ size: targets.length, hasFile: Boolean(body.file), signal: call.signal })
    if (checkCalls.length === 1) {
      return page(agentList.map((a) => ({ ...a, status: 'ok', fileStatus: 'unchecked' })))
    }
    return batch2Pending
  })

  await click(L.start)
  const setupDialog = await screen.findByRole('dialog')
  await within(setupDialog).findByText(new RegExp(L.planCount))
  fireEvent.click(within(setupDialog).getByRole('checkbox', { name: L.digest }))
  fireEvent.change(within(setupDialog).getByLabelText(L.filePath), {
    target: { value: '/opt/hiops/files/p609/app.conf' },
  })
  fireEvent.change(within(setupDialog).getByLabelText(L.sha), {
    target: { value: 'sha256:' + '1'.repeat(64) },
  })
  fireEvent.click(within(setupDialog).getByRole('button', { name: L.submit }))

  await waitFor(() => expect(checkCalls).toHaveLength(2))
  await click(L.stop)
  await waitFor(() => expect(checkCalls[1].signal?.aborted).toBe(true))

  // 迟到响应不应覆盖或触发第 3 批
  await act(async () => {
    finishBatch2(
      page(saltList.slice(0, 32).map((s) => ({ ...s, status: 'ok', fileStatus: 'match' }))),
    )
    await batch2Pending
  })

  expect(checkCalls).toHaveLength(2)
  expect(screen.getByText(L.stopped)).toBeTruthy()
  expect(screen.getByText('31 / 66 ' + L.complete)).toBeTruthy()
  expect(screen.getByText(`${L.noReply} 32 ${L.count}`)).toBeTruthy()
  expect(screen.getByText(`${L.skipped} 3 ${L.count}`)).toBeTruthy()
  expect(screen.getByRole('button', { name: L.export })).toBeTruthy()
})

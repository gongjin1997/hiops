import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import { TestShell } from '@/testing/shell'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { msg } from '@/i18n'
import { authKeys } from '@/lib/auth'
import { Component } from '../routes'
import {
  adminKeys,
  type UpgradeHistoryItem,
  type UpgradeDetailResponse,
  type UpgradeListResponse,
} from '../api'
import L from '../upgradeMessages.json'
import { descCell, descValue } from '@/testing/descriptions'

const UP = msg.admin.upgrade
const C = msg.admin.common
const base = '/api/v1/system/upgrades'
const leftovers = '/api/v1/system/upgrade-leftovers'
const permission = 'system.upgrade:execute'
const digest = '0123456789abcdef'.repeat(4)
const build = 'Go 177+0123456789ab'
const timestamp = '2026-10-01T08:00:00Z'
const ended = {
  canCancel: false,
  requestedBy: 'admin',
  updatedAt: timestamp,
  stage: 'end',
  version: '2.3.0.1',
  binaryDigest: digest,
  status: 'success',
  schemaVersion: 177,
  createdAt: timestamp,
  finishedAt: timestamp,
}
const installed: UpgradeHistoryItem = {
  ...ended,
  id: 'first',
  recordKind: 'installation',
  eventType: 'first_install',
  version: '未记录',
  productVersion: '',
  versionRecorded: false,
  versionSource: 'unrecorded',
  buildVersion: build,
  message: '平台首次安装',
  canConfirm: false,
  canClear: true,
}
const upgraded: UpgradeHistoryItem = {
  ...ended,
  id: 'upgrade',
  recordKind: 'upgrade',
  eventType: 'upgrade',
  version: '2.4.0.2',
  productVersion: '2.4.0.2',
  versionRecorded: true,
  versionSource: 'release',
  buildVersion: build,
  message: '升级到 2.4.0.2',
  canConfirm: false,
  canClear: true,
}
const waiting: UpgradeHistoryItem = {
  ...upgraded,
  id: 'waiting',
  stage: 'manualConfirm',
  status: 'waiting',
  message: '等待人工确认',
  buildVersion: '',
  canConfirm: true,
  canClear: false,
  finishedAt: undefined,
}
const current = {
  currentVersion: '2.4.0',
  currentVersionRecorded: true,
  currentVersionSource: 'installation' as const,
}
const manifest = {
  candidateSchemaVersion: 199,
  candidateBinaryDigest: 'c'.repeat(64),
  candidateBundleDigest: 'b'.repeat(64),
  candidateETag: '"' + 'a'.repeat(64) + '"',
}
const listing: UpgradeListResponse = {
  ...current,
  ...manifest,
  currentDigest: digest,
  currentBuild: build,
  schemaVersion: 177,
  history: [installed, upgraded],
  candidateAvailable: true,
  candidateVersion: '2.5.0.1',
  candidateMessage: '可用升级包',
  unresolvedLeftovers: 0,
}

function details(row: UpgradeHistoryItem): UpgradeDetailResponse {
  return {
    info: { ...row },
    logs: [
      {
        id: 1,
        stage: row.stage,
        status: row.status,
        message: '合成日志',
        actor: 'admin',
        createdAt: timestamp,
      },
    ],
  }
}

type Request = {
  path: string
  method: string
  key: string | null
  tag: string | null
  body?: string
}
function mount(
  options: {
    list?: Partial<UpgradeListResponse>
    rows?: UpgradeHistoryItem[]
    grant?: boolean
    admin?: boolean
    left?: boolean
    read?: (path: string, n: number, url: string) => Response | undefined
    write?: (r: Request) => Response | Promise<Response>
  } = {},
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  const reads: string[] = []
  const writes: Request[] = []
  const permissions = options.grant === false ? [] : [permission]
  const data: UpgradeListResponse = {
    ...listing,
    history: options.rows ?? listing.history,
    ...options.list,
  }
  const leftover = {
    id: 7,
    category: 'general',
    source: 'upgrade',
    itemKey: 'item',
    reason: '合成迁移遗留',
    recordedAt: timestamp,
  }
  vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
    const path = url.split('?')[0]
    if (init.method !== 'GET') {
      const request = {
        path,
        method: init.method!,
        tag: new Headers(init.headers).get('If-Match'),
        key: new Headers(init.headers).get('Idempotency-Key'),
        body: init.body as string,
      }
      writes.push(request)
      return (
        options.write?.(request) ??
        Response.json({ error: { message: '服务端已拒绝' } }, { status: 403 })
      )
    }
    reads.push(path)
    const injected = options.read?.(path, reads.filter((r) => r === path).length, url)
    if (injected) return injected
    if (path === '/api/v1/me/navigation')
      return Response.json({ permissions, platformPermissions: permissions })
    if (path === '/api/v1/me')
      return Response.json({ user: { id: 'test', isAdmin: options.admin !== false } })
    if (path === '/api/v1/environments') return Response.json([])
    if (path === base) return Response.json(data)
    if (path === leftovers)
      return Response.json({
        items: options.left ? [leftover] : [],
        unresolvedCount: options.left ? 1 : 0,
      })
    const record = data.history.find((r) => base + '/' + r.id === path)
    if (record) return Response.json(details(record))
    return Response.json({}, { status: 404 })
  })
  const router = createMemoryRouter([{ path: '/console/admin/*', element: <Component /> }], {
    initialEntries: ['/console/admin/upgrade'],
  })
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </TestShell>,
  )
  return { client, reads, writes, data }
}

const ready = () => screen.findByText(L.history, {}, { timeout: 3500 })
const button = (name: string) => screen.getByRole<HTMLButtonElement>('button', { name })
const click = (name: string) => fireEvent.click(button(name))
const row = (id: string) =>
  within(document.querySelector('[data-row-key="' + id + '"]') as HTMLElement)
// 版本号就是进入详情的链接，排在行里第一个
const detail = (id: string) => fireEvent.click(row(id).getAllByRole('button')[0]!)
const action = (id: string, name: string) => fireEvent.click(row(id).getByRole('button', { name }))
const top = () => screen.getAllByRole('dialog').at(-1)!
const box = () => within(top())
const inDialog = (name: string) => box().getByRole<HTMLButtonElement>('button', { name })
const field = (label: string) => descValue(label)
async function open(id: string) {
  await ready()
  detail(id)
  await screen.findByText(UP.logsTitle)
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

describe('版本来源与历史', () => {
  it.each([
    ['installation', L.installation],
    ['release', L.release],
    ['runtime', L.runtime],
  ] as const)(
    '当前产品来自 %s，候选、构建、摘要与数据库结构独立',
    async (currentVersionSource, source) => {
      mount({ list: { currentVersionSource } })
      await ready()
      expect(field(L.current)).toBe('2.4.0')
      expect(field(L.source)).toBe(source)
      expect(field(L.build)).toBe(build)
      expect(field(L.schema)).toBe('V177')
      expect(field(UP.currentDigest)).toContain(digest.slice(0, 18))
      expect(field(L.candidate)).toBe('2.5.0.1')
    },
  )

  it.each([
    { currentVersion: 'dev' },
    { currentVersion: build },
    { currentVersion: '' },
    { currentVersion: 'unknown' },
    { currentVersionRecorded: false },
    { currentVersionSource: 'unrecorded' as const },
    { currentVersionRecorded: undefined },
    { currentVersionSource: undefined },
  ])('证据缺失或无效时不拿候选包、构建或历史补当前版本 %#', async (list) => {
    mount({ list })
    await ready()
    expect(field(L.current)).toBe(L.unknown)
    expect(field(L.source)).toBe(L.unknown)
    expect(field(L.candidate)).toBe('2.5.0.1')
  })

  it('首装、安装、成功升级、失败目标与回退分别展示，未知历史不补当前值', async () => {
    const install = {
      ...installed,
      id: 'install',
      eventType: 'install' as const,
      productVersion: '2.0.0',
      version: '2.0.0',
      versionRecorded: true,
      versionSource: 'installation' as const,
      message: '升级到 2.0.0',
    }
    const rollback = { ...install, id: 'back', eventType: 'rollback' as const, message: '' }
    const fail = {
      ...upgraded,
      id: 'bad',
      status: 'fail',
      message: '本地安装失败',
      buildVersion: '',
    }
    const { writes } = mount({ rows: [rollback, upgraded, fail, install, installed] })
    await ready()
    expect(row('first').getByText(L.first)).toBeTruthy()
    expect(row('first').getByText(L.unknown)).toBeTruthy()
    expect(row('first').queryByText('2.4.0')).toBeNull()
    expect(row('install').getByText(L.install)).toBeTruthy()
    expect(row('upgrade').getByText(upgraded.message)).toBeTruthy()
    expect(row('back').getByText('回退到 2.0.0')).toBeTruthy()
    expect(row('bad').getByText(/升级失败.*目标/)).toBeTruthy()
    await open('bad')
    expect(box().getByText(L.target)).toBeTruthy()
    expect(descValue(L.build, top())).toBe(L.unknown)
    expect(box().getByText(L.attempt)).toBeTruthy()
    expect(writes).toHaveLength(0)
  })

  it('详情可用键盘复制完整等宽构建号及摘要，保留阶段日志', async () => {
    const user = userEvent.setup()
    const copy = vi.spyOn(navigator.clipboard, 'writeText').mockResolvedValue()
    const { writes } = mount()
    await open(installed.id)
    const area = box().getByRole('group', { name: L.build })
    expect(within(area).getByText(build)).toBeTruthy()
    const buildButton = within(area).getByRole('button', { name: msg.common.copy })
    buildButton.focus()
    await user.keyboard('{Enter}')
    expect(copy).toHaveBeenLastCalledWith(build)
    const hash = descCell(UP.currentDigest, top())!
    within(hash).getByRole('button').focus()
    await user.keyboard(' ')
    expect(copy).toHaveBeenLastCalledWith(digest)
    expect(box().getByText('合成日志')).toBeTruthy()
    expect(descValue(L.product, top())).toBe(L.unknown)
    await user.keyboard('{Escape}')
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(writes).toHaveLength(0)
  })

  it('显式未记录甚至携带其他版本字符串，也不填充未知安装和回退', async () => {
    const rec = {
      ...installed,
      id: 'unknown',
      eventType: 'rollback' as const,
      version: '7.7.7',
      productVersion: '7.7.7',
      versionRecorded: false,
      message: '回退到 7.7.7',
      buildVersion: '',
    }
    mount({ rows: [rec] })
    await open(rec.id)
    expect(screen.queryByText(/7\.7\.7/)).toBeNull()
    expect(box().getByText(L.rolledBack)).toBeTruthy()
    expect(box().queryByRole('group', { name: L.build })).toBeNull()
  })
})

describe('升级操作与服务端约束', () => {
  it('无执行权限不读取历史或遗留项', async () => {
    const { reads, writes } = mount({ grant: false })
    await screen.findByText(/没有权限/)
    expect(reads.filter((p) => p.startsWith('/api/v1/system/'))).toEqual([])
    expect(writes).toHaveLength(0)
  })

  it('只读不显示启动、确认、清理和遗留处理，可看日志', async () => {
    const { writes } = mount({ admin: false, rows: [waiting, upgraded], left: true })
    await open(waiting.id)
    expect(screen.getByText('合成迁移遗留')).toBeTruthy()
    for (const name of [
      UP.start,
      UP.confirmInstall,
      UP.clear,
      UP.leftovers.resolve,
      msg.common.more,
    ]) {
      expect(screen.queryByRole('button', { name })).toBeNull()
    }
    expect(writes).toHaveLength(0)
  })

  it.each([
    { ...waiting, recordKind: 'installation' as const, eventType: 'first_install' as const },
    { ...waiting, canConfirm: false },
    { ...waiting, canConfirm: undefined },
    { ...waiting, canClear: true },
    { ...waiting, recordKind: undefined },
    { ...waiting, eventType: undefined },
    { ...waiting, stage: 'install' },
    { ...waiting, schemaVersion: 0 },
    { ...waiting, binaryDigest: '' },
    { ...waiting, productVersion: '' },
    { ...waiting, versionRecorded: false },
    { ...waiting, versionSource: undefined },
    { ...waiting, status: 'queued' },
    { ...waiting, status: 'running' },
    { ...installed, canClear: false },
    { ...installed, canConfirm: true },
    { ...upgraded, canClear: undefined },
    { ...upgraded, canConfirm: undefined },
    { ...upgraded, recordKind: undefined },
  ])('字段缺失、拒绝标志或状态矛盾时不给操作 %#', async (item) => {
    const { writes } = mount({ rows: [item as UpgradeHistoryItem] })
    await open(item.id)
    expect(row(item.id).queryByText(UP.confirmInstall)).toBeNull()
    expect(row(item.id).queryByRole('button', { name: msg.common.more })).toBeNull()
    expect(box().queryByText(UP.confirmInstall)).toBeNull()
    expect(box().queryByText(UP.clear)).toBeNull()
    expect(writes).toHaveLength(0)
  })

  it('等待任务缺少数据库结构版本，不能从列表或详情提交', async () => {
    const { writes } = mount({
      rows: [waiting],
      read: (path) => {
        if (path === base)
          return Response.json({
            ...listing,
            history: [{ ...waiting, schemaVersion: undefined }],
          })
        if (path === base + '/waiting')
          return Response.json({
            info: { ...details(waiting).info, schemaVersion: undefined },
            logs: [],
          })
      },
    })
    await open(waiting.id)
    expect(screen.queryByText(UP.confirmInstall)).toBeNull()
    expect(writes).toHaveLength(0)
  })

  it('取消确认框不触发操作', async () => {
    const { writes } = mount({ rows: [waiting] })
    await open(waiting.id)
    expect(descValue(UP.cols.stage, top())).toBe(UP.stages.manualConfirm)
    expect(descValue(UP.cols.status, top())).toBe(msg.status.upgrade.waiting)
    fireEvent.click(inDialog(UP.confirmInstall))
    await screen.findByText(UP.confirmInstallBody)
    fireEvent.click(inDialog(C.cancel))
    expect(writes).toHaveLength(0)
  })

  it('等待升级按详情字段核对，确认前零写，二次点击仅发一次', async () => {
    const { writes, data } = mount({
      rows: [waiting],
      write: () => {
        const queued = { ...waiting, stage: 'install', status: 'queued', canConfirm: false }
        data.history = [queued]
        return Response.json(
          { id: waiting.id, stage: 'install', status: 'queued' },
          { status: 202 },
        )
      },
    })
    await ready()
    expect(screen.queryByText(UP.start)).toBeNull()
    action(waiting.id, UP.confirmInstall)
    await screen.findByText(UP.confirmInstallBody)
    await waitFor(() => expect(inDialog(UP.confirmInstall).disabled).toBe(false))
    expect(writes).toEqual([])
    const ok = inDialog(UP.confirmInstall)
    fireEvent.click(ok)
    fireEvent.click(ok)
    await screen.findByText(UP.confirmed)
    expect(writes).toHaveLength(1)
    expect(writes[0]).toMatchObject({
      path: base + '/waiting/actions/confirm',
      method: 'POST',
      body: '{}',
    })
    expect(writes[0].key).toBeTruthy()
    expect(row(waiting.id).queryByText(UP.confirmInstall)).toBeNull()
  })

  it.each([
    { canConfirm: false },
    { id: 'other' },
    { recordKind: 'installation' },
    { version: '9.9.9.9' },
    { stage: undefined },
    { stage: '7' },
    { stage: 'end' },
    { stage: 'install' },
    { stage: '' },
    { status: 'running' },
    { status: 'queued' },
    { status: undefined },
    { productVersion: '9.1.0.1' },
    { updatedAt: '2026-10-01T08:00:02Z' },
    { createdAt: undefined },
    { requestedBy: 'another' },
    { canCancel: true },
    { binaryDigest: 'different' },
    { binaryDigest: undefined },
    { canClear: undefined },
    { canConfirm: undefined },
  ])('详情拒绝或记录错位禁止从列表确认 %#', async (mismatch) => {
    const { writes } = mount({
      rows: [waiting],
      read: (path) =>
        path === base + '/waiting'
          ? Response.json({ info: { ...details(waiting).info, ...mismatch }, logs: [] })
          : undefined,
    })
    await ready()
    action(waiting.id, UP.confirmInstall)
    await screen.findByText(L.incomplete)
    expect(inDialog(UP.confirmInstall).disabled).toBe(true)
    fireEvent.click(inDialog(UP.confirmInstall))
    expect(writes).toHaveLength(0)
  })

  it('排队安装直接显示队列状态和安装阶段，不能确认或清理', async () => {
    const queued = { ...waiting, stage: 'install', status: 'queued', canConfirm: false }
    const { writes } = mount({ rows: [queued] })
    await open(queued.id)
    expect(box().getByText(UP.stages.install)).toBeTruthy()
    expect(descValue(UP.cols.status, top())).toBe(msg.status.upgrade.queued)
    expect(box().queryByText(UP.confirmInstall)).toBeNull()
    expect(box().queryByText(UP.clear)).toBeNull()
    expect(writes).toHaveLength(0)
  })

  it('末次读取丢失阶段时禁止写入', async () => {
    const value = details(waiting)
    const { writes } = mount({
      rows: [waiting],
      read: (path, n) =>
        path === base + '/' + waiting.id && n > 1
          ? Response.json({ ...value, info: { ...value.info, stage: undefined } })
          : undefined,
    })
    await ready()
    action(waiting.id, UP.confirmInstall)
    await waitFor(() => expect(inDialog(UP.confirmInstall).disabled).toBe(false))
    fireEvent.click(inDialog(UP.confirmInstall))
    await screen.findByText(L.conflict)
    expect(writes).toHaveLength(0)
  })

  it.each([
    { stage: 'manualConfirm' },
    { status: 'fail' },
    { status: undefined },
    { canClear: false },
    { canConfirm: undefined },
  ])('已结束记录清理前也复读两侧阶段及权限 %#', async (changes) => {
    const { writes } = mount({
      rows: [installed],
      read: (path, n) =>
        path === base + '/' + installed.id && n > 1
          ? Response.json({ info: { ...details(installed).info, ...changes }, logs: [] })
          : undefined,
    })
    await open(installed.id)
    fireEvent.click(inDialog(UP.clear))
    await waitFor(() => expect(inDialog(UP.clear).disabled).toBe(false))
    fireEvent.click(inDialog(UP.clear))
    await screen.findByText(L.conflict)
    expect(writes).toHaveLength(0)
  })

  it.each([
    { canConfirm: false },
    { stage: 'install' },
    { status: 'queued' },
    { binaryDigest: 'f'.repeat(64) },
  ])('末次列表读取发生变化，原详情不能继续授权 %#', async (changes) => {
    const { writes } = mount({
      rows: [waiting],
      read: (path, n) =>
        path === base && n > 1
          ? Response.json({ ...listing, history: [{ ...waiting, ...changes }] })
          : undefined,
    })
    await ready()
    action(waiting.id, UP.confirmInstall)
    await waitFor(() => expect(inDialog(UP.confirmInstall).disabled).toBe(false))
    fireEvent.click(inDialog(UP.confirmInstall))
    await screen.findByText(L.conflict)
    expect(writes).toHaveLength(0)
  })

  it('打开确认后修订状态变化，最终回读拒绝则零写', async () => {
    const { writes } = mount({
      rows: [waiting],
      read: (path, n) =>
        path === base + '/waiting' && n > 1
          ? Response.json(details({ ...waiting, canConfirm: false }))
          : undefined,
    })
    await ready()
    action(waiting.id, UP.confirmInstall)
    await waitFor(() => expect(inDialog(UP.confirmInstall).disabled).toBe(false))
    fireEvent.click(inDialog(UP.confirmInstall))
    await screen.findByText(L.conflict)
    expect(inDialog(UP.confirmInstall).disabled).toBe(true)
    expect(writes).toHaveLength(0)
  })

  it('列表明确禁止而详情允许时，两处同样隐藏确认操作', async () => {
    const { writes } = mount({
      rows: [{ ...waiting, canConfirm: false }],
      read: (path) => (path === base + '/waiting' ? Response.json(details(waiting)) : undefined),
    })
    await open(waiting.id)
    expect(screen.queryByText(UP.confirmInstall)).toBeNull()
    expect(writes).toHaveLength(0)
  })

  it('未知首装仅允许按编号清理隐藏，保留确认且不触发升级', async () => {
    const { writes, data } = mount({
      rows: [installed],
      write: () => {
        data.history = []
        return Response.json({ deleted: true, id: installed.id })
      },
    })
    await open(installed.id)
    expect(box().queryByText(UP.confirmInstall)).toBeNull()
    fireEvent.click(inDialog(UP.clear))
    await screen.findByText(L.clearBody)
    expect(writes.length).toBe(0)
    fireEvent.click(inDialog(UP.clear))
    await screen.findByText(UP.cleared)
    expect(writes.map((r) => [r.method, r.path])).toEqual([['DELETE', base + '/first']])
    await screen.findByText(L.noHistory)
  })

  it.each([403, 404])('详情读取 %i 错误不能继续使用记录操作', async (status) => {
    const { writes } = mount({
      rows: [waiting],
      read: (path) => (path === base + '/waiting' ? Response.json({}, { status }) : undefined),
    })
    await ready()
    detail(waiting.id)
    await screen.findByText(status === 403 ? L.denied : L.missing)
    expect(box().queryByText(UP.confirmInstall)).toBeNull()
    expect(row(waiting.id).queryByText(UP.confirmInstall)).toBeNull()
    expect(writes.length).toBe(0)
  })

  it.each([403, 409, 200])('服务端 %i 拒绝或缺少正确回执不报确认成功', async (status) => {
    const { writes } = mount({
      rows: [waiting],
      write: () => Response.json({ id: 'wrong' }, { status }),
    })
    await ready()
    action(waiting.id, UP.confirmInstall)
    await waitFor(() => expect(inDialog(UP.confirmInstall).disabled).toBe(false))
    fireEvent.click(inDialog(UP.confirmInstall))
    await screen.findByText(status === 403 ? L.denied : status === 409 ? L.conflict : L.unconfirmed)
    expect(screen.queryByText(UP.confirmed)).toBeNull()
    expect(writes).toHaveLength(1)
  })

  it.each([
    { candidateVersion: '' },
    { candidateVersion: build },
    { candidateAvailable: false },
    { candidateVersion: '0.0.0.0' },
    { candidateVersion: undefined },
    { candidateVersion: '2.4' },
  ])('无真实可用候选版本时没有启动按钮 %#', async (list) => {
    const { writes } = mount({ list })
    await ready()
    expect(screen.queryByText(UP.start)).toBeNull()
    expect(writes).toHaveLength(0)
  })

  it.each(['2.5.0.1', '2.5.0.2'])(
    '候选版本不高于已记录的四段式产品版本 %s 时保留候选信息，禁止启动',
    async (currentVersion) => {
      const { writes } = mount({ list: { currentVersion } })
      await ready()
      expect(screen.getByText(L.notNewer)).toBeTruthy()
      expect(field(L.candidate)).toContain('2.5.0.1')
      expect(screen.queryByText(UP.start)).toBeNull()
      expect(writes.length).toBe(0)
    },
  )

  it('启动升级需输入完整候选版本，确认前候选变更不得启动', async () => {
    const { writes, data } = mount()
    await ready()
    click(UP.start)
    expect(inDialog(UP.start).disabled).toBe(true)
    const input = box().getByRole('textbox')
    fireEvent.change(input, { target: { value: data.currentVersion } })
    expect(inDialog(UP.start).disabled).toBe(true)
    fireEvent.change(input, { target: { value: data.candidateVersion } })
    expect(inDialog(UP.start).disabled).toBe(false)
    data.candidateVersion = '2.5.0.2'
    fireEvent.click(inDialog(UP.start))
    await screen.findByText(L.recheck)
    expect(writes.length).toBe(0)
  })

  it.each([undefined, 198])(
    '启动回执的结构版本缺失或变化时不打开任务 %s',
    async (schemaVersion) => {
      const { writes } = mount({
        write: () =>
          Response.json(
            {
              id: 'other',
              version: listing.candidateVersion,
              schemaVersion,
              status: 'waiting',
              stage: 'manualConfirm',
            },
            { status: 202 },
          ),
      })
      await ready()
      click(UP.start)
      fireEvent.change(box().getByRole('textbox'), { target: { value: listing.candidateVersion } })
      fireEvent.click(inDialog(UP.start))
      await screen.findByText(L.unconfirmed)
      expect(screen.queryByText(UP.started)).toBeNull()
      expect(writes).toHaveLength(1)
      expect(writes[0].tag).toBe(manifest.candidateETag)
    },
  )

  it('只有匹配候选和正确的等待确认回执才打开新任务，不能自动确认', async () => {
    const created = {
      ...waiting,
      schemaVersion: manifest.candidateSchemaVersion,
      binaryDigest: manifest.candidateBinaryDigest,
      version: listing.candidateVersion,
      productVersion: listing.candidateVersion,
    }
    const { writes, data } = mount({
      write: () => {
        data.history = [created]
        return Response.json(
          {
            id: created.id,
            version: created.version,
            schemaVersion: created.schemaVersion,
            stage: created.stage,
            status: created.status,
          },
          { status: 202 },
        )
      },
    })
    await ready()
    click(UP.start)
    fireEvent.change(box().getByRole('textbox'), { target: { value: listing.candidateVersion } })
    fireEvent.click(inDialog(UP.start))
    await screen.findByText(UP.logsTitle)
    expect(writes).toHaveLength(1)
    expect(writes[0]).toMatchObject({
      method: 'POST',
      path: base + '/actions/start',
      tag: manifest.candidateETag,
      body: '{}',
    })
    expect(writes[0].key).toBeTruthy()
    expect(inDialog(UP.confirmInstall)).toBeTruthy()
  })

  it('服务器给出的空回执不算清理成功', async () => {
    const { writes } = mount({ write: () => Response.json({}) })
    await open(installed.id)
    fireEvent.click(inDialog(UP.clear))
    await screen.findByText(L.clearBody)
    fireEvent.click(inDialog(UP.clear))
    await screen.findByText(L.unconfirmed)
    expect(screen.queryByText(UP.cleared)).toBeNull()
    expect(writes).toHaveLength(1)
  })

  it('刷新详情同时撤销管理员权限，确认不可发出', async () => {
    const { writes, client } = mount({
      rows: [waiting],
      read: (path, n) => {
        if (path === base + '/waiting' && n > 1) {
          client.setQueryData(authKeys.me, { user: { id: 'test', isAdmin: false } })
          return Response.json(details(waiting))
        }
      },
    })
    await ready()
    action(waiting.id, UP.confirmInstall)
    await waitFor(() => expect(inDialog(UP.confirmInstall).disabled).toBe(false))
    fireEvent.click(inDialog(UP.confirmInstall))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(writes).toHaveLength(0)
  })

  it('撤权关闭已打开的确认对话框，阻断后续操作', async () => {
    const { writes, client } = mount({ rows: [waiting] })
    await ready()
    action(waiting.id, UP.confirmInstall)
    await screen.findByText(UP.confirmInstallBody)
    act(() => {
      client.setQueryData(authKeys.navigation(''), { permissions: [], platformPermissions: [] })
    })
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(writes.length).toBe(0)
  })

  it('保留遗留卡片和标记入口，关闭不发请求', async () => {
    const { writes } = mount({ left: true })
    await screen.findByText('合成迁移遗留')
    click(UP.leftovers.resolve)
    await screen.findByText(UP.leftovers.resolveTitle)
    fireEvent.click(inDialog(C.cancel))
    expect(writes.length).toBe(0)
  })

  it('列表刷新失败不继续显示旧数据或启动操作', async () => {
    const { client, writes } = mount({
      read: (path, n) => (path === base && n > 1 ? Response.json({}, { status: 403 }) : undefined),
    })
    await ready()
    await act(async () => {
      await client.invalidateQueries({ queryKey: adminKeys.upgrades })
    })
    await screen.findByText(L.denied)
    expect(screen.queryByText(build)).toBeNull()
    expect(screen.queryByText(UP.start)).toBeNull()
    expect(writes).toHaveLength(0)
  })
})

describe('升级遗留按实际迁移分类复核', () => {
  const cat = 'sendapi_reauth'
  const counts = {
    [cat]: 101,
    referenced_legacy_builtin: 1,
    unsupported_kitting_format: 1,
    pending_account: 1,
  }
  const label = UP.leftovers.categories.api_call_auth + ' 101'

  it('使用分类计数和服务端游标，已处理开关重置游标，链接只定位原环境', async () => {
    const seen: URLSearchParams[] = []
    const { writes } = mount({
      read: (path, _n, url) => {
        if (path !== leftovers) return
        const q = new URL(url, 'https://fixture.invalid').searchParams
        seen.push(q)
        const tail = q.has('before')
        return Response.json({
          unresolvedCount: 104,
          categoryCounts: counts,
          hasMore: !tail,
          nextCursor: tail ? undefined : 87,
          items: [
            {
              id: tail ? 12 : 87,
              category: cat,
              environmentId: 'sample',
              source: 'private-source',
              itemKey: 'private-key',
              reason: tail ? '末项认证' : '首项认证',
              recordedAt: timestamp,
            },
          ],
        })
      },
    })
    await screen.findByText(label)
    expect(screen.getByText(UP.leftovers.categories.legacy_builtin + ' 1')).toBeTruthy()
    expect(screen.getByText(UP.leftovers.categories.kitting_format + ' 1')).toBeTruthy()
    click(label)
    await screen.findByText('首项认证')
    expect(box().getByRole('link').getAttribute('href')).toBe('/console/env/sample/apps/templates')
    expect(seen.at(-1)?.get('category')).toBe(cat)
    fireEvent.click(inDialog(msg.common.nextPage))
    await screen.findByText('末项认证')
    expect(seen.at(-1)?.get('before')).toBe('87')
    expect(inDialog(msg.common.nextPage).disabled).toBe(true)
    expect(screen.queryByText('private-key')).toBeNull()
    fireEvent.click(box().getByRole('switch'))
    await screen.findByText('首项认证')
    expect(seen.at(-1)?.get('includeResolved')).toBe('true')
    expect(seen.at(-1)?.has('before')).toBe(false)
    expect(writes).toHaveLength(0)
  })

  it('待激活账号只指向原用户，不能跳过临时密码处理', async () => {
    mount({
      read: (path) =>
        path === leftovers
          ? Response.json({
              unresolvedCount: 1,
              categoryCounts: { pending_account: 1 },
              items: [
                {
                  id: 10,
                  category: 'pending_account',
                  source: 'iam_users',
                  itemKey: 'acct-a',
                  reason: '待重设',
                  recordedAt: timestamp,
                },
              ],
            })
          : undefined,
    })
    await screen.findByText('待重设')
    expect(screen.getByRole('link', { name: L.process }).getAttribute('href')).toBe(
      '/console/admin/users/acct-a/profile',
    )
    expect(screen.queryByText(UP.leftovers.resolve)).toBeNull()
  })

  it('处理按原号确认并重读，最后一项消失后收起遗留卡片', async () => {
    let done = false
    const { writes } = mount({
      left: true,
      read: (path) =>
        path === leftovers && done
          ? Response.json({ items: [], unresolvedCount: 0, categoryCounts: {} })
          : undefined,
      write: () => {
        done = true
        return Response.json({ id: 7, resolvedAt: timestamp })
      },
    })
    await screen.findByText('合成迁移遗留')
    click(UP.leftovers.resolve)
    fireEvent.change(box().getByLabelText(UP.leftovers.noteLabel), {
      target: { value: ' 已核对 ' },
    })
    fireEvent.click(inDialog(UP.leftovers.resolve))
    await waitFor(() => expect(screen.queryByText(UP.leftovers.title(1))).toBeNull())
    expect(writes).toHaveLength(1)
    expect(writes[0]).toMatchObject({
      method: 'POST',
      path: leftovers + '/7/resolve',
      body: '{"note":"已核对"}',
    })
    expect(writes[0].key).toBeTruthy()
  })

  it('续页撤权立即清除原行及操作', async () => {
    const { writes } = mount({
      read: (path, _n, url) => {
        if (path !== leftovers) return
        if (url.includes('before=')) return Response.json({}, { status: 403 })
        return Response.json({
          unresolvedCount: 2,
          hasMore: true,
          nextCursor: 10,
          items: [{ id: 10, category: cat, reason: '遗留项一', recordedAt: timestamp }],
        })
      },
    })
    await screen.findByText(L.leftoverAll)
    click(L.leftoverAll)
    await screen.findByText('遗留项一')
    fireEvent.click(inDialog(msg.common.nextPage))
    await screen.findByText(L.denied)
    expect(screen.queryByText('遗留项一')).toBeNull()
    expect(screen.queryByText(UP.leftovers.resolve)).toBeNull()
    expect(writes).toHaveLength(0)
  })
})

describe('候选发行包与人工决定', () => {
  it.each([
    [{ candidateSchemaVersion: 170 }, L.olderSchema],
    [{ candidateBinaryDigest: digest }, L.alreadyInstalled],
    [{ candidateBundleDigest: undefined }, L.recheck],
    [{ candidateETag: undefined }, L.recheck],
    [{ candidateETag: '*' }, L.recheck],
    [
      {
        candidateETag: undefined,
        candidateBundleDigest: undefined,
        candidateBinaryDigest: undefined,
        candidateSchemaVersion: undefined,
      },
      L.recheck,
    ],
  ] as const)('结构落后、已安装和不完整的候选不可启动 %#', async (extra, expected) => {
    mount({ list: extra })
    await ready()
    expect(field(L.candidate)).toContain(expected)
    expect(screen.queryByText(UP.start)).toBeNull()
  })

  it('版本相同但发行包已更换时撤回启动', async () => {
    const { data, writes } = mount()
    await ready()
    expect(field(L.candidateSchema)).toContain('V199')
    expect(field(L.candidateBundle)).toContain('bbbbbbbb')
    click(UP.start)
    fireEvent.change(box().getByRole('textbox'), { target: { value: data.candidateVersion } })
    data.candidateETag = '"' + 'f'.repeat(64) + '"'
    fireEvent.click(inDialog(UP.start))
    await screen.findByText(L.recheck)
    expect(writes).toHaveLength(0)
  })

  it('放弃回执报失败时不得提示放弃成功', async () => {
    const item = { ...waiting, canCancel: true }
    const { writes } = mount({
      rows: [item],
      write: () => Response.json({ id: item.id, status: 'fail', stage: 'end' }),
    })
    await open(item.id)
    fireEvent.click(inDialog(L.cancelUpgrade))
    await screen.findByText(L.cancelBody)
    await waitFor(() => expect(inDialog(L.cancelUpgrade).disabled).toBe(false))
    fireEvent.click(inDialog(L.cancelUpgrade))
    await screen.findByText(L.unconfirmed)
    expect(screen.queryByText(L.canceled)).toBeNull()
    expect(writes.map((r) => r.path)).toEqual([base + '/waiting/actions/cancel'])
  })

  it('详情放弃先重读再按号提交，不能误确认安装', async () => {
    const item = { ...waiting, canCancel: true }
    const { writes, data } = mount({
      rows: [item],
      write: () => {
        const ended = {
          ...item,
          status: 'canceled',
          stage: 'end',
          canCancel: false,
          canConfirm: false,
          canClear: true,
        }
        data.history = [ended]
        return Response.json(ended)
      },
    })
    await open(item.id)
    fireEvent.click(inDialog(L.cancelUpgrade))
    await screen.findByText(L.cancelBody)
    await waitFor(() => expect(inDialog(L.cancelUpgrade).disabled).toBe(false))
    expect(writes).toHaveLength(0)
    fireEvent.click(inDialog(L.cancelUpgrade))
    await screen.findByText(L.canceled)
    expect(row(item.id).getByText(msg.status.upgrade.canceled)).toBeTruthy()
    expect(row(item.id).queryByText(L.failed)).toBeNull()
    expect(writes.map((r) => r.path)).toEqual([base + '/waiting/actions/cancel'])
    expect(writes[0].key).toBeTruthy()
  })

  const failed = {
    ...upgraded,
    id: 'failed',
    status: 'fail',
    canRetry: true,
    binaryDigest: manifest.candidateBinaryDigest,
    version: listing.candidateVersion,
    productVersion: listing.candidateVersion,
    schemaVersion: manifest.candidateSchemaVersion,
  }

  it.each([412, 428])('提交时发行包校验被拒绝 %i，要求重新检测', async (status) => {
    const { writes } = mount({ write: () => Response.json({}, { status }) })
    await ready()
    click(UP.start)
    fireEvent.change(box().getByRole('textbox'), { target: { value: listing.candidateVersion } })
    fireEvent.click(inDialog(UP.start))
    await screen.findByText(L.recheck)
    expect(writes).toHaveLength(1)
    expect(writes[0].tag).toBe(manifest.candidateETag)
    expect(screen.queryByText(UP.started)).toBeNull()
  })

  it('打开重试后，原任务的更新时间变化即撤销确认', async () => {
    const { data, writes } = mount({ rows: [failed] })
    await open(failed.id)
    fireEvent.click(inDialog(L.retryInstall))
    await screen.findByText(L.retryBody)
    data.history = [{ ...failed, updatedAt: '2026-10-01T08:00:06Z' }]
    fireEvent.change(box().getByRole('textbox'), { target: { value: listing.candidateVersion } })
    fireEvent.click(inDialog(L.retryInstall))
    await screen.findByText(L.conflict)
    expect(writes).toHaveLength(0)
  })

  it('重试同一包带摘要条件并等待新一轮人工决定', async () => {
    const { data, writes } = mount({
      rows: [failed],
      write: () => {
        const created = {
          ...failed,
          id: 'next',
          status: 'waiting',
          stage: 'manualConfirm',
          canConfirm: true,
          canClear: false,
          canRetry: false,
        }
        data.history = [created, failed]
        return Response.json(created, { status: 202 })
      },
    })
    await open(failed.id)
    fireEvent.click(inDialog(L.retryInstall))
    await screen.findByText(L.retryBody)
    fireEvent.change(box().getByRole('textbox'), { target: { value: listing.candidateVersion } })
    fireEvent.click(inDialog(L.retryInstall))
    await waitFor(() => expect(inDialog(UP.confirmInstall)).toBeTruthy())
    expect(writes).toHaveLength(1)
    expect(writes[0]).toMatchObject({
      path: base + '/failed/actions/retry',
      method: 'POST',
      tag: manifest.candidateETag,
    })
  })
})

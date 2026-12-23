import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { Component } from '../routes'
import { validDirectoryName, validDirectoryPath, type Directory } from '../fileStores/directories'
import D from '../fileStores/directories.json'
import L from '../fileStores/messages.json'
import { ConfirmProvider } from '@/kit'

const route = (env: string) => '/console/admin/environments/' + env + '/storage'
const path = (env: string) => '/api/v1/environments/' + env + '/ops/file-collect/directories'
const read = ['env.settings:read']
const manage = [...read, 'env.settings:write']
const original = { id: 'a'.repeat(32), name: '订单日志', path: '/var/log/orders', revision: 1 }
const renewal = { ...original, id: 'b'.repeat(32) }
const other = { id: 'c'.repeat(32), name: '库存日志', path: '/srv/inventory', revision: 3 }
const secret = 'private-result'
const error = (status: number, field?: string) =>
  Response.json(
    {
      error: {
        message: secret,
        details: { fields: field ? [{ field, message: secret }] : [], path: secret },
      },
    },
    { status },
  )
const list = (...items: Directory[]) => Response.json({ items })
const grants = (
  environmentId: string,
  envPermissions: string[],
  platformPermissions: string[] = [],
) => ({
  environmentId,
  envPermissions,
  platformPermissions,
  permissions: [...envPermissions, ...platformPermissions],
})
type Write = {
  url: string
  method: string
  body: Record<string, unknown>
  key: string | null
  signal?: AbortSignal | null
}

function mount(
  opts: {
    permissions?: string[]
    platform?: string[]
    subject?: string
    wrong?: boolean
    production?: boolean
    load?: (count: number, signal: AbortSignal) => Response | Promise<Response>
    write?: (index: number, request: Write) => Response | Promise<Response>
  } = {},
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  const home = { id: 'lab', name: '研发', class: opts.production ? 'production' : 'development' }
  const nav = grants(opts.wrong ? 'elsewhere' : 'lab', opts.permissions ?? manage, opts.platform)
  client.setQueryData(authKeys.me, { user: { id: 'member', subjectType: opts.subject ?? 'user' } })
  client.setQueryData(envKeys.list, [home, { id: 'next', name: '联调', class: 'staging' }])
  client.setQueryData(authKeys.navigation('lab'), nav)
  client.setQueryData(authKeys.navigation('next'), grants('next', manage))
  const writes: Write[] = []
  const reads: string[] = []
  vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
    if (init.method === 'GET') {
      reads.push(url)
      if (url.startsWith('/api/v1/me/navigation')) return Response.json(nav)
      if (url.endsWith('/storage-bindings/file_collect'))
        return Response.json({
          revision: 2,
          function: 'file_collect',
          storeId: 'one',
          stores: [{ id: 'one', name: '归档', revision: 3 }],
        })
      if (url === '/api/v1/system/environments/lab') return Response.json(home)
      if (url.endsWith('/integrations/k8s_cluster'))
        return Response.json({ kind: 'k8s_cluster', scope: 'lab' })
      if (url.endsWith('/integrations/object_store'))
        return Response.json({ kind: 'object_store', scope: 'lab', config: {} })
      if (url === path('lab'))
        return opts.load?.(reads.filter((p) => p === url).length, init.signal!) ?? list(original)
      if (url === path('next')) return list(other)
      return error(404)
    }
    const write = {
      url,
      method: init.method!,
      body: JSON.parse(String(init.body)),
      key: new Headers(init.headers).get('Idempotency-Key'),
      signal: init.signal,
    }
    writes.push(write)
    return opts.write?.(writes.length, write) ?? error(403)
  })
  const router = createMemoryRouter([{ path: '/console/admin/*', element: <Component /> }], {
    initialEntries: [route('lab')],
  })
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <ConfirmProvider>
          <RouterProvider router={router} />
        </ConfirmProvider>
      </QueryClientProvider>
    </TestShell>,
  )
  return {
    reads,
    writes,
    client,
    switchEnv: () =>
      act(async () => {
        await router.navigate(route('next'))
      }),
    downgrade: () =>
      act(() => {
        client.setQueryData(authKeys.navigation('lab'), grants('lab', read))
      }),
  }
}

const click = (text: string) => fireEvent.click(screen.getByRole('button', { name: text }))
const field = (name: string) => screen.getByLabelText<HTMLInputElement>(name)
const fill = (label: string, value: string) => fireEvent.change(field(label), { target: { value } })
const start = async () => {
  await waitFor(() =>
    expect(screen.getByRole<HTMLButtonElement>('button', { name: D.add }).disabled).toBe(false),
  )
  click(D.add)
  await screen.findByRole('dialog')
  fill(D.name, original.name)
  fill(D.path, original.path)
}
const revoke = async () => {
  click(D.revoke)
  await screen.findByText(D.confirm)
  fireEvent.click(within(screen.getByRole('dialog')).getByText(D.confirm))
}
const cached = (client: QueryClient) =>
  JSON.stringify([
    client
      .getQueryCache()
      .getAll()
      .map((q) => q.state),
    client
      .getMutationCache()
      .getAll()
      .map((m) => m.state),
  ])
beforeEach(() => {
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((element) => style(element))
})
afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

it.each([
  { subject: 'personal_token' },
  { subject: 'service_account' },
  { subject: 'unknown' },
  { permissions: read },
  { permissions: [...read, 'ops.collect:execute'] },
  {
    permissions: read,
    platform: ['system.environment:read', 'system.environment:write', 'env.settings:write'],
  },
  { wrong: true },
])('无本环境本人写权限不读目录，不显示路径 %#', async (opts) => {
  const { reads, writes, client } = mount(opts)
  await screen.findByText(opts.wrong ? L.denied : '归档')
  expect(reads.some((url) => url.includes('/directories'))).toBe(false)
  expect(screen.queryByText(D.add)).toBeNull()
  expect(document.body.innerHTML + cached(client)).not.toContain(original.path)
  expect(writes).toHaveLength(0)
})

it('仅有本环境写权限也可管理，不请求平台详情和无权读取的存储选用', async () => {
  const { reads, client } = mount({ permissions: ['env.settings:write'] })
  await screen.findByText(original.path)
  expect(reads).toEqual([path('lab')])
  expect(cached(client)).not.toContain(original.path)
  expect(document.body.innerHTML).not.toContain(original.id)
})

it('有平台详情权保留原有连接和存储选用', async () => {
  const { reads } = mount({ platform: ['system.environment:read'] })
  await screen.findByText(original.path)
  expect(screen.getByText('归档')).toBeTruthy()
  fireEvent.click(screen.getByText(L.legacy))
  await waitFor(() =>
    expect(reads.some((p) => p.endsWith('/integrations/object_store'))).toBe(true),
  )
})

it('撤销需确认并传当前修订，撤销后重登走新编号，全程无原地编辑', async () => {
  let rows = [original]
  const { writes, reads } = mount({
    load: () => list(...rows),
    write: (i, request) => {
      if (i === 2) {
        rows = [renewal]
        return Response.json(renewal, { status: 201 })
      }
      rows = []
      return Response.json({ id: request.url.split('/').at(-1), revision: 2 })
    },
  })
  await screen.findByText(original.path)
  click(D.revoke)
  expect(document.body.textContent).toContain(D.impact)
  click('取消')
  expect(writes).toEqual([])
  await revoke()
  await screen.findByText(D.empty)
  await start()
  click(D.create)
  await screen.findByText(original.path)
  await revoke()
  await screen.findByText(D.empty)
  expect(writes.map(({ method, url, body }) => ({ method, url, body }))).toEqual([
    { method: 'DELETE', url: path('lab') + '/' + original.id, body: { revision: 1 } },
    { method: 'POST', url: path('lab'), body: { name: original.name, path: original.path } },
    { method: 'DELETE', url: path('lab') + '/' + renewal.id, body: { revision: 1 } },
  ])
  expect(writes.every((w) => !!w.key)).toBe(true)
  expect(new Set(writes.map((w) => w.key)).size).toBe(3)
  expect(reads.some((p) => p.includes('/system/'))).toBe(false)
})

it('生产环境撤销需要输入名称，未确认零写入', async () => {
  const { writes } = mount({ production: true })
  await screen.findByText(original.path)
  click(D.revoke)
  const modal = within(screen.getByRole('dialog'))
  const confirm = modal.getByRole<HTMLButtonElement>('button', { name: D.confirm })
  expect(confirm.disabled).toBe(true)
  expect(writes).toHaveLength(0)
  fireEvent.change(modal.getByRole('textbox'), { target: { value: original.name } })
  expect(confirm.disabled).toBe(false)
})

it('409 回读更新修订，不自动重复撤销，下一次确认使用新键和新修订', async () => {
  const { writes } = mount({
    load: (n) =>
      n === 1
        ? list(original)
        : n === 2
          ? list({ ...original, revision: 7, name: '新授权' })
          : list(),
    write: (n) => (n === 1 ? error(409) : Response.json({ id: original.id, revision: 8 })),
  })
  await screen.findByText(original.path)
  await revoke()
  await screen.findByText('新授权')
  expect(screen.getByText(D.stale)).toBeTruthy()
  expect(writes).toHaveLength(1)
  await revoke()
  await screen.findByText(D.empty)
  expect(writes[1].body).toEqual({ revision: 7 })
  expect(writes[0].key).not.toBe(writes[1].key)
})

it('重名冲突回读且保留草稿，422 定位路径，修正后换键', async () => {
  const { writes, reads } = mount({
    load: () => list(),
    write: (i) => (i === 1 ? error(409) : error(422, 'path')),
  })
  await start()
  click(D.create)
  await screen.findByText(D.duplicate)
  expect(reads.filter((p) => p === path('lab'))).toHaveLength(2)
  await waitFor(() => expect(field(D.name).disabled).toBe(false))
  expect(field(D.path).value).toBe(original.path)
  click(D.create)
  await screen.findByText(D.badPath)
  await waitFor(() => expect(document.activeElement === field(D.path)).toBe(true))
  expect(field(D.name).value).toBe(original.name)
  expect(writes[0].key).not.toBe(writes[1].key)
  expect(document.body.innerHTML).not.toContain(secret)
})

it('网络中断只回读，原样手动重试复用幂等键，修改后换键', async () => {
  const { writes } = mount({
    load: () => list(),
    write: () => {
      throw new TypeError(secret)
    },
  })
  await start()
  for (let i = 1; i <= 3; i++) {
    if (i === 3) fill(D.name, '其他目录')
    click(D.create)
    await screen.findByText(D.unknown)
    await waitFor(() => expect(field(D.name).disabled).toBe(false))
    expect(writes).toHaveLength(i)
  }
  expect(writes[0].key).toBe(writes[1].key)
  expect(writes[2].key).not.toBe(writes[1].key)
})

it('切换环境中止在途读取，旧响应不串入新页面或缓存', async () => {
  let resolve!: (response: Response) => void
  let signal!: AbortSignal
  const { switchEnv, client } = mount({
    load: (_, s) => {
      signal = s
      return new Promise((r) => {
        resolve = r
      })
    },
  })
  await screen.findByText('归档')
  await switchEnv()
  await screen.findByText(other.path)
  expect(signal.aborted).toBe(true)
  await act(async () => {
    resolve(list(original))
  })
  expect(document.body.innerHTML + cached(client)).not.toContain(original.path)
  expect(cached(client)).not.toContain(other.path)
})

it.each(['downgrade', 'actor', 'switch'])(
  '在途登记隔离 %s，双击单写，迟回无路径或成功提示',
  async (change) => {
    let release!: (response: Response) => void
    const { client, writes, downgrade, switchEnv } = mount({
      write: () =>
        new Promise((r) => {
          release = r
        }),
    })
    await start()
    const button = screen.getByRole('button', { name: D.create })
    fireEvent.click(button)
    fireEvent.click(button)
    await waitFor(() => expect(writes).toHaveLength(1))
    if (change === 'downgrade') downgrade()
    if (change === 'actor')
      act(() => {
        client.setQueryData(authKeys.me, { user: { id: 'other', subjectType: 'personal_token' } })
      })
    if (change === 'switch') await switchEnv()
    await waitFor(() => expect(writes[0].signal?.aborted).toBe(true))
    await act(async () => {
      release(Response.json(original, { status: 201 }))
    })
    expect(document.body.innerHTML + cached(client)).not.toContain(original.path)
    expect(screen.queryByText(D.created)).toBeNull()
    expect(screen.queryByRole('dialog')).toBeNull()
  },
)

it('失权时移除打开的确认框，服务端拒绝时清除已有路径', async () => {
  const { downgrade } = mount()
  await screen.findByText(original.path)
  click(D.revoke)
  await screen.findByRole('dialog')
  downgrade()
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(screen.queryByText(original.path)).toBeNull()
})

it.each([401, 403])('拒绝写入 %i 立即清理目录和弹窗，导航仍为旧权也不再读目录', async (status) => {
  const { reads, client } = mount({ write: () => error(status) })
  await screen.findByText(original.path)
  await start()
  click(D.create)
  await screen.findByText(D.denied)
  expect(document.body.innerHTML + cached(client)).not.toContain(original.path)
  expect(document.body.innerHTML).not.toContain(secret)
  expect(reads.filter((r) => r === path('lab'))).toHaveLength(1)
  expect(screen.queryByRole('dialog')).toBeNull()
})

it.each([
  list({ ...original, envId: 'foreign' } as Directory),
  list(original, original),
  error(500),
])('异常列表不当空态，也不显示部分路径 %#', async (response) => {
  const { client } = mount({ load: () => response })
  await screen.findByRole('alert')
  const data = document.body.innerHTML + cached(client)
  for (const value of [original.path, D.empty, secret]) expect(data).not.toContain(value)
  expect(screen.queryByText(D.add)).toBeTruthy()
})

it('目录名称按字符计数，路径检查不折叠、截断或改写', () => {
  expect(validDirectoryName('项'.repeat(128))).toBe(true)
  for (const t of ['', '目录/日志', '目录\\日志', '项'.repeat(129), ' 目录 '])
    expect(validDirectoryName(t)).toBe(false)
  for (const t of [
    '/',
    '/etc',
    '/root',
    '/home',
    '/opt/demo',
    '/var/log',
    '/srv/订单/日志',
    '/srv/.hidden',
    '/srv/app/*',
    '/srv/a:b',
  ]) {
    expect(validDirectoryPath(t), t).toBe(true)
  }
  for (const t of [
    '',
    'app/log',
    '//',
    '/var/log/',
    '/var//log',
    '/srv/app/../logs',
    '/srv/./logs',
    '/srv/app ',
    '/srv/a\\b',
    '/srv/a\u0000',
  ]) {
    expect(validDirectoryPath(t), t).toBe(false)
  }
})

it('撤销结果未知时先回读，原修订手工重试复用键，返回编号错误不报成功', async () => {
  const { writes, reads } = mount({
    write: (n) => (n === 1 ? Response.json({ id: other.id, revision: 2 }) : error(409)),
  })
  await screen.findByText(original.path)
  await revoke()
  await screen.findByText(D.unknown)
  await screen.findByText(original.path)
  expect(reads.filter((url) => url === path('lab'))).toHaveLength(2)
  expect(screen.queryByText(D.revoked)).toBeNull()
  await revoke()
  await screen.findByText(D.stale)
  expect(writes).toHaveLength(2)
  expect(!!writes[0].key && writes[0].key === writes[1].key).toBe(true)
})

it('读取失权后立即清空已有目录，不展示错误信封或缓存路径', async () => {
  const { client, reads } = mount({ load: (n) => (n === 1 ? list(original) : error(403)) })
  await screen.findByText(original.path)
  fireEvent.click(
    within(screen.getByRole('region', { name: D.title })).getByRole('button', { name: '刷新' }),
  )
  await screen.findByText(D.denied)
  expect(reads.filter((p) => p === path('lab'))).toHaveLength(2)
  expect(screen.queryByText(original.path)).toBeNull()
  expect(screen.queryByText(D.add)).toBeNull()
  expect(document.body.innerHTML + cached(client)).not.toContain(secret)
})

it('过期撤销后回读失败保留显式重试，重试仅 GET', async () => {
  const { writes, reads } = mount({
    load: (n) => (n === 1 ? list(original) : n === 2 ? error(502) : list(renewal)),
    write: () => error(409),
  })
  await screen.findByText(original.path)
  await revoke()
  await screen.findByText(D.readFailed)
  expect(screen.queryByText(original.path)).toBeNull()
  click(D.read)
  await screen.findByText(original.path)
  expect(writes).toHaveLength(1)
  expect(reads.filter((url) => url === path('lab'))).toHaveLength(3)
})

it('异环境的新增回执不能当作成功，重新读取当前环境', async () => {
  const { reads } = mount({
    load: () => list(),
    write: () => Response.json({ ...renewal, envId: 'next' }, { status: 201 }),
  })
  await start()
  click(D.create)
  await screen.findByText(D.unknown)
  expect(screen.queryByText(D.created)).toBeNull()
  expect(field(D.path).value).toBe(original.path)
  await waitFor(() => expect(reads.filter((p) => p === path('lab'))).toHaveLength(2))
})

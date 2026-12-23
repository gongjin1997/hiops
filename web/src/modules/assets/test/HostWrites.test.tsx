import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { expectFieldFocus, fieldEl } from '@/testing/field'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryRouter, RouterProvider } from '@/lib/router'

import { TestShell } from '@/testing/shell'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { envKeys } from '@/lib/env'
import { authKeys } from '@/lib/auth'
import { msg } from '@/i18n'
import { formatAuditAction } from '@/lib/audit/format'
import { assetKeys } from '../api'
import { Component } from '../routes'
import M from '../hostMessages.json'
import { ConfirmProvider } from '@/kit'

const H = msg.assets.hosts
const U = msg.assets.hostDetail.usage
const host = {
  id: 'h1',
  hostName: 'api_01',
  address: '192.0.2.11',
  revision: 1,
  channelType: 'none',
  lifecycleStatus: 'active',
}
const other = { ...host, id: 'h2', hostName: 'data_02', address: '192.0.2.12' }
const record = {
  id: 'r1',
  assetId: 'h1',
  revision: 2,
  requesterName: '经办人',
  purpose: '联调验证',
  state: 'assigned',
}
const target = '/api/v1/environments/lab/hosts'
const page = '/console/env/lab/assets/hosts'
const secret = 'synthetic-private-value'
const failure = (status: number, details: object = {}) =>
  Response.json(
    { error: { code: status === 422 ? 'VALIDATION_FAILED' : 'FAILED', message: secret, details } },
    { status },
  )
const invalid = (...names: string[]) =>
  failure(422, { fields: names.map((field) => ({ field, message: secret })) })
type Write = { path: string; method: string; body: Record<string, unknown>; key: string | null }

function mount(
  opts: {
    detail?: boolean
    usage?: typeof record
    write?: (i: number, body: Write) => Response | Promise<Response>
    failRead?: boolean
    prod?: boolean
    readOnly?: boolean
    wrongEnv?: boolean
    after?: (typeof record)[]
    retired?: boolean
  } = {},
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  const reads: string[] = []
  const writes: Write[] = []
  const readonly = ['cmdb.asset:read']
  const permissions = opts.readOnly
    ? readonly
    : [...readonly, 'cmdb.asset:write', 'cmdb.request:create', 'config.item:read']
  client.setQueryData(envKeys.list, [
    { id: 'lab', name: '甲环境', class: opts.prod ? 'production' : 'staging' },
    { id: 'next', name: '乙环境' },
  ])
  for (const env of ['lab', 'next']) {
    client.setQueryData(authKeys.navigation(env), {
      environmentId: opts.wrongEnv ? 'elsewhere' : env,
      permissions,
    })
  }
  vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
    const path = new URL(url, 'http://local').pathname
    if (init.method !== 'GET') {
      const req = {
        path,
        method: init.method!,
        body: JSON.parse(String(init.body ?? '{}')),
        key: new Headers(init.headers).get('Idempotency-Key'),
      }
      writes.push(req)
      return opts.write?.(writes.length, req) ?? Response.json(host)
    }
    reads.push(path)
    if (path.endsWith('/incidents')) return Response.json([])
    const entry =
      path.includes('/next/') || path.endsWith('/h2')
        ? other
        : {
            ...host,
            lifecycleStatus: opts.retired ? 'retired' : 'active',
            activeRequest: opts.usage,
          }
    if (opts.failRead && path === target + '/h1' && reads.filter((r) => r === path).length === 2)
      return failure(503)
    if (path.endsWith('/hosts')) return Response.json({ items: [entry], total: 1 })
    if (path.endsWith('/requests'))
      return Response.json({
        items: path.endsWith('/h2/requests')
          ? []
          : writes.length && opts.after
            ? opts.after
            : opts.usage
              ? [opts.usage]
              : [],
      })
    if (path.includes('/hosts/')) return Response.json(entry)
    return Response.json({ items: [], total: 0 })
  })
  const router = createMemoryRouter(
    [{ path: '/console/env/:env/assets/*', element: <Component /> }],
    { initialEntries: [opts.detail ? page + '/h1/usage' : page] },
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
  return {
    replaceHost: (row: typeof host) =>
      act(() => {
        client.setQueryData(assetKeys.hosts('lab'), { items: [row], total: 1 })
      }),
    writes,
    reads,
    go: (to: string) =>
      act(async () => {
        await router.navigate(to)
      }),
    revoke: () =>
      act(() => {
        client.setQueryData(authKeys.navigation('lab'), {
          permissions: readonly,
          environmentId: 'lab',
        })
      }),
  }
}

const field = (id: string) => fieldEl(id) as HTMLInputElement
const type = (id: string, value: string) => fireEvent.change(field(id), { target: { value } })
const modal = () => within(screen.getByRole('dialog'))
const submit = (label: string) => fireEvent.click(modal().getByRole('button', { name: label }))
const open = async (name: string) => {
  fireEvent.click(await screen.findByRole('button', { name }))
  await screen.findByRole('dialog')
}
async function add() {
  await open(H.add)
  type('hostName', 'test_01')
  type('address', '192.0.2.25')
}
const focus = expectFieldFocus
async function action(label: string) {
  const row = within((await screen.findByText(host.hostName)).closest('tr')!)
  fireEvent.click(row.getByRole('button', { name: msg.common.more }))
  const menu = within(await screen.findByRole('menu'))
  fireEvent.click(menu.getByText(label))
  await screen.findByRole('dialog')
}
const closed = () => waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())

beforeEach(() => {
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

it('主机名上限 32，支持下划线，前置校验与服务端错误均可聚焦，按控件顺序保稿重提', async () => {
  const { writes } = mount({
    write: (i) =>
      i === 1 ? invalid('address', 'labels.secret', 'hostName', 'hostName') : Response.json(host),
  })
  await add()
  expect(field('hostName').maxLength).toBe(32)
  type('hostName', 'x'.repeat(33))
  submit(H.add)
  await focus('hostName')
  expect(writes).toHaveLength(0)
  type('hostName', 'x_'.repeat(16))
  type('description', '保留说明')
  submit(H.add)
  await screen.findByText(M.hidden)
  await focus('hostName')
  expect(await screen.findAllByText(M.nameError)).toHaveLength(1)
  expect(field('address').getAttribute('aria-invalid')).toBe('true')
  expect(field('description').value).toBe('保留说明')
  expect(document.body.innerHTML).not.toContain(secret)
  type('hostName', 'new_01')
  expect(field('address').getAttribute('aria-invalid')).toBe('true')
  submit(H.add)
  await closed()
  expect(writes).toHaveLength(2)
  expect(writes[1]).toMatchObject({
    method: 'POST',
    path: target,
    body: { hostName: 'new_01', description: '保留说明', lifecycleStatus: 'active' },
  })
})

it('区域和安全域联合错误同时定位，主机名与地址不受影响', async () => {
  mount({ write: () => invalid('securityZoneId', 'regionId') })
  await add()
  submit(H.add)
  await focus('regionId')
  expect(screen.getByText(M.zone)).toBeTruthy()
  expect(field('address').value).toBe('192.0.2.25')
  expect(screen.queryByText(M.hidden)).toBeNull()
})

it('登记冲突只回读，重开表单没有旧错误或草稿', async () => {
  const { reads, writes } = mount({ write: () => failure(409) })
  await add()
  submit(H.add)
  await screen.findByText(M.duplicate)
  expect(reads.filter((p) => p === target)).toHaveLength(2)
  expect(writes).toHaveLength(1)
  expect(field('hostName').value).toBe('test_01')
  submit(msg.common.cancel)
  fireEvent.click(await screen.findByText(msg.common.leave))
  await closed()
  await open(H.add)
  expect(field('hostName').value).toBe('')
  expect(screen.queryByText(M.duplicate)).toBeNull()
})

it('退役主机可以恢复，提交原修订并按中文动作显示', async () => {
  const { writes } = mount({ retired: true })
  await open(H.restore)
  expect(field('reason').disabled).toBe(false)
  expect(screen.queryByText(M.changed)).toBeNull()
  type('reason', '重新启用')
  submit(H.lifecycleOk)
  await closed()
  expect(writes).toHaveLength(1)
  expect(writes[0]).toMatchObject({
    path: target + '/h1/lifecycle',
    method: 'PUT',
    body: { status: 'active', reason: '重新启用', revision: 1 },
  })
  expect(formatAuditAction('cmdb.host.unretire')).toBe('恢复使用主机')
})

it('同名在用时恢复冲突只回读，保留原因等待处理', async () => {
  const { writes, reads } = mount({ retired: true, write: () => failure(409) })
  await open(H.restore)
  type('reason', '重新启用')
  submit(H.lifecycleOk)
  await screen.findByText(M.conflict)
  expect(field('reason').value).toBe('重新启用')
  expect(writes).toHaveLength(1)
  expect(reads.filter((p) => p === target)).toHaveLength(2)
})

it.each([
  { ...host, lifecycleStatus: 'retired', revision: 2 },
  { ...host, lifecycleStatus: 'active' },
  { ...host, lifecycleStatus: 'retired', address: other.address },
  other,
])('恢复时原主机或修订变更，拒绝旧确认 %#', async (row) => {
  const { replaceHost, writes } = mount({ retired: true })
  await open(H.restore)
  expect(field('reason').disabled).toBe(false)
  await replaceHost(row)
  await screen.findByText(M.changed)
  expect(field('reason').disabled).toBe(true)
  submit(H.lifecycleOk)
  expect(writes).toHaveLength(0)
})

it('维护表单打开后主机已退役，旧意图不能变成恢复', async () => {
  const { writes, replaceHost } = mount()
  await action(H.setMaintenance)
  await replaceHost({ ...host, lifecycleStatus: 'retired', revision: 2 })
  await screen.findByText(M.changed)
  submit(H.lifecycleOk)
  expect(writes).toHaveLength(0)
})

it('维护原因保稿，目标状态不映射到可编辑控件，修改后再提交', async () => {
  const { writes } = mount({
    write: (i) => (i === 1 ? invalid('status', 'reason') : Response.json(host)),
  })
  await action(H.setMaintenance)
  type('reason', '例行维护')
  submit(H.lifecycleOk)
  await screen.findByText(M.status)
  await focus('reason')
  expect(field('reason').value).toBe('例行维护')
  type('reason', '维护时段调整')
  submit(H.lifecycleOk)
  await closed()
  expect(writes[1]).toMatchObject({
    method: 'PUT',
    path: target + '/h1/lifecycle',
    body: { status: 'maintenance', reason: '维护时段调整' },
  })
})

it('生产退役需要名称确认，422 不丢确认文字或原因，业务正文没有确认字段', async () => {
  const { writes } = mount({ prod: true, write: () => invalid('reason') })
  await action(H.retire)
  const button = modal().getByRole<HTMLButtonElement>('button', { name: H.retireOk })
  expect(button.disabled).toBe(true)
  type('reason', '移出服务')
  type('confirmName', 'wrong')
  expect(button.disabled).toBe(true)
  expect(writes).toHaveLength(0)
  type('confirmName', host.hostName)
  await waitFor(() => expect(button.disabled).toBe(false))
  fireEvent.click(button)
  await screen.findByText(M.retire)
  await focus('reason')
  expect(field('confirmName').value).toBe(host.hostName)
  expect(writes[0].body).toEqual({ status: 'retired', reason: '移出服务', revision: 1 })
  expect(screen.getByText(M.retire)).toBeTruthy()
})

it.each([true, false])(
  '使用登记入口详情=%s，兼容原因回用途，服务端隐藏字段安全兜底，重提直接生效',
  async (detail) => {
    const { writes } = mount({
      detail,
      after: [record],
      write: (i) =>
        i === 1 ? invalid('user', 'reason', 'expiresAt') : Response.json(record, { status: 201 }),
    })
    await open(U.register)
    type('purpose', '联调验证')
    submit(U.register)
    await focus('purpose')
    expect(screen.getByText(M.hidden)).toBeTruthy()
    expect(document.body.innerHTML).not.toContain(secret)
    expect(field('purpose').value).toBe('联调验证')
    type('purpose', '联调环境使用')
    submit(U.register)
    await closed()
    expect(writes).toHaveLength(2)
    expect(writes[1].body).toEqual({ purpose: '联调环境使用', reason: '联调环境使用' })
    expect(writes.every((w) => w.path === target + '/h1/requests' && !!w.key)).toBe(true)
    expect(writes[0].key).not.toBe(writes[1].key)
    if (detail) expect(screen.getByRole('button', { name: U.giveBack })).toBeTruthy()
  },
)

it('归还可以直接确认，422 归还说明可改，登记不变时原样保留', async () => {
  const { writes } = mount({
    detail: true,
    usage: record,
    write: (i) =>
      i === 1 ? invalid('reason', 'requestId') : Response.json({ ...record, state: 'returned' }),
  })
  await open(U.giveBack)
  expect(field('reason').getAttribute('aria-required')).toBeNull()
  submit(msg.common.cancel)
  await closed()
  expect(writes).toHaveLength(0)
  await open(U.giveBack)
  submit(U.giveBack)
  await focus('reason')
  expect(screen.getByText(M.hidden)).toBeTruthy()
  expect(writes[0].body).toEqual({ reason: '' })
  type('reason', '使用完成')
  submit(U.giveBack)
  await closed()
  expect(writes[1].body).toEqual({ reason: '使用完成' })
  expect(writes.every((w) => w.path === target + '/h1/requests/r1/return' && !!w.key)).toBe(true)
})

it('历史待处理仍按旧修订撤回，不调用归还路径', async () => {
  const { writes } = mount({ detail: true, usage: { ...record, state: 'requested' } })
  expect(await screen.findByText('待审批')).toBeTruthy()
  await open(U.withdraw)
  expect(modal().queryByRole('textbox')).toBeNull()
  submit(U.withdraw)
  await closed()
  expect(writes).toHaveLength(1)
  expect(writes[0]).toMatchObject({
    path: '/api/v1/environments/lab/inventory/commands',
    body: { action: 'request.withdraw', id: 'r1', revision: 2, reason: U.giveBackReason },
  })
  expect(writes[0].key).toBeTruthy()
})

it('归还 409 回读详情与使用记录，替换后的登记不能沿旧确认提交', async () => {
  const { writes, reads } = mount({
    detail: true,
    usage: record,
    after: [{ ...record, id: 'r2' }],
    write: () => failure(409),
  })
  await open(U.giveBack)
  type('reason', '已处理')
  submit(U.giveBack)
  await screen.findByText(M.changed)
  expect(field('reason').value).toBe('已处理')
  expect(modal().getByRole<HTMLButtonElement>('button', { name: U.giveBack }).disabled).toBe(true)
  expect(reads.filter((p) => p === target + '/h1/requests')).toHaveLength(2)
  expect(reads.filter((p) => p === target + '/h1')).toHaveLength(2)
  expect(writes).toHaveLength(1)
})

it.each(['env', 'host', 'access'])(
  '迟到的使用登记响应不串入其他环境、主机或权限上下文 %s',
  async (change) => {
    let finish!: (x: Response) => void
    const { writes, go, revoke } = mount({
      detail: true,
      write: () =>
        new Promise((r) => {
          finish = r
        }),
    })
    await open(U.register)
    type('purpose', '当前主机')
    submit(U.register)
    submit(U.register)
    await waitFor(() => expect(writes).toHaveLength(1))
    if (change === 'access') revoke()
    else await go(change === 'env' ? '/console/env/next/assets/hosts/h2/usage' : page + '/h2/usage')
    await closed()
    await act(async () => {
      finish(invalid('purpose'))
    })
    expect(screen.queryByText(M.purpose)).toBeNull()
    expect(screen.queryByDisplayValue('当前主机')).toBeNull()
    expect(writes).toHaveLength(1)
  },
)

it.each([{ readOnly: true }, { wrongEnv: true }, { retired: true }])(
  '只读、权限环境错位或已退役不可登记使用 %#',
  async (opts) => {
    const { writes } = mount({ ...opts, detail: true })
    await screen.findByText(U.none)
    expect(screen.queryByRole('button', { name: U.register })).toBeNull()
    expect(writes).toHaveLength(0)
  },
)

it.each([403, 500])(
  '错误 %i 不映射伪造字段或原始消息，仅内部错误有安全复制入口',
  async (status) => {
    const { writes } = mount({
      write: () =>
        failure(status, {
          fields: [{ field: 'hostName', message: secret }],
          requestId: 'req_1234abcd1234abcd1234abcd',
        }),
    })
    await add()
    submit(H.add)
    expect(await screen.findByRole('alert')).toBeTruthy()
    expect(document.body.innerHTML).not.toContain(secret)
    expect(field('hostName').getAttribute('aria-invalid')).toBeNull()
    expect(screen.queryByText(msg.common.errors.copyRequestId) !== null).toBe(status === 500)
    expect(writes).toHaveLength(1)
  },
)

it('409 后详情暂时读取失败，草稿留在原处，重试只重读', async () => {
  const { reads, writes } = mount({ detail: true, failRead: true, write: () => failure(409) })
  await open(U.register)
  type('purpose', '保留用途')
  submit(U.register)
  const read = await screen.findByRole('button', { name: M.load })
  expect(field('purpose').value).toBe('保留用途')
  expect(modal().getByRole<HTMLButtonElement>('button', { name: U.register }).disabled).toBe(true)
  fireEvent.click(read)
  await waitFor(() => expect(field('purpose').disabled).toBe(false))
  expect(field('purpose').value).toBe('保留用途')
  expect(writes).toHaveLength(1)
  expect(reads.filter((p) => p === target + '/h1')).toHaveLength(3)
})

it('不向其他主机的使用登记发归还请求', async () => {
  const { writes } = mount({ detail: true, usage: { ...record, assetId: 'h2' } })
  await screen.findByText(M.changed)
  expect(screen.queryByRole('button', { name: U.giveBack })).toBeNull()
  expect(screen.queryByText(record.purpose)).toBeNull()
  expect(writes).toHaveLength(0)
})

it('退役对话框取消不发请求', async () => {
  const { writes } = mount()
  await action(H.retire)
  submit(msg.common.cancel)
  await closed()
  expect(writes).toHaveLength(0)
})

it('退役原因不填也能提交', async () => {
  const { writes } = mount({ write: () => Response.json(host) })
  await action(H.retire)
  submit(H.retireOk)
  await closed()
  expect(writes).toHaveLength(1)
  expect(writes[0]).toMatchObject({
    method: 'PUT',
    path: target + '/h1/lifecycle',
    body: { status: 'retired' },
  })
})

it('使用用途按服务端字节边界拦截，修改后只提交一次', async () => {
  const { writes } = mount({ detail: true, write: () => Response.json(record) })
  await open(U.register)
  for (const value of ['', '测'.repeat(801)]) {
    type('purpose', value)
    submit(U.register)
    await focus('purpose')
    expect(writes).toHaveLength(0)
  }
  type('purpose', '测'.repeat(800))
  submit(U.register)
  await closed()
  expect(writes).toHaveLength(1)
})

it('归还仅收到未显示字段时，保留原有说明，安全提示可聚焦', async () => {
  mount({ detail: true, usage: record, write: () => invalid('hostId', 'requestId', 'extraSafe') })
  await open(U.giveBack)
  type('reason', '完成联调')
  submit(U.giveBack)
  await screen.findByText(M.hidden)
  await waitFor(() => expect(document.activeElement?.textContent).toBe(M.hidden))
  expect(field('reason').getAttribute('aria-invalid')).toBeNull()
  expect(field('reason').value).toBe('完成联调')
  expect(document.body.textContent).not.toContain('extraSafe')
})

it('主机详情的分区不套框：单表分区和使用记录铺满右栏，执行记录的匹配说明只写在表脚一处', async () => {
  const D = msg.assets.hostDetail
  const { go } = mount({ detail: true })
  await screen.findByText(D.usage.records)
  // 使用登记：上面是“当前使用”，下面的使用记录是填满右栏的表，不是缩进在内边距里的表
  expect(document.querySelector('[data-table-frame=inset]')).toBeNull()
  expect(document.querySelector('[data-table-frame]')).toBeTruthy()
  for (const section of ['services', 'processes', 'history']) {
    await go(`${page}/h1/${section}`)
    await waitFor(() => expect(document.querySelector('[data-table-frame]')).toBeTruthy())
    expect(document.querySelector('[data-table-frame=inset]')).toBeNull()
  }
  await go(`${page}/h1/runs`)
  await screen.findByText(D.runs.empty)
  expect(screen.getAllByText(D.runs.note)).toHaveLength(1)
})

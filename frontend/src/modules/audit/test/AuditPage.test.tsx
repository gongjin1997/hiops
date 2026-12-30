import { afterEach, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryRouter, RouterProvider } from '@/lib/router'

import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { formatAuditAction } from '@/lib/audit/format'
import { AuditPage } from '../pages/AuditPage'

const row = {
  id: 708,
  projectId: 'lab',
  occurredAt: '2026-12-17T12:00:00Z',
  actorId: 'u1',
  actorName: '验收管理',
  actorType: 'user',
  action: 'cmdb.host.create',
  resourceType: 'cmdb',
  resourceId: 'audit-host',
  outcome: 'success',
  sourceIp: '127.0.0.1',
  requestId: 'req-host',
  verificationStatus: 'verified',
}
const head = { items: [row], first: 'start', total: 2, hasMore: true, next: 'next' }
const tail = {
  items: [{ ...row, id: 700, actorName: '实施人员' }],
  first: 'start',
  total: 0,
  hasMore: false,
}

function mount(first: typeof head | typeof tail = head) {
  const calls: URLSearchParams[] = []
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(authKeys.bootstrap, { site: { timezone: 'Asia/Shanghai' } })
  client.setQueryData(authKeys.me, { user: { id: 'u1', subjectType: 'user' } })
  client.setQueryData(envKeys.list, [{ id: 'lab', name: '验收' }])
  client.setQueryData(authKeys.navigation('lab'), {
    environmentId: 'lab',
    permissions: ['audit.log:read'],
  })
  vi.stubGlobal(
    'fetch',
    vi.fn(async (url: string) => {
      const params = new URL(url, 'https://fixture.invalid').searchParams
      calls.push(params)
      return Response.json(params.get('before') === 'next' ? tail : first)
    }),
  )
  const router = createMemoryRouter([{ path: '/console/env/:env/audit', element: <AuditPage /> }], {
    initialEntries: ['/console/env/lab/audit?range=all&resourceType=cmdb'],
  })
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  )
  return calls
}

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

it('详情分别展示源记录编号和请求编号', async () => {
  mount()
  fireEvent.click(await screen.findByRole('button', { name: formatAuditAction(row.action) }))
  expect(await screen.findByText('请求编号')).toBeTruthy()
  expect(screen.getByText('req-host')).toBeTruthy()
  expect(screen.getByText('记录编号')).toBeTruthy()
  expect(screen.getByText('708')).toBeTruthy()
})

it('全部时间翻回首屏沿用原记录范围，手动刷新才读取新范围', async () => {
  const calls = mount()
  await screen.findByText('验收管理')
  fireEvent.click(screen.getByText('下一页'))
  await screen.findByText('实施人员')
  fireEvent.click(screen.getByText('上一页'))
  await screen.findByText('验收管理')
  expect(calls.map((q) => q.get('before'))).toEqual([null, 'next', 'start'])
  fireEvent.click(screen.getByRole('button', { name: /刷新/ }))
  await waitFor(() => expect(calls).toHaveLength(4))
  expect(calls[3].has('before')).toBe(false)
  expect(calls.every((q) => q.get('resourceType') === 'cmdb')).toBe(true)
})

it('服务端缺少首屏范围时可以看详情，不能从新范围导出', async () => {
  mount({ ...head, first: '' })
  await screen.findByText('验收管理')
  expect(screen.getByRole('button', { name: '导出全部' })).toHaveProperty('disabled', true)
})

it('“更多筛选”里的文字条件先填好，点“查询”一次都带上', async () => {
  const calls = mount()
  await screen.findByText('验收管理')
  fireEvent.click(screen.getByRole('button', { name: /更多筛选/ }))
  const filters = { actor: '验收管理', object: 'audit-host', action: 'cmdb.host.create' }
  const labels = { actor: '操作人名称或编号', object: '对象名称或编号', action: '动作' }
  for (const [key, value] of Object.entries(filters)) {
    const box = await screen.findByRole('textbox', { name: labels[key as keyof typeof labels] })
    fireEvent.change(box, { target: { value } })
    expect(box.isConnected).toBe(true)
  }
  expect(calls).toHaveLength(1)
  fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: '查询' }))
  await waitFor(() => expect(calls).toHaveLength(2))
  expect(Object.fromEntries(calls.at(-1)!)).toMatchObject({ ...filters, resourceType: 'cmdb' })
})

it('搜索生效后输入框还是原来那个，能接着打字', async () => {
  const calls = mount()
  await screen.findByText('验收管理')
  const box = screen.getByPlaceholderText('搜索操作人、动作或对象')
  box.focus()
  fireEvent.change(box, { target: { value: 'cmdb' } })
  fireEvent.keyDown(box, { key: 'Enter' })
  await waitFor(() => expect(calls.at(-1)?.get('q')).toBe('cmdb'))
  await screen.findByText('验收管理')
  expect(document.activeElement).toBe(box)
})

it('没有附带数据的记录写一句说明，不放空编辑器', async () => {
  mount()
  fireEvent.click(await screen.findByRole('button', { name: formatAuditAction(row.action) }))
  expect(await screen.findByText('这次操作没有附带数据')).toBeTruthy()
})

it('动作名都带动词', () => {
  expect(formatAuditAction('observe.check.run')).toBe('试运行服务检查')
  expect(formatAuditAction('execution.retry')).toBe('执行记录 · 重试')
})

it('在续页刷新只读新的首页，不用旧游标发起中间请求', async () => {
  const calls = mount()
  await screen.findByText('验收管理')
  fireEvent.click(screen.getByText('下一页'))
  await screen.findByText('实施人员')
  fireEvent.click(screen.getByRole('button', { name: '刷新' }))
  await screen.findByText('验收管理')
  expect(calls.map((q) => q.get('before'))).toEqual([null, 'next', null])
})

it('审计等待下一页时保留旧行，暂时不能查看、重复翻页或导出旧范围', async () => {
  mount()
  const previous = await screen.findByText('验收管理')
  let finish!: (r: Response) => void
  const requested = vi.fn(
    () =>
      new Promise<Response>((resolve) => {
        finish = resolve
      }),
  )
  vi.stubGlobal('fetch', requested)
  fireEvent.click(screen.getByText('下一页'))
  await waitFor(() => expect(requested).toHaveBeenCalledOnce())
  expect(screen.getByText('验收管理')).toBe(previous)
  await waitFor(() => expect(previous.closest('[aria-busy="true"]')).toBeTruthy())
  expect(
    (screen.getByRole('button', { name: formatAuditAction(row.action) }) as HTMLButtonElement)
      .disabled,
  ).toBe(true)
  expect((screen.getByRole('button', { name: '导出全部' }) as HTMLButtonElement).disabled).toBe(
    true,
  )
  expect(screen.queryByText('下一页')).toBeNull()
  finish(Response.json(tail))
  const next = await screen.findByText('实施人员')
  expect(next.closest('[aria-busy="true"]')).toBeNull()
  expect(screen.queryByText('验收管理')).toBeNull()
})

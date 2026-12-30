// DEF-FE-06 回归测试：数据字典右侧表格默认隐藏次要列并接入列设置，避免 1280 横向溢出。
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { fieldEl } from '@/testing/field'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryRouter, RouterProvider } from '@/lib/router'

import { TestShell } from '@/testing/shell'
import { stubPhone } from '@/testing/phone'
import { NARROW_PANE, stubTableWidth } from '@/testing/table'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import L from '../dictionary/messages.json'
import { DictionaryPage } from '../pages/DictionaryPage'

const PERMS = ['config.item:read', 'config.dictionary:write']

beforeEach(() => stubTableWidth(NARROW_PANE))
afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

describe('DEF-FE-06：数据字典右侧表格 1280 列宽收口', () => {
  it('默认只展示编码、内容、取值与操作列，次要列收进列设置', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () =>
        Response.json({
          environmentId: 'lab',
          namespace: 'platform',
          page: 1,
          total: 2,
          items: [
            {
              id: 'cat-1',
              namespace: 'platform',
              parentCode: '0',
              code: 'filePermission',
              name: '文件权限编码',
            },
            {
              id: 'item-1',
              namespace: 'platform',
              parentCode: 'filePermission',
              code: '0644',
              name: '-rw-r--r--',
              value: '0644',
              description: '默认文件权限',
              orderNum: 1,
            },
          ],
        }),
      ),
    )
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    client.setQueryData(authKeys.me, {
      user: { id: 'u1', name: '管理员', username: 'admin', isAdmin: true, subjectType: 'user' },
      platformPermissions: PERMS,
      envPermissions: PERMS,
    })
    client.setQueryData(envKeys.list, [
      {
        id: 'lab',
        name: '实施验证',
        class: 'staging',
        level: 'manage',
        selected: true,
      },
    ])
    client.setQueryData(authKeys.navigation('lab'), {
      environmentId: 'lab',
      items: [],
      permissions: PERMS,
      envPermissions: PERMS,
      platformPermissions: PERMS,
    })
    const router = createMemoryRouter(
      [{ path: '/console/env/:env/config/dictionary', element: <DictionaryPage /> }],
      {
        initialEntries: ['/console/env/lab/config/dictionary'],
      },
    )

    const { container } = render(
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    )

    expect(await screen.findByText('-rw-r--r--')).toBeTruthy()
    const headers = Array.from(container.querySelectorAll('thead th')).map((th) =>
      th.textContent?.trim(),
    )
    expect(headers).toEqual(['编码', '内容', '取值', '操作'])
    expect(headers).not.toContain('说明')
    expect(headers).not.toContain('扩展字段')
    expect(headers).not.toContain('排序')
    expect(headers).not.toContain('是否加密')
  })
})

function directory(
  reply: (request: RequestInit) => Response,
  prepare?: (client: QueryClient) => void,
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.me, { user: { id: 'u1' } })
  client.setQueryData(envKeys.list, [{ id: 'lab' }])
  client.setQueryData(authKeys.navigation('lab'), { environmentId: 'lab', permissions: PERMS })
  prepare?.(client)
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
  vi.stubGlobal('fetch', async (_url: string, request: RequestInit) => reply(request))
  const router = createMemoryRouter(
    [{ path: '/console/env/:env/config/dictionary', element: <DictionaryPage /> }],
    { initialEntries: ['/console/env/lab/config/dictionary?space=delivery'] },
  )
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </TestShell>,
  )
}

const category = { id: 'parent', code: 'g', parentCode: '0', name: '新分类', namespace: 'delivery' }
const child = {
  id: 'child',
  code: 'c',
  parentCode: 'g',
  name: '新增字典项',
  namespace: 'delivery',
}
const response = (items: unknown[]) =>
  Response.json({
    environmentId: 'lab',
    namespace: 'delivery',
    page: 1,
    total: items.length,
    items,
  })

it('环境列表后台复核时进入字典，等待复核后自动读取', async () => {
  const read = vi.fn(() => response([category, child]))
  let resolve!: (list: { id: string }[]) => void
  const loading = new Promise<{ id: string }[]>((done) => {
    resolve = done
  })
  directory(read, (client) => {
    void client.fetchQuery({ queryKey: envKeys.list, staleTime: 0, queryFn: () => loading })
  })
  expect(read).not.toHaveBeenCalled()
  await act(async () => {
    resolve([{ id: 'lab' }])
  })
  expect(await screen.findByText(child.name)).toBeTruthy()
  expect(screen.queryByText(L.denied)).toBeNull()
  expect(read).toHaveBeenCalledOnce()
})

it('手机收起分类后仍可辨认当前字典空间', async () => {
  stubPhone()
  directory(() => response([category, child]))
  expect(await screen.findByRole('button', { name: /交付空间.*新分类/ })).toBeTruthy()
})

it('空交付空间导入后回读失败保留回执，再次核对只读不重传并定位子项', async () => {
  let writes = 0
  let reads = 0
  directory((request) => {
    if (request.method === 'POST') {
      writes++
      return Response.json(
        {
          environmentId: 'lab',
          namespace: 'delivery',
          imported: 2,
          items: [
            { id: child.id, code: child.code, row: 2 },
            { id: category.id, code: category.code, row: 3 },
          ],
        },
        { status: 201 },
      )
    }
    reads++
    if (!writes) return response([])
    return reads === 2
      ? Response.json({ error: { message: '读取失败' } }, { status: 500 })
      : response([child, category])
  })
  const open = await screen.findByRole('button', { name: L.import })
  await waitFor(() => expect(open.hasAttribute('disabled')).toBe(false))
  fireEvent.click(open)
  const drawer = await screen.findByRole('dialog')
  const input = drawer.querySelector('input[type=file]')!
  fireEvent.change(input, { target: { files: [new File(['book'], 'sample.xlsx')] } })
  await screen.findByText('sample.xlsx')
  fireEvent.click(within(drawer).getByRole('button', { name: '取消' }))
  fireEvent.click(await screen.findByRole('button', { name: '继续编辑' }))
  expect(writes).toBe(0)
  expect(within(drawer).getByText('sample.xlsx')).toBeTruthy()
  fireEvent.click(within(drawer).getByRole('button', { name: L.add }))
  await screen.findByText(L.readback)
  fireEvent.click(screen.getByRole('button', { name: L.again }))
  fireEvent.click(await screen.findByRole('button', { name: L.locate }))
  expect(await screen.findByText(child.name)).toBeTruthy()
  expect([writes, reads]).toEqual([1, 3])
})

it('交付新建按父编码关联，分别保存取值和第一个扩展字段', async () => {
  const writes: Record<string, unknown>[] = []
  directory((request) => {
    if (request.method === 'POST') {
      const body = JSON.parse(String(request.body))
      writes.push(body)
      return Response.json({ ...body, id: 'reading-id' }, { status: 201 })
    }
    return response(
      writes.length ? [category, child, { ...writes[0], id: 'reading-id' }] : [category, child],
    )
  })
  await screen.findByText(child.name)
  fireEvent.click(screen.getByRole('button', { name: '新建字典项' }))
  const drawer = await screen.findByRole('dialog')
  for (const [key, value] of Object.entries({
    code: 'reading',
    name: '交付记录',
    value: '原始值',
    extValue1: '扩展说明',
  })) {
    fireEvent.change(fieldEl(key, drawer)!, { target: { value } })
  }
  fireEvent.click(within(drawer).getByRole('button', { name: '创建' }))
  await waitFor(() => expect(writes).toHaveLength(1))
  expect(writes[0]).toMatchObject({
    namespace: 'delivery',
    parentCode: category.code,
    code: 'reading',
    value: '原始值',
    extValue1: '扩展说明',
  })
  expect(writes[0]).not.toHaveProperty('parentId')
  expect(await screen.findByText('交付记录')).toBeTruthy()
})

it('受保护的交付字典项仅更新名称与排序，编码不可改且不回填任何受保护字段', async () => {
  const locked = {
    ...child,
    type: 'pwd',
    encrypted: true,
    value: 'hidden-fixture',
    description: 'hidden-fixture',
  }
  const updates: Record<string, unknown>[] = []
  directory((request) => {
    if (request.method === 'PUT') {
      updates.push(JSON.parse(String(request.body)))
      return Response.json({ ...locked, name: '改名' })
    }
    return response([category, locked])
  })
  await screen.findByText('已加密')
  fireEvent.click(screen.getByRole('button', { name: '编辑' }))
  const drawer = await screen.findByRole('dialog')
  expect(fieldEl('code', drawer)?.hasAttribute('disabled')).toBe(true)
  expect(fieldEl('value', drawer)).toBeNull()
  expect(document.body.innerHTML).not.toContain('hidden-fixture')
  fireEvent.change(fieldEl('name', drawer)!, { target: { value: '改名' } })
  fireEvent.click(within(drawer).getByRole('button', { name: '保存' }))
  await waitFor(() =>
    expect(updates).toEqual([
      {
        name: '改名',
      },
    ]),
  )
})

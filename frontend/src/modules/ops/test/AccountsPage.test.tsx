import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { fieldEl } from '@/testing/field'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { AccountsPage } from '../pages/AccountsPage'
import { ConfirmProvider } from '@/kit'
import { msg } from '@/i18n'

const env = 'main'
const home = '/console/env/main/ops/accounts'
const grants = ['ops.record:read', 'ops.account:write']
const nav = (permissions = grants, environmentId = env) => ({ environmentId, permissions })
const identity = (id: string) => ({ user: { id, subjectType: 'user' } })
const item = {
  id: 'mem-id',
  envId: env,
  name: '维护账号',
  username: 'runner',
  authKind: 'os_user',
  description: '值班',
  hasSecret: false,
}
const failure = (names: string[], status = 422) =>
  Response.json(
    {
      error: {
        message: 'untrusted',
        details: { fields: names.map((field) => ({ field, message: 'raw-error' })) },
      },
    },
    { status },
  )
const success = (patch: object = {}) => Response.json({ ...item, ...patch }, { status: 201 })
const hold = () => {
  let resolve!: (value: Response) => void
  const promise = new Promise<Response>((done) => {
    resolve = done
  })
  return { resolve, promise }
}
const reads: string[] = []
const writes: string[] = []

function mount(create: () => Response | Promise<Response>, permissions = grants, initial = home) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.me, identity('user-a'))
  client.setQueryData(authKeys.navigation(env), nav(permissions))
  client.setQueryData(authKeys.navigation('lab'), nav(grants, 'lab'))
  client.setQueryData(envKeys.list, [
    { id: env, appId: 'one' },
    { id: 'lab', appId: 'two' },
  ])
  let saved = false
  vi.stubGlobal('fetch', async (path: string, init: RequestInit) => {
    const uri = new URL(path, 'http://localhost')
    if (init.method === 'GET') {
      reads.push(uri.pathname)
      if (uri.searchParams.get('page') === '2') {
        const old = {
          ...item,
          id: 'old',
          username: 'other',
          name: '原有记录',
          updatedAt: '2026-12-01T00:00:00Z',
        }
        return Response.json({ items: [old], page: 2, pageSize: 20, total: 21 })
      }
      const items =
        saved && uri.pathname.includes('/main/')
          ? [{ ...item, updatedAt: '2026-12-01T00:00:00Z' }]
          : []
      return Response.json({ items, total: items.length, page: 1, pageSize: 20 })
    }
    if (init.method !== 'POST') throw new Error('unexpected write')
    writes.push(uri.pathname)
    const response = await create()
    if (response.ok) saved = true
    return response
  })
  const router = createMemoryRouter(
    [{ path: '/console/env/:env/ops/accounts', element: <AccountsPage /> }],
    { initialEntries: [initial] },
  )
  render(
    <QueryClientProvider client={client}>
      <TestShell>
        <ConfirmProvider>
          <RouterProvider router={router} />
        </ConfirmProvider>
      </TestShell>
    </QueryClientProvider>,
  )
  return { router, client }
}
const dialog = () => within(screen.getByRole('dialog'))
const field = (name: string) => fieldEl(name) as HTMLInputElement
const fill = (name: string, value: string) => fireEvent.change(field(name), { target: { value } })
const save = () => fireEvent.click(dialog().getByRole('button', { name: '保存' }))
async function open() {
  fireEvent.click(await screen.findByRole('button', { name: '新建执行账号' }))
  await screen.findByRole('dialog')
  fill('name', '维护账号')
  fill('username', 'runner')
  fill('description', '值班')
}

beforeEach(() => {
  reads.length = 0
  writes.length = 0
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

it.each(['name', 'username'])('空白 %s 不提交并定位', async (key) => {
  mount(() => success())
  await open()
  fill(key, '  ')
  save()
  await waitFor(() => expect(document.activeElement === field(key)).toBe(true))
  expect(writes).toEqual([])
  expect(field('description').value).toBe('值班')
})
it.each([
  ['name', 'username'],
  ['username', 'name'],
])('422 两项按返回首项 %s 聚焦，保稿更正后仅重提一次', async (first, second) => {
  mount(() => (writes.length === 1 ? failure([first, second]) : success()))
  await open()
  save()
  await screen.findByText('请填写账号名称')
  await screen.findByText('请填写系统用户名')
  await waitFor(() => expect(document.activeElement === field(first)).toBe(true))
  expect(field('description').value).toBe('值班')
  expect(field('username').value).toBe('runner')
  expect(document.body.textContent).not.toContain('raw-error')
  fill('name', ' 维护账号 ')
  fill('username', ' runner ')
  save()
  await screen.findByText('执行账号已创建')
  await screen.findByText('runner')
  expect(writes).toEqual(Array(2).fill('/api/v1/environments/main/ops/accounts'))
  expect(reads.length).toBeGreaterThanOrEqual(2)
})

it.each([[], ['secret'], ['other'], ['name', 'bad.field']].map((fields) => ({ fields })))(
  '不能映射的反馈在抽屉中可见 %#',
  async ({ fields }) => {
    mount(() => failure(fields))
    await open()
    save()
    await dialog().findByText('表单已变更，请重新核对')
    if (fields.includes('name')) await screen.findByText('请填写账号名称')
    expect(document.body.textContent).not.toContain('untrusted')
    expect(field('description').value).toBe('值班')
  },
)
it('只读无创建入口', async () => {
  mount(() => success(), ['ops.record:read'])
  await screen.findByText('还没有执行账号')
  expect(screen.queryByText('新建执行账号')).toBeNull()
  expect(writes).toEqual([])
})
it.each(['user', 'env', 'permission', 'app'])(
  '已发请求在 %s 切换后迟回，旧结果不提示成功或自动重发',
  async (key) => {
    const delayed = hold()
    const { client, router } = mount(() => delayed.promise)
    await open()
    save()
    await waitFor(() => expect(writes.length).toBe(1))
    await act(async () => {
      if (key === 'user') client.setQueryData(authKeys.me, identity('user-b'))
      if (key === 'env') await router.navigate('/console/env/lab/ops/accounts')
      if (key === 'permission')
        client.setQueryData(authKeys.navigation(env), nav(['ops.record:read']))
      if (key === 'app') client.setQueryData(envKeys.list, [{ id: env, appId: 'other' }])
    })
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    await act(async () => {
      delayed.resolve(success())
      await delayed.promise
    })
    expect(screen.queryByText('执行账号已创建')).toBeNull()
    expect(screen.queryByText('runner')).toBeNull()
    expect(writes.length).toBe(1)
  },
)
it('并发点击只提交一次，错环境响应不关闭或重发', async () => {
  const pending = hold()
  mount(() => pending.promise)
  await open()
  save()
  save()
  await waitFor(() => expect(writes).toHaveLength(1))
  await act(async () => {
    pending.resolve(success({ envId: 'else' }))
    await pending.promise
  })
  await dialog().findByRole('alert')
  expect(field('name').value).toBe('维护账号')
  expect(writes).toHaveLength(1)
})
it('A-12：新建只登记系统用户，不再提供口令或私钥，提交为系统用户切换且不带凭据', async () => {
  let body: Record<string, unknown> = {}
  mount(() => success())
  const stubbed = globalThis.fetch
  vi.stubGlobal('fetch', async (path: string, init: RequestInit) => {
    if (init.method === 'POST') body = JSON.parse(String(init.body)) as Record<string, unknown>
    return stubbed(path, init)
  })
  await open()
  expect(dialog().queryByText('凭据类型')).toBeNull()
  expect(field('secret')).toBeNull()
  expect(dialog().getByText(msg.ops.accounts.osUserOnly)).toBeTruthy()
  save()
  await waitFor(() => expect(writes).toHaveLength(1))
  expect(body.authKind).toBe('os_user')
  expect('secret' in body).toBe(false)
})

it('在筛选后的第二页新建，清除原检索并回到首页按新编号回读', async () => {
  const { router } = mount(() => success(), grants, home + '?page=2&q=other')
  await screen.findByText('原有记录')
  await open()
  save()
  await screen.findByText('执行账号已创建')
  await screen.findByText('runner')
  expect(router.state.location.search).toBe('')
  expect(document.querySelector('tr[data-row-key="mem-id"]')).toBeTruthy()
  expect(document.querySelector('tr[data-row-key="old"]')).toBeNull()
  expect(writes).toEqual(['/api/v1/environments/main/ops/accounts'])
})

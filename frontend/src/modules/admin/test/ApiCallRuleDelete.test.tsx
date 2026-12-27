// 删除接口调用规则（D61，页面设计「环境管理」）：删除在“更多”里，确认框写明凭据清掉、记录保留、名称可再用；
// 失败的提示留在确认框里，成功后这一行消失；只读成员没有删除。
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { fieldEl } from '@/testing/field'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { authKeys } from '@/lib/auth'
import { msg } from '@/i18n'
import { ConfirmProvider } from '@/kit'
import { EnvApiCallSection } from '../sections/EnvApiK8sFilesSection'

const A = msg.admin.env.apicall

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

const initial = [
  {
    id: 'r1',
    appId: 'a',
    name: '订单回调',
    httpsPrefix: 'https://order.example/api/',
    authType: 'bearer',
    hasCredentials: true,
  },
  {
    id: 'r2',
    appId: 'a',
    name: '库存查询',
    httpsPrefix: 'https://stock.example/api/',
    authType: 'none',
    hasCredentials: false,
  },
]

function mount(permissions: string[], refuse = { value: false }) {
  let rules = [...initial]
  const deletes: string[] = []
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(authKeys.navigation('a'), {
    environmentId: 'a',
    permissions,
    platformPermissions: [],
    envPermissions: permissions,
  })
  vi.stubGlobal('fetch', async (url: string, init?: RequestInit) => {
    const u = new URL(url, 'http://local')
    if ((init?.method ?? 'GET') === 'DELETE') {
      deletes.push(u.pathname)
      if (refuse.value)
        return Response.json({ error: { message: '接口调用规则不存在' } }, { status: 422 })
      const id = decodeURIComponent(u.pathname.split('/').pop() ?? '')
      rules = rules.filter((r) => r.id !== id)
      return Response.json({ deleted: id })
    }
    if (u.pathname.endsWith('/environments/a/api-call-rules'))
      return Response.json({ items: rules })
    return Response.json({ error: { message: 'not found' } }, { status: 404 })
  })
  const router = createMemoryRouter(
    [{ path: '/console/admin/environments/:id/apicall', element: <EnvApiCallSection envId="a" /> }],
    {
      initialEntries: ['/console/admin/environments/a/apicall'],
    },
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
  return deletes
}

const rowOf = async (name: string) =>
  within((await screen.findByText(name)).closest('tr') as HTMLElement)

it('接口规则空表单保存先定位必填项，修改后取消可继续编辑', async () => {
  mount(['env.settings:read', 'env.settings:write'])
  await screen.findByText('订单回调')
  fireEvent.click(screen.getByRole('button', { name: A.add }))
  const dialog = within(await screen.findByRole('dialog'))
  fireEvent.click(dialog.getByRole('button', { name: msg.admin.common.save }))
  await dialog.findByText(A.nameRequired)
  const name = fieldEl('name') as HTMLInputElement
  await waitFor(() => expect(document.activeElement).toBe(name))
  fireEvent.change(name, { target: { value: '通知回调' } })
  fireEvent.click(dialog.getByRole('button', { name: msg.common.cancel }))
  fireEvent.click(await screen.findByRole('button', { name: msg.common.continueEditing }))
  await waitFor(() => expect(screen.queryByText(msg.common.leaveTitle)).toBeNull())
  expect(fieldEl('name')).toBe(name)
  expect(name.value).toBe('通知回调')
})

describe('删除接口调用规则（D61）', () => {
  it('确认框写明凭据清掉、记录保留；失败留在确认框，成功后行消失', async () => {
    const refuse = { value: true }
    const deletes = mount(['env.settings:read', 'env.settings:write'], refuse)
    fireEvent.click((await rowOf('订单回调')).getByRole('button', { name: /更多/ }))
    fireEvent.click(await screen.findByRole('menuitem', { name: msg.admin.common.delete }))

    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByText(A.deleteTitle('订单回调'))).toBeTruthy()
    expect(
      within(dialog).getByText(/保存的凭据会一并清掉；规则记录保留，名称可以再用/),
    ).toBeTruthy()

    fireEvent.click(within(dialog).getByRole('button', { name: msg.admin.common.delete }))
    expect(await within(dialog).findByText('接口调用规则不存在')).toBeTruthy()
    expect(deletes).toEqual(['/api/v1/environments/a/api-call-rules/r1'])

    refuse.value = false
    fireEvent.click(within(dialog).getByRole('button', { name: msg.admin.common.delete }))
    await waitFor(() => expect(screen.queryByText('订单回调')).toBeNull())
    expect(screen.getByText('库存查询')).toBeTruthy()
    expect(deletes).toEqual([
      '/api/v1/environments/a/api-call-rules/r1',
      '/api/v1/environments/a/api-call-rules/r1',
    ])
    expect(await screen.findByText(msg.admin.common.deleted)).toBeTruthy()
  })

  it('只读成员没有删除', async () => {
    mount(['env.settings:read'])
    const row = await rowOf('订单回调')
    expect(row.queryByRole('button', { name: /更多/ })).toBeNull()
    expect(row.queryByRole('button', { name: msg.admin.common.delete })).toBeNull()
  })
})

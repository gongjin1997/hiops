import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { msg } from '@/i18n'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { setUnauthenticatedHandler } from '@/lib/request/client'
import { scriptRegistryKey } from '@/domain/Scripts/registry'
import { ScriptsPage } from '../../pages/ScriptsPage'
import type { DetailLabels } from '../page'
const env = 'main'
const path = '/api/v1/environments/main/ops/scripts'
export const script = { id: 'id + 1', sha256: 'a'.repeat(64), revision: 7, name: '同名脚本' }
export const row = {
  ...script,
  scriptName: script.name,
  envId: env,
  status: 'approved',
  type: 'shell',
}
export const cursor = 'opaque+/=%'
export const fail = (status: number, field = 'cursor') =>
  Response.json({ error: { message: 'private-marker', details: { field } } }, { status })
export const click = async (name: string) =>
  fireEvent.click(await screen.findByRole('button', { name }))

type Case = {
  path: 'template-references' | 'node-status'
  permission: string
  labels: DetailLabels
  response: object
  firstId: string
  nextItem: object
  nextId: string
  previousLabel: string
}

/** 两个详情抽屉共用同一套翻页、搜索、权限变更和迟回检查。 */
export function testScriptDetails({
  path: suffix,
  permission,
  labels: L,
  response,
  firstId,
  nextItem,
  nextId,
  previousLabel,
}: Case) {
  const rights = ['ops.record:read', permission]
  const endpoint = path + '/id%20%2B%201/' + suffix
  const firstPage = () => Response.json({ ...response, nextCursor: cursor })
  const calls: { url: URL; init: RequestInit }[] = []
  const pages = () => calls.filter((c) => c.url.pathname === endpoint)
  const search = (value: string) =>
    fireEvent.change(screen.getByLabelText(L.search), { target: { value } })
  const nav = (permissions = rights) => ({ environmentId: env, permissions })

  // 搜索防抖按虚拟时钟校验。请求与结果渲染仍由真实的查询组件处理。
  function searchAfterPause(value: string) {
    const before = pages().length
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
    try {
      search(value)
      act(() => {
        vi.advanceTimersByTime(299)
      })
      expect(pages()).toHaveLength(before)
      act(() => {
        vi.advanceTimersByTime(1)
      })
      expect(pages()).toHaveLength(before + 1)
    } finally {
      vi.useRealTimers()
    }
  }

  function mount(
    reply: (q: URLSearchParams) => Response | Promise<Response> = firstPage,
    permissions = rights,
    patch = {},
  ) {
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Infinity } },
    })
    client.setQueryData(envKeys.list, [{ id: env }, { id: 'other' }])
    client.setQueryData(authKeys.me, { user: { id: 'member', subjectType: 'user' } })
    client.setQueryData(authKeys.navigation(env), nav(permissions))
    client.setQueryData(authKeys.navigation('other'), { environmentId: 'other', permissions: [] })
    vi.stubGlobal('fetch', async (input: string, init: RequestInit) => {
      const url = new URL(input, 'http://localhost')
      calls.push({ url, init })
      if (url.pathname === path) return Response.json({ items: [{ ...row, ...patch }] })
      if (url.pathname === endpoint) return reply(url.searchParams)
      return fail(404)
    })
    const router = createMemoryRouter(
      [{ path: '/console/env/:env/ops/scripts', element: <ScriptsPage /> }],
      { initialEntries: ['/console/env/main/ops/scripts'] },
    )
    render(
      <TestShell>
        <QueryClientProvider client={client}>
          <RouterProvider router={router} />
        </QueryClientProvider>
      </TestShell>,
    )
    return { client, router }
  }

  beforeEach(() => {
    calls.length = 0
    const style = window.getComputedStyle.bind(window)
    vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
  })
  afterEach(() => {
    cleanup()
    vi.restoreAllMocks()
    vi.unstubAllGlobals()
    setUnauthenticatedHandler(null)
    expect(
      calls.every((c) => c.init.method === 'GET' && [path, endpoint].includes(c.url.pathname)),
    ).toBe(true)
  })

  it('显式打开才按编号读取，游标原样续传，改查询回首页', async () => {
    mount((q) =>
      q.has('cursor') ? Response.json({ ...response, items: [nextItem] }) : firstPage(),
    )
    await screen.findByText(row.scriptName)
    expect(pages()).toHaveLength(0)
    await click(L.action)
    await screen.findByText(firstId)
    await click(msg.common.nextPage)
    await screen.findByText(nextId)
    searchAfterPause('  End %_Template  ')
    await screen.findByText(firstId)
    expect(pages().map((c) => Object.fromEntries(c.url.searchParams))).toEqual([
      { limit: '20' },
      { limit: '20', cursor },
      { limit: '20', q: 'End %_Template' },
    ])
    expect(
      pages().every((c) => new Headers(c.init.headers).get('cache-control') === 'no-store'),
    ).toBe(true)
  })

  it('输入期间先撤旧结果，选词后回车只查最终值', async () => {
    mount()
    await click(L.action)
    await screen.findByText(firstId)
    const field = screen.getByLabelText(L.search)
    fireEvent.compositionStart(field)
    search('mo')
    fireEvent.keyDown(field, { key: 'Enter', code: 'Enter', keyCode: 13 })
    expect(screen.queryByText(firstId)).toBeNull()
    expect(pages()).toHaveLength(1)
    search('模板')
    fireEvent.compositionEnd(field)
    fireEvent.keyDown(field, { key: 'Enter', code: 'Enter', keyCode: 13 })
    await screen.findByText(firstId)
    expect(pages().map((c) => c.url.searchParams.get('q'))).toEqual([null, '模板'])
  })

  it.each(rights)('缺少 %s 不查详情', async (missing) => {
    mount(
      firstPage,
      rights.filter((k) => k !== missing),
    )
    await waitFor(() =>
      expect(screen.queryByText(row.scriptName) || screen.queryByRole('status')).toBeTruthy(),
    )
    expect(screen.queryByText(L.action)).toBeNull()
    expect(pages()).toHaveLength(0)
  })

  it('续页 409 先重新读取脚本登记', async () => {
    mount((q) => (q.has('cursor') ? fail(409) : firstPage()))
    await click(L.action)
    await click(msg.common.nextPage)
    await screen.findByText(L.changed)
    expect(screen.queryByText(previousLabel)).toBeNull()
    await click(L.reload)
    await waitFor(() => expect(calls.filter((c) => c.url.pathname === path)).toHaveLength(2))
    expect(screen.queryByRole('dialog')).toBeNull()
  })

  it.each(['撤权', '主体', '主体类型', '环境', '修订', '状态', '搜索', '关闭'])(
    '%s 取消续页，迟回 401 不跳转',
    async (change) => {
      let finish!: (res: Response) => void
      const pending = new Promise<Response>((resolve) => {
        finish = resolve
      })
      const { client, router } = mount((q) => (q.has('cursor') ? pending : firstPage()))
      const redirect = vi.fn()
      setUnauthenticatedHandler(redirect)
      await click(L.action)
      await click(msg.common.nextPage)
      await waitFor(() => expect(pages()).toHaveLength(2))
      if (change === '撤权')
        act(() => {
          client.setQueryData(authKeys.navigation(env), nav(rights.slice(0, 1)))
        })
      if (change === '主体')
        act(() => {
          client.setQueryData(authKeys.me, { user: { id: 'other' } })
        })
      if (change === '主体类型')
        act(() => {
          client.setQueryData(authKeys.me, { user: { id: 'member', subjectType: 'another' } })
        })
      if (change === '环境') await act(() => router.navigate('/console/env/other/ops/scripts'))
      if (change === '修订')
        act(() => {
          client.setQueryData(scriptRegistryKey({ env, actor: 'member', subject: 'user' }), [
            { ...row, revision: 8 },
          ])
        })
      if (change === '状态')
        act(() => {
          client.setQueryData(scriptRegistryKey({ env, actor: 'member', subject: 'user' }), [
            { ...row, status: 'revoked' },
          ])
        })
      if (change === '搜索') search('name')
      if (change === '关闭')
        fireEvent.click(screen.getAllByRole('button', { name: msg.common.close }).at(-1)!)
      await waitFor(() => expect(pages()[1].init.signal?.aborted).toBe(true))
      await act(async () => {
        finish(fail(401))
        await pending
      })
      expect(redirect).not.toHaveBeenCalled()
      if (change !== '搜索') expect(screen.queryByRole('dialog')).toBeNull()
      expect(document.body.innerHTML).not.toContain('private-marker')
    },
  )

  return { mount, rights, firstPage, search, searchAfterPause, pages }
}

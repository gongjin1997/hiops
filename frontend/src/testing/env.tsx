// 把一个模块的路由挂到某个环境下，接口用假的回答。页面测试都从地址进来，和真实使用走同一条路。
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, cleanup, render } from '@testing-library/react'
import type { ComponentType } from 'react'
import { afterEach, beforeEach, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { TestShell } from './shell'

export interface Call {
  method: string
  /** 环境接口去掉 /api/v1/environments/{env}，其他接口去掉 /api/v1 */
  path: string
  query: URLSearchParams
  // eslint-disable-next-line @typescript-eslint/no-explicit-any
  body: any
  key: string | null
}

/** 回答：值原样当 JSON 返回，函数按请求算；返回 undefined 时接着找前一个同样匹配的回答。 */
type Answer = unknown

export const list = <T,>(items: T[]) => ({ items, total: items.length })

/** 已受理，结果要等：202。 */
export const accepted = (value: object) => Response.json(value, { status: 202 })

/** 服务端拒绝：message 是给人看的原因，fields 是出错的字段。 */
export function refuse(status: number, message = '', fields: Record<string, string> = {}) {
  const rows = Object.entries(fields).map(([field, text]) => ({ field, message: text }))
  return Response.json(
    {
      error: {
        code: status === 422 ? 'VALIDATION_FAILED' : 'FAILED',
        message,
        details: rows.length ? { fields: rows } : {},
      },
    },
    { status },
  )
}

const matches = (route: string, call: Call) => {
  const [method, pattern] = route.includes(' ') ? route.split(' ') : ['GET', route]
  if (method !== call.method) return false
  const want = pattern.split('/')
  const got = call.path.split('/')
  return want.length === got.length && want.every((part, i) => part === '*' || part === got[i])
}

export function mountEnv({
  page: Page,
  at,
  perms,
  routes = {},
  env = {},
}: {
  /** 模块的路由组件 */
  page: ComponentType
  /** 环境里的地址，例如 assets/hosts?q=web；系统管理的写整个地址，/console/admin/… */
  at: string
  perms: string[]
  /** 键是“方法 路径”，只写路径时是 GET；* 顶一段。没写到的查询回空列表。 */
  routes?: Record<string, Answer>
  env?: { class?: string; name?: string }
}) {
  const answers: [string, Answer][] = Object.entries(routes)
  const calls: Call[] = []
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity }, mutations: { retry: false } },
  })
  const grant = (own: string[], total = own, id = 'lab') =>
    client.setQueryData(authKeys.navigation(id), {
      environmentId: id,
      permissions: total,
      envPermissions: own,
    })
  client.setQueryData(authKeys.me, {
    user: { id: 'u1', name: '运维', isAdmin: false, subjectType: 'user' },
  })
  client.setQueryData(envKeys.list, [
    { id: 'lab', name: env.name ?? '实施验证', class: env.class ?? 'staging' },
    { id: 'next', name: '另一个环境', class: 'staging' },
  ])
  grant(perms)
  grant(perms, perms, 'next')
  // 不分环境的页面
  grant(perms, perms, '')

  vi.stubGlobal('fetch', async (input: string, init: RequestInit = {}) => {
    const url = new URL(input, 'http://local')
    const raw = init.body
    const call: Call = {
      method: (init.method ?? 'GET').toUpperCase(),
      path: url.pathname.replace('/api/v1', '').replace(/^\/environments\/[^/]+/, ''),
      query: url.searchParams,
      body: typeof raw === 'string' && raw ? JSON.parse(raw) : raw,
      key: new Headers(init.headers).get('Idempotency-Key'),
    }
    calls.push(call)
    for (let i = answers.length - 1; i >= 0; i--) {
      const [route, answer] = answers[i]
      if (!matches(route, call)) continue
      const value = await (typeof answer === 'function' ? answer(call) : answer)
      if (value === undefined) continue
      return value instanceof Response ? value : Response.json(value)
    }
    return Response.json(call.method === 'GET' ? list([]) : {})
  })

  const module = at.split('/')[0]
  const home = `/console/env/lab/`
  const router = createMemoryRouter(
    [
      { path: module ? `/console/env/:env/${module}/*` : '/console/admin/*', element: <Page /> },
      { path: '*', element: <p>别的页面</p> },
    ],
    { initialEntries: [module ? home + at : at] },
  )
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </TestShell>,
  )
  return {
    client,
    calls,
    /** 写操作，按发出的先后 */
    writes: () =>
      calls
        .filter((c) => c.method !== 'GET')
        .map(({ method, path, body }) => ({ method, path, body })),
    /** 某个地址读了几次 */
    reads: (path: string) => calls.filter((c) => c.method === 'GET' && c.path === path).length,
    /** 某个地址最近一次读的查询参数 */
    lastQuery: (path: string) =>
      Object.fromEntries(calls.filter((c) => c.method === 'GET' && c.path === path).at(-1)!.query),
    /** 改掉一个回答，后写的先用 */
    answer: (route: string, value: Answer) => answers.push([route, value]),
    go: (to: string) =>
      act(async () => {
        await router.navigate(to.startsWith('/') ? to : home + to)
      }),
    /** 现在的地址，去掉环境前缀 */
    at: () =>
      (router.state.location.pathname + router.state.location.search).replace(
        /^\/console\/env\/lab\//,
        '',
      ),
    /** 改权限：own 是这个环境里的，total 是合计 */
    grant: (own: string[], total?: string[]) => act(() => void grant(own, total)),
  }
}

beforeEach(() => {
  // jsdom 不支持读伪元素的样式，每次都会报一条错
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  window.localStorage.clear()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

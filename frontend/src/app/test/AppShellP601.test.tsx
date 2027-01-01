import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider, useQuery } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { useEffect, useState } from 'react'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, expect, it, vi } from 'vitest'
import { authApi, authKeys, type Me, type NavNode, type Navigation } from '@/lib/auth'
import { envKeys, type Environment } from '@/lib/env'
import { PERM_VERSION_HEADER, api, requestRaw, resetLastPermVersion } from '@/lib/request/client'
import { RequirePerm } from '@/kit'
import { AdminIndex, ConsoleIndex } from '../guards'
import { AppShell } from '../shell/AppShell'
import { UserMenu } from '../shell/UserMenu'
import { HelpManualPage } from '../help/HelpManualPage'
import { recordVisit } from '../shell/SearchPalette'

const ENV_PROD: Environment = {
  id: 'main',
  name: '华东生产',
  class: 'production',
  level: 'manage',
  maintenanceReadOnly: false,
  selected: true,
}
const ENV_DEV: Environment = {
  id: 'dev',
  name: '华北开发',
  class: 'development',
  level: 'operate',
  maintenanceReadOnly: false,
  selected: false,
}

const AUDIT_NODE: NavNode = {
  key: 'audit',
  name: '审计日志',
  defaultName: '审计日志',
  scope: 'environment',
  path: '/console/env/main/audit',
  showOrder: 110,
}
const HOME_NODE: NavNode = {
  key: 'overview',
  name: '运维总览',
  defaultName: '运维总览',
  scope: 'environment',
  path: '/console/env/main/home',
  showOrder: 10,
}
const OPS_MANAGE_NODE: NavNode = {
  key: 'ops',
  name: '运维作业',
  defaultName: '运维作业',
  scope: 'environment',
  path: '/console/env/main/ops',
  showOrder: 80,
  children: [
    {
      key: 'ops.dispatch',
      name: '文件分发',
      defaultName: '文件分发',
      scope: 'environment',
      path: '/console/env/main/ops/dispatch',
      showOrder: 10,
    },
    {
      key: 'ops.records',
      name: '执行记录',
      defaultName: '执行记录',
      scope: 'environment',
      path: '/console/env/main/ops/runs',
      showOrder: 40,
    },
  ],
}
const OPS_READ_NODE: NavNode = {
  ...OPS_MANAGE_NODE,
  children: [
    {
      key: 'ops.records',
      name: '执行记录',
      defaultName: '执行记录',
      scope: 'environment',
      path: '/console/env/main/ops/runs',
      showOrder: 40,
    },
  ],
}

function jsonWithVersion(body: unknown, version: string, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json', [PERM_VERSION_HEADER]: version },
  })
}

function stubMatchMedia(matcher: (query: string) => boolean) {
  Object.defineProperty(window, 'matchMedia', {
    writable: true,
    configurable: true,
    value: (query: string) => ({
      matches: matcher(query),
      media: query,
      onchange: null,
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
      addListener: vi.fn(),
      removeListener: vi.fn(),
      dispatchEvent: vi.fn(),
    }),
  })
}

let draftOpened = 0

function DraftFormPage() {
  const [text, setText] = useState('')
  useEffect(() => {
    draftOpened += 1
  }, [])
  return (
    <div>
      <label htmlFor="draft-input">草稿输入</label>
      <input id="draft-input" value={text} onChange={(e) => setText(e.target.value)} />
    </div>
  )
}

afterEach(() => {
  cleanup()
  localStorage.clear()
  resetLastPermVersion()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
  stubMatchMedia(() => false)
})

it('主动撤权（权限版本变化与失权响应）：已开页立即切无权限/不可访问，侧栏与搜索同步清理，合法页面不丢输入', async () => {
  stubMatchMedia(() => false)
  let permVersion = 'v1-manage'
  let environments: Environment[] = [ENV_PROD, ENV_DEV]
  let navMain: Navigation = {
    environmentId: 'main',
    items: [HOME_NODE, OPS_MANAGE_NODE, AUDIT_NODE],
    platformPermissions: [],
    envPermissions: [
      'audit.log:read',
      'ops.dispatch:execute',
      'ops.record:read',
      'env.member:write',
      'env.settings:write',
    ],
    permissions: [
      'audit.log:read',
      'ops.dispatch:execute',
      'ops.record:read',
      'env.member:write',
      'env.settings:write',
    ],
  }
  const me: Me = {
    user: { id: 'u1', name: '张管理', username: 'mgr', isAdmin: false, subjectType: 'user' },
    platformPermissions: [],
    envPermissions: navMain.envPermissions,
    security: {
      mustChangePassword: false,
      passwordExpired: false,
      passwordExpiringSoon: false,
      passwordExpiresInDays: 90,
      mfaEnabled: false,
    },
  }
  let navFetchCount = 0

  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: string) => {
      const u = new URL(input, 'https://fixture.invalid')
      if (u.pathname === '/api/v1/bootstrap')
        return jsonWithVersion(
          { user: me.user, site: { name: '现场', timezone: 'Asia/Shanghai', version: 'v1' } },
          permVersion,
        )
      if (u.pathname === '/api/v1/me') return jsonWithVersion(me, permVersion)
      if (u.pathname === '/api/v1/environments') return jsonWithVersion(environments, permVersion)
      if (u.pathname === '/api/v1/me/navigation') {
        navFetchCount += 1
        return jsonWithVersion(navMain, permVersion)
      }
      return jsonWithVersion({}, permVersion)
    }),
  )

  recordVisit({
    owner: JSON.stringify(['user', 'u1']),
    env: 'main',
    path: '/console/env/main/audit',
    label: '审计日志',
  })

  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const router = createMemoryRouter(
    [
      {
        path: '/console/env/:env',
        element: <AppShell scope="env" />,
        children: [
          { path: 'home', element: <div>总览页</div> },
          {
            path: 'audit',
            element: (
              <RequirePerm any={['audit.log:read']}>
                <div>审计正文与导出</div>
              </RequirePerm>
            ),
          },
          {
            path: 'ops/runs',
            element: (
              <RequirePerm any={['ops.record:read']}>
                <DraftFormPage />
              </RequirePerm>
            ),
          },
        ],
      },
    ],
    { initialEntries: ['/console/env/main/ops/runs'] },
  )

  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </TestShell>,
  )

  // 1. 合法页面输入草稿：权限版本未变时，focus 探针不触发导航重拉也不卸载输入框
  const input = await screen.findByLabelText('草稿输入')
  fireEvent.change(input, { target: { value: '尚未保存的输入' } })
  // 身份、环境、导航先后回来，页面也只打开一次，不会装好又重来
  expect(draftOpened).toBe(1)
  const countBeforeFocus = navFetchCount
  await act(async () => {
    window.dispatchEvent(new Event('focus'))
  })
  await new Promise((r) => setTimeout(r, 50))
  expect(navFetchCount).toBe(countBeforeFocus)
  expect((screen.getByLabelText('草稿输入') as HTMLInputElement).value).toBe('尚未保存的输入')

  // 2. 输入框聚焦时 Ctrl+K 不得误触全局搜索（DESIGN.md「键盘与可访问性」）
  input.focus()
  fireEvent.keyDown(input, { key: 'k', ctrlKey: true, bubbles: true })
  expect(screen.queryByRole('combobox', { name: /搜索页面/ })).toBeNull()

  // 3. 菜单改名（权限版本变化）但当前页仍合法：后台刷新同步导航，不卸载输入框，草稿仍在
  permVersion = 'v2-renamed'
  navMain = {
    ...navMain,
    items: [HOME_NODE, OPS_MANAGE_NODE, { ...AUDIT_NODE, name: '合规审计', showOrder: 5 }],
  }
  await new Promise((r) => setTimeout(r, 320))
  await act(async () => {
    window.dispatchEvent(new Event('focus'))
  })
  await waitFor(() => expect(screen.getByRole('link', { name: '合规审计' })).toBeTruthy())
  expect((screen.getByLabelText('草稿输入') as HTMLInputElement).value).toBe('尚未保存的输入')

  // 4. 切到审计页，面包屑、document.title 与环境切换器同步使用改名后的“合规审计”
  await act(async () => {
    await router.navigate('/console/env/main/audit')
  })
  expect(await screen.findByText('审计正文与导出')).toBeTruthy()
  expect(screen.getByRole('heading', { level: 1 }).textContent).toBe('合规审计')
  expect(document.title).toContain('合规审计')
  fireEvent.click(screen.getByRole('button', { name: /华东生产/ }))
  expect(await screen.findByText('切换后停留在“合规审计”')).toBeTruthy()
  for (const [label, section] of [
    ['应用', 'apps'],
    ['交付文件', 'files'],
    ['成员', 'members'],
  ]) {
    expect(screen.getByRole('link', { name: label }).getAttribute('href')).toBe(
      '/console/admin/environments/main/' + section,
    )
  }
  expect(screen.queryByRole('link', { name: '环境管理' })).toBeNull()
  fireEvent.keyDown(screen.getByRole('listbox', { name: '切换环境' }), { key: 'Escape' })

  // 5. 服务端降权 manage -> read，回切标签页（focus）：无需手动刷新，审计页立即变无权限，侧栏移除审计菜单
  permVersion = 'v3-read'
  environments = [{ ...ENV_PROD, level: 'read' }, ENV_DEV]
  navMain = {
    environmentId: 'main',
    items: [HOME_NODE, OPS_READ_NODE],
    platformPermissions: [],
    envPermissions: ['ops.record:read'],
    permissions: ['ops.record:read'],
  }
  await new Promise((r) => setTimeout(r, 320))
  await act(async () => {
    window.dispatchEvent(new Event('focus'))
  })
  await waitFor(() => expect(screen.getByText('没有权限访问此页面')).toBeTruthy())
  expect(screen.queryByText('审计正文与导出')).toBeNull()
  expect(screen.queryByRole('link', { name: '合规审计' })).toBeNull()
  expect(screen.queryByRole('link', { name: '审计日志' })).toBeNull()

  fireEvent.click(screen.getByRole('button', { name: /华东生产/ }))
  const options = await screen.findByRole('listbox', { name: '切换环境' })
  expect(screen.queryByRole('link', { name: /^(应用|交付文件|成员)$/ })).toBeNull()
  fireEvent.keyDown(options, { key: 'Escape' })

  // 6. 服务端移出 main 环境：立即显示“此环境已不可访问”，Logo 与“切换环境”按钮切往仍可访问的 dev 环境而非死循环回 main
  permVersion = 'v4-removed'
  environments = [ENV_DEV]
  navMain = {
    environmentId: 'main',
    items: [],
    platformPermissions: [],
    envPermissions: [],
    permissions: [],
  }
  await new Promise((r) => setTimeout(r, 320))
  await act(async () => {
    window.dispatchEvent(new Event('focus'))
  })
  await waitFor(() => expect(screen.getByText('此环境已不可访问')).toBeTruthy())
  const logoLink = screen.getByRole('link', { name: '回到运维总览' })
  expect(logoLink.getAttribute('href')).toBe('/console/env/dev/home')
  expect(within(screen.getByRole('banner')).getByRole('button', { name: '切换环境' })).toBeTruthy()
  fireEvent.click(within(screen.getByRole('main')).getByRole('button', { name: '切换环境' }))
  await waitFor(() => expect(router.state.location.pathname).toBe('/console/env/dev/home'))
})

it('中等视口 992–1199px 默认折叠，点击顶栏菜单按钮可展开与收起且不污染宽屏偏好', async () => {
  stubMatchMedia((q) => q === '(max-width: 1199px)')
  const nav: Navigation = {
    environmentId: 'main',
    items: [HOME_NODE],
    platformPermissions: [],
    envPermissions: ['ops.record:read'],
    permissions: ['ops.record:read'],
  }
  const me: Me = {
    user: { id: 'u1', name: '测试', username: 'u1', isAdmin: false, subjectType: 'user' },
    platformPermissions: [],
    envPermissions: nav.envPermissions,
    security: {
      mustChangePassword: false,
      passwordExpired: false,
      passwordExpiringSoon: false,
      passwordExpiresInDays: 90,
      mfaEnabled: false,
    },
  }
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: string) => {
      const u = new URL(input, 'https://fixture.invalid')
      if (u.pathname === '/api/v1/me/navigation') return Response.json(nav)
      if (u.pathname === '/api/v1/environments') return Response.json([ENV_PROD])
      if (u.pathname === '/api/v1/me') return Response.json(me)
      return Response.json({
        user: me.user,
        site: { name: '现场', timezone: 'Asia/Shanghai', version: 'v1' },
      })
    }),
  )

  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const router = createMemoryRouter(
    [
      {
        path: '/console/env/:env',
        element: <AppShell scope="env" />,
        children: [{ path: 'home', element: <div>总览</div> }],
      },
    ],
    { initialEntries: ['/console/env/main/home'] },
  )
  const { container } = render(
    <TestShell>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </TestShell>,
  )

  await screen.findByText('总览')
  const root = container.querySelector('[data-shell]') as HTMLElement
  expect(root.dataset.shell).toBe('collapsed')

  const toggle = screen.getByRole('button', { name: '折叠或展开导航' })
  fireEvent.click(toggle)
  expect(root.dataset.shell).toBe('expanded')
  expect(localStorage.getItem('hiops.pref.sidebarCollapsed')).toBeNull()

  fireEvent.click(toggle)
  expect(root.dataset.shell).toBe('collapsed')
})

it('AdminIndex 对有环境的非平台管理员返回无权限而非未分配环境；零环境才返回未分配环境；ConsoleIndex 错误态可重试', async () => {
  const renderGuard = (element: React.ReactElement, envs: Environment[], envErr = false) => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    if (envErr) {
      vi.stubGlobal(
        'fetch',
        vi.fn(async () => new Response('{}', { status: 503 })),
      )
    } else {
      client.setQueryData(envKeys.list, envs)
      client.setQueryData(authKeys.navigation(envs[0]?.id ?? ''), {
        environmentId: envs[0]?.id ?? '',
        items: [],
        platformPermissions: [],
        envPermissions: envs.length ? ['ops.record:read'] : [],
        permissions: envs.length ? ['ops.record:read'] : [],
      })
    }
    const router = createMemoryRouter([{ path: '*', element }], {
      initialEntries: ['/console/admin'],
    })
    return render(
      <TestShell>
        <QueryClientProvider client={client}>
          <RouterProvider router={router} />
        </QueryClientProvider>
      </TestShell>,
    )
  }

  renderGuard(<AdminIndex />, [ENV_PROD])
  expect(screen.getByText('没有权限访问此页面')).toBeTruthy()
  expect(screen.getByRole('button', { name: '回到运维总览' })).toBeTruthy()
  cleanup()

  renderGuard(<AdminIndex />, [])
  expect(screen.getByText('尚未分配环境')).toBeTruthy()
  cleanup()

  renderGuard(<ConsoleIndex />, [], true)
  expect(await screen.findByRole('button', { name: /重\s*试/ })).toBeTruthy()
})

it('requestRaw 不触发外壳权限信号或 401 跳转，api.get 的 403 与环境 404 会触发权限重校验', async () => {
  let navRefetches = 0
  const me: Me = {
    user: { id: 'u1', name: '测试', username: 'u1', isAdmin: false, subjectType: 'user' },
    platformPermissions: [],
    envPermissions: ['ops.record:read'],
    permissions: undefined as never,
    security: {
      mustChangePassword: false,
      passwordExpired: false,
      passwordExpiringSoon: false,
      passwordExpiresInDays: 90,
      mfaEnabled: false,
    },
  } as unknown as Me
  const nav: Navigation = {
    environmentId: 'main',
    items: [HOME_NODE],
    platformPermissions: [],
    envPermissions: ['ops.record:read'],
    permissions: ['ops.record:read'],
  }
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: string) => {
      const u = new URL(input, 'https://fixture.invalid')
      if (u.pathname === '/api/v1/me') return Response.json(me)
      if (u.pathname === '/api/v1/environments') return Response.json([ENV_PROD])
      if (u.pathname === '/api/v1/me/navigation') {
        navRefetches += 1
        return Response.json(nav)
      }
      if (u.pathname === '/api/v1/environments/main/audit-logs')
        return new Response('{}', { status: 403 })
      if (u.pathname === '/api/v1/environments/main/gateway/test')
        return new Response('upstream 403', { status: 403 })
      return Response.json({
        user: me.user,
        site: { name: '现场', timezone: 'Asia/Shanghai', version: 'v1' },
      })
    }),
  )

  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const router = createMemoryRouter(
    [
      {
        path: '/console/env/:env',
        element: <AppShell scope="env" />,
        children: [{ path: 'home', element: <div>ok</div> }],
      },
    ],
    { initialEntries: ['/console/env/main/home'] },
  )
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </TestShell>,
  )
  await screen.findByText('ok')
  const baseline = navRefetches

  const raw = await requestRaw('POST', '/environments/main/gateway/test')
  expect(raw.status).toBe(403)
  await new Promise((r) => setTimeout(r, 50))
  expect(navRefetches).toBe(baseline)

  await expect(api.get('/environments/main/audit-logs')).rejects.toThrow()
  await waitFor(() => expect(navRefetches).toBeGreaterThan(baseline))
})

it('主动退出在进入登录页前清空旧账号缓存，不清除新页面的查询', async () => {
  stubMatchMedia(() => false)
  const logout = vi.spyOn(authApi, 'logout').mockResolvedValue(undefined)
  const client = new QueryClient()
  const user = { id: 'u1', name: '张管理', username: 'mgr', isAdmin: true }
  client.setQueryData(authKeys.me, { user })
  const sessionKey = ['auth', 'login-session']
  let hadOldAccount = false
  const router = createMemoryRouter(
    [
      { path: '/console', element: <UserMenu user={user} collapsed={false} /> },
      {
        path: '/login',
        loader: () => {
          hadOldAccount = client.getQueryData(authKeys.me) !== undefined
          client.setQueryData(sessionKey, null)
          return null
        },
        element: <div>登录页</div>,
      },
    ],
    { initialEntries: ['/console'] },
  )
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </TestShell>,
  )
  fireEvent.click(screen.getByRole('button', { name: '账号' }))
  fireEvent.click(await screen.findByRole('menuitem', { name: '退出登录' }))
  expect(await screen.findByText('登录页')).toBeTruthy()
  expect(logout).toHaveBeenCalledTimes(1)
  expect(router.state.location.search).toBe('')
  expect(router.state.location.state).toBeNull()
  expect(hadOldAccount).toBe(false)
  expect(client.getQueryData(sessionKey)).toBeNull()
})

it('同权限换号清空上一账号业务缓存，旧会话 401 清缓存跳登录，迟到过期探针被丢弃', async () => {
  stubMatchMedia(() => false)
  let activeUser = { id: 'u1', name: '甲只读', username: 'reader1', ver: 'v-u1-read' }
  let sessionExpired = false
  let releaseLateProbe: ((r: Response) => void) | null = null
  const methods: string[] = []

  const navRead: Navigation = {
    environmentId: 'main',
    items: [HOME_NODE, OPS_READ_NODE],
    platformPermissions: [],
    envPermissions: ['ops.record:read'],
    permissions: ['ops.record:read'],
  }
  const makeMe = (): Me => ({
    user: {
      id: activeUser.id,
      name: activeUser.name,
      username: activeUser.username,
      isAdmin: false,
      subjectType: 'user',
    },
    platformPermissions: [],
    envPermissions: navRead.envPermissions,
    security: {
      mustChangePassword: false,
      passwordExpired: false,
      passwordExpiringSoon: false,
      passwordExpiresInDays: 90,
      mfaEnabled: false,
    },
  })

  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: string, init?: RequestInit) => {
      const u = new URL(input, 'https://fixture.invalid')
      if (u.pathname === '/api/v1/bootstrap')
        return jsonWithVersion(
          { user: makeMe().user, site: { name: '现场', timezone: 'Asia/Shanghai', version: 'v1' } },
          activeUser.ver,
        )
      if (u.pathname === '/api/v1/me') {
        methods.push(init?.method ?? 'GET')
        if (sessionExpired) return new Response(null, { status: 401 })
        // 挂起首次静默核对，切换后再返回旧版本。
        if (init?.method === 'HEAD' && !releaseLateProbe) {
          return new Promise<Response>((resolve) => {
            releaseLateProbe = resolve
          })
        }
        return jsonWithVersion(makeMe(), activeUser.ver)
      }
      if (u.pathname === '/api/v1/environments')
        return jsonWithVersion([{ ...ENV_PROD, level: 'read' }], activeUser.ver)
      if (u.pathname === '/api/v1/me/navigation') return jsonWithVersion(navRead, activeUser.ver)
      if (u.pathname === '/api/v1/environments/main/sample-data') {
        return jsonWithVersion({ owner: activeUser.username }, activeUser.ver)
      }
      return jsonWithVersion({}, activeUser.ver)
    }),
  )

  function SampleDataPage() {
    const q = useQuery({
      queryKey: ['sample-data', 'main'],
      queryFn: () => api.get<{ owner: string }>('/environments/main/sample-data'),
      staleTime: Infinity,
    })
    return <div data-testid="sample-owner">{q.data?.owner ?? 'loading'}</div>
  }

  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const router = createMemoryRouter(
    [
      { path: '/login', element: <div>登录页</div> },
      {
        path: '/console/env/:env',
        element: <AppShell scope="env" />,
        children: [{ path: 'ops/runs', element: <SampleDataPage /> }],
      },
    ],
    { initialEntries: ['/console/env/main/ops/runs'] },
  )

  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </TestShell>,
  )

  // 首屏依次加载用户、环境、导航和业务数据。只给首次路由挂载留出时间。
  await waitFor(() => expect(screen.getByTestId('sample-owner').textContent).toBe('reader1'), {
    timeout: 5000,
  })
  expect(screen.getByRole('button', { name: '账号' }).textContent).toContain('甲只读')

  // 触发挂起的旧探针
  await act(async () => {
    window.dispatchEvent(new Event('focus'))
  })
  await waitFor(() => expect(releaseLateProbe).not.toBeNull())
  expect(methods[0]).toBe('GET')
  expect(methods).toContain('HEAD')

  // 同权限换号（u1 -> u2，都是 main 的只读成员，仅主体不同导致版本指纹不同），通过一次业务响应或新探针切号
  activeUser = { id: 'u2', name: '乙只读', username: 'reader2', ver: 'v-u2-read' }
  await api.get('/environments/main/sample-data')
  await waitFor(() =>
    expect(screen.getByRole('button', { name: '账号' }).textContent).toContain('乙只读'),
  )
  await waitFor(() => expect(screen.getByTestId('sample-owner').textContent).toBe('reader2'))

  // 此时释放早先挂起的 u1 过期探针响应：必须被单调序号丢弃，不能把版本或账号回滚
  await act(async () => {
    releaseLateProbe?.(new Response(null, { headers: { [PERM_VERSION_HEADER]: 'v-u1-read' } }))
  })
  await new Promise((r) => setTimeout(r, 50))
  expect(screen.getByRole('button', { name: '账号' }).textContent).toContain('乙只读')

  // 旧会话 401：静默探针收到 401 后立即跳登录页并带 returnTo
  sessionExpired = true
  await new Promise((r) => setTimeout(r, 320))
  await act(async () => {
    window.dispatchEvent(new Event('focus'))
  })
  await waitFor(() => expect(router.state.location.pathname).toBe('/login'))
  expect(methods.at(-1)).toBe('HEAD')
  expect(router.state.location.search).toContain('returnTo=')
  expect(router.state.location.state).toEqual({ reauthenticate: true })
  expect(client.getQueryData(['sample-data', 'main'])).toBeUndefined()
})

it('帮助菜单提供新标签页“使用手册”本地入口，/console/help 展示外壳与导航说明且无外链死链', async () => {
  stubMatchMedia(() => false)
  const me: Me = {
    user: { id: 'u1', name: '测试', username: 'u1', isAdmin: false, subjectType: 'user' },
    platformPermissions: [],
    envPermissions: ['ops.record:read'],
    security: {
      mustChangePassword: false,
      passwordExpired: false,
      passwordExpiringSoon: false,
      passwordExpiresInDays: 90,
      mfaEnabled: false,
    },
  }
  const nav: Navigation = {
    environmentId: 'main',
    items: [HOME_NODE],
    platformPermissions: [],
    envPermissions: ['ops.record:read'],
    permissions: ['ops.record:read'],
  }
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: string) => {
      const u = new URL(input, 'https://fixture.invalid')
      if (u.pathname === '/api/v1/me') return Response.json(me)
      if (u.pathname === '/api/v1/environments') return Response.json([ENV_PROD])
      if (u.pathname === '/api/v1/me/navigation') return Response.json(nav)
      return Response.json({
        user: me.user,
        site: { name: '现场', timezone: 'Asia/Shanghai', version: 'v1' },
      })
    }),
  )

  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const router = createMemoryRouter(
    [
      {
        path: '/console/help',
        element: <AppShell scope="platform" />,
        children: [{ index: true, element: <HelpManualPage /> }],
      },
    ],
    { initialEntries: ['/console/help'] },
  )

  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </TestShell>,
  )

  expect(await screen.findByText('环境与平台范围')).toBeTruthy()
  expect(screen.getByRole('heading', { level: 1 }).textContent).toBe('使用手册')
  expect(document.title).toContain('使用手册')

  fireEvent.click(screen.getByRole('button', { name: '帮助' }))
  const manualLink = await screen.findByRole('menuitem', { name: '使用手册' })
  expect(manualLink.getAttribute('href')).toBe('/console/help')
  expect(manualLink.getAttribute('target')).toBe('_blank')
  expect(manualLink.getAttribute('rel')).toContain('noopener')
})

it('帮助与账号下拉菜单进入菜单项后按 Esc 回焦对应触发器，关闭帮助弹窗后回焦帮助按钮，正常跳转不抢焦', async () => {
  stubMatchMedia(() => false)
  const me: Me = {
    user: { id: 'u1', name: '测试员', username: 'u1', isAdmin: false, subjectType: 'user' },
    platformPermissions: [],
    envPermissions: ['ops.record:read'],
    security: {
      mustChangePassword: false,
      passwordExpired: false,
      passwordExpiringSoon: false,
      passwordExpiresInDays: 90,
      mfaEnabled: false,
    },
  }
  const nav: Navigation = {
    environmentId: 'main',
    items: [HOME_NODE],
    platformPermissions: [],
    envPermissions: ['ops.record:read'],
    permissions: ['ops.record:read'],
  }
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: string) => {
      const u = new URL(input, 'https://fixture.invalid')
      if (u.pathname === '/api/v1/me') return Response.json(me)
      if (u.pathname === '/api/v1/environments') return Response.json([ENV_PROD])
      if (u.pathname === '/api/v1/me/navigation') return Response.json(nav)
      return Response.json({
        user: me.user,
        version: 'v1.0.0',
        site: { name: '现场', timezone: 'Asia/Shanghai', version: 'v1' },
      })
    }),
  )

  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const router = createMemoryRouter(
    [
      {
        path: '/console/env/:env',
        element: <AppShell scope="env" />,
        children: [{ path: 'home', element: <div>总览页</div> }],
      },
      {
        path: '/account/*',
        element: <AppShell scope="platform" />,
        children: [{ path: '*', element: <button type="button">资料页控件</button> }],
      },
    ],
    { initialEntries: ['/console/env/main/home'] },
  )

  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </TestShell>,
  )
  await screen.findByText('总览页', {}, { timeout: 5000 })

  // 1. 帮助下拉菜单进入菜单项后按 Esc -> 回焦帮助按钮
  const helpBtn = screen.getByRole('button', { name: '帮助' })
  fireEvent.click(helpBtn)
  const shortcutsItem = await screen.findByRole('menuitem', { name: '键盘快捷键' })
  shortcutsItem.focus()
  fireEvent.keyDown(shortcutsItem, { key: 'Escape' })
  await waitFor(() => expect(helpBtn.getAttribute('aria-expanded')).toBe('false'))
  expect(document.activeElement).toBe(helpBtn)

  // 2. 帮助弹窗（键盘快捷键、版本信息）关闭后回焦帮助按钮
  for (const label of ['键盘快捷键', '版本信息']) {
    fireEvent.click(helpBtn)
    const item = await screen.findByRole('menuitem', { name: label })
    expect(screen.queryByRole('menuitem', { name: '改了什么' })).toBeNull()
    fireEvent.click(item)
    const closeBtn = await screen.findByRole('button', { name: '关闭窗口' })
    fireEvent.click(closeBtn)
    await waitFor(() => expect(document.activeElement).toBe(helpBtn))
  }

  // 3. 账号下拉菜单进入菜单项后按 Esc -> 回焦账号按钮
  const accountBtn = screen.getByRole('button', { name: '账号' })
  fireEvent.click(accountBtn)
  const profileItem = await screen.findByRole('menuitem', { name: '基本资料' })
  profileItem.focus()
  fireEvent.keyDown(profileItem, { key: 'Escape' })
  await waitFor(() => expect(accountBtn.getAttribute('aria-expanded')).toBe('false'))
  expect(document.activeElement).toBe(accountBtn)

  // 4. 账号下拉菜单点击“基本资料”正常跳转后，不抢焦回账号按钮
  fireEvent.click(accountBtn)
  fireEvent.click(await screen.findByRole('menuitem', { name: '基本资料' }))
  const profileCtrl = await screen.findByRole('button', { name: '资料页控件' })
  profileCtrl.focus()
  await new Promise((r) => setTimeout(r, 40))
  expect(document.activeElement).toBe(profileCtrl)
})

it('环境维护时页面顶上有提示，环境切换器标出维护中；换到别的环境提示消失', async () => {
  const me = {
    user: { id: 'u1', name: '张管理', username: 'mgr', isAdmin: false, subjectType: 'user' },
    platformPermissions: [],
    envPermissions: [],
    security: {},
  }
  vi.stubGlobal('fetch', async (input: string) => {
    const { pathname } = new URL(input, 'https://fixture.invalid')
    if (pathname === '/api/v1/bootstrap')
      return Response.json({
        user: me.user,
        site: { name: '现场', timezone: 'Asia/Shanghai', version: 'v1' },
      })
    if (pathname === '/api/v1/me') return Response.json(me)
    if (pathname === '/api/v1/environments')
      return Response.json([{ ...ENV_PROD, maintenanceReadOnly: true }, ENV_DEV])
    if (pathname === '/api/v1/me/navigation')
      return Response.json({
        environmentId: new URL(input, 'https://fixture.invalid').searchParams.get('environment'),
        items: [HOME_NODE],
        platformPermissions: [],
        envPermissions: [],
        permissions: [],
      })
    return Response.json({})
  })
  const router = createMemoryRouter(
    [
      {
        path: '/console/env/:env',
        element: <AppShell scope="env" />,
        children: [{ path: 'home', element: <div>总览页</div> }],
      },
    ],
    { initialEntries: ['/console/env/main/home'] },
  )
  render(
    <TestShell>
      <QueryClientProvider client={new QueryClient()}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </TestShell>,
  )
  expect(await screen.findByText('环境正在维护，现在只能查看。')).toBeTruthy()
  expect(screen.getByText('总览页')).toBeTruthy()
  fireEvent.click(screen.getByRole('button', { name: /华东生产/ }))
  const options = await screen.findByRole('listbox', { name: '切换环境' })
  expect(within(options).getAllByText('维护中')).toHaveLength(1)
  await act(async () => {
    await router.navigate('/console/env/dev/home')
  })
  await waitFor(() => expect(screen.queryByText('环境正在维护，现在只能查看。')).toBeNull())
})

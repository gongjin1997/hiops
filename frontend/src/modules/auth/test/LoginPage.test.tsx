import { afterEach, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { type InitialEntry, MemoryRouter, Route, Routes } from '@/lib/router'
import { msg } from '@/i18n'
import { LoginPage } from '../LoginPage'
import { StageStatic } from '../stage/LoginStage'

type FetchHandler = (path: string, init?: RequestInit) => Promise<Response> | Response

/** wide：是否按宽屏（≥ 1024）渲染。宽屏左栏放 SVG 动画。 */
function mount(wide = false, handler?: FetchHandler, initialEntry: InitialEntry = '/login') {
  vi.stubGlobal('matchMedia', (query: string) => ({
    matches: wide && query.includes('min-width'),
    media: query,
    onchange: null,
    addListener: () => {},
    removeListener: () => {},
    addEventListener: () => {},
    removeEventListener: () => {},
    dispatchEvent: () => false,
  }))
  vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockReturnValue(null)
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: string | URL, init?: RequestInit) => {
      const path = String(input)
      if (handler) {
        const custom = await handler(path, init)
        if (custom) return custom
      }
      const url = new URL(path, 'http://localhost')
      if (url.pathname.endsWith('/bootstrap')) return Response.json({ user: null })
      if (url.pathname.endsWith('/sso/providers')) return Response.json({ enabled: false })
      return Response.json({}, { status: 404 })
    }),
  )
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={[initialEntry]}>
          <Routes>
            <Route path="/login" element={<LoginPage />} />
            <Route
              path="/account/tokens"
              element={<div data-testid="dest-tokens">目标令牌页</div>}
            />
            <Route path="/console" element={<div data-testid="dest-console">目标控制台</div>} />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>
    </TestShell>,
  )
}

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

it('登录页只有标志和表单，不写“第一次登录”“忘记密码”之类的说明', async () => {
  mount()
  expect(await screen.findByLabelText('登录名')).toBeTruthy()
  expect(screen.getByLabelText('密码')).toBeTruthy()
  expect(screen.getByRole('heading', { name: msg.common.product })).toBeTruthy()
  expect(screen.queryByText(/第一次登录|临时密码|忘记密码/)).toBeNull()
})

it('窄屏（不到 1024）不渲染左侧动画', async () => {
  mount()
  await screen.findByLabelText('登录名')
  expect(screen.queryByRole('complementary')).toBeNull()
})

it('业务请求 401 后即使会话查询仍有用户，也等重新登录成功才返回，直接访问登录页不受影响', async () => {
  const user = { id: 'u1', username: 'demo', name: '示例', isAdmin: false }
  let submissions = 0
  const respond: FetchHandler = (path) => {
    const url = new URL(path, 'http://localhost')
    if (url.pathname.endsWith('/bootstrap') || url.pathname.endsWith('/me')) {
      return Response.json({ user })
    }
    if (url.pathname.endsWith('/sso/providers')) return Response.json({ enabled: false })
    if (url.pathname.endsWith('/login')) {
      submissions++
      return Response.json(user)
    }
    return Response.json({}, { status: 404 })
  }
  const entry = { pathname: '/login', search: '?returnTo=%2Faccount%2Ftokens' }
  mount(false, respond, entry)
  expect(await screen.findByTestId('dest-tokens')).toBeTruthy()
  cleanup()
  mount(false, respond, { ...entry, state: { reauthenticate: true } })
  expect(await screen.findByText(msg.auth.reauthenticate)).toBeTruthy()
  const username = screen.getByLabelText(msg.auth.username)
  expect(screen.queryByTestId('dest-tokens')).toBeNull()
  expect(submissions).toBe(0)
  fireEvent.change(username, { target: { value: 'demo' } })
  fireEvent.change(screen.getByLabelText(msg.auth.password), { target: { value: 'sample' } })
  fireEvent.click(screen.getByRole('button', { name: /^登\s*录$/ }))
  expect(await screen.findByTestId('dest-tokens')).toBeTruthy()
  expect(submissions).toBe(1)
})

it('宽屏左栏放 SVG 动画，右栏登录可操作', async () => {
  mount(true)
  const stage = await screen.findByRole('complementary', { name: msg.auth.stage.label })
  await within(stage).findByRole('button', { name: msg.auth.stage.pause })
  expect(stage.querySelector("svg [data-part='world']")).toBeTruthy()
  expect(stage.querySelector('canvas,video,img')).toBeNull()
  expect(screen.getByLabelText('登录名')).toBeTruthy()
  expect(screen.getByRole('button', { name: /^登\s*录$/ })).toBeTruthy()
})

it('静帧是一张图，说明从沟通资源讲到用户用上产品，停在最后一幕', () => {
  render(<StageStatic />)
  const image = screen.getByRole('img')
  expect(image.getAttribute('aria-label')).toMatch(
    /客户.*确认.*容器平台.*数据库.*DevOps.*汇联易.*用户/,
  )
  expect(image.querySelector("[data-part='staff-tick']")?.getAttribute('display')).toBe('inline')
})

it('启用 OIDC 单点登录时渲染服务端给出的登录链接，启用 LDAP 时可切换本地与域账号模式', async () => {
  mount(false, (path) => {
    const url = new URL(path, 'http://localhost')
    if (url.pathname.endsWith('/bootstrap')) return Response.json({ user: null })
    if (url.pathname.endsWith('/sso/providers')) {
      return Response.json({
        enabled: true,
        kind: 'oidc',
        name: '企业 OIDC',
        loginUrl: '/api/v1/sso/oidc/start',
      })
    }
    return Response.json({}, { status: 404 })
  })
  const oidcLink = await screen.findByRole('link', { name: msg.auth.ssoNamed('企业 OIDC') })
  expect(oidcLink.getAttribute('href')).toBe('/api/v1/sso/oidc/start')

  cleanup()
  mount(false, (path) => {
    const url = new URL(path, 'http://localhost')
    if (url.pathname.endsWith('/bootstrap')) return Response.json({ user: null })
    if (url.pathname.endsWith('/sso/providers')) {
      return Response.json({ enabled: true, kind: 'ldap', name: '公司目录' })
    }
    return Response.json({}, { status: 404 })
  })
  const toggleBtn = await screen.findByRole('button', { name: msg.auth.ssoNamed('公司目录') })
  fireEvent.click(toggleBtn)
  expect(await screen.findByRole('button', { name: msg.auth.ldapMode })).toBeTruthy()
  expect(screen.getByRole('button', { name: msg.auth.localMode })).toBeTruthy()
})

it('OIDC 仅携带显式合法 returnTo，忽略非法返回地址，不把参数带给无参数和 LDAP 入口', async () => {
  const oidcHandler: FetchHandler = (path) => {
    const url = new URL(path, 'http://localhost')
    if (url.pathname.endsWith('/bootstrap')) return Response.json({ user: null })
    if (url.pathname.endsWith('/sso/providers')) {
      return Response.json({
        enabled: true,
        kind: 'oidc',
        name: '企业 OIDC',
        loginUrl: '/api/v1/sso/oidc/start',
      })
    }
    return Response.json({}, { status: 404 })
  }

  mount(false, oidcHandler, '/login?returnTo=%2Faccount%2Ftokens')
  expect(
    (await screen.findByRole('link', { name: msg.auth.ssoNamed('企业 OIDC') })).getAttribute(
      'href',
    ),
  ).toBe('/api/v1/sso/oidc/start?returnTo=%2Faccount%2Ftokens')

  cleanup()
  mount(false, oidcHandler, '/login?returnTo=https%3A%2F%2Fevil.example%2Fphish')
  expect(
    (await screen.findByRole('link', { name: msg.auth.ssoNamed('企业 OIDC') })).getAttribute(
      'href',
    ),
  ).toBe('/api/v1/sso/oidc/start')

  cleanup()
  mount(false, oidcHandler, '/login?returnTo=%2Fconsole%2F..%2Fevil')
  expect(
    (await screen.findByRole('link', { name: msg.auth.ssoNamed('企业 OIDC') })).getAttribute(
      'href',
    ),
  ).toBe('/api/v1/sso/oidc/start')
})

it('ssoError 仅按固定枚举显示本地文案、绝不透出原文，且支持重试 OIDC 与本地账号登录', async () => {
  let localSubmitted = false
  const oidcHandler: FetchHandler = (path) => {
    const url = new URL(path, 'http://localhost')
    if (url.pathname.endsWith('/bootstrap')) return Response.json({ user: null })
    if (url.pathname.endsWith('/sso/providers')) {
      return Response.json({
        enabled: true,
        kind: 'oidc',
        name: '企业 OIDC',
        loginUrl: '/api/v1/sso/oidc/start',
      })
    }
    if (url.pathname.endsWith('/login')) {
      localSubmitted = true
      return Response.json({ id: 'u1', username: 'local_u', name: '本地账号', isAdmin: false })
    }
    return Response.json({}, { status: 404 })
  }

  mount(false, oidcHandler, '/login?returnTo=%2Faccount%2Ftokens&ssoError=cancelled')
  expect(await screen.findByText(msg.auth.ssoErrors.cancelled)).toBeTruthy()
  expect(
    screen.getByRole('link', { name: msg.auth.ssoNamed('企业 OIDC') }).getAttribute('href'),
  ).toBe('/api/v1/sso/oidc/start?returnTo=%2Faccount%2Ftokens')
  fireEvent.change(screen.getByLabelText(msg.auth.username), { target: { value: 'local_u' } })
  fireEvent.change(screen.getByLabelText(msg.auth.password), {
    target: { value: 'Passw0rd!Test99' },
  })
  fireEvent.click(screen.getByRole('button', { name: /^登\s*录$/ }))
  await waitFor(() => expect(localSubmitted).toBe(true))

  cleanup()
  mount(false, oidcHandler, '/login?ssoError=RAW_SENSITIVE_IDP_CODE&error_description=DO_NOT_LEAK')
  expect(await screen.findByText(msg.auth.ssoErrorFallback)).toBeTruthy()
  expect(screen.queryByText(/RAW_SENSITIVE_IDP_CODE|DO_NOT_LEAK/)).toBeNull()
})

it('双因素步骤切换恢复码/验证码时清空残留输入，返回登录时保留登录名', async () => {
  mount(false, (path) => {
    const url = new URL(path, 'http://localhost')
    if (url.pathname.endsWith('/bootstrap')) return Response.json({ user: null })
    if (url.pathname.endsWith('/sso/providers')) return Response.json({ enabled: false })
    if (url.pathname.endsWith('/login')) {
      return Response.json(
        { error: { code: 'MFA_REQUIRED', message: '需要双因素验证码' } },
        { status: 401 },
      )
    }
    return Response.json({}, { status: 404 })
  })
  fireEvent.change(await screen.findByLabelText(msg.auth.username), {
    target: { value: 'alice_mfa' },
  })
  fireEvent.change(screen.getByLabelText(msg.auth.password), {
    target: { value: 'Passw0rd!Test99' },
  })
  fireEvent.click(screen.getByRole('button', { name: /^登\s*录$/ }))

  const codeInput = (await screen.findByLabelText(msg.auth.mfaCode)) as HTMLInputElement
  fireEvent.change(codeInput, { target: { value: '123456' } })
  expect(codeInput.value).toBe('123456')

  fireEvent.click(screen.getByRole('button', { name: msg.auth.useRecovery }))
  const recInput = (await screen.findByLabelText(msg.auth.recoveryCode)) as HTMLInputElement
  expect(recInput.value).toBe('')

  fireEvent.click(screen.getByRole('button', { name: msg.auth.backToLogin }))
  const userAgain = (await screen.findByLabelText(msg.auth.username)) as HTMLInputElement
  expect(userAgain.value).toBe('alice_mfa')
})

it('首次改密 422 字段错误精确落在新密码字段且不重复顶部告警，保存成功后回登录并提示', async () => {
  let attempt = 0
  let changed = false
  mount(false, (path) => {
    const url = new URL(path, 'http://localhost')
    if (url.pathname.endsWith('/bootstrap')) {
      return Response.json({
        user: changed ? null : { id: 'u1', username: 'temp_u', name: '临时账号', isAdmin: false },
      })
    }
    if (url.pathname.endsWith('/me')) {
      return Response.json({
        user: { id: 'u1', username: 'temp_u', name: '临时账号', isAdmin: false },
        platformPermissions: [],
        envPermissions: [],
        security: {
          mustChangePassword: true,
          passwordExpired: false,
          passwordExpiringSoon: false,
          passwordExpiresInDays: 0,
          mfaEnabled: false,
        },
      })
    }
    if (url.pathname.endsWith('/sso/providers')) return Response.json({ enabled: false })
    if (url.pathname.endsWith('/me/password')) {
      attempt += 1
      if (attempt === 1) {
        return Response.json(
          {
            error: {
              code: 'validation_error',
              message: '参数校验失败',
              details: {
                fields: [{ field: 'new', message: '新密码不能与最近 5 次使用过的密码相同' }],
              },
            },
          },
          { status: 422 },
        )
      }
      changed = true
      return new Response(null, { status: 204 })
    }
    return Response.json({}, { status: 404 })
  })

  expect(await screen.findByRole('heading', { name: msg.auth.setTitle })).toBeTruthy()
  fireEvent.change(screen.getByLabelText(msg.auth.tempPassword), {
    target: { value: 'TempPass!2026aa' },
  })
  fireEvent.change(screen.getByLabelText(msg.auth.newPassword), {
    target: { value: 'NewPass!2026bb' },
  })
  fireEvent.change(screen.getByLabelText(msg.auth.confirmPassword), {
    target: { value: 'NewPass!2026bb' },
  })
  fireEvent.click(screen.getByRole('button', { name: msg.auth.saveNew }))

  expect(await screen.findByText('新密码不能与最近 5 次使用过的密码相同')).toBeTruthy()
  expect(screen.queryAllByRole('alert')).toHaveLength(0)

  fireEvent.change(screen.getByLabelText(msg.auth.newPassword), {
    target: { value: 'NewPass!2026cc' },
  })
  fireEvent.change(screen.getByLabelText(msg.auth.confirmPassword), {
    target: { value: 'NewPass!2026cc' },
  })
  fireEvent.click(screen.getByRole('button', { name: msg.auth.saveNew }))

  await waitFor(() => expect(screen.getByText(msg.auth.changed)).toBeTruthy())
  expect(screen.getByLabelText(msg.auth.username)).toBeTruthy()
})

it('首次改密或密码过期时遇到 401，清除暂存密码并保留站内返回地址，可直接重新登录', async () => {
  let loginPhase = 0
  mount(
    false,
    (path, init) => {
      const url = new URL(path, 'http://localhost')
      if (url.pathname.endsWith('/bootstrap')) return Response.json({ user: null })
      if (url.pathname.endsWith('/sso/providers')) return Response.json({ enabled: false })
      if (url.pathname.endsWith('/login')) {
        loginPhase += 1
        if (loginPhase === 1) {
          return Response.json({
            id: 'u1',
            username: 'temp_u',
            name: '临时账号',
            isAdmin: false,
            mustChangePassword: true,
            passwordExpired: false,
          })
        }
        const body = init?.body ? (JSON.parse(String(init.body)) as { password?: string }) : {}
        // 再次登录返回正常会话，验证安全 returnTo 被保留并直达目标页
        return Response.json({
          id: 'u1',
          username: 'temp_u',
          name: '临时账号',
          isAdmin: false,
          mustChangePassword: false,
          passwordExpired: false,
          got: body.password,
        })
      }
      if (url.pathname.endsWith('/me/password')) {
        return Response.json(
          { error: { code: 'unauthenticated', message: '请先登录' } },
          { status: 401 },
        )
      }
      return Response.json({}, { status: 404 })
    },
    '/login?returnTo=%2Faccount%2Ftokens',
  )

  // 1) 临时密码登录进入强改页（自动预填暂存临时密码）
  fireEvent.change(await screen.findByLabelText(msg.auth.username), { target: { value: 'temp_u' } })
  fireEvent.change(screen.getByLabelText(msg.auth.password), {
    target: { value: 'TempPass!2026aa' },
  })
  fireEvent.click(screen.getByRole('button', { name: /^登\s*录$/ }))
  expect(await screen.findByRole('heading', { name: msg.auth.setTitle })).toBeTruthy()
  expect((screen.getByLabelText(msg.auth.tempPassword) as HTMLInputElement).value).toBe(
    'TempPass!2026aa',
  )

  // 2) 会话中途过期，提交收到 401 -> 切回本地登录表单、显明确提示、清暂存密码、密码框空且可直登
  fireEvent.change(screen.getByLabelText(msg.auth.newPassword), {
    target: { value: 'NewPass!2026bb' },
  })
  fireEvent.change(screen.getByLabelText(msg.auth.confirmPassword), {
    target: { value: 'NewPass!2026bb' },
  })
  fireEvent.click(screen.getByRole('button', { name: msg.auth.saveNew }))

  expect(await screen.findByText(msg.common.errors.sessionEnded)).toBeTruthy()
  expect(screen.queryByRole('heading', { name: msg.auth.setTitle })).toBeNull()
  const pwInput = screen.getByLabelText(msg.auth.password) as HTMLInputElement
  expect((screen.getByLabelText(msg.auth.username) as HTMLInputElement).value).toBe('temp_u')
  expect(pwInput.value).toBe('')

  // 3) 直接重登 -> 沿保留的安全 returnTo 进入 /account/tokens
  fireEvent.change(pwInput, { target: { value: 'FreshPass!2026cc' } })
  fireEvent.click(screen.getByRole('button', { name: /^登\s*录$/ }))
  expect(await screen.findByTestId('dest-tokens')).toBeTruthy()

  // 4) passwordExpired 路径由 /me 恢复进入强改页后遇 401 同样清状态回本地登录且不回弹回改密页
  cleanup()
  let expiredSessionAlive = true
  mount(
    false,
    (path) => {
      const url = new URL(path, 'http://localhost')
      if (url.pathname.endsWith('/bootstrap')) {
        return Response.json({
          user: expiredSessionAlive
            ? { id: 'u2', username: 'exp_u', name: '过期账号', isAdmin: false }
            : null,
        })
      }
      if (url.pathname.endsWith('/me')) {
        return Response.json({
          user: { id: 'u2', username: 'exp_u', name: '过期账号', isAdmin: false },
          platformPermissions: [],
          envPermissions: [],
          security: {
            mustChangePassword: false,
            passwordExpired: true,
            passwordExpiringSoon: false,
            passwordExpiresInDays: 0,
            mfaEnabled: false,
          },
        })
      }
      if (url.pathname.endsWith('/sso/providers')) return Response.json({ enabled: false })
      if (url.pathname.endsWith('/me/password')) {
        expiredSessionAlive = false
        return Response.json(
          { error: { code: 'unauthenticated', message: '会话已过期' } },
          { status: 401 },
        )
      }
      return Response.json({}, { status: 404 })
    },
    '/login?returnTo=https%3A%2F%2Fevil.example%2Fphish',
  )

  expect(await screen.findByRole('heading', { name: msg.auth.expiredTitle })).toBeTruthy()
  fireEvent.change(screen.getByLabelText(msg.auth.currentPassword), {
    target: { value: 'OldPass!2026aa' },
  })
  fireEvent.change(screen.getByLabelText(msg.auth.newPassword), {
    target: { value: 'NewPass!2026bb' },
  })
  fireEvent.change(screen.getByLabelText(msg.auth.confirmPassword), {
    target: { value: 'NewPass!2026bb' },
  })
  fireEvent.click(screen.getByRole('button', { name: msg.auth.saveNew }))

  expect(await screen.findByText(msg.common.errors.sessionEnded)).toBeTruthy()
  expect(screen.queryByRole('heading', { name: msg.auth.expiredTitle })).toBeNull()
  expect(screen.getByLabelText(msg.auth.password)).toBeTruthy()
})

it('强改步骤遇到 403 错当前密码或 503 临时故障时仍停留在原表单可纠正或重试', async () => {
  let attempt = 0
  let sessionAlive = true
  mount(false, (path) => {
    const url = new URL(path, 'http://localhost')
    if (url.pathname.endsWith('/bootstrap')) {
      return Response.json({
        user: sessionAlive
          ? { id: 'u3', username: 'retry_u', name: '重试账号', isAdmin: false }
          : null,
      })
    }
    if (url.pathname.endsWith('/me')) {
      return Response.json({
        user: { id: 'u3', username: 'retry_u', name: '重试账号', isAdmin: false },
        platformPermissions: [],
        envPermissions: [],
        security: {
          mustChangePassword: true,
          passwordExpired: false,
          passwordExpiringSoon: false,
          passwordExpiresInDays: 0,
          mfaEnabled: false,
        },
      })
    }
    if (url.pathname.endsWith('/sso/providers')) return Response.json({ enabled: false })
    if (url.pathname.endsWith('/me/password')) {
      attempt += 1
      if (attempt === 1) {
        return Response.json(
          { error: { code: 'forbidden', message: '当前密码不匹配' } },
          { status: 403 },
        )
      }
      if (attempt === 2) {
        return Response.json(
          { error: { code: 'unavailable', message: '服务暂时不可用' } },
          { status: 503 },
        )
      }
      sessionAlive = false
      return new Response(null, { status: 204 })
    }
    return Response.json({}, { status: 404 })
  })

  expect(await screen.findByRole('heading', { name: msg.auth.setTitle })).toBeTruthy()
  fireEvent.change(screen.getByLabelText(msg.auth.tempPassword), {
    target: { value: 'WrongTemp!2026aa' },
  })
  fireEvent.change(screen.getByLabelText(msg.auth.newPassword), {
    target: { value: 'NewPass!2026bb' },
  })
  fireEvent.change(screen.getByLabelText(msg.auth.confirmPassword), {
    target: { value: 'NewPass!2026bb' },
  })
  fireEvent.click(screen.getByRole('button', { name: msg.auth.saveNew }))

  expect(await screen.findByText(msg.auth.wrongCurrent)).toBeTruthy()
  expect(screen.getByRole('heading', { name: msg.auth.setTitle })).toBeTruthy()

  // 纠正临时密码后遇 503 仍留原表单并保留新密码可重试
  fireEvent.change(screen.getByLabelText(msg.auth.tempPassword), {
    target: { value: 'RealTemp!2026aa' },
  })
  fireEvent.click(screen.getByRole('button', { name: msg.auth.saveNew }))
  expect(await screen.findByRole('alert')).toBeTruthy()
  expect(screen.getByRole('heading', { name: msg.auth.setTitle })).toBeTruthy()
  expect((screen.getByLabelText(msg.auth.newPassword) as HTMLInputElement).value).toBe(
    'NewPass!2026bb',
  )

  // 再次提交成功回登录
  fireEvent.click(screen.getByRole('button', { name: msg.auth.saveNew }))
  expect(await screen.findByText(msg.auth.changed)).toBeTruthy()
})

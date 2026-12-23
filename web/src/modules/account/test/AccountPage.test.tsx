import { afterEach, describe, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { authKeys } from '@/lib/auth'
import { msg } from '@/i18n'
import { ConfirmProvider } from '@/kit'
import { formatTime } from '@/lib/format'
import { accountKeys, tokenState } from '../api'
import { AccountPage } from '../AccountPage'

type FetchHandler = (
  pathname: string,
  method: string,
  init?: RequestInit,
) => Promise<Response> | Response

afterEach(() => {
  cleanup()
  window.localStorage.clear()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

function mountAccount(path: string, handler: FetchHandler) {
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: string | URL, init?: RequestInit) => {
      const pathname = new URL(String(input), 'http://local').pathname
      const method = (init?.method ?? 'GET').toUpperCase()
      return handler(pathname, method, init)
    }),
  )
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(authKeys.me, {
    user: { id: 'u1', name: '测试成员', username: 'member_a', isAdmin: false },
    platformPermissions: [],
    envPermissions: [],
    security: {
      mustChangePassword: false,
      passwordExpired: false,
      passwordExpiringSoon: false,
      passwordExpiresInDays: 90,
      mfaEnabled: false,
      mfaEnrollmentRequired: false,
    },
  })
  const router = createMemoryRouter(
    [
      { path: '/login', element: <div data-testid="login-page">登录页</div> },
      { path: '/account/:section', element: <AccountPage /> },
    ],
    { initialEntries: [path] },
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
  return { router, client }
}

describe('AccountPage 交互、异常重试与聚焦回归（P6-03）', () => {
  it('基本资料列出能进入的环境、类型和我的级别，不重复左栏的姓名和登录名', async () => {
    mountAccount('/account/profile', () =>
      Response.json([
        { id: 'lab', appId: 'app-lab', name: '实施验证', class: 'production', role: 'operator' },
      ]),
    )
    const row = (await screen.findByText('实施验证')).closest('tr')!
    expect(within(row).getByText(msg.shell.envClass.production)).toBeTruthy()
    expect(within(row).getByText(msg.account.level.operator)).toBeTruthy()
    expect(screen.getAllByText('member_a')).toHaveLength(1)
  })

  it('基本资料页 /environments 503 显示内联错误并支持重试恢复，不冒充无环境', async () => {
    let calls = 0
    mountAccount('/account/profile', (pathname) => {
      if (pathname.endsWith('/environments')) {
        calls += 1
        if (calls === 1) {
          return Response.json(
            { error: { code: 'unavailable', message: '服务暂时不可用' } },
            { status: 503 },
          )
        }
        return Response.json([{ id: 'lab', appId: 'app-lab', name: '实施验证', role: 'operator' }])
      }
      return Response.json({ items: [] })
    })

    expect(await screen.findByRole('alert')).toBeTruthy()
    expect(screen.queryByText(msg.account.noEnvironments)).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: msg.common.retry }))
    expect(await screen.findByText(/实施验证/)).toBeTruthy()
    expect(calls).toBe(2)
  })

  it('安全页改密 422 字段错误不重复顶部告警，MFA 503 显示错误并支持重试', async () => {
    let mfaCalls = 0
    mountAccount('/account/security', (pathname, method) => {
      if (pathname.endsWith('/me/mfa')) {
        mfaCalls += 1
        if (mfaCalls === 1) {
          return Response.json(
            { error: { code: 'unavailable', message: 'MFA 状态暂时不可用' } },
            { status: 503 },
          )
        }
        return Response.json({ enabled: false, required: false, recoveryRemaining: 0 })
      }
      if (pathname.endsWith('/me/password') && method === 'POST') {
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
      return Response.json({ items: [] })
    })

    expect(await screen.findByRole('alert')).toBeTruthy()
    expect(screen.queryByRole('button', { name: msg.account.mfaEnable })).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: msg.common.retry }))
    expect(await screen.findByRole('button', { name: msg.account.mfaEnable })).toBeTruthy()

    fireEvent.change(screen.getByLabelText(msg.account.currentPassword), {
      target: { value: 'OldPass!2026aa' },
    })
    fireEvent.change(screen.getByLabelText(msg.account.newPassword), {
      target: { value: 'NewPass!2026bb' },
    })
    fireEvent.change(screen.getByLabelText(msg.account.confirmPassword), {
      target: { value: 'NewPass!2026bb' },
    })
    fireEvent.click(screen.getByRole('button', { name: msg.account.savePassword }))

    expect(await screen.findByText('新密码不能与最近 5 次使用过的密码相同')).toBeTruthy()
    expect(screen.queryAllByRole('alert')).toHaveLength(0)
  })

  it('MFA 开启弹窗首呼失败可重试，验证码 422 仅标字段不重复弹窗底部提示；停用弹窗空码被拦截', async () => {
    let setupCalls = 0
    let enabled = false
    mountAccount('/account/security', (pathname, method) => {
      if (pathname.endsWith('/me/mfa')) {
        return Response.json({
          enabled,
          required: false,
          recoveryRemaining: enabled ? 8 : 0,
          verifiedAt: enabled ? '2026-12-20T00:00:00Z' : undefined,
        })
      }
      if (pathname.endsWith('/me/mfa/setup') && method === 'POST') {
        setupCalls += 1
        if (setupCalls === 1) {
          return Response.json(
            { error: { code: 'unavailable', message: '初始化失败' } },
            { status: 503 },
          )
        }
        return Response.json({
          secret: 'SYNTHETICSECRETBASE32',
          otpauthUri: 'otpauth://totp/test?secret=SYNTHETIC',
          digits: 6,
          period: 30,
        })
      }
      if (pathname.endsWith('/me/mfa/enable') && method === 'POST') {
        return Response.json(
          {
            error: {
              code: 'validation_error',
              message: '动态验证码无效或已过期',
              details: { field: 'code' },
            },
          },
          { status: 422 },
        )
      }
      return Response.json({})
    })

    fireEvent.click(await screen.findByRole('button', { name: msg.account.mfaEnable }))
    const dialog = await screen.findByRole('dialog', { name: msg.account.mfaSetupTitle })
    expect(await within(dialog).findByRole('alert')).toBeTruthy()
    expect(within(dialog).queryByRole('button', { name: msg.account.mfaConfirm })).toBeNull()

    fireEvent.click(within(dialog).getByRole('button', { name: msg.common.retry }))
    const codeInput = await within(dialog).findByLabelText(msg.account.mfaCode)
    fireEvent.change(codeInput, { target: { value: '000000' } })
    fireEvent.click(within(dialog).getByRole('button', { name: msg.account.mfaConfirm }))

    expect(await within(dialog).findByText('动态验证码无效或已过期')).toBeTruthy()
    expect(within(dialog).queryAllByRole('alert')).toHaveLength(0)
    fireEvent.click(within(dialog).getByRole('button', { name: msg.common.cancel }))

    // 停用弹窗：既不填验证码也不填恢复码时前端拦截，不发请求
    enabled = true
    cleanup()
    let disablePosted = false
    mountAccount('/account/security', (pathname, method) => {
      if (pathname.endsWith('/me/mfa')) {
        return Response.json({
          enabled: true,
          required: false,
          recoveryRemaining: 8,
          verifiedAt: '2026-12-20T00:00:00Z',
        })
      }
      if (pathname.endsWith('/me/mfa/disable') && method === 'POST') {
        disablePosted = true
        return new Response(null, { status: 204 })
      }
      return Response.json({})
    })
    fireEvent.click(await screen.findByRole('button', { name: msg.account.mfaDisable }))
    const disDialog = await screen.findByRole('dialog', { name: msg.account.mfaDisableTitle })
    fireEvent.change(within(disDialog).getByLabelText(msg.account.currentPassword), {
      target: { value: 'Pass!2026Valid' },
    })
    fireEvent.click(within(disDialog).getByRole('button', { name: msg.account.mfaDisable }))
    expect(await within(disDialog).findByText(msg.account.mfaDisableNeedCode)).toBeTruthy()
    expect(disablePosted).toBe(false)
  })

  it('登录设备页单条退出使用 L2 确认框，批量退出中途失败仍刷新会话列表', async () => {
    let sessionsList = [
      {
        id: 's-cur',
        userAgent: 'Chrome/159 Linux',
        ipAddress: '127.0.0.1',
        createdAt: '2026-12-19T00:00:00Z',
        lastSeenAt: '2026-12-20T00:00:00Z',
        expiresAt: '2026-12-26T00:00:00Z',
        current: true,
      },
      {
        id: 's-1',
        userAgent: 'Firefox/120 Linux',
        ipAddress: '10.0.0.2',
        createdAt: '2026-12-19T00:00:00Z',
        lastSeenAt: '2026-12-19T08:00:00Z',
        expiresAt: '2026-12-26T00:00:00Z',
        current: false,
      },
      {
        id: 's-2',
        userAgent: 'Safari/17 macOS',
        ipAddress: '10.0.0.3',
        createdAt: '2026-12-19T00:00:00Z',
        lastSeenAt: '2026-12-19T07:00:00Z',
        expiresAt: '2026-12-26T00:00:00Z',
        current: false,
      },
    ]
    let getCount = 0
    mountAccount('/account/sessions', (pathname, method) => {
      if (pathname.endsWith('/me/sessions') && method === 'GET') {
        getCount += 1
        return Response.json({ items: sessionsList })
      }
      if (pathname.endsWith('/me/sessions/s-1') && method === 'DELETE') {
        sessionsList = sessionsList.filter((s) => s.id !== 's-1')
        return new Response(null, { status: 204 })
      }
      if (pathname.endsWith('/me/sessions/s-2') && method === 'DELETE') {
        return Response.json(
          { error: { code: 'unavailable', message: '第二台设备注销失败' } },
          { status: 503 },
        )
      }
      return Response.json({ items: [] })
    })

    expect(await screen.findByText('10.0.0.2')).toBeTruthy()
    // 每行只有一个操作，直接显示；点了打开 L2 确认框
    expect(screen.queryByRole('button', { name: msg.common.more })).toBeNull()
    fireEvent.click(screen.getAllByRole('button', { name: msg.account.revokeSession })[0])
    const singleDialog = await screen.findByRole('dialog', { name: msg.account.revokeSessionTitle })
    expect(within(singleDialog).getByRole('button', { name: msg.common.cancel })).toBeTruthy()
    fireEvent.click(within(singleDialog).getByRole('button', { name: msg.common.cancel }))

    // 批量退出：s-1 成功，s-2 失败 -> 错误留在弹窗且 finally 仍失效刷新列表移除 s-1
    fireEvent.click(screen.getByRole('button', { name: msg.account.revokeOthers }))
    const allDialog = await screen.findByRole('dialog', { name: msg.account.revokeOthersTitle })
    fireEvent.click(within(allDialog).getByRole('button', { name: msg.account.revokeOthers }))
    await waitFor(() => expect(getCount).toBeGreaterThanOrEqual(2))
    await waitFor(() => expect(screen.queryByText('10.0.0.2')).toBeNull())
    expect(screen.getByText('10.0.0.3')).toBeTruthy()
  })

  it('新建令牌 422 字段错误仅落字段不重复弹窗底部告警', async () => {
    mountAccount('/account/tokens', (pathname, method) => {
      if (pathname.endsWith('/me/tokens') && method === 'GET') {
        return Response.json({ items: [] })
      }
      if (pathname.endsWith('/me/tokens') && method === 'POST') {
        return Response.json(
          {
            error: {
              code: 'validation_error',
              message: '参数校验失败',
              details: { fields: [{ field: 'name', message: '令牌名称无效' }] },
            },
          },
          { status: 422 },
        )
      }
      return Response.json({ items: [] })
    })

    const newBtns = await screen.findAllByRole('button', { name: msg.account.newToken })
    fireEvent.click(newBtns[0])
    const dialog = await screen.findByRole('dialog', { name: msg.account.newToken })
    fireEvent.change(within(dialog).getByLabelText(msg.account.tokenName), {
      target: { value: 'bad name' },
    })
    fireEvent.click(within(dialog).getByRole('button', { name: msg.account.newToken }))

    expect(await within(dialog).findByText('令牌名称无效')).toBeTruthy()
    expect(within(dialog).queryAllByRole('alert')).toHaveLength(0)
  })
})

describe('个人访问令牌（P7-09）', () => {
  const item = {
    id: 'tk-1',
    ownerId: 'u1',
    ownerType: 'user',
    name: '菜单回读',
    tokenPrefix: 'sample',
    createdAt: '2026-12-01T00:00:00Z',
    expiresAt: '2026-12-08T00:00:00Z',
  }

  it('空态保留两个新建入口且只有一个主按钮，空态入口可打开表单', async () => {
    mountAccount('/account/tokens', () => Response.json({ items: [] }))
    await screen.findByText(msg.account.tokensEmpty)
    const buttons = screen.getAllByRole('button', { name: msg.account.newToken })
    expect(buttons).toHaveLength(2)
    expect(buttons.filter((b) => b.classList.contains('bg-primary'))).toHaveLength(1)
    fireEvent.click(buttons[1])
    expect(await screen.findByRole('dialog', { name: msg.account.newToken })).toBeTruthy()
  })

  it('七天整进入临期，到期或无效时间不显示有效，吊销优先', () => {
    const now = Date.parse(item.createdAt)
    expect(tokenState(item, now - 1)).toBe('active')
    expect(tokenState(item, now)).toBe('expiring')
    expect(tokenState(item, Date.parse(item.expiresAt))).toBe('expired')
    expect(tokenState({ ...item, expiresAt: '' }, now)).toBe('expired')
    expect(tokenState({ ...item, revokedAt: item.createdAt }, Date.parse(item.expiresAt))).toBe(
      'revoked',
    )
  })

  it('重开个人令牌页读取管理员吊销后的状态，刷新失败不继续显示旧行', async () => {
    let revoked = false
    let unavailable = false
    const { router, client } = mountAccount('/account/tokens', (path) => {
      if (!path.endsWith('/me/tokens')) return Response.json([])
      if (unavailable)
        return Response.json({ error: { message: '列表暂时不可用' } }, { status: 503 })
      return Response.json({
        items: [
          {
            ...item,
            expiresAt: '2099-01-01T00:00:00Z',
            revokedAt: revoked ? item.createdAt : undefined,
          },
        ],
      })
    })
    expect(await screen.findByText(msg.status.tokenHealth.active)).toBeTruthy()
    await act(() => router.navigate('/account/profile'))
    revoked = true
    await act(() => router.navigate('/account/tokens'))
    expect(await screen.findByText(msg.status.tokenHealth.revoked)).toBeTruthy()
    expect(screen.getByText(item.name).closest('tr')?.querySelector('button')).toBeNull()
    unavailable = true
    await act(() => client.invalidateQueries({ queryKey: accountKeys.tokens }))
    expect(await screen.findByRole('alert')).toBeTruthy()
    expect(screen.queryByText(item.name)).toBeNull()
    expect(screen.queryByText(msg.account.tokensEmpty)).toBeNull()
    unavailable = false
    fireEvent.click(screen.getByRole('button', { name: msg.common.retry }))
    expect(await screen.findByText(msg.status.tokenHealth.revoked)).toBeTruthy()
  })

  it('服务端返回已到期的时间时不展示或复制明文，离开页面清除弹窗', async () => {
    const { router } = mountAccount('/account/tokens', (path, method) => {
      if (path.endsWith('/me/tokens') && method === 'POST') {
        return Response.json({
          token: crypto.randomUUID(),
          item: { ...item, expiresAt: new Date(Date.now() - 1000).toISOString() },
        })
      }
      return Response.json({ items: [] })
    })
    fireEvent.click((await screen.findAllByRole('button', { name: msg.account.newToken }))[0])
    const form = await screen.findByRole('dialog', { name: msg.account.newToken })
    fireEvent.change(within(form).getByLabelText(msg.account.tokenName), {
      target: { value: item.name },
    })
    fireEvent.click(within(form).getByRole('button', { name: msg.account.newToken }))
    const modal = await screen.findByRole('dialog', { name: msg.account.tokenCreated })
    const field = within(modal).getByLabelText(msg.common.oneTimeSecret) as HTMLInputElement
    expect(field.disabled && field.value === msg.common.expired).toBe(true)
    expect(within(modal).queryByRole('button', { name: msg.common.copy })).toBeNull()
    expect(within(modal).queryByRole('button', { name: msg.common.download })).toBeNull()
    await act(() => router.navigate('/account/sessions'))
    expect(screen.queryByLabelText(msg.common.oneTimeSecret)).toBeNull()
  })

  it('一次性显示签发响应的有效期，取消关闭仍可保存，确认后不在页面和请求缓存保留', async () => {
    const token = crypto.randomUUID()
    const expiresAt = new Date(Date.now() + 3 * 86_400_000).toISOString()
    let posts = 0
    const { client } = mountAccount('/account/tokens', (path, method) => {
      if (path.endsWith('/me/tokens') && method === 'POST') {
        posts++
        return Response.json({ token, item: { ...item, expiresAt } }, { status: 201 })
      }
      return Response.json({ items: posts ? [{ ...item, expiresAt }] : [] })
    })
    fireEvent.click((await screen.findAllByRole('button', { name: msg.account.newToken }))[0])
    const form = await screen.findByRole('dialog', { name: msg.account.newToken })
    fireEvent.change(within(form).getByLabelText(msg.account.tokenName), {
      target: { value: item.name },
    })
    fireEvent.click(within(form).getByRole('button', { name: msg.account.newToken }))
    const modal = await screen.findByRole('dialog', { name: msg.account.tokenCreated })
    const field = within(modal).getByLabelText(msg.common.oneTimeSecret) as HTMLInputElement
    expect(field.readOnly && field.value === token).toBe(true)
    expect(modal.textContent).toContain(formatTime(expiresAt))
    const close = () =>
      fireEvent.click(within(modal).getByRole('button', { name: msg.common.close }))
    const confirmation = async () => {
      const title = await screen.findByText(msg.common.confirmSavedTitle)
      return title.closest<HTMLElement>('[role="dialog"]')!
    }
    await waitFor(() => expect(client.isMutating()).toBe(0))
    close()
    fireEvent.click(within(await confirmation()).getByRole('button', { name: msg.common.cancel }))
    expect(field.isConnected && field.value === token).toBe(true)
    close()
    fireEvent.click(
      within(await confirmation()).getByRole('button', { name: msg.common.confirmSavedOk }),
    )
    await waitFor(() => expect(screen.queryByLabelText(msg.common.oneTimeSecret)).toBeNull())
    expect(await screen.findByText(item.name)).toBeTruthy()
    expect(posts).toBe(1)
    expect(JSON.stringify(client.getQueriesData({})).includes(token)).toBe(false)
    expect(
      client
        .getMutationCache()
        .getAll()
        .some((m) => JSON.stringify(m.state).includes(token)),
    ).toBe(false)
  })
})

import { afterEach, describe, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryRouter, RouterProvider } from '@/lib/router'

import { TestShell } from '@/testing/shell'
import { api } from '@/lib/request/client'
import { ApiError } from '@/lib/request/errors'
import { Component } from '../routes'
import { adminKeys } from '../api'
import { msg } from '@/i18n'
import { notifications } from '../notifications'
import { notify as N } from '../integrationMessages.json'
import { ConfirmProvider } from '@/kit'

const base = '/console/admin/'
const notify = base + 'integrations/notify'
const cluster = (id: string) => base + 'environments/' + id + '/k8s'
const channel = {
  id: 'channel',
  revision: 1,
  kind: 'webhook' as const,
  name: '值班组',
  enabled: true,
  purposes: ['alert' as const],
  urlHost: 'hooks.invalid',
  hasUrl: true,
  hasSigningSecret: true,
  updatedAt: '',
  lastTest: null,
}
const data = {
  items: [channel],
  capabilities: { kinds: ['webhook'], purposes: ['alert'] },
  total: 1,
}

function mount(
  path: string,
  {
    write = true,
    read = true,
    admin = true,
    channels = async (): Promise<unknown> => data,
    states = async (): Promise<unknown> => ({
      integrations: { notify: { status: 'configured_tested' } },
    }),
    grants = [] as string[],
    answers = {} as Record<string, unknown>,
  } = {},
) {
  const permissions = [
    'system.environment:read',
    ...(read ? ['system.integration:read'] : []),
    ...(write ? ['system.integration:write', 'env.settings:write'] : []),
    ...grants,
  ]
  const get = vi.spyOn(api, 'get').mockImplementation(async (url, options) => {
    if (url in answers) return answers[url]
    if (url === '/me') return { user: { id: 'actor', isAdmin: admin } }
    if (url === '/me/navigation' && path.endsWith('/k8s')) {
      const platformPermissions = [
        'system.environment:read',
        ...(write ? ['system.environment:write'] : []),
      ]
      return {
        environmentId: options?.query?.environment,
        permissions: platformPermissions,
        platformPermissions,
        envPermissions: [],
      }
    }
    if (url === '/me/navigation') return { permissions, platformPermissions: permissions }
    if (url === '/environments') return []
    if (url === '/system/integrations/status') return states()
    if (url === '/system/integrations/object-stores') return { items: [] }
    if (url === '/system/integrations') return { items: [] }
    if (url === '/system/notification-channels') return channels()
    if (url.startsWith('/system/environments/')) return { id: url.split('/').pop(), name: '环境' }
    if (url.endsWith('/k8s_cluster')) {
      const scope = url.split('/')[2]
      if (scope === 'denied') throw new ApiError(403, 'hidden')
      return {
        scope,
        kind: 'k8s_cluster',
        source: scope === 'b' ? 'unconfigured' : 'environment',
        status: 'configured_tested',
        hasCredentials: true,
        configured: true,
        enabled: true,
        config: { apiServer: 'hidden', namespace: 'sample', caCertPem: 'hidden' },
        lastTestStatus: 'passed',
        lastTestMessage: 'hidden',
      }
    }
    throw new Error('Unexpected request')
  })
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  const router = createMemoryRouter([{ path: '/console/admin/*', element: <Component /> }], {
    initialEntries: [path],
  })
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <ConfirmProvider>
          <RouterProvider router={router} />
        </ConfirmProvider>
      </QueryClientProvider>
    </TestShell>,
  )
  return { get, router, client }
}

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
})

it('未知集成分区保持原地址，显示页面不存在且不请求连接状态和渠道', async () => {
  const path = base + 'integrations/overview'
  const { get, router } = mount(path)
  await screen.findByText('页面不存在')
  expect(router.state.location.pathname).toBe(path)
  expect(get.mock.calls.some(([url]) => url.startsWith('/system/'))).toBe(false)
})

it('单点登录一次只填一种方式，先打开使用中的那种，切换后没保存的内容还在', async () => {
  const provider = (kind: string, enabled: boolean) => ({
    kind,
    enabled,
    name: kind.toUpperCase(),
    autoProvision: false,
    hasSecret: false,
    config: {},
  })
  mount(base + 'integrations/sso', {
    grants: ['system.user:read', 'system.user:write'],
    answers: { '/system/sso': { items: [provider('oidc', false), provider('ldap', true)] } },
  })
  const S = msg.admin.integrations.sso
  expect(
    (await screen.findByRole('radio', { name: S.inUse('LDAP') })).getAttribute('aria-checked'),
  ).toBe('true')
  expect(screen.getAllByRole('button', { name: msg.admin.common.save })).toHaveLength(1)
  fireEvent.change(screen.getByRole('textbox', { name: new RegExp(S.userDnTemplate) }), {
    target: { value: 'uid={0}' },
  })
  fireEvent.click(screen.getByRole('radio', { name: 'OIDC' }))
  expect(screen.queryByRole('textbox', { name: new RegExp(S.userDnTemplate) })).toBeNull()
  fireEvent.click(screen.getByRole('radio', { name: S.inUse('LDAP') }))
  expect(
    screen.getByRole<HTMLInputElement>('textbox', { name: new RegExp(S.userDnTemplate) }).value,
  ).toBe('uid={0}')
})

it('用户详情列出能进入的环境和级别，点环境去它的成员列表', async () => {
  mount(base + 'users/u1/profile', {
    grants: ['system.user:read'],
    answers: {
      '/accounts': [
        { id: 'u1', name: '周明远', username: 'zhou', status: 'active', isAdmin: false },
      ],
      '/accounts/u1/environments': {
        items: [{ id: 'e1', name: '华东', class: 'production', level: 'operate' }],
      },
    },
  })
  const link = await screen.findByRole('link', { name: '华东' })
  expect(link.getAttribute('href')).toBe(base + 'environments/e1/members')
  expect(link.closest('tr')!.textContent).toContain(msg.common.envLevels.operate)
})

describe('通知分区与权限', () => {
  it.each(['返回 404', '缺少能力清单'])(
    '渠道读取%s时在原地重试，不跳到对象存储',
    async (failure) => {
      const channels = vi
        .fn()
        .mockImplementationOnce(async () => {
          if (failure === '返回 404') throw new ApiError(404, 'hidden')
          return { items: [], total: 0 }
        })
        .mockResolvedValue(data)
      const { get, router } = mount(notify, { channels })
      await screen.findByText(N.unavailable)
      expect(router.state.location.pathname).toBe(notify)
      expect(channels).toHaveBeenCalledTimes(1)
      expect(get.mock.calls.some(([url]) => url === '/openapi.json')).toBe(false)
      expect(get.mock.calls.some(([url]) => url.endsWith('/object-stores'))).toBe(false)
      fireEvent.click(screen.getByText('重试'))
      await screen.findByText(channel.name)
      expect(channels).toHaveBeenCalledTimes(2)
    },
  )
  it('无平台读权不请求通知路由和渠道', async () => {
    const { get } = mount(notify, { read: false })
    await screen.findByText(/没有权限/)
    expect(
      get.mock.calls.some(([url]) => url.includes('notification') || url === '/openapi.json'),
    ).toBe(false)
  })
  it.each([{ write: false }, { admin: false }])(
    '只读与非管理员均只能看脱敏详情 %o',
    async (props) => {
      mount(notify, props)
      fireEvent.click(await screen.findByText('查看'))
      await screen.findByText(channel.urlHost)
      expect(screen.queryByText(N.send)).toBeNull()
      expect(screen.queryByText(N.add)).toBeNull()
      expect(document.querySelector('input[type="password"]')).toBeNull()
      expect(screen.queryByText(N.task)).toBeNull()
    },
  )
  it('渠道刷新缺页时保留已确认的只读列表，重试成功后才允许写入', async () => {
    const channels = vi
      .fn()
      .mockResolvedValueOnce(data)
      .mockResolvedValueOnce({ ...data, total: 2 })
      .mockResolvedValue(data)
    mount(notify, { channels })
    await screen.findByText(N.add)
    fireEvent.click(screen.getByRole('button', { name: '刷新' }))
    await screen.findByText(N.unavailable)
    expect(screen.getByText(channel.name)).toBeTruthy()
    expect(screen.queryByText(N.add)).toBeNull()
    expect(screen.queryByText(N.send)).toBeNull()
    expect(screen.queryByText('编辑')).toBeNull()
    fireEvent.click(screen.getByText(N.retry))
    await screen.findByText(N.add)
    expect(screen.getByText('编辑')).toBeTruthy()
    expect(screen.queryByText(N.unavailable)).toBeNull()
  })
  it('读取失败可重试，刷新 403 时清除旧行', async () => {
    const channels = vi
      .fn()
      .mockRejectedValueOnce(new ApiError(503, 'hidden'))
      .mockResolvedValueOnce(data)
      .mockRejectedValue(new ApiError(403, 'hidden'))
    mount(notify, { channels })
    fireEvent.click(await screen.findByText('重试'))
    await screen.findByText(channel.name)
    fireEvent.click(screen.getByRole('button', { name: '刷新' }))
    await screen.findByText(N.denied)
    expect(screen.queryByText(channel.name)).toBeNull()
    expect(document.body.textContent).not.toContain('hidden')
  })
  it('字段错误不回显服务端原文，未保存的地址和密钥均为空', async () => {
    const save = vi.spyOn(notifications, 'save').mockRejectedValue(
      new ApiError(422, 'hidden', '', {
        fields: [{ field: 'url', message: 'hidden' }],
      }),
    )
    mount(notify)
    fireEvent.click(await screen.findByText('编辑'))
    await screen.findByText(N.address)
    expect(
      [...document.querySelectorAll<HTMLInputElement>('input[type="password"]')].map(
        (i) => i.value,
      ),
    ).toEqual(['', ''])
    fireEvent.click(screen.getByText('保存'))
    await screen.findByText(N.addressInvalid)
    expect(save).toHaveBeenCalledTimes(1)
    expect(document.body.textContent).not.toContain('hidden')
  })
})

describe('环境集群按环境隔离', () => {
  it('同一路由切换环境时立即丢弃前一个环境结果，拒绝后无残留', async () => {
    const { router, get } = mount(cluster('a'), { write: false })
    await screen.findByText('已配置并测试通过')
    expect(document.querySelector('form')).toBeNull()
    expect(document.body.textContent).not.toContain('hidden')
    await act(async () => {
      await router.navigate(cluster('b'))
    })
    await screen.findByText(/尚未登记容器集群/)
    expect(screen.queryByText('已配置并测试通过')).toBeNull()
    expect(screen.queryByText('已设置')).toBeNull()
    await act(async () => {
      await router.navigate(cluster('denied'))
    })
    await screen.findByText(/无法访问本环境的集群/)
    expect(screen.queryByText('已配置并测试通过')).toBeNull()
    expect(get.mock.calls.filter(([url]) => url.endsWith('k8s_cluster'))).toHaveLength(3)
  })
  it('集群凭据留空，不缺省覆盖未挂载的参数，地址变化时必须重填', async () => {
    const put = vi.spyOn(api, 'put').mockResolvedValue({
      scope: 'a',
      kind: 'k8s_cluster',
      source: 'environment',
      enabled: true,
      hasCredentials: true,
      config: { apiServer: 'hidden', namespace: 'sample', caCertPem: 'hidden' },
    })
    mount(cluster('a'))
    await screen.findByText('已配置并测试通过')
    fireEvent.click(await screen.findByText('保存'))
    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    expect(put.mock.calls[0]?.[1]).toMatchObject({
      config: { namespace: 'sample' },
      credentials: undefined,
    })
    await waitFor(() => expect(screen.getByText('保存').closest('button')?.disabled).toBe(false))
    fireEvent.click(screen.getByText('手动填写连接参数'))
    const input = await screen.findByLabelText(/API Server/)
    expect((input as HTMLInputElement).value).toBe('')
    fireEvent.change(input, { target: { value: 'changed' } })
    await waitFor(() => expect((input as HTMLInputElement).value).toBe('changed'))
    fireEvent.click(screen.getByText('保存'))
    await screen.findByText(/更换集群地址后/)
    expect(put).toHaveBeenCalledTimes(1)
  })
})

describe('平台连接状态', () => {
  it('刷新失败时隐藏旧结果并允许重新读取，设置分区忽略旧版状态', async () => {
    const storage = base + 'integrations/storage'
    const tested = { status: 'configured_tested' }
    const states = vi
      .fn()
      .mockResolvedValueOnce({
        integrations: { registry: tested, upstreams: tested },
      })
      .mockRejectedValueOnce(new ApiError(503, 'hidden-probe'))
      .mockResolvedValue({ integrations: { registry: { status: 'test_failed' } } })
    const { client } = mount(storage, { states })
    const dot = (key: string) =>
      document.querySelector(
        'a[href="' + base + 'integrations/' + key + '"] [role="img"][data-tone]',
      )
    await waitFor(
      () => expect(dot('registry')?.getAttribute('aria-label')).toBe('已配置并测试通过'),
      { timeout: 3500 },
    )
    expect(dot('storage')).toBeNull()
    expect(dot('runtime')).toBeNull()
    expect(dot('security')).toBeNull()
    await act(async () => {
      await client.invalidateQueries({ queryKey: adminKeys.integrationsStatus })
    })
    await screen.findByText(msg.admin.integrations.statusUnavailable)
    expect(dot('registry')).toBeNull()
    expect(document.body.textContent).not.toContain('hidden-probe')
    fireEvent.click(screen.getByRole('button', { name: msg.common.retry }))
    await waitFor(() => expect(dot('registry')?.getAttribute('aria-label')).toBe('测试失败'))
    expect(screen.queryByText(msg.admin.integrations.statusUnavailable)).toBeNull()
  })
})

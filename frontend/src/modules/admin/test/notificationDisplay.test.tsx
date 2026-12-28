import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { fieldEl } from '@/testing/field'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { NARROW_PANE, stubTableWidth } from '@/testing/table'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { msg } from '@/i18n'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { notify as N } from '../integrationMessages.json'
import F from '../notificationMessages.json'
import {
  availableKinds,
  canTest,
  channelBody,
  createSaveIntent,
  draftErrors,
  readChannels,
  receipt,
  robotHosts,
  testSummary,
  validAddress,
  type Channel,
  type ChannelKind,
  type ChannelList,
  type Draft,
} from '../notifications'
import { Component } from '../routes'
import { ConfirmProvider } from '@/kit'

type HttpChannelKind = 'webhook' | 'wecom' | 'dingtalk' | 'feishu'
const kinds: HttpChannelKind[] = ['webhook', 'wecom', 'dingtalk', 'feishu']
const robots = ['wecom', 'dingtalk', 'feishu'] as const
const list: ChannelList = { purposes: ['alert', 'task'], kinds, items: [] }
const draft: Draft = { name: '研发值班', enabled: true, purposes: ['task'] }
const test = {
  testId: 'sample',
  channelId: 'demo',
  revision: 3,
  status: 'failed' as const,
  requestId: 'req_12345678',
  createdAt: '',
}
function row(kind: HttpChannelKind): Channel {
  return {
    id: 'demo',
    name: '研发值班',
    kind,
    revision: 3,
    enabled: true,
    purposes: ['alert'],
    hasUrl: true,
    hasSigningSecret: kind !== 'wecom',
    urlHost: kind === 'webhook' ? 'hooks.invalid' : robotHosts[kind],
    updatedAt: '',
    lastTest: null,
  }
}
const address = (authority: string) => ['https:', '', authority, 'fixture-only'].join('/')

describe('渠道能力、主机与凭据', () => {
  it('只用本次声明的方式和用途，忽略未知类型和多余数据', () => {
    const first = readChannels({
      capabilities: { kinds: ['wecom', 'other', 'webhook', 'wecom'], purposes: ['alert'] },
      items: kinds.map((kind) => ({
        ...row(kind),
        url: 'private-url',
        signingSecret: 'private-signature',
        hasSigningSecret: true,
      })),
      total: 4,
    })
    expect(availableKinds(first!)).toEqual(['webhook', 'wecom'])
    expect(first?.items.map((c) => c.kind)).toEqual(['webhook', 'wecom'])
    expect(first?.items[1].hasSigningSecret).toBe(false)
    expect(JSON.stringify(first)).not.toContain('private-')
    expect(
      readChannels({
        capabilities: { kinds: ['other'], purposes: ['alert'] },
        items: [],
        total: 0,
      }),
    ).toBeNull()
  })

  it('仅通用能力时，不能把机器人保存为通用渠道', () => {
    const legacy = { purposes: list.purposes, items: [] }
    expect(availableKinds(legacy)).toEqual(['webhook'])
    expect(draftErrors({ ...draft, kind: 'wecom' }, legacy).kind).toBe(F.choose)
    expect(() => channelBody({ ...draft, kind: 'wecom' }, legacy)).toThrow(F.choose)
  })

  it.each(robots)('%s 校验精确主机与 HTTPS 默认端口', (kind) => {
    const host = robotHosts[kind]
    for (const good of [host, host.toUpperCase(), host + ':443'])
      expect(validAddress(address(good), kind)).toBe(true)
    for (const bad of [
      'x.' + host,
      host + '.invalid',
      host + '.',
      'x@' + host,
      host + '@hooks.invalid',
      host + ':444',
      '@' + host,
    ]) {
      expect(validAddress(address(bad), kind)).toBe(false)
    }
    expect(validAddress(address(host).replace('https:', 'http:'), kind)).toBe(false)
    expect(validAddress(address(host) + '#extra', kind)).toBe(false)
    expect(draftErrors({ ...draft, kind, url: address('hooks.invalid') }, list).url).toContain(host)
    const bad = { ...row(kind), urlHost: 'hooks.invalid' }
    expect(canTest(bad)).toBe(false)
    expect(draftErrors(draft, list, bad).url).toBe(F.hostError)
  })

  it.each(kinds)('%s 保留方式、旧连接和修订，禁用不改名称或已有用途', (kind) => {
    const c = row(kind)
    expect(canTest(c)).toBe(true)
    expect(channelBody(draft, list, c)).toEqual({
      kind,
      name: draft.name,
      revision: 3,
      enabled: true,
      purposes: ['task'],
    })
    expect(
      channelBody(
        { ...draft, enabled: false, name: '其他', url: 'discarded', signingSecret: 'discarded' },
        list,
        c,
      ),
    ).toEqual({ kind, name: c.name, revision: 3, enabled: false, purposes: c.purposes })
    const different = kind === 'webhook' ? 'wecom' : 'webhook'
    expect(() => channelBody({ ...draft, kind: different }, list, c)).toThrow(F.choose)
  })

  it('企业微信不提交任何签名字段，切换方式后幂等键改变', () => {
    const intent = createSaveIntent()
    const wecom = channelBody(
      { ...draft, kind: 'wecom', signingSecret: 'private-signature', clearSigningSecret: true },
      list,
    )
    expect(wecom).not.toHaveProperty('signingSecret')
    expect(wecom).not.toHaveProperty('clearSigningSecret')
    const first = intent(wecom)
    expect(intent({ ...wecom })).toBe(first)
    expect(intent(channelBody({ ...draft, kind: 'dingtalk' }, list))).not.toBe(first)
  })

  it.each(['dingtalk', 'feishu'] as const)('%s 允许无签名，原来已签名时换址必须重填', (kind) => {
    const next = { ...draft, kind, url: address(robotHosts[kind]) }
    expect(draftErrors(next, list)).toEqual({})
    expect(draftErrors(next, list, row(kind)).signingSecret).toBe(N.secretRequired)
    expect(
      draftErrors({ ...next, clearSigningSecret: true }, list, row(kind)).clearSigningSecret,
    ).toBe(N.secretInvalid)
    expect(
      channelBody({ ...draft, clearSigningSecret: true }, list, row(kind)).clearSigningSecret,
    ).toBe(true)
    expect(channelBody({ ...next, signingSecret: 'sample' }, list, row(kind)).signingSecret).toBe(
      'sample',
    )
  })
})

describe('只显示安全的测试结果', () => {
  it.each(kinds)('%s 策略拒绝只用当前主机提示', (kind) => {
    const c = row(kind)
    const result = receipt({ ...test, message: '出站策略拒绝连接 private-body' }, c)
    expect(testSummary(c, result!)).toContain(c.urlHost)
    expect(JSON.stringify(result)).not.toContain('private-body')
    expect(receipt({ ...test, revision: 9, message: '出站策略拒绝连接' }, c)).toBeNull()
  })
  it('严格模式拒绝与重试耗尽使用固定摘要', () => {
    const c = row('wecom')
    const denied = receipt(
      { ...test, message: '请检查出站策略与地址，严格模式需将 qyapi.weixin.qq.com 加入允许列表' },
      c,
    )
    expect(testSummary(c, denied!)).toBe(F.policy + ' ' + robotHosts.wecom)
    const exhausted = receipt({ ...test, message: '机器人发送频率已达上限，已达到重试上限' }, c)
    const summary = testSummary(c, exhausted!)
    expect(summary).toBe('机器人发送频率已达上限，已达到重试上限')
  })

  it.each([
    ['wecom', '机器人返回错误码 40014', '40014', false],
    ['wecom', '机器人返回错误码 45009', '45009', true],
    ['dingtalk', '机器人返回错误码 310000', '310000', false],
    ['feishu', '机器人返回错误码 11232', '11232', true],
    ['feishu', '机器人返回错误码 19021', '19021', false],
    ['feishu', '接收端返回 HTTP 429，请核对渠道配置', '429', true],
    ['wecom', '接收端返回 HTTP 403，请核对渠道配置', '403', false],
  ] as const)('对照实际摘要 %s %s，未决不报失败', (kind, message, code, limited) => {
    const c = row(kind)
    const result = receipt({ ...test, message }, c)
    expect(testSummary(c, result!)).toContain(code)
    expect(result?.retry).toBeUndefined()
    if (!limited) return
    const waiting = receipt({ ...test, status: 'pending', message: message + '，一分钟后重试' }, c)
    expect(waiting?.retry).toBe('scheduled')
    expect(testSummary(c, waiting!)).toContain(F.scheduled)
    expect(testSummary(c, waiting!)).toContain(code)
    const failed = receipt({ ...test, message: message + '，已达到重试上限' }, c)
    expect(failed?.retry).toBe('exhausted')
    expect(testSummary(c, failed!)).toContain(F.exhausted)
    expect(testSummary(c, failed!)).toContain(code)
    const unknown = receipt({ ...test, status: 'unknown', message: message + '，一分钟后重试' }, c)
    expect(testSummary(c, unknown!)).toBe(N.unknown)
  })

  it.each([
    ['接收端返回 HTTP 403，请核对渠道配置', '403'],
    ['飞书错误码 21012', '21012'],
    ['errcode=-1', '-1'],
  ])('从 %s 仅保留数字', (message, code) => {
    const c = row('feishu')
    const result = receipt({ ...test, message: message + ' private-body' }, c)
    expect(testSummary(c, result!)).toContain(code)
    expect(JSON.stringify(result)).not.toContain('private-body')
  })
})

const channelPath = '/api/v1/system/notification-channels'
const runtime = '/api/v1/system/settings/runtime'
const doc = {
  paths: {
    '/system/notification-channels': { get: {}, post: {} },
    '/system/notification-channels/{id}': { put: {} },
    '/system/notification-channels/{id}/test': { post: {} },
    '/system/notification-tests/{id}': { get: {} },
    '/environments/{env}/notification-options': { get: {} },
  },
}
const permission = (write: boolean) => {
  const permissions = ['system.integration:read', ...(write ? ['system.integration:write'] : [])]
  return { permissions, platformPermissions: permissions }
}
let client: QueryClient
const unexpected: string[] = []
beforeEach(() => {
  stubTableWidth(NARROW_PANE)
  client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } })
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  client.clear()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
  expect(unexpected.splice(0)).toEqual([])
})

function mount(
  options: {
    settings?: (Response | Promise<Response>)[]
    write?: boolean
    read?: boolean
    types?: ChannelKind[]
    original?: Channel
    save?: Response | Promise<Response>
  } = {},
) {
  const {
    settings = [Response.json({ externalUrl: '' })],
    types = kinds,
    original = row(types[0] === 'smtp' ? 'webhook' : types[0]),
  } = options
  const gets: string[] = []
  const writes: unknown[] = []
  const nav =
    options.read === false
      ? { permissions: [], platformPermissions: [] }
      : permission(options.write !== false)
  client.setQueryData(envKeys.list, [])
  client.setQueryData(authKeys.me, { user: { id: 'actor', isAdmin: true } })
  client.setQueryData(authKeys.navigation(''), nav)
  client.setQueryData(authKeys.bootstrap, { site: { timezone: 'Asia/Shanghai' } })
  vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
    if (init.method === 'GET') {
      gets.push(url)
      if (url === '/api/v1/openapi.json') return Response.json(doc)
      if (url === '/api/v1/system/integrations/status') return Response.json({ integrations: {} })
      if (url === runtime && settings.length) return settings.shift()
      if (url === channelPath + '?page=1&pageSize=200') {
        return Response.json({
          items: [original],
          total: 1,
          capabilities: { kinds: types, purposes: list.purposes },
        })
      }
    }
    if (options.save && init.method === 'PUT' && url === channelPath + '/demo') {
      writes.push(JSON.parse(String(init.body)))
      return options.save
    }
    unexpected.push(init.method + ' ' + url)
    return new Response(null, { status: 403 })
  })
  const router = createMemoryRouter([{ path: '/console/admin/*', element: <Component /> }], {
    initialEntries: ['/console/admin/integrations/notify'],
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
  return { gets, writes }
}

it('空白地址提示只链接已有运行分区，不新增设置', async () => {
  const { gets, writes } = mount({ settings: [Response.json({ externalUrl: ' \t ' })] })
  await screen.findByText(F.missing)
  expect(screen.getByRole('link', { name: F.runtime }).getAttribute('href')).toBe(
    '/console/admin/integrations/runtime',
  )
  expect(gets.filter((x) => x === runtime)).toHaveLength(1)
  expect(writes).toEqual([])
})

it('读取中及失败不误报未配置，重试后仅缓存地址有无', async () => {
  let finish!: (r: Response) => void
  const pending = new Promise<Response>((resolve) => {
    finish = resolve
  })
  const { gets } = mount({
    settings: [
      pending,
      Response.json({ externalUrl: address('site.invalid'), extra: 'private-value' }),
    ],
  })
  await screen.findByText(N.add)
  expect(screen.queryByText(F.missing)).toBeNull()
  await act(async () => {
    finish(Response.json({ message: 'private-value' }, { status: 503 }))
  })
  fireEvent.click(await screen.findByText(F.retry))
  await waitFor(() =>
    expect(
      client.getQueryData(['platform', 'settings', 'all', 'notification-links', 'actor']),
    ).toBe('configured'),
  )
  expect(gets.filter((x) => x === runtime)).toHaveLength(2)
  expect(screen.queryByText(F.missing)).toBeNull()
  expect(JSON.stringify(client.getQueriesData({}))).not.toMatch(/site\.invalid|private-value/)
})

it('地址读取 403 与渠道只读不影响查看，不给设置或写入口', async () => {
  mount({ settings: [new Response(null, { status: 403 })], write: false, original: row('wecom') })
  await screen.findByText(F.noAccess)
  expect(screen.queryByText(F.runtime)).toBeNull()
  expect(screen.queryByText(F.missing)).toBeNull()
  expect(screen.queryByText(N.add)).toBeNull()
  fireEvent.click(screen.getByText('查看'))
  const details = within(await screen.findByRole('dialog'))
  expect(details.getByText(F.kinds.wecom)).toBeTruthy()
  expect(details.queryByText(N.secret)).toBeNull()
  expect(details.getByText(robotHosts.wecom)).toBeTruthy()
})

it('无平台读权限不加载渠道或地址', async () => {
  const { gets } = mount({ read: false })
  await screen.findByText(/没有权限/)
  expect(gets).toEqual([])
})

it.each(kinds)('%s 编辑沿用方式与已存连接，不把原地址或密钥写回', async (kind) => {
  const save = Response.json(
    {
      error: {
        code: 'VALIDATION_FAILED',
        message: 'private-value',
        details: { fields: [{ field: 'url', message: '出站策略拒绝连接 private-value' }] },
      },
    },
    { status: 422 },
  )
  const { writes } = mount({ original: row(kind), save })
  fireEvent.click(await screen.findByText('编辑'))
  const dialog = await screen.findByRole('dialog')
  expect(within(dialog).getByText(F.kinds[kind])).toBeTruthy()
  expect(fieldEl('kind', dialog)).toBeNull()
  expect(dialog.querySelectorAll('input[type="password"]')).toHaveLength(kind === 'wecom' ? 1 : 2)
  fireEvent.click(within(dialog).getByText('保存'))
  await within(dialog).findByText(
    kind === 'webhook' ? N.addressInvalid : F.policy + ' ' + robotHosts[kind],
  )
  expect(writes).toEqual([
    { kind, revision: 3, purposes: ['alert'], name: '研发值班', enabled: true },
  ])
  expect(document.body.textContent).not.toContain('private-value')
})

it('旧服务无机器人选项，失权后丢弃输入与抽屉', async () => {
  mount({
    types: ['webhook'],
    settings: [Response.json({ externalUrl: '' }), Response.json({ externalUrl: '' })],
  })
  fireEvent.click(await screen.findByText(N.add))
  const dialog = await screen.findByRole('dialog')
  expect(fieldEl('kind', dialog)).toBeNull()
  expect(dialog.textContent).not.toContain(F.kinds.feishu)
  fireEvent.change(fieldEl('url', dialog)!, { target: { value: address('hooks.invalid') } })
  await act(async () => {
    client.setQueryData(authKeys.navigation(''), permission(false))
  })
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(screen.queryByText(N.add)).toBeNull()
  expect(screen.queryByText(F.runtime)).toBeNull()
})

it('SMTP 渠道查看脱敏展示与回执数字摘要正确，编辑不把原密码写回', async () => {
  const smtpChannel: Channel = {
    id: 'demo',
    name: '运维邮箱',
    kind: 'smtp',
    revision: 3,
    enabled: true,
    purposes: ['alert'],
    hasUrl: true,
    hasSigningSecret: false,
    urlHost: '127.0.0.1:2525',
    smtpHost: '127.0.0.1',
    smtpPort: 2525,
    smtpTlsMode: 'starttls',
    smtpFrom: 'ops@hiops.local',
    smtpTo: ['oncall@hiops.local'],
    smtpUsername: 'mailer',
    hasSmtpPassword: true,
    updatedAt: '',
    lastTest: {
      ...test,
      status: 'failed',
      message: '邮件服务器认证失败（SMTP 535）',
    } as Channel['lastTest'],
  }
  const failed = receipt(
    { ...test, message: '邮件服务器认证失败（SMTP 535） private-secret' },
    smtpChannel,
  )
  expect(testSummary(smtpChannel, failed!)).toBe(F.smtp + ' 535')
  expect(JSON.stringify(failed)).not.toContain('private-secret')
  mount({ types: ['webhook', 'smtp'], original: smtpChannel, write: false })
  fireEvent.click(await screen.findByText('查看'))
  const details = within(await screen.findByRole('dialog'))
  expect(details.getByText(F.kinds.smtp)).toBeTruthy()
  expect(details.getByText('127.0.0.1:2525')).toBeTruthy()
  expect(details.getByText('ops@hiops.local')).toBeTruthy()
  expect(details.queryByText(N.secret)).toBeNull()
})

it('默认列保留回执状态和操作，最近测试可从列设置打开并在详情复核', async () => {
  const when = '2026-12-20T08:04:05Z'
  const original = row('webhook')
  original.lastTest = { ...test, createdAt: when, finishedAt: when, status: 'succeeded' }
  const { writes } = mount({ original })
  await screen.findByText(N.received)
  const last = msg.admin.common.lastTestedAt
  const header = () => screen.queryByRole('columnheader', { name: last })
  expect(header()).toBeNull()
  expect(screen.getByRole('button', { name: N.send })).toBeTruthy()
  fireEvent.click(screen.getByRole('button', { name: original.name }))
  const detail = within(await screen.findByRole('dialog'))
  expect(detail.getByText(last)).toBeTruthy()
  expect(detail.getByText('2026-12-20 16:04:05')).toBeTruthy()
  fireEvent.click(detail.getByRole('button', { name: msg.common.close }))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  fireEvent.click(screen.getByRole('button', { name: msg.common.columnSettings }))
  const options = await screen.findByRole('list', { name: msg.common.columnSettings })
  const checkbox = within(options).getByRole('checkbox', { name: last })
  fireEvent.click(checkbox)
  await waitFor(() => expect(header()).toBeTruthy())
  expect(screen.getByText('2026-12-20 16:04:05')).toBeTruthy()
  fireEvent.click(checkbox)
  await waitFor(() => expect(header()).toBeNull())
  expect(writes).toEqual([])
})

import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { SchedulesPage } from '../pages/SchedulesPage'
import { ConfirmProvider } from '@/kit'

const schedule = {
  id: 'weekly',
  ownerId: 'owner',
  name: '每周核对',
  revision: 27,
  templateName: '巡检',
  kind: 'weekly',
  timezone: 'Asia/Tokyo',
  localStart: '2032-01-05T00:15',
  state: 'active',
  nextRunAt: '2032-01-04T15:15:00Z',
}
const original = { revision: 3, channelIds: ['results'], events: ['succeeded'] }
const root = '/api/v1/environments/sample/'
const path = root + 'schedules/weekly/notification-binding'
const options = root + 'notification-options?purpose=task'
const channel = { id: 'results', name: '结果通知', kind: 'webhook', available: true, enabled: true }

function mount(
  reply: (method: string) => Response | Promise<Response>,
  user = 'owner',
  write = true,
  candidates = () => Response.json({ items: [channel] }),
) {
  const client = new QueryClient({
    defaultOptions: { queries: { staleTime: Infinity, retry: false } },
  })
  client.setQueryData(authKeys.me, { user: { id: user, isAdmin: user === 'platform' } })
  client.setQueryData(envKeys.list, [
    { id: 'sample', level: user === 'admin' ? 'manage' : 'operate' },
  ])
  client.setQueryData(authKeys.navigation('sample'), {
    permissions: ['flow.workflow:read', ...(write ? ['flow.schedule:write'] : [])],
  })
  client.setQueryData(authKeys.bootstrap, { site: { timezone: 'Asia/Tokyo' } })
  const writes: { key: string | null; body: unknown }[] = []
  const requests = vi.fn(async (url: string, init: RequestInit) => {
    const pathname = new URL(url, 'http://localhost').pathname
    if (pathname === root + 'schedules')
      return Response.json({ items: [{ ...schedule, projectId: 'sample' }], total: 1 })
    if (pathname === '/api/v1/environments/other/schedules')
      return Response.json({
        items: [{ ...schedule, projectId: 'other', name: '乙区任务' }],
        total: 1,
      })
    if (url === options) return candidates()
    if (url !== path) throw new Error(url)
    if (init.method === 'PUT')
      writes.push({
        key: new Headers(init.headers).get('Idempotency-Key'),
        body: JSON.parse(String(init.body)),
      })
    return reply(init.method ?? '')
  })
  vi.stubGlobal('fetch', requests)
  const router = createMemoryRouter([{ path: '/:env', element: <SchedulesPage /> }], {
    initialEntries: ['/sample'],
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
  return { client, router, writes, requests }
}

async function open() {
  await screen.findByText('每周一 00:15')
  await waitFor(() => expect(screen.queryByText('正在读取通知渠道…')).toBeNull())
  const more = screen.queryByRole('button', { name: '更多' })
  if (more) fireEvent.click(more)
  fireEvent.click(await screen.findByText('通知设置'))
  return within(await screen.findByRole('dialog'))
}

beforeEach(() => {
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

it.each([
  ['owner', false, false],
  ['peer', true, false],
  ['admin', true, true],
  ['platform', true, true],
] as const)('按任务所有权及权限显示保存入口 %s', async (user, writable, allowed) => {
  const { writes } = mount(() => Response.json(original), user, writable)
  const d = await open()
  await d.findAllByText('结果通知')
  expect(!!d.queryByRole('combobox')).toBe(allowed)
  expect(!!d.queryByText('保存')).toBe(allowed)
  expect(!!d.queryByText('解除绑定')).toBe(allowed)
  expect(d.queryByText('告警触发')).toBeNull()
  expect(writes).toHaveLength(0)
})

it('冲突重读版本 4，不套用模板修订 27，保留双事件草稿，取消覆盖不写入', async () => {
  const live = { revision: 4, channelIds: [], events: [] }
  const updated = { ...original, revision: 5, events: ['failed', 'succeeded'] }
  const replies = [
    Response.json(original),
    new Response(null, { status: 409 }),
    Response.json(live),
    Response.json(updated),
    Response.json(updated),
  ]
  const { writes, requests } = mount(() => replies.shift()!)
  const d = await open()
  fireEvent.click(await d.findByText('执行失败'))
  fireEvent.click(d.getByText('保存'))
  await d.findByText('数据已被其他人修改')
  expect(d.getByText('尚未绑定通知渠道')).toBeTruthy()
  expect(d.getAllByRole('checkbox', { checked: true })).toHaveLength(2)
  fireEvent.click(d.getByText('覆盖保存'))
  const cancel = within((await screen.findAllByRole('dialog')).at(-1)!)
  fireEvent.click(cancel.getByText('取消'))
  await waitFor(() => expect(screen.getAllByRole('dialog')).toHaveLength(1))
  expect(writes).toHaveLength(1)
  fireEvent.click(d.getByText('覆盖保存'))
  fireEvent.click((await screen.findAllByText('覆盖保存')).at(-1)!)
  await d.findByText('通知设置已保存')
  expect(writes.map((w) => w.body)).toEqual(
    [3, 4].map((revision) => ({ ...original, revision, events: ['succeeded', 'failed'] })),
  )
  expect(writes.every((w) => !!w.key)).toBe(true)
  expect(writes[0].key).not.toBe(writes[1].key)
  expect(
    requests.mock.calls.filter(([url]) => url === path).map(([, init]) => init.method),
  ).toEqual(['GET', 'PUT', 'GET', 'PUT', 'GET'])
})

it('网络中断时原意图复用幂等键，缺少回执不报成功，编辑后提交生成新键', async () => {
  let tries = 0
  const { writes } = mount((method) => {
    if (method === 'GET') return Response.json(original)
    if (++tries === 1) throw new TypeError('offline')
    if (tries === 2) return new Response(null, { status: 204 })
    return Response.json({ error: { message: 'sensitive-marker' } }, { status: 403 })
  })
  const d = await open()
  fireEvent.click(await d.findByText('执行失败'))
  fireEvent.click(d.getByText('保存'))
  await d.findByText(/通知设置保存失败/)
  fireEvent.click(d.getByText('保存'))
  await d.findByText(/未能确认保存结果/)
  expect(d.queryByText('通知设置已保存')).toBeNull()
  expect(writes[0]).toEqual(writes[1])
  fireEvent.click(d.getByText('执行成功'))
  fireEvent.click(d.getByText('保存'))
  await d.findByText(/没有权限查看/)
  expect(writes[2].key).not.toBe(writes[0].key)
  expect(d.queryByText('结果通知')).toBeNull()
  expect(d.queryByText('sensitive-marker')).toBeNull()
  expect(d.queryByText('保存')).toBeNull()
})

it('绑定读取被拒绝时不开放写入口或显示候选值', async () => {
  const { requests, writes } = mount(() => new Response(null, { status: 403 }))
  const d = await open()
  await d.findByText(/没有权限查看/)
  expect(d.queryByText('保存')).toBeNull()
  expect(d.queryByText('结果通知')).toBeNull()
  expect(requests.mock.calls.some(([url]) => url === options)).toBe(true)
  expect(writes).toHaveLength(0)
})

it('冲突后重读失败不允许覆盖，重试成功才显示当前值和草稿', async () => {
  const replies = [
    Response.json(original),
    new Response(null, { status: 409 }),
    new Response(null, { status: 503 }),
    Response.json({ revision: 4, events: [], channelIds: [] }),
  ]
  const { writes } = mount(() => replies.shift()!)
  const d = await open()
  fireEvent.click(await d.findByText('执行失败'))
  fireEvent.click(d.getByText('保存'))
  await d.findByText(/通知设置读取失败/)
  expect(d.queryByText('覆盖保存')).toBeNull()
  fireEvent.click(d.getByText('重试'))
  await d.findByText('尚未绑定通知渠道')
  expect(d.getAllByRole('checkbox', { checked: true })).toHaveLength(2)
  expect(d.getByText('覆盖保存')).toBeTruthy()
  expect(writes).toHaveLength(1)
})

const kinds = [
  ['webhook', 'Webhook'],
  ['wecom', 'WeCom'],
  ['dingtalk', 'DingTalk'],
  ['feishu', 'Feishu'],
] as const

function candidate(kind: string) {
  return {
    id: 'sample-' + kind,
    name: '合成-' + kind,
    kind,
    enabled: true,
    available: true,
    testStatus: 'untested',
    unavailableCode: '',
    unavailableReason: '',
  }
}

it.each(kinds)('task %s 单独可选，使用绑定修订提交失败事件并回读', async (kind, label) => {
  const item = candidate(kind)
  const initial = { revision: 7, events: [], channelIds: [] }
  const saved = { revision: 8, events: ['failed'], channelIds: [item.id] }
  const { requests, writes } = mount(
    (method) => Response.json(method === 'PUT' || writes.length ? saved : initial),
    'owner',
    true,
    () => Response.json({ items: [item] }),
  )
  const d = await open()
  fireEvent.mouseDown(await d.findByRole('combobox'))
  const choice = await screen.findByText(label + ' · 未测试')
  expect(choice.parentElement?.textContent).toContain(item.name)
  fireEvent.click(choice)
  fireEvent.click(d.getByText('执行失败'))
  fireEvent.click(d.getByText('保存'))
  await d.findByText('通知设置已保存')
  expect(d.getByText(item.name)).toBeTruthy()
  expect(writes).toHaveLength(1)
  expect(writes[0].body).toEqual({ ...saved, revision: 7 })
  expect(
    requests.mock.calls.filter(([url]) => url === path).map(([, init]) => init.method),
  ).toEqual(['GET', 'PUT', 'GET'])
  expect(
    requests.mock.calls
      .filter(([url]) => url !== path && !url.split('?')[0]?.endsWith('/schedules'))
      .map(([url]) => url),
  ).toEqual([options, options])
})

it('任务过滤失效和未知候选，保留通用旧绑定并追加机器人', async () => {
  const valid = candidate('wecom')
  const excluded = [
    { enabled: false },
    { available: false },
    { enabled: 1 },
    { available: 'true' },
    { kind: 'sms' },
    { kind: 'WECom' },
    { kind: ['feishu'] },
    { id: '' },
    { id: ' ' },
    { id: 1 },
    { name: ' ' },
    { name: 1 },
    { name: 'https://hidden.invalid' },
  ].map((change, i) => ({ ...valid, id: 'bad-' + i, name: 'invalid-' + i, ...change }))
  const saved = { ...original, revision: 4, channelIds: [channel.id, valid.id] }
  const { client, writes } = mount(
    () => Response.json(writes.length ? saved : original),
    'owner',
    true,
    () => Response.json({ items: [null, ...excluded, channel, valid] }),
  )
  const d = await open()
  const field = await d.findByRole('combobox')
  expect(d.getAllByText(channel.name).length).toBeGreaterThan(0)
  expect(client.getQueryData(['sample', 'notification-options', 'task'])).toMatchObject([
    { value: channel.id },
    { value: valid.id },
  ])
  fireEvent.mouseDown(field)
  fireEvent.click(await screen.findByText('WeCom · 未测试'))
  fireEvent.click(d.getByText('保存'))
  await d.findByText('通知设置已保存')
  expect(d.getByText(channel.name + '、' + valid.name)).toBeTruthy()
  expect(writes).toHaveLength(1)
  expect(writes[0].body).toEqual({ ...saved, revision: 3 })
})

it('任务机器人初始绑定为只读，非所有者不能解除或保存', async () => {
  const item = candidate('feishu')
  const { writes } = mount(
    () => Response.json({ ...original, channelIds: [item.id] }),
    'peer',
    true,
    () => Response.json({ items: [item] }),
  )
  const d = await open()
  await d.findByText(item.name)
  expect(d.queryByRole('combobox')).toBeNull()
  expect(d.queryByText('保存')).toBeNull()
  expect(d.queryByText('解除绑定')).toBeNull()
  expect(writes).toEqual([])
})

it('同号任务切换环境后不接收原机器人绑定的迟回', async () => {
  const item = candidate('dingtalk')
  let finish!: (r: Response) => void
  const { client, router, writes } = mount(
    () =>
      new Promise<Response>((resolve) => {
        finish = resolve
      }),
    'owner',
    true,
    () => Response.json({ items: [item] }),
  )
  client.setQueryData(authKeys.navigation('other'), { permissions: ['flow.workflow:read'] })
  await open()
  await act(async () => router.navigate('/other'))
  await screen.findByText('乙区任务')
  await act(async () => finish(Response.json({ ...original, channelIds: [item.id] })))
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(screen.queryByText(item.name)).toBeNull()
  expect(writes).toEqual([])
})

it('任务机器人冲突重读后，确认覆盖前失去写权限不再提交', async () => {
  const item = candidate('dingtalk')
  let revision = 3
  const { client, writes } = mount(
    (method) => {
      if (method === 'PUT') {
        revision++
        return new Response(null, { status: 409 })
      }
      return Response.json({ ...original, revision, channelIds: [item.id] })
    },
    'owner',
    true,
    () => Response.json({ items: [item] }),
  )
  const d = await open()
  fireEvent.click(await d.findByText('执行失败'))
  fireEvent.click(d.getByText('保存'))
  fireEvent.click(await d.findByText('覆盖保存'))
  const confirm = await screen.findByText('确认覆盖当前通知设置？')
  await act(async () => {
    client.setQueryData(authKeys.navigation('sample'), { permissions: ['flow.workflow:read'] })
  })
  await screen.findByText(/需要定时任务写权限/)
  expect(confirm.isConnected).toBe(false)
  expect(screen.queryByText('覆盖保存')).toBeNull()
  await waitFor(() => expect(screen.getAllByRole('dialog')).toHaveLength(1))
  expect(writes).toHaveLength(1)
})

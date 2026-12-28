import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import { TestShell } from '@/testing/shell'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { msg } from '@/i18n'
import { authKeys } from '@/lib/auth'
import { envKeys, switchEnvPath } from '@/lib/env'
import { monitorKeys } from '../api'
import { Component } from '../routes'
import L from '../checks/detailMessages.json'
import { checkHref } from '../checks/checkLink'

const C = msg.monitor.checks
const read = 'observe.metric:read'
const write = 'observe.check:write'
const path = (env = 'a') => '/console/env/' + env + '/monitor/checks'
const base = (env = 'a') => '/api/v1/environments/' + env
const historyPath = (id: string, env = 'a') =>
  base(env) + '/check-runs?' + new URLSearchParams({ checkId: id, limit: '30' })
const privateText = 'hidden-marker'
function definition(id: string, projectId = 'a') {
  return {
    id,
    projectId,
    name: projectId + '-' + id,
    scopeType: 'periodic',
    checkType: 'http',
    executor: 'platform',
    status: 'active',
    config: { url: 'https://example.invalid', headers: { key: privateText } },
    periodSeconds: 60,
    consecutiveFailures: 3,
    alertAfterFailures: 5,
    lastVerdict: 'fail',
    lastRunAt: '2026-12-12T12:20:00Z',
  }
}
function record(checkId: string, projectId = 'a') {
  return {
    id: 'run',
    checkId,
    projectId,
    triggerType: 'periodic',
    status: 'fail',
    passRate: 25,
    startedAt: '2026-12-12T12:20:00Z',
    summary: 'history-' + projectId + '-' + checkId,
  }
}
const reject = (status: number) =>
  Response.json(
    {
      error: {
        code: 'ERROR',
        message: privateText,
        details: { requestId: 'req_3f9c2a1e4d6b708192a3b4c5' },
      },
    },
    { status },
  )

function mount(
  query: string,
  options: {
    grants?: string[]
    navEnv?: string
    list?: (env: string) => Response | Promise<Response>
    runs?: (env: string, id: string) => Response | Promise<Response>
  } = {},
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(
    envKeys.list,
    ['a', 'b'].map((id) => ({ id, name: id, class: 'development' })),
  )
  client.setQueryData(authKeys.navigation('a'), {
    permissions: options.grants ?? [read],
    environmentId: options.navEnv ?? 'a',
  })
  const reads: string[] = []
  const unexpected: string[] = []
  vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
    if (init.method === 'GET') {
      reads.push(url)
      if (url === '/api/v1/me/navigation?environment=b')
        return Response.json({ permissions: [read], environmentId: 'b' })
      for (const env of ['a', 'b']) {
        if (url === base(env) + '/notification-options?purpose=alert')
          return Response.json({ items: [] })
        if (url === base(env) + '/checks')
          return (
            options.list?.(env) ??
            Response.json({ items: ['one', 'two'].map((id) => definition(id, env)) })
          )
        if (url.startsWith(base(env) + '/check-runs?')) {
          const id = new URL(url, 'http://localhost').searchParams.get('checkId')!
          if (url === historyPath(id, env))
            return options.runs?.(env, id) ?? Response.json({ items: [record(id, env)] })
        }
      }
    }
    unexpected.push(init.method + ' ' + url)
    return reject(403)
  })
  const router = createMemoryRouter(
    [{ path: '/console/env/:env/monitor/*', element: <Component /> }],
    { initialEntries: [path() + query] },
  )
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </TestShell>,
  )
  const go = async (to: string | number) =>
    act(async () => {
      if (typeof to === 'number') await router.navigate(to)
      else await router.navigate(to)
    })
  const location = () => router.state.location
  const switchEnv = () =>
    go(switchEnvPath(location().pathname, location().search, 'b', 'monitor/checks'))
  return { client, reads, unexpected, go, location, switchEnv }
}

let user: ReturnType<typeof userEvent.setup>
beforeEach(() => {
  user = userEvent.setup()
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})
const dialog = () => within(screen.getByRole('dialog'))
const closed = () => waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
const history = (reads: string[]) => reads.filter((url) => url.includes('/check-runs'))
const close = () => fireEvent.click(dialog().getByText(msg.common.close))

it.each([{ grants: [read] }, { grants: [read, write] }])(
  '直达取完整列表精确匹配，忽略展示筛选和页码，关闭只移除 check %#',
  async ({ grants }) => {
    const id = '服务/1 +?#%&'
    const query = new URLSearchParams(
      'q=none&checkType=tcp&executor=node&page=3&pageSize=10&x=1&x=2',
    )
    const { reads, unexpected, location } = mount(
      '?' + query + '&check=' + encodeURIComponent(id) + '#part',
      {
        grants,
        list: () => Response.json({ items: [definition('one'), definition(id)] }),
      },
    )
    await screen.findByText('history-a-' + id)
    expect(dialog().getByText(C.runsDrawerTitle('a-' + id))).toBeTruthy()
    expect(dialog().getByText(id)).toBeTruthy()
    expect(dialog().getByText(C.failurePair(3, 5))).toBeTruthy()
    expect(dialog().queryByRole('textbox')).toBeNull()
    for (const action of [C.create, C.runNow, msg.monitor.common.delete, msg.monitor.common.edit]) {
      expect(screen.queryByText(action)).toBeNull()
    }
    expect(document.body.innerHTML).not.toContain(privateText)
    expect(reads).toEqual([base() + '/checks', historyPath(id)])
    close()
    await closed()
    expect(location().search).toBe('?' + query)
    expect(location().hash).toBe('#part')
    expect(unexpected).toEqual([])
  },
)

it('名称可复制链接，键盘回车打开、Esc 回焦，行里不再另放“运行记录”，浏览器前进后退保持一致', async () => {
  const { location, go, reads, unexpected } = mount('?q=one&tag=1&tag=2#fixed', {
    grants: [read, write],
  })
  const link = await screen.findByRole('link', { name: 'a-one' })
  expect(link.getAttribute('href')).toBe(path() + '?q=one&tag=1&tag=2&check=one#fixed')
  link.focus()
  await user.keyboard('{Enter}')
  await screen.findByText('history-a-one')
  expect(screen.queryByText(C.runNow)).toBeNull()
  await user.keyboard('{Escape}')
  await closed()
  expect(document.activeElement).toBe(link)
  expect(location().search).toBe('?q=one&tag=1&tag=2')
  expect(screen.queryByRole('button', { name: C.runsHistory })).toBeNull()
  await user.keyboard('{Enter}')
  await screen.findByText('history-a-one')
  await go(-1)
  await closed()
  await go(1)
  await screen.findByText('history-a-one')
  expect(history(reads)).toEqual([historyPath('one')])
  expect(unexpected).toEqual([])
})

it.each(['?check=', '?check=%20', '?check=one&check=two', '?check=two&check=two', '?check=one%00'])(
  '无效或重复参数不自动选第一条 %s',
  async (query) => {
    const { reads, unexpected, location } = mount(query + '&keep=y')
    await screen.findByText(L.invalid)
    await screen.findByText('a-one')
    close()
    await closed()
    expect(location().search).toBe('?keep=y')
    expect(history(reads)).toEqual([])
    expect(unexpected).toEqual([])
  },
)

it.each([
  { items: [definition('other')], text: L.missing },
  { items: [definition('one', 'b')], text: L.missing },
  { items: [definition('one'), definition('one')], text: L.unavailable },
  { items: null, text: L.unavailable },
  { items: [null, {}, { id: 'one' }], text: L.missing },
])('目标删除、越环境、重复编号或异常列表不请求历史 %#', async ({ items, text }) => {
  const { reads, unexpected } = mount('?check=one', { list: () => Response.json({ items }) })
  expect(await screen.findByText(text)).toBeTruthy()
  expect(history(reads)).toEqual([])
  expect(unexpected).toEqual([])
})

it.each([{ grants: [] }, { grants: [write] }, { navEnv: 'b', grants: [read, write] }])(
  '无读权、仅具写权或导航环境错位均不能直达 %#',
  async (opts) => {
    const { reads, unexpected } = mount('?check=one', opts)
    await screen.findByText(msg.shell.states.forbiddenPageTitle)
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(reads).toEqual([])
    expect(unexpected).toEqual([])
  },
)

it('切换环境不继承旧 check，保留列表查询，迟到的定义不能打开新环境同号项', async () => {
  let release!: (r: Response) => void
  const { reads, unexpected, switchEnv, location } = mount('?check=one&pageSize=10&tag=a&tag=b', {
    list: (env) =>
      env === 'a'
        ? new Promise<Response>((resolve) => {
            release = resolve
          })
        : Response.json({ items: [definition('one', env)] }),
  })
  await screen.findByRole('dialog')
  await switchEnv()
  await screen.findByText('b-one')
  expect(location().search).toBe('?pageSize=10&tag=a&tag=b')
  await act(async () => release(Response.json({ items: [definition('one')] })))
  expect(history(reads)).toEqual([])
  expect(screen.queryByText('a-one')).toBeNull()
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(unexpected).toEqual([])
})

it.each(['same', 'other', 'close', 'revoke'])(
  '等待历史时发生 %s，旧响应不影响当前页面',
  async (mode) => {
    let release!: (r: Response) => void
    const { client, reads, unexpected, switchEnv, go } = mount('?check=one', {
      runs: (env, id) =>
        env === 'a' && id === 'one'
          ? new Promise<Response>((resolve) => {
              release = resolve
            })
          : Response.json({ items: [record(id, env)] }),
    })
    await waitFor(() => expect(history(reads)).toHaveLength(1))
    if (mode === 'same') {
      await switchEnv()
      await screen.findByText('b-one')
      await closed()
      expect(history(reads)).toEqual([historyPath('one')])
      await go(path('b') + '?check=one')
      await screen.findByText('history-b-one')
    } else if (mode === 'other') {
      await go(path() + '?check=two')
      await screen.findByText('history-a-two')
    } else if (mode === 'close') {
      close()
      await closed()
    } else {
      await act(async () => {
        client.setQueryData(authKeys.navigation('a'), { environmentId: 'a', permissions: [] })
      })
      await screen.findByText(msg.shell.states.forbiddenPageTitle)
    }
    await act(async () => release(Response.json({ items: [record('one')] })))
    expect(screen.queryByText('history-a-one')).toBeNull()
    if (mode === 'same' || mode === 'other')
      expect(screen.getByText(mode === 'same' ? 'history-b-one' : 'history-a-two')).toBeTruthy()
    else expect(screen.queryByRole('dialog')).toBeNull()
    expect(unexpected).toEqual([])
  },
)

it.each([{ checkId: 'other' }, { projectId: 'b' }, { checkId: undefined }])(
  '运行记录归属异常不展示原文 %#',
  async (change) => {
    const { unexpected } = mount('?check=one', {
      runs: () => Response.json({ items: [{ ...record('one'), ...change, summary: privateText }] }),
    })
    await screen.findByText(L.unavailableRuns)
    expect(document.body.innerHTML).not.toContain(privateText)
    expect(unexpected).toEqual([])
  },
)

it.each([403, 404, 500, 503])('定义读取失败 %i 不读取运行记录，故障可只读重试', async (status) => {
  let calls = 0
  const { reads, unexpected } = mount('?check=one', {
    list: () => (++calls === 1 ? reject(status) : Response.json({ items: [definition('one')] })),
  })
  await screen.findByText(
    status === 403
      ? L.denied
      : status === 404
        ? L.missing
        : status === 500
          ? msg.common.errors.requestFailed('3f9c2a1e')
          : L.unavailable,
  )
  expect(document.body.innerHTML).not.toContain(privateText)
  expect(history(reads)).toEqual([])
  if (status >= 500) {
    fireEvent.click(dialog().getByText(msg.common.retry))
    await screen.findByText('history-a-one')
  } else expect(dialog().queryByText(msg.common.retry)).toBeNull()
  expect(unexpected).toEqual([])
})

it('运行记录读取失败不暴露服务端原文，重试后空态仍保留定义，移除定义立即关闭其历史', async () => {
  let calls = 0
  const { client, reads, unexpected } = mount('?check=one', {
    runs: () => (++calls === 1 ? reject(503) : Response.json({ items: [] })),
  })
  await screen.findByText(L.unavailableRuns)
  expect(document.body.innerHTML).not.toContain(privateText)
  fireEvent.click(dialog().getByText(msg.common.retry))
  await screen.findByText(C.noRuns)
  expect(dialog().getByText(C.runsDrawerTitle('a-one'))).toBeTruthy()
  await act(async () => {
    client.setQueryData(monitorKeys.checks('a'), { items: [] })
  })
  await screen.findByText(L.missing)
  expect(screen.queryByText(C.noRuns)).toBeNull()
  expect(history(reads)).toHaveLength(2)
  expect(unexpected).toEqual([])
})

it.each([
  ['passed', 'periodic', '通过', C.triggers.periodic],
  ['timeout', 'stack', '超时', C.triggers.stack],
  ['pending_config', 'manual', msg.status.switch.pending_config, C.triggers.manual],
])(
  '按检查返回值 %s 与触发来源 %s 显示详情及运行记录',
  async (status, triggerType, result, trigger) => {
    const { unexpected } = mount('?check=one', {
      list: () => Response.json({ items: [{ ...definition('one'), lastVerdict: status }] }),
      runs: () => Response.json({ items: [{ ...record('one'), status, triggerType }] }),
    })
    await screen.findByText('history-a-one')
    expect(dialog().getAllByText(result)).toHaveLength(2)
    expect(dialog().getByText(trigger)).toBeTruthy()
    expect(unexpected).toEqual([])
  },
)

it.each(['one', 'two'])(
  '直接打开另一环境的检查 %s 不当作切换环境，前进和后退保留选择',
  async (id) => {
    const { go, location, unexpected } = mount('?check=one')
    await screen.findByText('history-a-one')
    await go(path('b') + '?check=' + id + '&tag=b')
    await screen.findByText('history-b-' + id)
    expect(location().search).toBe('?check=' + id + '&tag=b')
    expect(screen.queryByText('history-a-one')).toBeNull()
    await go(-1)
    await screen.findByText('history-a-one')
    await go(1)
    await screen.findByText('history-b-' + id)
    expect(unexpected).toEqual([])
  },
)

it('Chrome 88 没有 URLSearchParams.size 时关闭详情不留下多余的问号', () => {
  const desc = Object.getOwnPropertyDescriptor(URLSearchParams.prototype, 'size')
  Object.defineProperty(URLSearchParams.prototype, 'size', {
    configurable: true,
    get: () => undefined,
  })
  try {
    const at = (search: string) =>
      ({ pathname: '/console/env/main/monitor/checks', search, hash: '' }) as unknown as Parameters<
        typeof checkHref
      >[0]
    expect(checkHref(at('?check=a'))).toBe('/console/env/main/monitor/checks')
    expect(checkHref(at(''), 'b')).toBe('/console/env/main/monitor/checks?check=b')
  } finally {
    if (desc) Object.defineProperty(URLSearchParams.prototype, 'size', desc)
  }
})

it('空列表保留一个新建入口', async () => {
  mount('', { grants: [read, write], list: () => Response.json({ items: [] }) })
  await screen.findByText(C.emptyTitle)
  expect(screen.getAllByRole('button', { name: C.create })).toHaveLength(1)
})

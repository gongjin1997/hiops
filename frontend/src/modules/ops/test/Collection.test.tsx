import { webcrypto } from 'node:crypto'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { opsKeys, type KernelRun } from '../api'
import {
  collectionRows,
  parseTail,
  validCollectionPath,
  validHosts,
  validRelativeFile,
} from '../collection'
import { Component } from '../routes'
import T from '../i18n/zh-CN/collect.json'
import { FormNavigation } from '@/kit'

const base = '/api/v1/environments/lab'
const page = '/console/env/lab/ops/'
const path = '/opt/hiops/files/demo.txt'
const read = 'ops.record:read'
const execute = 'ops.collect:execute'
const dir = { id: 'a1'.repeat(16), name: '运行日志', revision: 3 }
const selected = { directoryId: dir.id, directoryRevision: dir.revision }
const relative = 'app/error.log'
const candidates = base + '/ops/file-collect/directories/candidates'
const full = { mode: 'full', offset: 0, length: 3, sourceSize: 3 }
const file = {
  range: full,
  nodeUser: 'sample',
  size: 3,
  sha256: 'ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad',
  download: base + '/ops/file-collect/r/targets/t/download',
  // 有效回执不随整组用例的运行耗时过期。过期和下载途中到期的用例单独指定时间。
  expiresAt: '2099-01-01T00:00:00Z',
}
const responseHeaders = {
  'Content-Type': 'application/octet-stream',
  'Content-Length': '3',
  ETag: '"' + file.sha256 + '"',
}

function run(status: KernelRun['status'] = 'succeeded', output: unknown = file): KernelRun {
  const updatedAt = new Date().toISOString()
  return {
    id: 'r',
    envId: 'lab',
    name: '样例',
    createdAt: updatedAt,
    updatedAt,
    errorCount: 0,
    policy: {},
    kind: 'ops_job',
    actor: 'owner',
    actorType: 'user',
    status,
    steps: [
      {
        id: 's',
        position: 0,
        policy: {},
        updatedAt,
        stepKey: 'file-collect',
        executorType: 'opsFileCollect',
        runId: 'r',
        status,
        name: '收集',
        input: { hosts: ['demo'], collection: {} },
        targets: [
          {
            id: 't',
            batchIndex: 0,
            ordinal: 0,
            updatedAt,
            runId: 'r',
            stepId: 's',
            status,
            targetKind: 'host',
            targetKey: 'demo',
            attemptCount: 1,
            maxAttempts: 1,
            output: output as Record<string, unknown>,
          },
        ],
      },
    ],
  }
}

const hosts = Array.from({ length: 200 }, (_, i) => 'host-' + i)
it('主机数量、重复与字节上限和收发工作区严格对齐，文件名不设额外限制', () => {
  expect(validHosts(hosts)).toBe(true)
  for (const h of [[], [...hosts, 'last'], ['a', 'a'], [' a'], ['中'.repeat(43)], ['h\n2']])
    expect(validHosts(h)).toBe(false)
  const root = '/opt/hiops/files/'
  for (const p of [
    '',
    '.',
    '..',
    'a/./b',
    'a/../b',
    'a//b',
    'a/',
    ' a',
    'a /b',
    'a ',
    'a\u0000',
    'a\u009f',
    'a\\b',
  ]) {
    expect(validCollectionPath(root + p), p).toBe(false)
  }
  for (const p of ['.a', 'a/.env', 'a:b', 'a%2fb', 'a?', 'a*', 'a[b]', '..a', 'a..b']) {
    expect(validCollectionPath(root + p), p).toBe(true)
    expect(validRelativeFile(p), p).toBe(true)
  }
  expect(validCollectionPath('/var/log/demo')).toBe(false)
  expect(validCollectionPath('/opt/hiops/files2/a')).toBe(false)
  const limit = root + '中'.repeat(335) + '.a'
  expect(validCollectionPath(limit)).toBe(true)
  expect(validCollectionPath(limit + 'x')).toBe(false)
})

it('回执到期日按原始日期核对闰日、跨时区和非法日期', () => {
  const receipt = (expiresAt: string) =>
    collectionRows('lab', 'r', run('succeeded', { ...file, expiresAt }))[0].file
  for (const date of ['2096-02-29T00:05:00+14:00', '2099-12-31T23:59:59.123456789-08:00']) {
    expect(receipt(date)?.expiresAt).toBe(date)
  }
  for (const date of [
    '2100-02-29T23:00:00Z',
    '2099-04-31T08:00:00+09:00',
    '2099-13-01T00:00:00Z',
  ]) {
    expect(receipt(date)).toBeUndefined()
  }
})

it('回执必须带有效的节点程序账号，root 也可以', () => {
  const receipt = (nodeUser: unknown) =>
    collectionRows('lab', 'r', run('succeeded', { ...file, nodeUser }))[0].file
  for (const user of ['root', '_svc-1.a']) expect(receipt(user)?.nodeUser).toBe(user)
  for (const bad of ['', 'a b', 'a/b', '2x', 'a'.repeat(65), 3, null]) {
    expect(receipt(bad), String(bad)).toBeUndefined()
  }
})

it('逐机回执显示节点程序账号', async () => {
  mount({ detail: run('succeeded', { ...file, nodeUser: 'root' }) })
  await screen.findByText(T.nodeUser.replace('{user}', 'root'))
})

it('只认目标 output 与当前环境、执行和逐机绑定，不信任其他路径或异常元数据', () => {
  const results = (x: KernelRun) => collectionRows('lab', 'r', x)
  expect(results(run())[0].file?.sha256).toBe(file.sha256)
  for (const changes of [
    { nodeUser: undefined },
    { range: undefined },
    { size: 0 },
    { size: 1024 ** 3 + 1 },
    { size: 0.3 },
    { size: '3' },
    { sha256: 'z'.repeat(64) },
    { expiresAt: '2099' },
    { expiresAt: 'x' },
    { expiresAt: '2099-02-30T10:35:59Z' },
    { download: 'https://invalid.example/' },
    { download: file.download + '?x' },
    { download: file.download.replace('lab', 'other') },
    { download: file.download.replace('/t/', '/other/') },
  ])
    expect(results(run('succeeded', { ...file, ...changes }))[0].file).toBeUndefined()
  for (const status of [
    'running',
    'pending',
    'failed',
    'cancelled',
    'unconfirmed',
    'manual_intervention',
    'skipped',
    'other',
  ]) {
    const record = run()
    record.steps![0].targets![0].status = status
    expect(results(record)[0].file).toBeUndefined()
  }
  for (const changes of [{ id: 'other' }, { envId: 'other' }, { kind: 'release' }])
    expect(results({ ...run(), ...changes })).toEqual([])
  for (const changes of [
    { runId: 'other' },
    { stepId: 'other' },
    { targetKey: 'other' },
    { targetKind: 'external' },
    { id: '..' },
  ]) {
    const r = run()
    Object.assign(r.steps![0].targets![0], changes)
    expect(results(r)).toEqual([])
  }
  const duplicated = run()
  const step = duplicated.steps![0]
  step.input = { ...step.input, hosts: ['demo', 'b'] }
  step.targets!.push({ ...step.targets![0], targetKey: 'b' })
  expect(results(duplicated)).toEqual([])
  step.targets![1].id = 't2'
  step.targets![1].status = 'failed'
  duplicated.status = 'failed'
  expect(results(duplicated).map((row) => !!row.file)).toEqual([true, false])
})

type Options = {
  detail?: KernelRun
  prod?: boolean
  actor?: string
  subject?: string
  permissions?: string[]
  choices?: (call: number, signal: AbortSignal) => Response | Promise<Response>
  post?: () => Response | Promise<Response>
  download?: (signal: AbortSignal) => Response | Promise<Response>
}
function mount(opts: Options = {}) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(
    envKeys.list,
    ['lab', 'other'].map((id) => ({
      id,
      name: '甲区',
      class: opts.prod ? 'production' : 'staging',
    })),
  )
  client.setQueryData(authKeys.me, {
    user: { id: opts.actor ?? 'owner', subjectType: opts.subject ?? 'user' },
  })
  for (const env of ['lab', 'other'])
    client.setQueryData(authKeys.navigation(env), {
      permissions: opts.permissions ?? [read, execute, 'deploy.stack:execute'],
    })
  const directoryReads: string[] = []
  const postKeys: (string | null)[] = []
  const posts: unknown[] = []
  const downloads: string[] = []
  const accountReads: string[] = []
  vi.stubGlobal('fetch', async (input: string, init: RequestInit) => {
    const url = new URL(input, 'http://localhost')
    if (url.pathname.endsWith('/hosts'))
      return Response.json({
        items: [
          { id: 'id', hostName: 'demo', nodeId: 'n1', nodeOnline: true, lifecycleStatus: 'active' },
          {
            id: 'down',
            hostName: 'down',
            nodeId: 'n2',
            nodeOnline: false,
            lifecycleStatus: 'active',
          },
        ],
      })
    if (input.includes('/directories')) {
      directoryReads.push(init.method + ' ' + input)
      if (
        init.method !== 'GET' ||
        ![candidates, candidates.replace('/lab/', '/other/')].includes(input)
      )
        throw new Error(input)
      return opts.choices
        ? opts.choices(directoryReads.length, init.signal!)
        : Response.json({ items: [dir] })
    }
    // 收集页不再选执行账号，任何账号候选读取都算回归。
    if (url.pathname.endsWith('/ops/accounts/candidates')) {
      accountReads.push(url.search)
      return Response.json({ items: [] })
    }
    if (input === base + '/ops/file-collect' && init.method === 'POST') {
      postKeys.push(new Headers(init.headers).get('Idempotency-Key'))
      posts.push(JSON.parse(String(init.body)))
      return opts.post ? opts.post() : Response.json(run('pending'), { status: 202 })
    }
    if (input === base + '/executions/r') return Response.json(opts.detail ?? run('running'))
    if (input.endsWith('/download') && init.method === 'GET') {
      downloads.push(input)
      return opts.download ? opts.download(init.signal!) : new Response(null, { status: 410 })
    }
    throw new Error(input)
  })
  const router = createMemoryRouter(
    [
      {
        path: '/console/env/:env/ops/*',
        element: (
          <FormNavigation>
            <Component />
          </FormNavigation>
        ),
      },
    ],
    {
      initialEntries: [page + (opts.detail ? 'runs/r' : 'collect')],
    },
  )
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </TestShell>,
  )
  return { client, posts, postKeys, downloads, accountReads, directoryReads, router }
}

const submit = () => screen.getByRole('button', { name: '发起收集' })
const download = () => screen.queryByRole('button', { name: '下载 demo' })
const textPath = () => screen.getByRole('textbox', { name: '待收集绝对路径' })
const failure = (status: number, details: unknown = {}, code = 'VALIDATION_FAILED') =>
  Response.json({ error: { code, message: '请核对', details } }, { status })

async function fill() {
  fireEvent.click(screen.getByText('选择主机'))
  fireEvent.click(await screen.findByRole('checkbox', { name: '选择 demo' }))
  fireEvent.click(screen.getByText('确定'))
  await screen.findByText('更改')
  fireEvent.change(textPath(), { target: { value: path } })
}

beforeEach(() => {
  vi.stubGlobal('crypto', webcrypto)
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

it('空主机和无效路径就地阻断，不送请求，也没有执行账号可选', async () => {
  const { posts, accountReads } = mount()
  fireEvent.click(submit())
  await screen.findByText(T.pathError)
  expect(screen.queryByRole('combobox', { name: '执行账号' })).toBeNull()
  expect(accountReads).toEqual([])
  expect(screen.getByText(T.hostError)).toBeTruthy()
  expect(posts).toEqual([])
})

it('完整生产名确认后只传主机名和路径，202 即使成功仍只看详情回执', async () => {
  const { posts, accountReads, router } = mount({ prod: true })
  await fill()
  fireEvent.click(submit())
  const modal = within(await screen.findByRole('dialog'))
  const ok = modal.getByRole('button', { name: '发起收集' })
  fireEvent.change(modal.getByRole('textbox'), { target: { value: '甲' } })
  expect(ok.hasAttribute('disabled')).toBe(true)
  expect(posts).toEqual([])
  fireEvent.change(modal.getByRole('textbox'), { target: { value: '甲区' } })
  fireEvent.click(ok)
  await screen.findByText(T.waiting)
  expect(posts).toEqual([{ hosts: ['demo'], path, confirmEnvironment: '甲区' }])
  expect(accountReads).toEqual([])
  expect(router.state.location.pathname).toBe(page + 'runs/r')
  expect(download()).toBeNull()
  expect(screen.queryByText(T.verified)).toBeNull()
})

it('非生产不传确认名，能力不足不跳转、不清空、不重复提交', async () => {
  const { posts, router } = mount({
    post: () =>
      failure(409, { violations: [{ code: 'collection_unavailable' }] }, 'GATE_UNSATISFIED'),
  })
  await fill()
  fireEvent.click(submit())
  fireEvent.click(submit())
  await screen.findByText(T.unavailable)
  expect(posts).toEqual([{ hosts: ['demo'], path }])
  expect(router.state.location.pathname).toBe(page + 'collect')
  expect(screen.getByDisplayValue(path)).toBeTruthy()
})

it('服务端多字段拒绝后保留输入并逐项定位', async () => {
  const { posts } = mount({
    post: () =>
      failure(422, {
        fields: [
          { field: 'hosts', message: '已离线' },
          { field: 'path', message: '路径失效' },
        ],
      }),
  })
  await fill()
  fireEvent.click(submit())
  await screen.findByText('已离线')
  expect(screen.getByText('路径失效')).toBeTruthy()
  expect(screen.getByDisplayValue(path)).toBeTruthy()
  expect(posts).toHaveLength(1)
})

it('切环境后不复用路径或主机', async () => {
  const { router, posts } = mount()
  await fill()
  await act(async () => {
    void router.navigate('/console/env/other/ops/collect')
  })
  fireEvent.click(await screen.findByText('离开'))
  await waitFor(() => expect(router.state.location.pathname).toContain('/other/'))
  await screen.findByText('选择主机')
  expect(posts).toEqual([])
  expect(screen.queryByDisplayValue(path)).toBeNull()
  expect(screen.queryByText('更改')).toBeNull()
})

it.each([{ envId: 'other' }, { status: 'succeeded' }, { kind: 'delivery' }, { id: '../invalid' }])(
  '受理回执异常时停止重发并提示核对 %j',
  async (invalid) => {
    const { posts } = mount({
      post: () => Response.json({ ...run('pending'), ...invalid }, { status: 202 }),
    })
    await fill()
    fireEvent.click(submit())
    await screen.findByText(T.unknown)
    expect(submit().hasAttribute('disabled')).toBe(true)
    expect(posts).toHaveLength(1)
  },
)

it('用访问令牌时不能发起收集', async () => {
  const { posts } = mount({ subject: 'personal_token' })
  await screen.findByText(T.session)
  expect(screen.queryByText('发起收集')).toBeNull()
  expect(posts).toEqual([])
})

it('只有执行权不能读取候选或提交', async () => {
  const { posts, accountReads, directoryReads } = mount({ permissions: [execute] })
  expect(directoryBox().hasAttribute('disabled')).toBe(true)
  expect(submit().hasAttribute('disabled')).toBe(true)
  expect([accountReads, posts, directoryReads]).toEqual([[], [], []])
})

it('旧控制步骤成功但无逐机文件时不显示成功或下载', async () => {
  const detail = run()
  Object.assign(detail.steps![0], { executorType: 'startStep', targets: [] })
  mount({ detail })
  await screen.findByText(T.missing)
  expect(screen.queryByText('成功')).toBeNull()
  expect(download()).toBeNull()
})

it.each(['failed', 'unconfirmed', 'manual_intervention'] as const)(
  '%s 不开放通用重试、确认成功或下载',
  async (status) => {
    mount({ detail: run(status) })
    await screen.findByText(T.receipt)
    expect(screen.queryByText(/重试|确认成功/)).toBeNull()
    expect(download()).toBeNull()
  },
)

it.each([{ actor: 'another' }, { permissions: [read] }, { subject: 'personal_token' }])(
  '下载可见性遵守 $actor $permissions $subject 的限制',
  async (opts) => {
    mount({ detail: run(), ...opts })
    await screen.findByText(T.verified)
    expect(download()).toBeNull()
  },
)

it('回执过期没有下载动作', async () => {
  mount({ detail: run('succeeded', { ...file, expiresAt: '2020-02-02T00:00:00Z' }) })
  await screen.findByText(T.expired)
  expect(download()).toBeNull()
})

it.each([
  [410, T.expired],
  [404, T.unavailableFile],
  [403, T.denied],
] as const)('下载返回 %i 后撤下入口', async (status, label) => {
  const { downloads } = mount({ detail: run(), download: () => failure(status) })
  fireEvent.click(await screen.findByRole('button', { name: '下载 demo' }))
  await screen.findByText(label)
  expect(downloads).toEqual([file.download])
  expect(download()).toBeNull()
})

it('相同大小错误摘要的内容不触发保存', async () => {
  const clicked = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})
  mount({
    detail: run(),
    download: () => new Response('xyz', { headers: responseHeaders }),
  })
  fireEvent.click(await screen.findByRole('button', { name: '下载 demo' }))
  await screen.findByText(T.badFile)
  expect(clicked).not.toHaveBeenCalled()
})

it('在途下载撤权后取消请求且迟回不保存', async () => {
  let finish!: (r: Response) => void
  let active!: AbortSignal
  const clicked = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})
  const { client } = mount({
    detail: run(),
    download: (signal) =>
      new Promise<Response>((resolve) => {
        active = signal
        finish = resolve
      }),
  })
  fireEvent.click(await screen.findByRole('button', { name: '下载 demo' }))
  act(() => {
    client.setQueryData(authKeys.navigation('lab'), { permissions: [read] })
  })
  await screen.findByText(T.denied)
  expect(active.aborted).toBe(true)
  await act(async () => finish(new Response('abc', { headers: responseHeaders })))
  expect(clicked).not.toHaveBeenCalled()
})

it('当前环境有通道但离线的已选主机不能进入确认', async () => {
  const { posts } = mount({ prod: true })
  await fill()
  fireEvent.click(screen.getByText('更改'))
  fireEvent.click(await screen.findByRole('checkbox', { name: '选择 down' }))
  fireEvent.click(screen.getByText('确定'))
  fireEvent.click(submit())
  await screen.findByText(T.hostError)
  expect(posts).toHaveLength(0)
})

it('服务端再次核实生产名失败不跳转、不自动重发', async () => {
  const { posts, router } = mount({
    prod: true,
    post: () => failure(422, {}, 'production_confirm_required'),
  })
  await fill()
  fireEvent.click(submit())
  const modal = within(await screen.findByRole('dialog'))
  fireEvent.change(modal.getByRole('textbox'), { target: { value: '甲区' } })
  fireEvent.click(modal.getByRole('button', { name: '发起收集' }))
  await screen.findByText(T.confirmAgain)
  expect(posts).toHaveLength(1)
  expect(router.state.location.pathname).toBe(page + 'collect')
})

it('提交超时期间不引导用户重新发起', async () => {
  const { posts } = mount({ post: () => failure(504) })
  await fill()
  fireEvent.click(submit())
  await screen.findByText(T.unknown)
  expect(submit().hasAttribute('disabled')).toBe(true)
  expect(posts).toHaveLength(1)
})

it.each([
  { body: 'abc', mime: 'text/html' },
  { body: 'ab', mime: 'application/octet-stream' },
])('类型或文件大小不符时不保存 $mime', async ({ body, mime }) => {
  const clicked = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})
  mount({
    detail: run(),
    download: () => new Response(body, { headers: { ...responseHeaders, 'Content-Type': mime } }),
  })
  fireEvent.click(await screen.findByRole('button', { name: '下载 demo' }))
  await screen.findByText(T.badFile)
  expect(clicked).not.toHaveBeenCalled()
})

it('普通作业仍走原有详情', async () => {
  const detail = run('failed')
  Object.assign(detail.steps![0], { stepKey: 'command', executorType: 'runScript' })
  mount({ detail })
  await screen.findByText('重试失败项')
  expect(screen.queryByText(T.receipt)).toBeNull()
})

it.each([8 * 1024 ** 2 - 1, 8 * 1024 ** 2, 8 * 1024 ** 2 + 1, 1024 ** 3, 10 * 1024 ** 3 + 1])(
  '合法回执大小 %i 字节按原目标读取，不带出对象地址或其他字段',
  (size) => {
    const range = { ...full, length: size, sourceSize: size }
    const data = run('succeeded', {
      ...file,
      size,
      range,
      objectUrl: 'https://bucket.invalid/forbidden',
    })
    expect(collectionRows('lab', 'r', data)[0].file).toEqual({
      size,
      nodeUser: file.nodeUser,
      range,
      expiresAt: file.expiresAt,
      sha256: file.sha256,
    })
  },
)

it('无大文件 Worker 时保留合法回执并明确提示，不能发下载请求', async () => {
  vi.stubGlobal('Worker', undefined)
  const { downloads } = mount({
    detail: run('succeeded', {
      ...file,
      size: 1024 ** 3,
      range: { ...full, sourceSize: 1024 ** 3, length: 1024 ** 3 },
    }),
  })
  await screen.findByText(T.unsupported)
  expect(screen.getByText(T.verified)).toBeTruthy()
  expect(download()).toBeNull()
  expect(downloads).toEqual([])
})

it('收集帮助显示目录授权入口，没有文件大小配额', async () => {
  mount()
  await screen.findByText(T.pathHelp)
  expect([T.pathHelp, T.tailHelp, T.tailError, T.fullHelp].join('')).not.toMatch(/GiB|最多/)
  expect(T.pathHelp).not.toMatch(/8 MiB|旧版/)
  expect(T.pathHelp).toMatch(/默认工作区.*环境管理.*收集目录/)
  expect(T.intro).toContain('所选目录内')
  expect(T.intro).not.toContain('所有文件都能读')
})

it('下载过程中取消，响应迟到也不会交付，允许主动重试', async () => {
  let finish!: (r: Response) => void
  let active!: AbortSignal
  const clicked = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})
  const { downloads } = mount({
    detail: run(),
    download: (signal) =>
      new Promise<Response>((resolve) => {
        active = signal
        finish = resolve
      }),
  })
  const button = await screen.findByRole('button', { name: '下载 demo' })
  fireEvent.click(button)
  fireEvent.click(button)
  fireEvent.click(await screen.findByRole('button', { name: '取消下载 demo' }))
  expect(active.aborted).toBe(true)
  await act(async () => finish(new Response('abc', { headers: responseHeaders })))
  await screen.findByText(T.cancelled)
  expect(downloads).toHaveLength(1)
  expect(clicked).not.toHaveBeenCalled()
  expect(download()).toBeTruthy()
})

it('页面切环境取消原下载，旧字节不进入新环境', async () => {
  let finish!: (r: Response) => void
  let active!: AbortSignal
  const clicked = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})
  const { router, downloads } = mount({
    detail: run(),
    download: (signal) =>
      new Promise<Response>((resolve) => {
        active = signal
        finish = resolve
      }),
  })
  fireEvent.click(await screen.findByRole('button', { name: '下载 demo' }))
  await act(async () => {
    await router.navigate('/console/env/other/ops/runs/r')
  })
  expect(active.aborted).toBe(true)
  await act(async () => finish(new Response('abc', { headers: responseHeaders })))
  expect(downloads).toEqual([file.download])
  expect(download()).toBeNull()
  expect(clicked).not.toHaveBeenCalled()
})

it('下载过程中超过截止时间，正确内容也不会触发保存', async () => {
  let finish!: (r: Response) => void
  const clicked = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})
  const expiresAt = new Date(Date.now() + 30_000).toISOString()
  mount({
    detail: run('succeeded', { ...file, expiresAt }),
    download: () =>
      new Promise<Response>((resolve) => {
        finish = resolve
      }),
  })
  fireEvent.click(await screen.findByRole('button', { name: '下载 demo' }))
  vi.spyOn(Date, 'now').mockReturnValue(Date.parse(expiresAt))
  await act(async () => finish(new Response('abc', { headers: responseHeaders })))
  await screen.findByText(T.expired)
  expect(clicked).not.toHaveBeenCalled()
})

it.each([true, false])(
  '500 使用安全错误编号及复制入口，不回显原文，优先响应头 %s',
  async (withHeader) => {
    const id = 'req_1234567890abcdef12345678'
    const headers = new Headers()
    if (withHeader) headers.set('X-Request-Id', id)
    const { downloads } = mount({
      detail: run(),
      download: () =>
        Response.json(
          {
            error: {
              code: 'INTERNAL_ERROR',
              message: 'hidden-detail',
              details: { requestId: withHeader ? 'other-id' : id },
            },
          },
          { status: 500, headers },
        ),
    })
    fireEvent.click(await screen.findByRole('button', { name: '下载 demo' }))
    await screen.findByText(/12345678/)
    expect(screen.getByRole('button', { name: '复制请求编号' })).toBeTruthy()
    expect(document.body.innerHTML).not.toContain('hidden-detail')
    expect(downloads).toHaveLength(1)
  },
)

it('不能在权限响应指向别的环境时使用同名授权', async () => {
  const { client, downloads } = mount({ detail: run() })
  await screen.findByRole('button', { name: '下载 demo' })
  act(() => {
    client.setQueryData(authKeys.navigation('lab'), {
      environmentId: 'other',
      permissions: [read, execute],
    })
  })
  await screen.findByText(T.denied)
  expect(download()).toBeNull()
  expect(downloads).toHaveLength(0)
})

it('摘要核对返回前缓存换成新回执时，旧内容不能交付', async () => {
  const clicked = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})
  const { client } = mount({
    detail: run(),
    download: () => new Response('abc', { headers: responseHeaders }),
  })
  let done!: (digest: ArrayBuffer) => void
  const pending = new Promise<ArrayBuffer>((resolve) => {
    done = resolve
  })
  const compute = vi.spyOn(crypto.subtle, 'digest').mockReturnValue(pending)
  fireEvent.click(await screen.findByRole('button', { name: '下载 demo' }))
  await waitFor(() => expect(compute).toHaveBeenCalledOnce())
  await act(async () => {
    client.setQueryData(
      opsKeys.execution('lab', 'r'),
      run('succeeded', { ...file, sha256: '0'.repeat(64) }),
    )
    done(Uint8Array.from(file.sha256.match(/../g)!, (pair) => parseInt(pair, 16)).buffer)
    await pending
  })
  expect(clicked).not.toHaveBeenCalled()
})

it('完整小文件可核验交付，使用本地 Blob，随后回收地址', async () => {
  const clicked = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})
  const create = vi.spyOn(URL, 'createObjectURL').mockReturnValue('blob:receipt-local')
  const revoke = vi.spyOn(URL, 'revokeObjectURL').mockImplementation(() => {})
  mount({
    detail: run(),
    download: () => new Response('abc', { headers: responseHeaders }),
  })
  fireEvent.click(await screen.findByRole('button', { name: '下载 demo' }))
  await screen.findByText(T.ready)
  expect(create).toHaveBeenCalledOnce()
  expect(clicked).toHaveBeenCalledOnce()
  expect(clicked.mock.contexts[0]).toMatchObject({
    download: 'collection.bin',
    href: 'blob:receipt-local',
  })
  await waitFor(() => expect(revoke).toHaveBeenCalledWith('blob:receipt-local'))
})

const directoryBox = () => screen.getByRole('combobox', { name: T.directory })
const tailBox = () => screen.getByRole('textbox', { name: T.tailLabel })
const relativeBox = () => screen.getByRole('textbox', { name: T.relative })
const type = (input: HTMLElement, value: string) => fireEvent.change(input, { target: { value } })
const toggleTail = () => screen.getByRole('radio', { name: T.tail }) as HTMLInputElement
async function chooseDirectory() {
  await waitFor(() => expect(directoryBox().hasAttribute('disabled')).toBe(false))
  fireEvent.mouseDown(directoryBox())
  fireEvent.click(await screen.findByText(/运行日志.*修订 3/))
  expect((relativeBox() as HTMLInputElement).value).toBe('')
  type(relativeBox(), relative)
}

async function chooseTail(value = '13') {
  await waitFor(() => expect(toggleTail().disabled).toBe(false))
  fireEvent.click(toggleTail())
  fireEvent.mouseDown(screen.getByRole('combobox', { name: T.tailUnit }))
  fireEvent.click(await screen.findByRole('option', { name: T.tailUnitBytes }))
  type(tailBox(), value)
}

it('相对路径复用节点字节限制，拒绝绝对、跳转、目录和空段，隐藏文件和特殊字符照收', () => {
  for (const p of [
    '',
    path,
    '/a',
    'a/../b',
    'a/.',
    'a//b',
    'a/',
    'a\\b',
    'a/ b',
    'a\n',
    'a\u0000',
    '中'.repeat(336),
  ])
    expect(validRelativeFile(p), p).toBe(false)
  for (const p of ['.env', 'a/*', 'a%2Fb', 'a:1', 'a?#', '中'.repeat(335) + '.a', relative])
    expect(validRelativeFile(p), p).toBe(true)
})

it('只接受可精确换算为字节的十进制正整数', () => {
  for (const v of [
    '',
    ' ',
    ' 1',
    '1 ',
    '0',
    '-1',
    '+1',
    '.5',
    '1.0',
    '1e3',
    '0xff',
    '1,024',
    '１',
    '9007199254740992',
  ]) {
    expect(parseTail(v, 'B'), v).toBeUndefined()
  }
  expect(parseTail('1', 'B')).toBe(1)
  expect(parseTail('1073741824', 'B')).toBe(1024 ** 3)
  expect(parseTail('64', 'KiB')).toBe(64 * 1024)
  expect(parseTail('1024', 'MiB')).toBe(1024 ** 3)
  expect(parseTail('1025', 'MiB')).toBe(1025 * 1024 ** 2)
  expect(parseTail('128', 'GiB')).toBe(128 * 1024 ** 3)
  expect(parseTail('8388608', 'GiB')).toBeUndefined()
})

it('授权目录生产确认显示路径、目录修订与尾长，仅用候选、同份授权和一个幂等键', async () => {
  const { posts, directoryReads, client, postKeys } = mount({
    prod: true,
    choices: () =>
      Response.json({
        items: [
          { id: 'f'.repeat(32), name: '归档', revision: 7 },
          { ...dir, path: '/physical/hidden' },
        ],
      }),
  })
  await fill()
  await chooseDirectory()
  await chooseTail()
  expect(
    JSON.stringify(client.getQueriesData({ queryKey: ['lab', 'ops', 'collectionDirectories'] })),
  ).not.toContain('physical')
  expect(document.body.innerHTML).not.toContain('physical')
  fireEvent.click(submit())
  const modal = within(await screen.findByRole('dialog'))
  expect(modal.getByText(/app\/error.log/)).toBeTruthy()
  expect(modal.getByText(/运行日志.*修订 3.*末尾 13 字节/)).toBeTruthy()
  expect(posts).toEqual([])
  type(modal.getByRole('textbox'), '甲区')
  fireEvent.click(modal.getByRole('button', { name: '发起收集' }))
  await screen.findByText(T.waiting)
  expect(posts).toEqual([
    { hosts: ['demo'], path: relative, ...selected, tailBytes: 13, confirmEnvironment: '甲区' },
  ])
  expect(directoryReads).toEqual(['GET ' + candidates, 'GET ' + candidates])
  expect(postKeys).toEqual([expect.stringMatching(/.+/)])
})

it('从末尾主动切回整份才省略 tailBytes，保留授权编号与修订', async () => {
  const { posts } = mount()
  await fill()
  await chooseDirectory()
  await chooseTail()
  fireEvent.click(screen.getByRole('radio', { name: T.full }))
  fireEvent.click(submit())
  await screen.findByText(T.waiting)
  expect(posts).toEqual([{ hosts: ['demo'], path: relative, ...selected }])
})

it.each(['1', '1073741824', '10737418241'])(
  '无登记项时工作区也能取末尾 %s，不发送任何目录字段',
  async (bytes) => {
    const { posts, directoryReads } = mount({ choices: () => Response.json({ items: [] }) })
    await fill()
    await chooseTail(bytes)
    fireEvent.click(submit())
    await screen.findByText(T.waiting)
    expect(posts).toEqual([{ hosts: ['demo'], path, tailBytes: Number(bytes) }])
    expect(directoryReads).toEqual(['GET ' + candidates])
  },
)

it('路径和尾长错误分别定位，不发请求或退回整份', async () => {
  const { posts, directoryReads } = mount()
  await fill()
  await chooseDirectory()
  type(relativeBox(), '/root/forbidden')
  await chooseTail('0')
  fireEvent.click(submit())
  expect(screen.getByText(T.relativeError)).toBeTruthy()
  expect(screen.getByText(T.tailError)).toBeTruthy()
  expect(document.activeElement).toBe(relativeBox())
  type(relativeBox(), 'a')
  expect(document.activeElement).toBe(relativeBox())
  type(relativeBox(), relative)
  type(tailBox(), '9007199254740992')
  fireEvent.click(submit())
  expect(document.activeElement).toBe(tailBox())
  expect(posts).toEqual([])
  expect(directoryReads).toHaveLength(1)
})

it('目录列表读取失败不影响默认工作区的末尾截取', async () => {
  const { posts, directoryReads } = mount({ choices: () => failure(404) })
  await fill()
  await screen.findByText(T.scopeFailed)
  await chooseTail('13')
  fireEvent.click(submit())
  await screen.findByText(T.waiting)
  expect(posts).toEqual([{ hosts: ['demo'], path, tailBytes: 13 }])
  expect(directoryReads).toHaveLength(1)
})

it.each(
  [[], [{ ...dir, id: 'b'.repeat(32) }], [{ ...dir, revision: 4 }]].map((items) => ({ items })),
)('提交复核时撤销、同名重建或修订变化必须主动重选 $items', async ({ items }) => {
  const { posts } = mount({ choices: (n) => Response.json({ items: n === 1 ? [dir] : items }) })
  await fill()
  await chooseDirectory()
  await chooseTail()
  fireEvent.click(submit())
  await screen.findByText(T.revoked)
  expect(screen.getByDisplayValue(relative)).toBeTruthy()
  expect(screen.getByDisplayValue('13')).toBeTruthy()
  expect(toggleTail().checked).toBe(true)
  expect(submit().hasAttribute('disabled')).toBe(true)
  expect(posts).toEqual([])
})

it('提交时授权目录失效，保留末尾长度且不改成工作区收集', async () => {
  const { posts } = mount({
    choices: (n) => (n === 1 ? Response.json({ items: [dir] }) : failure(404)),
  })
  await fill()
  await chooseDirectory()
  await chooseTail()
  fireEvent.click(submit())
  await screen.findAllByText(T.scopeFailed)
  expect(toggleTail().checked).toBe(true)
  expect(screen.getByDisplayValue('13')).toBeTruthy()
  expect(submit().hasAttribute('disabled')).toBe(true)
  expect(posts).toEqual([])
})

it.each([
  [409, 'storage_unavailable', T.storageUnavailable],
  [409, 'collection_unavailable', T.unavailable],
  [403, '', T.forbidden],
  [404, '', T.revoked],
  [409, '', T.revisionChanged],
] as const)('授权目录拒绝 %i %s 不重放、不切换整份、不丢失路径', async (status, code, label) => {
  const { posts } = mount({
    post: () => failure(status, code ? { violations: [{ gate: 'file_collect', code }] } : {}),
  })
  await fill()
  await chooseDirectory()
  await chooseTail()
  fireEvent.click(submit())
  fireEvent.click(submit())
  await screen.findByText(label)
  expect(posts).toEqual([{ hosts: ['demo'], path: relative, ...selected, tailBytes: 13 }])
  expect(toggleTail().checked).toBe(true)
  expect(screen.getByDisplayValue(relative)).toBeTruthy()
  expect(screen.getByDisplayValue('13')).toBeTruthy()
})

it('422 目录修订、相对文件和尾长拒绝分别落到字段，不展示服务端根路径', async () => {
  const fields = ['directoryRevision', 'directoryId', 'path', 'tailBytes'].map((field) => ({
    field,
    message: '/physical/hidden',
  }))
  const { posts } = mount({ post: () => failure(422, { fields }) })
  await fill()
  await chooseDirectory()
  await chooseTail()
  fireEvent.click(submit())
  await screen.findByText(T.revisionChanged)
  expect(screen.getByText(T.relativeError)).toBeTruthy()
  expect(screen.getByText(T.tailError)).toBeTruthy()
  expect(document.body.innerHTML).not.toContain('physical')
  expect(document.activeElement).toBe(directoryBox())
  expect(posts).toHaveLength(1)
})

it('只在明确重选新修订后重新提交，仍是原尾长，使用新幂等键', async () => {
  const { posts, postKeys } = mount({
    choices: (n) => Response.json({ items: [{ ...dir, revision: n > 2 ? 4 : 3 }] }),
    post: () =>
      posts.length === 1 ? failure(409) : Response.json(run('pending'), { status: 202 }),
  })
  await fill()
  await chooseDirectory()
  await chooseTail()
  fireEvent.click(submit())
  await screen.findByText(T.revisionChanged)
  fireEvent.click(screen.getByText(T.refresh))
  await waitFor(() => expect(directoryBox().hasAttribute('disabled')).toBe(false))
  expect(submit().hasAttribute('disabled')).toBe(true)
  fireEvent.mouseDown(directoryBox())
  fireEvent.click(await screen.findByText(/运行日志.*修订 4/))
  fireEvent.click(submit())
  await screen.findByText(T.waiting)
  expect(posts).toEqual(
    [3, 4].map((directoryRevision) => ({
      hosts: ['demo'],
      path: relative,
      ...selected,
      directoryRevision,
      tailBytes: 13,
    })),
  )
  expect(postKeys[0]).not.toBe(postKeys[1])
})

it.each([
  { items: [{ ...dir, id: '' }] },
  { items: [{ ...dir, name: '/physical/hidden' }] },
  { items: [{ ...dir, revision: 1.5 }] },
  { items: [dir, dir] },
  { items: null },
])('不使用异常候选或披露根路径 $items', async (response) => {
  mount({ choices: () => Response.json(response) })
  await screen.findByText(T.scopeFailed)
  expect(toggleTail().disabled).toBe(false)
  expect(document.body.innerHTML).not.toContain('physical')
})

it('换环境中止目录复核，迟回不提交，新环境不复用路径、目录或末尾值', async () => {
  let finish!: (res: Response) => void
  let pending!: AbortSignal
  const { posts, router, directoryReads } = mount({
    choices: (n, signal) =>
      n === 2
        ? new Promise<Response>((resolve) => {
            pending = signal
            finish = resolve
          })
        : Response.json({ items: n === 1 ? [dir] : [] }),
  })
  await fill()
  await chooseDirectory()
  await chooseTail()
  fireEvent.click(submit())
  await waitFor(() => expect(pending).toBeTruthy())
  await act(async () => {
    void router.navigate('/console/env/other/ops/collect')
  })
  fireEvent.click(await screen.findByText('离开'))
  await screen.findByText(T.empty)
  expect(pending.aborted).toBe(true)
  await act(async () => finish(Response.json({ items: [dir] })))
  expect(directoryReads.at(-1)).toBe('GET ' + candidates.replace('/lab/', '/other/'))
  expect(posts).toEqual([])
  expect(toggleTail().checked).toBe(false)
  expect(screen.queryByDisplayValue(relative)).toBeNull()
  expect(screen.queryByText(/运行日志/)).toBeNull()
})

it('复核时读取权限被撤销，候选迟到也不能提交', async () => {
  let finish!: (res: Response) => void
  const { client, posts } = mount({
    choices: (n) =>
      n === 2
        ? new Promise<Response>((resolve) => {
            finish = resolve
          })
        : Response.json({ items: [dir] }),
  })
  await fill()
  await chooseDirectory()
  await chooseTail()
  fireEvent.click(submit())
  await waitFor(() => expect(finish).toBeTruthy())
  await act(async () => {
    client.setQueryData(authKeys.navigation('lab'), { permissions: [execute] })
    finish(Response.json({ items: [dir] }))
  })
  await waitFor(() => expect(directoryBox().hasAttribute('disabled')).toBe(true))
  expect(submit().hasAttribute('disabled')).toBe(true)
  expect(posts).toEqual([])
})

const short = { ...full, mode: 'tail', tailBytes: 13 }
const large = { ...short, sourceSize: 1024 ** 3 + 113, offset: 1024 ** 3 + 100, length: 13 }
function planned(output: unknown, collection: unknown = { ...selected, tailBytes: 13 }) {
  const data = run('succeeded', output)
  Object.assign(data.steps![0].input!, { collection })
  return data
}

it('大源小片按实际字节收件，短文件保留请求长度，整份收集也核对范围', () => {
  const receipt = (detail: KernelRun) => collectionRows('lab', 'r', detail)[0].file
  expect(receipt(planned({ ...file, size: 13, range: large }))).toEqual({
    size: 13,
    sha256: file.sha256,
    expiresAt: file.expiresAt,
    range: large,
    nodeUser: file.nodeUser,
  })
  expect(receipt(planned({ ...file, range: short }, { tailBytes: 13 }))?.range).toEqual(short)
  expect(receipt(planned({ ...file, range: full }, selected))?.range).toEqual(full)
  expect(receipt(run())?.range).toEqual(full)
  expect(receipt(planned({ ...file, range: { ...short, root: '/physical' } }))?.range).toEqual(
    short,
  )
})

it('模式、偏移、长度、源大小、请求尾长或计划不符都不能下载', () => {
  for (const range of [
    null,
    false,
    3,
    'tail',
    [],
    {},
    { ...short, mode: 'other' },
    { ...short, offset: 1 },
    { ...short, offset: -1 },
    { ...short, length: '3' },
    { ...short, length: 2 },
    { ...short, sourceSize: 2 },
    { ...short, sourceSize: 3.1, offset: 0.1 },
    { ...short, sourceSize: 2 ** 54, offset: 2 ** 54 - 3 },
    { ...short, sourceSize: 4, offset: 1 },
    { ...short, tailBytes: '13' },
    { ...short, tailBytes: 0 },
    { ...short, tailBytes: 1 },
    { ...short, tailBytes: 13.5 },
    { ...short, tailBytes: Number.MAX_SAFE_INTEGER + 1 },
    { ...full, sourceSize: 4, offset: 1 },
    { ...full, tailBytes: 0 },
    { ...full, tailBytes: null },
  ]) {
    const result = planned({ ...file, range })
    expect(collectionRows('lab', 'r', result)[0].file, JSON.stringify(range)).toBeUndefined()
  }
  for (const detail of [
    planned({ ...file, range: undefined }),
    planned(file, null),
    planned({ ...file, range: full }),
    planned({ ...file, range: short }, selected),
    planned({ ...file, range: short }, { tailBytes: 14 }),
    planned({ ...file, range: full }, { directoryId: dir.id }),
    planned({ ...file, range: full }, null),
  ]) {
    expect(collectionRows('lab', 'r', detail)[0].file).toBeUndefined()
  }
})

it('片段短于请求时显示源大小、实际大小、零偏移、请求长度和受控下载', async () => {
  const { downloads } = mount({
    detail: planned({ ...file, range: short }),
    download: () => failure(404),
  })
  await screen.findByText('末尾 13 字节')
  expect(screen.getByText(T.short)).toBeTruthy()
  expect(screen.getByText('源文件 3 字节')).toBeTruthy()
  expect(screen.getByText('实际 3 字节')).toBeTruthy()
  expect(screen.getByText(/偏移 0/)).toBeTruthy()
  fireEvent.click(download()!)
  await screen.findByText(T.unavailableFile)
  expect(downloads).toEqual([file.download])
  expect(download()).toBeNull()
})

it('范围无效时不开放下载，也不展示额外物理目录', async () => {
  const { downloads } = mount({
    detail: planned({ ...file, range: { ...short, offset: 3, root: '/physical' } }),
  })
  await screen.findByText(T.invalidReceipt)
  expect(download()).toBeNull()
  expect(downloads).toEqual([])
  expect(document.body.innerHTML).not.toContain('physical')
})

it('过期片段仍可查看实际范围，不可下载', async () => {
  mount({ detail: planned({ ...file, range: short, expiresAt: '2020-01-02T00:00:00Z' }) })
  await screen.findByText(T.expired)
  expect(screen.getByText(T.short)).toBeTruthy()
  expect(download()).toBeNull()
})

it('摘要、到期和大小相同但缓存范围改变时，在途下载不保存', async () => {
  const clicked = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})
  let done!: (r: Response) => void
  const { client } = mount({
    detail: planned({ ...file, range: short }),
    download: () =>
      new Promise<Response>((resolve) => {
        done = resolve
      }),
  })
  fireEvent.click(await screen.findByRole('button', { name: '下载 demo' }))
  await act(async () => {
    client.setQueryData(
      opsKeys.execution('lab', 'r'),
      planned({ ...file, range: { ...short, tailBytes: 14 } }, { tailBytes: 14 }),
    )
    done(new Response('abc', { headers: responseHeaders }))
  })
  await screen.findByText('末尾 14 字节')
  expect(clicked).not.toHaveBeenCalled()
})

it('同一执行权限被候选接口明确拒绝后阻断发起，刷新通过才能恢复', async () => {
  const { posts } = mount({
    choices: (n) => (n === 1 ? failure(403) : Response.json({ items: [dir] })),
  })
  await screen.findByText(T.scopeDenied)
  expect(submit().hasAttribute('disabled')).toBe(true)
  expect(toggleTail().disabled).toBe(true)
  fireEvent.click(screen.getByText(T.refresh))
  await waitFor(() => expect(toggleTail().disabled).toBe(false))
  expect(submit().hasAttribute('disabled')).toBe(false)
  expect(posts).toEqual([])
})

it('已发请求切到其他环境，旧受理响应不能带用户跳回原执行', async () => {
  let reply!: (r: Response) => void
  const { posts, router } = mount({
    post: () =>
      new Promise<Response>((resolve) => {
        reply = resolve
      }),
  })
  await fill()
  await chooseDirectory()
  await chooseTail()
  fireEvent.click(submit())
  await waitFor(() => expect(reply).toBeTruthy())
  await act(async () => {
    void router.navigate('/console/env/other/ops/collect')
  })
  fireEvent.click(await screen.findByText('离开'))
  await waitFor(() => expect(router.state.location.pathname).toContain('/other/'))
  await act(async () => reply(Response.json(run('pending'), { status: 202 })))
  expect(posts).toHaveLength(1)
  expect(router.state.location.pathname).toBe('/console/env/other/ops/collect')
  expect(screen.queryByDisplayValue(relative)).toBeNull()
  expect(screen.queryByDisplayValue('13')).toBeNull()
})

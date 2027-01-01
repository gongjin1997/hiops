import { uploadResponse } from '@/testing/upload'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import type { SoftwareArtifact } from '../api'
import t from '@/domain/RepositoryFiles/packageUpload.json'
import { Component } from '../routes'

const path = '/api/v1/environments/lab/artifacts'
const read = 'ops.record:read',
  write = 'ops.software:write'
const artifact: SoftwareArtifact = {
  id: 'a',
  name: 'demo',
  version: '1',
  filename: 'demo.bin',
  size: 3,
  sha256: 'ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad',
}
const manifest: SoftwareArtifact = {
  ...artifact,
  id: 'es 1',
  name: 'Elasticsearch',
  filename: 'es.json',
  version: '8.19.25',
  packageFormat: 'elasticsearch-tar',
  fromVersion: true,
}
const file = () => new File(['abc'], artifact.filename)
const saved = (a = artifact) => Response.json(a, { status: 201 })
const error = (status: number, message = '操作未完成', details = {}) =>
  Response.json({ error: { message, details } }, { status })
const list = (items: SoftwareArtifact[]) => Response.json({ items })
type Request = {
  body: { name: string; version: string; filename: string; uploadId: string }
  signal: AbortSignal
}
type Options = {
  partError?: number
  permissions?: string[]
  put?: (init: RequestInit) => Response | Promise<Response>
  post?: (index: number) => Response | Promise<Response>
  get?: (index: number) => Response | Promise<Response>
}

function mount(opts: Options = {}) {
  const client = new QueryClient({
    defaultOptions: { queries: { staleTime: Infinity, retry: false } },
  })
  client.setQueryData(authKeys.me, { user: { id: 'member' } })
  client.setQueryData(envKeys.list, [{ id: 'lab' }, { id: 'other' }])
  for (const env of ['lab', 'other'])
    client.setQueryData(authKeys.navigation(env), {
      permissions: opts.permissions ?? [read, write],
    })
  const posts: Request[] = []
  const uploads: string[] = []
  const calls: string[] = []
  let gets = 0
  vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
    const part = uploadResponse(url, init)
    if (part) {
      uploads.push(url)
      if (opts.partError && url.includes('/parts/'))
        return error(opts.partError, 'private-storage-details')
      return part
    }
    calls.push(init.method + ' ' + url)
    if (url === '/api/v1/environments/other/artifacts' && init.method === 'GET') return list([])
    if (init.method === 'POST' && url.endsWith('/archive') && opts.put) return opts.put(init)
    if (url !== path) throw new Error('unexpected URL')
    if (init.method === 'GET')
      return opts.get ? opts.get(++gets) : list(posts.length ? [artifact] : [])
    if (init.method !== 'POST') throw new Error('unexpected write')
    posts.push({ body: JSON.parse(String(init.body)), signal: init.signal! })
    return opts.post ? opts.post(posts.length) : saved()
  })
  const router = createMemoryRouter([{ path: '/console/env/:env/ops/*', element: <Component /> }], {
    initialEntries: ['/console/env/lab/ops/packages'],
  })
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </TestShell>,
  )
  return { client, router, posts, calls, uploads }
}

beforeEach(() => {
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

const drawer = () => within(screen.getByRole('dialog'))
const select = (...files: File[]) =>
  fireEvent.drop(drawer().getByRole('button', { name: '拖入文件，或点击选择' }), {
    dataTransfer: { types: ['Files'], files },
  })
const submit = () => fireEvent.click(drawer().getByRole('button', { name: '上传' }))
const action = (name: string) =>
  fireEvent.click(drawer().getByRole('button', { name: name + ' demo.bin' }))
const input = (label: string, value: string) =>
  fireEvent.change(drawer().getByRole('textbox', { name: label }), { target: { value } })
async function open() {
  fireEvent.click(await screen.findByRole('button', { name: '上传软件包' }))
  await screen.findByRole('dialog')
  input('软件名称', ' demo ')
  input('版本号', ' 1 ')
}
async function start() {
  await open()
  select(file())
  await screen.findByText(t.ready)
  submit()
}

it('只有读取权限时保留列表与下载，隐藏上传', async () => {
  const { posts } = mount({
    permissions: [read],
    get: () => list([manifest]),
  })
  await screen.findByText(manifest.filename)
  expect(screen.queryByRole('button', { name: '上传归档' })).toBeNull()
  expect(screen.getByText('产品版本')).toBeTruthy()
  expect(screen.getByRole('button', { name: '下载' })).toBeTruthy()
  expect(screen.queryByRole('button', { name: '上传软件包' })).toBeNull()
  expect(posts).toHaveLength(0)
})

it('缺少页面读取权限时不查仓库', () => {
  const { calls } = mount({ permissions: [write] })
  expect(screen.queryByText('上传软件包')).toBeNull()
  expect(calls).toEqual([])
})

it('首次读取 503、403 与慢请求不冒充空仓库，真实空数组才显示空态', async () => {
  // 503：展示错误态与重试，重试成功后恢复列表
  let n = 0
  mount({ get: () => (++n === 1 ? error(503, '服务不可用') : list([artifact])) })
  expect(await screen.findByRole('alert')).toBeTruthy()
  expect(screen.queryByText('软件仓库里还没有软件包')).toBeNull()
  fireEvent.click(screen.getByRole('button', { name: '重试' }))
  expect(await screen.findByText(artifact.filename)).toBeTruthy()

  cleanup()
  // 403：展示无权限态，不冒充空仓库
  mount({ get: () => error(403, '无权读取软件仓库') })
  expect(await screen.findByText('没有权限查看')).toBeTruthy()
  expect(screen.queryByText('软件仓库里还没有软件包')).toBeNull()

  cleanup()
  // 慢请求：加载中不闪烁空态；返回真实 [] 后再显示空态
  let finish!: (r: Response) => void
  mount({
    get: () =>
      new Promise((resolve) => {
        finish = resolve
      }),
  })
  expect(screen.queryByText('软件仓库里还没有软件包')).toBeNull()
  await act(async () => finish(list([])))
  expect(await screen.findByText('软件仓库里还没有软件包')).toBeTruthy()
})

it('多文件整批拒绝，选择和移除都不写入，暂存区移除后焦点回到上传触发按钮', async () => {
  const { posts } = mount()
  await open()
  expect(document.querySelector<HTMLInputElement>('input[type="file"]')!.multiple).toBe(false)
  select(file(), new File(['d'], 'another.bin'))
  await screen.findByText(/请只选择一个文件/)
  select(file())
  expect(await screen.findByText(t.ready)).toBeTruthy()
  expect(drawer().queryByRole('button', { name: '中止 demo.bin' })).toBeNull()
  const removeBtn = drawer().getByRole('button', { name: '移除 demo.bin' })
  removeBtn.focus()
  fireEvent.click(removeBtn)
  const trigger = drawer().getByRole('button', { name: '拖入文件，或点击选择' })
  await waitFor(() => expect(document.activeElement).toBe(trigger))
  submit()
  await screen.findByText('请选择要上传的软件包文件')
  expect(posts).toHaveLength(0)
})

it('按 UTF-8 字节校验名称、版本和空白，校验失败保留文件', async () => {
  const { posts } = mount()
  await open()
  select(file())
  input('软件名称', '中'.repeat(43))
  input('版本号', '中'.repeat(22))
  submit()
  await screen.findByText(t.name)
  await screen.findByText(t.version)
  input('软件名称', '  ')
  submit()
  expect(screen.getByText(t.ready)).toBeTruthy()
  expect(posts).toHaveLength(0)
})

it.each([
  { filename: 'empty.bin', length: 0, expected: t.empty },
  { filename: 'a'.repeat(256), length: 3, expected: t.filename },
])('拒绝无效文件 $length B 且不提供无效重试', async ({ filename, length, expected }) => {
  const { posts } = mount()
  await open()
  const f = new File([], filename)
  Object.defineProperty(f, 'size', { value: length })
  select(f)
  const alert = await screen.findByText(expected)
  expect(alert.closest('li')?.getAttribute('data-state')).toBe('invalid')
  expect(drawer().queryByRole('button', { name: /重试/ })).toBeNull()
  expect(posts).toHaveLength(0)
})

it('单次 multipart 请求使用环境与去空白元数据，等待回执无进度，列表回读后才完成', async () => {
  let finish!: (r: Response) => void
  const { posts, calls } = mount({
    post: () =>
      new Promise((resolve) => {
        finish = resolve
      }),
  })
  await start()
  await waitFor(() => expect(posts).toHaveLength(1))
  const { body, signal } = posts[0]
  expect(body).toEqual({ name: 'demo', version: '1', filename: 'demo.bin', uploadId: 'upload-1' })
  expect(signal.aborted).toBe(false)
  expect(drawer().getByRole('progressbar').getAttribute('aria-valuenow')).toBe('100')
  expect(screen.queryByText('软件包已上传')).toBeNull()
  await act(async () => finish(saved()))
  await screen.findByText('软件包已上传')
  expect(calls).toEqual(['GET ' + path, 'POST ' + path, 'GET ' + path])
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(screen.getByText('demo.bin')).toBeTruthy()
})

it('中止实际请求，重试先查再传，迟回不影响新一轮', async () => {
  let late!: (r: Response) => void
  const { posts, calls } = mount({
    post: (i) =>
      i === 1
        ? new Promise((resolve) => {
            late = resolve
          })
        : saved(),
    get: (i) => list(i < 3 ? [] : [artifact]),
  })
  await start()
  await waitFor(() => expect(posts).toHaveLength(1))
  action('中止')
  expect(posts[0].signal.aborted).toBe(true)
  await screen.findByText(t.stop)
  action('重试')
  await screen.findByText('软件包已上传')
  expect(posts[1].signal).not.toBe(posts[0].signal)
  await act(async () => late(error(409)))
  expect(calls.map((s) => s.split(' ')[0])).toEqual(['GET', 'POST', 'GET', 'POST', 'GET'])
  expect(screen.queryByRole('dialog')).toBeNull()
})

it('确认保存后回读异常只重查，不重发', async () => {
  const { posts, calls } = mount({
    get: (i) => (i === 2 ? error(503) : list(i > 2 ? [artifact] : [])),
  })
  await start()
  await screen.findByText(t.readFailed)
  expect(screen.queryByText('软件包已上传')).toBeNull()
  action('重试')
  await screen.findByText('软件包已上传')
  expect(posts).toHaveLength(1)
  expect(calls.at(-1)).toBe('GET ' + path)
})

it('回读摘要不符拒绝判成功，也不会再次写入', async () => {
  const { posts } = mount({
    get: (i) => list(i === 1 ? [] : [{ ...artifact, sha256: 'c'.repeat(64) }]),
  })
  await start()
  await screen.findByText(t.mismatch)
  action('重试')
  await screen.findByText(t.mismatch)
  expect(screen.queryByText('软件包已上传')).toBeNull()
  expect(posts).toHaveLength(1)
})

it('同一软件版本的其他文件和其他平台不冒充当前登记，允许继续上传并定位新文件', async () => {
  const related = [
    { ...artifact, id: 'checksum', filename: 'checksums.txt' },
    {
      ...artifact,
      id: 'arm',
      platform: { arch: 'arm64', distribution: { id: 'kylin', version: 'V10' } },
    },
  ]
  const { posts } = mount({ get: (i) => list(i === 1 ? related : [...related, artifact]) })
  await start()
  await screen.findByText('软件包已上传')
  expect(posts).toHaveLength(1)
})

it('同名同版本先核对摘要，相同则不传文件并定位原记录', async () => {
  const { uploads, posts } = mount({ get: () => list([artifact]) })
  await start()
  await screen.findByText(t.reused)
  expect(uploads).toEqual([])
  expect(posts).toEqual([])
  expect(screen.queryByRole('dialog')).toBeNull()
})

it('同名同版本且长度一致但摘要不同，保留文件供更正，不发送任何块', async () => {
  const { uploads, posts } = mount({ get: () => list([{ ...artifact, sha256: 'a'.repeat(64) }]) })
  await start()
  await screen.findByText(t.conflict)
  expect(uploads).toEqual([])
  expect(posts).toEqual([])
  expect(drawer().getByRole('button', { name: '重试 demo.bin' })).toBeTruthy()
})

it('存储空间不足时说明可续传，不盲目重发也不登记软件包', async () => {
  const { posts, uploads } = mount({ partError: 507 })
  await start()
  await screen.findByText(/对象存储可用空间不足/)
  expect(screen.queryByText('private-storage-details')).toBeNull()
  expect(uploads).toHaveLength(2)
  expect(posts).toHaveLength(0)
})

it('提交结果未知时，核对同名版本的文件和摘要后只读复用', async () => {
  const { posts } = mount({ post: () => error(503) })
  await start()
  await screen.findByText(t.uncertain)
  action('重试')
  await screen.findByText(t.reused)
  expect(posts).toHaveLength(1)
})

it('产品版本带来的同名软件包不占用手工登记，也不能替代回读', async () => {
  const product = { ...artifact, id: 'from-kit', fromVersion: true }
  const { posts } = mount({ get: (i) => list(i === 1 ? [product] : [product, artifact]) })
  await start()
  await screen.findByText('软件包已上传')
  expect(posts).toHaveLength(1)
})

it('409 可更正版本再重试，回读按新版本判断', async () => {
  const corrected = { ...artifact, id: 'b', version: '2' }
  const { posts } = mount({
    post: (i) => (i === 1 ? error(409, '版本冲突') : saved(corrected)),
    // 首次读取后，另一位用户抢先登记版本 1。
    get: (i) => list(i === 1 ? [] : i === 2 ? [artifact] : [artifact, corrected]),
  })
  await start()
  await screen.findByText('版本冲突')
  input('版本号', '2')
  action('重试')
  await screen.findByText('软件包已上传')
  expect(posts.map((p) => p.body.version)).toEqual(['1', '2'])
})

it.each(['撤回权限', '切换环境', '切换会话', '关闭抽屉'])(
  '%s 取消在途请求并忽略迟回',
  async (kind) => {
    let late!: (r: Response) => void
    const { posts, calls, client, router } = mount({
      post: () =>
        new Promise((resolve) => {
          late = resolve
        }),
    })
    await start()
    await waitFor(() => expect(posts).toHaveLength(1))
    if (kind === '撤回权限')
      act(() => {
        client.setQueryData(authKeys.navigation('lab'), { permissions: [read] })
      })
    if (kind === '切换环境')
      await act(async () => {
        await router.navigate('/console/env/other/ops/packages')
      })
    if (kind === '切换会话')
      act(() => {
        client.setQueryData(authKeys.me, { user: { id: 'another' } })
      })
    if (kind === '关闭抽屉') {
      fireEvent.click(drawer().getByRole('button', { name: '取消' }))
      const leave = await screen.findByRole('button', { name: '离开' })
      expect(posts[0].signal.aborted).toBe(false)
      fireEvent.click(leave)
    }
    await waitFor(() => expect(posts[0].signal.aborted).toBe(true))
    await act(async () => late(saved()))
    expect(screen.queryByText('软件包已上传')).toBeNull()
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(calls.filter((c) => c === 'GET ' + path)).toHaveLength(1)
  },
)

it.each([{ sha256: '' }, { id: '' }, { size: 7 }, { filename: 'other.bin' }])(
  '不完整或错配的上传回执不能判成功 %o',
  async (partial) => {
    const { posts } = mount({ post: () => saved({ ...artifact, ...partial }) })
    await start()
    await screen.findByText(t.uncertain)
    expect(screen.queryByText('软件包已上传')).toBeNull()
    expect(posts).toHaveLength(1)
  },
)

it('字段错误回到对应输入，表单和文件均保留', async () => {
  mount({
    post: () => error(422, '请修改', { fields: [{ field: 'version', message: '版本号有误' }] }),
  })
  await start()
  await screen.findByText('版本号有误')
  expect(
    drawer()
      .getByRole('textbox', { name: /版本号/ })
      .getAttribute('aria-invalid'),
  ).toBe('true')
  expect(drawer().getByRole('button', { name: '重试 demo.bin' })).toBeTruthy()
})

it('传输异常且回读为空时，显式重试重新发送原文件', async () => {
  const { posts, calls } = mount({
    post: (i) => (i === 1 ? error(503) : saved()),
    get: (i) => list(i === 3 ? [artifact] : []),
  })
  await start()
  await screen.findByText(t.uncertain)
  action('重试')
  await screen.findByText('软件包已上传')
  expect(posts[1].body.uploadId).toBe(posts[0].body.uploadId)
  expect(calls.map((c) => c.split(' ')[0])).toEqual(['GET', 'POST', 'GET', 'POST', 'GET'])
})

it('提交结果不明，重试前取数失败不重发', async () => {
  const { posts } = mount({ post: () => error(503), get: (i) => (i > 1 ? error(503) : list([])) })
  await start()
  await screen.findByText(t.uncertain)
  action('重试')
  await screen.findByText(t.readFailed)
  expect(posts).toHaveLength(1)
})

const firstId = 'req_3f9c2a1e4d6b708192a3b4c5'
const nextId = 'req_3f9c2a1e1111111111111111'
const fault = (details: object) =>
  error(500, 'private-cause', {
    fields: [{ field: 'file', message: 'private-field' }],
    ...details,
  })
const copy = () => drawer().queryByRole('button', { name: '复制请求编号' })

it('POST 500 同时保留结果未知和安全短号，Tab 与 Enter 只复制完整编号', async () => {
  const user = userEvent.setup()
  const writeText = vi.spyOn(navigator.clipboard, 'writeText').mockResolvedValue(undefined)
  const { posts, calls } = mount({
    post: () => fault({ requestId: firstId }),
    get: (n) => list(n === 1 ? [] : [{ ...artifact, sha256: 'c'.repeat(64) }]),
  })
  await start()
  await screen.findByText(t.uncertain)
  const button = await drawer().findByRole('button', { name: '复制请求编号' })
  const text = screen.getByRole('dialog').textContent!
  expect(text.split('3f9c2a1e')).toHaveLength(2)
  expect(text).not.toContain(firstId)
  expect(text).not.toMatch(/private-|软件包已上传|\d+%/)
  expect(writeText).not.toHaveBeenCalled()
  drawer().getByRole('button', { name: '移除 demo.bin' }).focus()
  await user.tab()
  expect(document.activeElement).toBe(button)
  await user.keyboard('{Enter}')
  await screen.findByText('已复制')
  expect(writeText.mock.calls).toEqual([[firstId]])
  expect(posts).toHaveLength(1)
  expect(calls).toEqual(['GET ' + path, 'POST ' + path])
  action('重试')
  await screen.findByText(t.conflict)
  expect(copy()).toBeNull()
  expect(posts).toHaveLength(1)
  expect(calls.at(-1)).toBe('GET ' + path)
})

it.each([{}, { requestId: 'bad\nvalue' }, { requestId: 42 }, { requestId: 'hiops_pat_example' }])(
  '500 无号或异常编号不补造、不回显、不复制 %#',
  async (details) => {
    const { posts } = mount({ post: () => fault(details) })
    await start()
    await screen.findByText(t.uncertain)
    expect(copy()).toBeNull()
    expect(screen.getByRole('dialog').textContent).not.toMatch(
      /private-|hiops_pat_|bad|编号 [a-z0-9]+/,
    )
    expect(posts).toHaveLength(1)
  },
)

it('结果未知后核对失败更新同短号的复制目标，后续空仓才允许重传', async () => {
  const user = userEvent.setup()
  const writeText = vi.spyOn(navigator.clipboard, 'writeText').mockResolvedValue(undefined)
  const { posts, calls } = mount({
    post: (i) => (i === 1 ? fault({ requestId: firstId }) : saved()),
    get: (i) => (i === 2 ? fault({ requestId: nextId }) : list(i === 4 ? [artifact] : [])),
  })
  await start()
  await screen.findByText(t.uncertain)
  await user.click(await drawer().findByRole('button', { name: '复制请求编号' }))
  action('重试')
  await screen.findByText(t.readFailed)
  expect(posts).toHaveLength(1)
  expect(screen.queryByText('已复制')).toBeNull()
  await user.click(await drawer().findByRole('button', { name: '复制请求编号' }))
  expect(writeText.mock.calls).toEqual([[firstId], [nextId]])
  action('重试')
  await screen.findByText('软件包已上传')
  expect(calls.map((c) => c.split(' ')[0])).toEqual(['GET', 'POST', 'GET', 'GET', 'POST', 'GET'])
})

it('201 后回读 500 仅复制回读号，剪贴板拒绝时手动复制，重试不再写入', async () => {
  const user = userEvent.setup()
  vi.spyOn(navigator.clipboard, 'writeText').mockRejectedValue(new Error('denied'))
  const { posts, calls } = mount({
    get: (i) => (i === 2 ? fault({ requestId: firstId }) : list(i > 2 ? [artifact] : [])),
  })
  await start()
  await screen.findByText(t.readFailed)
  expect(screen.queryByText(t.uncertain)).toBeNull()
  await user.click(await drawer().findByRole('button', { name: '复制请求编号' }))
  const manual = await drawer().findByRole<HTMLInputElement>('textbox', { name: '完整请求编号' })
  expect(manual.value).toBe(firstId)
  expect(manual.readOnly).toBe(true)
  expect(document.activeElement).toBe(manual)
  await user.keyboard('{Enter}')
  expect(calls).toHaveLength(3)
  action('重试')
  await screen.findByText('软件包已上传')
  expect(posts).toHaveLength(1)
  expect(calls.map((c) => c.split(' ')[0])).toEqual(['GET', 'POST', 'GET', 'GET'])
})

it('移除、重选和切环境后不保留旧请求编号', async () => {
  const { router, posts } = mount({ post: () => fault({ requestId: firstId }) })
  await start()
  await screen.findByText(/3f9c2a1e/)
  action('移除')
  await waitFor(() => expect(copy()).toBeNull())
  select(file())
  await screen.findByText(t.ready)
  expect(copy()).toBeNull()
  submit()
  await screen.findByText(/3f9c2a1e/)
  await act(async () => {
    await router.navigate('/console/env/other/ops/packages')
  })
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(screen.queryByText(/3f9c2a1e/)).toBeNull()
  expect(posts).toHaveLength(2)
})

it.each(['文件', '软件名称'])('上传前只填%s也需确认离开，继续编辑不发送请求', async (kind) => {
  const { posts } = mount()
  fireEvent.click(await screen.findByRole('button', { name: '上传软件包' }))
  await screen.findByRole('dialog')
  if (kind === '文件') {
    select(file())
    await screen.findByText(t.ready)
  } else input('软件名称', '待提交')
  fireEvent.click(drawer().getByRole('button', { name: '取消' }))
  fireEvent.click(await screen.findByRole('button', { name: '继续编辑' }))
  await waitFor(() => expect(screen.queryByText('离开此页？')).toBeNull())
  if (kind === '文件') expect(screen.getByText(t.ready)).toBeTruthy()
  else expect(drawer().getByDisplayValue('待提交')).toBeTruthy()
  expect(posts).toHaveLength(0)
})

const archive = () => new File(['abc'], 'es.tar.gz', { type: 'application/gzip' })
async function chooseArchive() {
  fireEvent.click(await screen.findByRole('button', { name: '上传归档' }))
  await screen.findByRole('dialog')
  expect(drawer().getByText(manifest.filename)).toBeTruthy()
  expect(drawer().queryByRole('textbox')).toBeNull()
}
const sendArchive = () => fireEvent.click(drawer().getByRole('button', { name: '上传归档' }))

it('仅安装清单提供归档操作，按制品编号绑定已上传文件，校验不符保留文件供重试', async () => {
  const put = vi
    .fn<(init: RequestInit) => Response>()
    .mockReturnValueOnce(error(422, '归档摘要不一致'))
    .mockReturnValueOnce(Response.json({ size: 3, sha512: 'f'.repeat(128) }))
  const { calls, posts } = mount({ get: () => list([artifact, manifest]), put })
  await chooseArchive()
  select(archive())
  await screen.findByText(t.ready)
  expect(put).not.toHaveBeenCalled()
  sendArchive()
  await screen.findByText('归档摘要不一致')
  fireEvent.click(drawer().getByRole('button', { name: '重试 es.tar.gz' }))
  await screen.findByText('归档已上传')
  for (const [req] of put.mock.calls) {
    expect(JSON.parse(String(req.body))).toEqual({ uploadId: 'upload-1' })
  }
  expect(calls.filter((c) => c.endsWith('/archive'))).toEqual(
    Array(2).fill('POST ' + path + '/es%201/archive'),
  )
  expect(posts).toHaveLength(0)
})

it('归档超过 1 GiB 仍可选择，回执长度不符时不报成功', async () => {
  const put = vi.fn(() => Response.json({ size: 1, sha512: 'a'.repeat(128) }))
  mount({ get: () => list([manifest]), put })
  await chooseArchive()
  const huge = archive()
  Object.defineProperty(huge, 'size', { value: 1024 ** 3 + 1 })
  select(huge)
  await screen.findByText(t.ready)
  expect(put).not.toHaveBeenCalled()
  fireEvent.click(drawer().getByRole('button', { name: '移除 es.tar.gz' }))
  select(archive())
  await screen.findByText(t.ready)
  sendArchive()
  await screen.findByText(/未能确认归档/)
  expect(put).toHaveBeenCalledTimes(1)
  expect(screen.queryByText('归档已上传')).toBeNull()
})

it('切换环境中止在途归档，迟回不能改变新仓库', async () => {
  let late!: (res: Response) => void
  const put = vi.fn<(req: RequestInit) => Promise<Response>>(
    () =>
      new Promise((resolve) => {
        late = resolve
      }),
  )
  const { router } = mount({ get: () => list([manifest]), put })
  await chooseArchive()
  select(archive())
  await screen.findByText(t.ready)
  sendArchive()
  await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
  await act(async () => {
    await router.navigate('/console/env/other/ops/packages')
  })
  expect(put.mock.calls[0][0].signal?.aborted).toBe(true)
  await act(async () => {
    late(Response.json({ size: 3, sha512: 'f'.repeat(128) }))
  })
  expect(screen.queryByText('归档已上传')).toBeNull()
  expect(screen.queryByRole('dialog')).toBeNull()
})

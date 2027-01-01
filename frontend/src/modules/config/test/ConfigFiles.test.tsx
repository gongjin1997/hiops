import transfer from '@/lib/transfer/messages.json'
import { stagedFile } from '@/testing/upload'
import { digestBlob, readSlice } from '@/lib/transfer/digest'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, expect, it, vi } from 'vitest'
import { msg } from '@/i18n'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { ConfigFilesPage } from '../pages/ConfigFilesPage'

vi.mock('@/domain/Code/Code', () => import('@/testing/code'))

const F = msg.config.files
const root = '/api/v1/environments/main'
const bound = {
  id: 'f1',
  name: 'orders.yaml',
  application: 'orders',
  version: 1,
  versionId: 'r1',
  content: 'a: 1\n',
}
const candidates = {
  items: [
    { id: 'orders', name: '订单' },
    { id: 'legacy', name: '旧应用', disabled: true, disabledReason: '已归档' },
  ],
}

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

function mount(
  reply: (body: Record<string, unknown>) => Response,
  initial = '/console/env/main/config/files',
  versions: Array<typeof bound & { sizeBytes?: number; sha256?: string }> = [bound],
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.me, { user: { id: 'u', subjectType: 'user' } })
  client.setQueryData(envKeys.list, [{ id: 'main' }])
  client.setQueryData(authKeys.navigation('main'), {
    environmentId: 'main',
    permissions: ['config.file:read', 'config.file:write', 'env.settings:read'],
  })
  const posts: Record<string, unknown>[] = []
  const reads: string[] = []
  const staged = stagedFile()
  const paused = { once: false }
  async function metadata(file: (typeof versions)[number]) {
    const { content, ...item } = file
    const body = new Blob([content])
    return {
      ...item,
      sizeBytes: item.sizeBytes ?? body.size,
      sha256: item.sha256 ?? (await digestBlob(body, () => {})),
    }
  }
  vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
    const path = new URL(url, 'http://fixture.invalid').pathname
    if (paused.once && init.method === 'PUT' && path.includes('/uploads/')) {
      paused.once = false
      return new Promise<Response>((_, reject) => {
        init.signal?.addEventListener(
          'abort',
          () => reject(new DOMException('paused', 'AbortError')),
          { once: true },
        )
      })
    }
    const upload = staged.respond(path, init)
    if (upload) return upload
    if (init.method === 'GET') {
      reads.push(url)
      if (path === root + '/config-center/files') {
        const target = new URL(url, 'http://fixture.invalid').searchParams.get('versionId')
        const found = target ? versions.find((v) => v.versionId === target) : versions[0]
        if (!found) return Response.json({ items: [] })
        return Response.json({
          items: [
            { ...(await metadata(found)), applicationName: found.application ? '订单' : undefined },
          ],
        })
      }
      if (path.endsWith('/content')) {
        const id = new URL(url, 'http://fixture.invalid').searchParams.get('versionId')
        const found = versions.find((v) => v.versionId === id)
        return found ? new Response(found.content) : new Response(null, { status: 404 })
      }
      if (path === root + '/applications') return Response.json(candidates)
      if (path.startsWith(root + '/config-center/files/')) {
        return Response.json({ items: await Promise.all(versions.map(metadata)) })
      }
      return Response.json({}, { status: 404 })
    }
    if (
      (init.method === 'POST' && path === root + '/config-center/files') ||
      (init.method === 'PUT' && path === root + '/config-center/files/f1')
    ) {
      const body = JSON.parse(String(init.body)) as Record<string, unknown>
      posts.push(body)
      return reply(body)
    }
    return Response.json({}, { status: 400 })
  })
  const router = createMemoryRouter(
    [
      { path: '/console/env/:env/config/files', element: <ConfigFilesPage /> },
      { path: '/console/env/:env/config/files/:id', element: <ConfigFilesPage /> },
    ],
    { initialEntries: [initial] },
  )
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </TestShell>,
  )
  return { posts, reads, router, staged, paused }
}

async function fillCreate(application?: string) {
  fireEvent.click(await screen.findByRole('button', { name: F.create }))
  const drawer = await screen.findByRole('dialog')
  const box = within(drawer)
  fireEvent.change(box.getByLabelText(F.name), { target: { value: 'billing.yaml' } })
  const app = box.getByLabelText(F.application)
  fireEvent.mouseDown(app)
  const archived = await screen.findByText(F.appOption('旧应用', 'legacy'))
  expect(archived.closest('[role="option"]')?.getAttribute('aria-disabled')).toBe('true')
  if (application) fireEvent.click(await screen.findByText(application))
  else fireEvent.keyDown(app, { key: 'Escape' })
  fireEvent.change(box.getByLabelText(F.content), { target: { value: 'b: 2\n' } })
  fireEvent.click(box.getByRole('button', { name: msg.config.create }))
  return box
}

it('空仓库只留一个新建入口，带文件编号的地址仍提示对象不存在', async () => {
  const { router, reads } = mount(() => Response.json({}), undefined, [])
  await screen.findByText(F.emptyDesc)
  expect(screen.getAllByRole('button', { name: F.create })).toHaveLength(1)
  await act(async () => {
    await router.navigate('/console/env/main/config/files/gone?rev=1')
  })
  expect(await screen.findByText(msg.shell.states.objectGone(F.listLabel))).toBeTruthy()
  expect(screen.queryByText(F.emptyDesc)).toBeNull()
  expect(reads.every((url) => !url.includes('/gone/versions'))).toBe(true)
})

it('新建配置文件时可以绑定本环境未归档的应用', async () => {
  const { posts, reads } = mount((body) =>
    Response.json({ ...bound, ...body, id: 'f2', versionId: 'r2' }, { status: 201 }),
  )
  await fillCreate(F.appOption('订单', 'orders'))
  await waitFor(() =>
    expect(posts).toEqual([{ name: 'billing.yaml', application: 'orders', uploadId: 'upload-1' }]),
  )
  expect(reads.some((path) => path.includes('/settings'))).toBe(false)
  expect(reads.filter((path) => path.includes('/applications'))).toHaveLength(2)
})

it('不绑定时请求里不带应用', async () => {
  const { posts } = mount((body) =>
    Response.json({ ...body, id: 'f2', version: 1, versionId: 'r2' }, { status: 201 }),
  )
  await fillCreate()
  await waitFor(() => expect(posts).toEqual([{ name: 'billing.yaml', uploadId: 'upload-1' }]))
})

it('后端拒绝应用时错误标在绑定应用下面', async () => {
  mount(() =>
    Response.json(
      {
        error: {
          code: 'VALIDATION_FAILED',
          message: 'invalid',
          details: { fields: [{ field: 'application', message: '应用已归档' }] },
        },
      },
      { status: 422 },
    ),
  )
  const box = await fillCreate(F.appOption('订单', 'orders'))
  const field = box.getByLabelText(F.application).closest('[data-form-item]')!
  expect(await within(field as HTMLElement).findByText('应用已归档')).toBeTruthy()
})

it('详情标题直接显示文件绑定应用的名称，不请求应用目录', async () => {
  const { reads } = mount(
    () => Response.json({}, { status: 400 }),
    '/console/env/main/config/files/f1',
  )
  expect((await screen.findByTitle(F.application)).textContent).toBe('订单')
  expect(reads.filter((path) => /\/(applications|settings)/.test(path))).toEqual([])
})

it('没选文件时打开左栏第一个文件，内容直接铺满右栏，不套第二层卡片', async () => {
  const { router } = mount(() => Response.json({}, { status: 400 }))
  await waitFor(() =>
    expect(router.state.location.pathname).toBe('/console/env/main/config/files/f1'),
  )
  const content = await screen.findByLabelText('orders.yaml', { selector: 'pre' })
  expect(content.textContent).toBe('a: 1\n')
  expect(content.parentElement!.className).toMatch(/(^| )flex-1/)
  // 分栏卡片是唯一的卡片：右栏里没有再套一层 Panel，也没有“请选择左侧的文件”
  expect(document.querySelectorAll('[data-panel=card]')).toHaveLength(1)
  expect(screen.queryByText(F.pick)).toBeNull()
})

it('标题行的修订下拉切换旧修订：只读提示、对比当前、选回此修订；回到当前后才能编辑', async () => {
  const latest = { ...bound, version: 2, versionId: 'r2', content: 'a: 2\n' }
  const { router } = mount(
    () => Response.json({}, { status: 400 }),
    '/console/env/main/config/files/f1',
    [latest, bound],
  )
  expect((await screen.findByLabelText('orders.yaml', { selector: 'pre' })).textContent).toBe(
    'a: 2\n',
  )
  expect(screen.getByRole('button', { name: F.edit })).toBeTruthy()
  fireEvent.mouseDown(screen.getByRole('combobox', { name: F.revisions }))
  fireEvent.click(await screen.findByTitle(F.revision(1)))
  await waitFor(() =>
    expect(new URLSearchParams(router.state.location.search).get('rev')).toBe('1'),
  )
  expect((await screen.findByLabelText('orders.yaml', { selector: 'pre' })).textContent).toBe(
    'a: 1\n',
  )
  expect(screen.getByText(F.viewing(1))).toBeTruthy()
  expect(screen.getByRole('button', { name: F.compare })).toBeTruthy()
  expect(screen.getByRole('button', { name: F.restore })).toBeTruthy()
  expect(screen.queryByRole('button', { name: F.edit })).toBeNull()
  fireEvent.click(screen.getByRole('button', { name: F.backCurrent }))
  await waitFor(() => expect(router.state.location.search).toBe(''))
  expect(await screen.findByRole('button', { name: F.edit })).toBeTruthy()
})

const fileUrl = '/console/env/main/config/files/f1'
const current = { ...bound, version: 2, versionId: 'r2', content: 'a: 2\n' }

it('从部署回执按不可变编号打开当时的文件修订', async () => {
  const { router } = mount(() => Response.json({}), '/console/env/main/config/files?versionId=r1', [
    current,
    bound,
  ])
  await screen.findByText(F.viewing(1))
  expect(router.state.location.pathname).toBe(fileUrl)
  expect(router.state.location.search).toBe('?rev=1')
  expect((await screen.findByLabelText('orders.yaml', { selector: 'pre' })).textContent).toBe(
    bound.content,
  )
  expect(screen.queryByRole('button', { name: F.edit })).toBeNull()
})

it('回执修订不存在时不展示其他文件或读取其正文', async () => {
  const { router, reads } = mount(
    () => Response.json({}),
    '/console/env/main/config/files?versionId=missing',
    [current, bound],
  )
  await screen.findByText(msg.shell.states.objectGone(F.revisions))
  expect(router.state.location.search).toBe('?versionId=missing')
  expect(screen.queryByText(bound.name)).toBeNull()
  expect(reads).toEqual([root + '/config-center/files?versionId=missing'])
})

it('零号修订提示找不到，不能选回', async () => {
  mount(() => Response.json({}), fileUrl + '?rev=0')
  expect(await screen.findByText(F.revMissing)).toBeTruthy()
  expect(screen.queryByRole('button', { name: F.restore })).toBeNull()
})

it('选回历史只提交当前修订号和选中编号', async () => {
  const { posts } = mount(
    () => Response.json({ ...bound, version: 3, versionId: 'r3' }),
    fileUrl + '?rev=1',
    [current, bound],
  )
  await screen.findByText(F.viewing(1))
  expect((await screen.findByLabelText(bound.name)).textContent).toBe(bound.content)
  fireEvent.click(screen.getByRole('button', { name: F.restore }))
  fireEvent.click(
    within(await screen.findByRole('dialog')).getByRole('button', { name: F.restore }),
  )
  await waitFor(() =>
    expect(posts).toEqual([{ expectedVersion: 2, restoreVersionId: bound.versionId }]),
  )
})

it('省略 rev 显示当前内容，相同正文不可重复恢复，无变化不能提交', async () => {
  const { posts } = mount(() => Response.json({}), fileUrl, [
    current,
    { ...bound, content: current.content },
  ])
  const edit = await screen.findByRole('button', { name: F.edit })
  expect(screen.queryByText(F.viewing(1))).toBeNull()
  expect(screen.queryByRole('button', { name: F.restore })).toBeNull()
  fireEvent.mouseDown(screen.getByRole('combobox', { name: F.revisions }))
  fireEvent.click(await screen.findByTitle(F.revision(1)))
  await screen.findByText(F.viewing(1))
  expect(screen.getByRole('button', { name: F.restore }).hasAttribute('disabled')).toBe(true)
  expect(edit.isConnected).toBe(false)
  fireEvent.click(screen.getByRole('button', { name: F.backCurrent }))
  fireEvent.click(await screen.findByRole('button', { name: F.edit }))
  expect(screen.getByRole('button', { name: F.save }).hasAttribute('disabled')).toBe(true)
  expect(screen.queryByRole('combobox', { name: F.revisions })).toBeNull()
  expect(posts).toHaveLength(0)
})

it('409 关闭差异对话框并保留草稿，明确选择新版后才用新编号保存', async () => {
  const versions = [bound]
  const later = { ...bound, version: 2, versionId: 'r2', content: 'other: 2' }
  const { posts, staged } = mount(
    () => {
      if (versions.length === 1) {
        versions.unshift(later)
        return Response.json({ error: { message: '版本已变化' } }, { status: 409 })
      }
      return Response.json({ ...later, version: 3, versionId: 'r3' })
    },
    fileUrl,
    versions,
  )
  fireEvent.click(await screen.findByRole('button', { name: F.edit }))
  const draft = 'a: draft'
  fireEvent.change(screen.getByLabelText(bound.name), { target: { value: draft } })
  const save = async () => {
    fireEvent.click(screen.getByRole('button', { name: F.save }))
    fireEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: F.save }))
  }
  await save()
  const rebase = await screen.findByRole('button', { name: F.rebaseLatest(F.revision(2)) })
  expect(screen.queryByRole('dialog')).toBeNull()
  expect((screen.getByLabelText(bound.name) as HTMLTextAreaElement).value).toBe(draft)
  expect(posts).toEqual([{ expectedVersion: 1, uploadId: 'upload-1' }])
  expect(new TextDecoder().decode(await readSlice(staged.parts[0]))).toBe(draft)
  fireEvent.click(rebase)
  await save()
  await waitFor(() => expect(posts[1]).toEqual({ expectedVersion: 2, uploadId: 'upload-1' }))
})

it('大文件只列元数据，未打开全文也能原样下载和替换', async () => {
  const { reads, posts, staged } = mount(
    () => Response.json({ ...bound, version: 2, versionId: 'r2' }),
    fileUrl,
    [{ ...bound, sizeBytes: 10 * 1024 ** 3 + 1 }],
  )
  await screen.findByText(F.deferred)
  expect(screen.queryByRole('button', { name: F.edit })).toBeNull()
  expect(screen.getByRole('link', { name: F.download }).getAttribute('href')).toBe(
    root + '/config-center/files/f1/content?versionId=r1',
  )
  fireEvent.click(screen.getByRole('button', { name: F.upload }))
  const box = within(await screen.findByRole('dialog'))
  const raw = '\ufeff值=原样\r\n'
  const picker = box.getByLabelText(F.choose, { selector: 'input' })
  fireEvent.change(picker, { target: { files: [new File([raw], 'settings.ini')] } })
  fireEvent.click(box.getByRole('button', { name: F.save }))
  await waitFor(() => expect(posts).toEqual([{ expectedVersion: 1, uploadId: 'upload-1' }]))
  expect(Array.from(new Uint8Array(await readSlice(staged.parts[0])))).toEqual(
    Array.from(new TextEncoder().encode(raw)),
  )
  expect(reads.some((v) => v.includes('/content'))).toBe(false)
})

it('打开大文件历史时可直接选回，无需读取当前或历史正文', async () => {
  const { posts, reads, staged } = mount(
    () => Response.json({ ...bound, version: 3, versionId: 'r3' }),
    fileUrl + '?rev=1',
    [current, { ...bound, sizeBytes: 2 ** 34 }],
  )
  await screen.findByText(F.deferred)
  fireEvent.click(screen.getByRole('button', { name: F.restore }))
  await screen.findByRole('dialog')
  expect(reads.some((v) => v.includes('/content'))).toBe(false)
  fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: F.restore }))
  await waitFor(() => expect(posts).toEqual([{ expectedVersion: 2, restoreVersionId: 'r1' }]))
  expect(staged.parts).toHaveLength(0)
})

it('损坏的修订正文不进入编辑器', async () => {
  mount(() => Response.json({}), fileUrl, [{ ...bound, sha256: 'a'.repeat(64) }])
  await screen.findByText(F.loadError)
  expect(screen.queryByLabelText(bound.name)).toBeNull()
  expect(screen.queryByRole('button', { name: F.edit })).toBeNull()
})

it('新建时选择本地文件自动填名称，上传暂停后保留文件，重试只登记一次', async () => {
  const { paused, posts, staged } = mount(
    () => Response.json({ ...bound, versionId: 'new', id: 'f2' }, { status: 201 }),
    undefined,
    [],
  )
  paused.once = true
  fireEvent.click(await screen.findByRole('button', { name: F.create }))
  const box = within(await screen.findByRole('dialog'))
  fireEvent.change(box.getByLabelText(F.choose, { selector: 'input' }), {
    target: { files: [new File(['port=123'], 'local.conf')] },
  })
  await waitFor(() =>
    expect((box.getByLabelText(F.name) as HTMLInputElement).value).toBe('local.conf'),
  )
  const submit = () => fireEvent.click(box.getByRole('button', { name: msg.config.create }))
  submit()
  const pause = await box.findByRole('button', { name: transfer.cancel })
  expect(pause.hasAttribute('disabled')).toBe(false)
  fireEvent.click(pause)
  await box.findByText(transfer.resume)
  expect(posts).toHaveLength(0)
  expect(box.getByText('local.conf')).toBeTruthy()
  submit()
  await waitFor(() => expect(posts).toEqual([{ name: 'local.conf', uploadId: 'upload-1' }]))
  expect(new TextDecoder().decode(await readSlice(staged.parts[0]))).toBe('port=123')
})

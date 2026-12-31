// P5-26 产品版本引入对话框焦点与草稿守卫回归（DESIGN.md「弹出层」「未保存的修改」、D57、G05）：
// 打开后聚焦首个可编辑字段；未修改时点击取消、Esc、右上关闭均直接关闭并回焦到“引入版本”触发按钮；
// 有未保存草稿时触发离开确认，继续编辑保留输入，确认离开后回焦并清空重开状态；字段错误聚焦首错，成功后打开新版本。
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryRouter, RouterProvider } from '@/lib/router'

import { TestShell } from '@/testing/shell'
import { msg } from '@/i18n'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { deliveryKeys } from '../../api'
import { VersionsPage } from '../VersionsPage'

const V = msg.delivery.versions
const C = msg.common
const root = '/console/env/a/delivery/versions'
const permissions = ['ops.record:read', 'ops.script:write', 'system.integration:write']

function mount(
  write?: (body: Record<string, unknown>) => Response | Promise<Response>,
  read = () => Response.json({ items: [] }),
  list?: { permissions: string[]; items: unknown[] },
) {
  const posts: Record<string, unknown>[] = []
  const client = new QueryClient({
    defaultOptions: { queries: { staleTime: Infinity, retry: false } },
  })
  client.setQueryData(envKeys.list, [{ id: 'a', name: '甲区' }])
  client.setQueryData(authKeys.navigation('a'), { permissions: list?.permissions ?? permissions })
  client.setQueryData(deliveryKeys.versionPage('a'), {
    items: list?.items ?? [],
    total: list?.items.length ?? 0,
  })
  vi.stubGlobal('fetch', async (path: string, init?: RequestInit) => {
    const u = new URL(path, 'http://localhost')
    if (u.pathname === '/api/v1/system/product-versions/sources') return read()
    if (init?.method === 'POST' && u.pathname === '/api/v1/system/product-versions/import') {
      const body = JSON.parse(String(init.body)) as Record<string, unknown>
      posts.push(body)
      return write ? write(body) : Response.json({ id: 'v-1', version: '1.0.0' }, { status: 201 })
    }
    if (u.pathname.endsWith('/product-versions')) return Response.json({ items: [] })
    throw new Error(`unexpected fetch ${path}`)
  })
  const router = createMemoryRouter(
    [
      { path: '/console/env/:env/delivery/versions', element: <VersionsPage /> },
      { path: '/console/env/:env/delivery/versions/:id', element: <></> },
    ],
    { initialEntries: [root] },
  )
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </TestShell>,
  )
  const expectImported = async (id: string) => {
    await waitFor(() => expect(router.state.location.pathname).toBe(root + '/' + id))
    expect(router.state.errors).toBeNull()
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(screen.queryByText(C.leaveTitle)).toBeNull()
  }
  return { posts, expectImported, router }
}

function getTrigger() {
  return screen.getByRole('button', { name: V.import })
}

async function openImportDialog() {
  const trigger = getTrigger()
  trigger.focus()
  fireEvent.click(trigger)
  const dialog = await screen.findByRole('dialog', { name: V.importTitle })
  await waitFor(() =>
    expect(document.activeElement).toBe(within(dialog).getByLabelText(V.sourcePath)),
  )
  return { trigger, dialog }
}

it('选目录不自动提交，引入后进入详情，返回重开时刷新目录', async () => {
  const read = vi.fn(() => Response.json({ items: ['erp/3.0', 'orders/1.0.0'] }))
  const { posts, expectImported, router } = mount(undefined, read)
  expect(read).not.toHaveBeenCalled()
  const { dialog } = await openImportDialog()
  const field = within(dialog).getByLabelText(V.sourcePath) as HTMLInputElement
  fireEvent.mouseDown(field)
  await screen.findByRole('option', { name: 'erp/3.0' })
  expect(field.value).toBe('')
  fireEvent.change(field, { target: { value: 'ord' } })
  expect(screen.queryByRole('option', { name: 'erp/3.0' })).toBeNull()
  fireEvent.click(screen.getByRole('option', { name: 'orders/1.0.0' }))
  expect(field.value).toBe('orders/1.0.0')
  expect(posts).toHaveLength(0)
  fireEvent.click(within(dialog).getByRole('button', { name: V.startImport }))
  await expectImported('v-1')
  expect(posts).toEqual([{ sourcePath: 'orders/1.0.0', requireSignature: false }])
  await act(() => router.navigate(-1))
  await openImportDialog()
  await waitFor(() => expect(read).toHaveBeenCalledTimes(2))
})

it('交付源未配置时直接说明原因，不显示目录为空或引入校验失败', async () => {
  const message = '平台尚未配置交付源目录（delivery.kit_root）'
  const { posts } = mount(undefined, () =>
    Response.json({ error: { code: 'VALIDATION_FAILED', message } }, { status: 422 }),
  )
  const { dialog } = await openImportDialog()
  const panel = within(dialog)
  await panel.findByText(message)
  expect(panel.queryByText(V.sourceEmpty)).toBeNull()
  expect(posts).toHaveLength(0)
})

it('读取建议失败仍可粘贴清单并提交', async () => {
  const { posts, expectImported } = mount(undefined, () => new Response('', { status: 503 }))
  const { dialog } = await openImportDialog()
  const panel = within(dialog)
  await panel.findByText(V.sourceUnavailable)
  const sourcePath = 'offline/bundle/main.json'
  fireEvent.change(panel.getByLabelText(V.sourcePath), { target: { value: sourcePath } })
  fireEvent.click(panel.getByRole('button', { name: V.startImport }))
  await expectImported('v-1')
  expect(posts).toEqual([{ sourcePath, requireSignature: false }])
})

it('只填到版本目录即可引入，展开示例不改写草稿', async () => {
  const { posts, expectImported } = mount()
  const { dialog } = await openImportDialog()
  const panel = within(dialog)
  fireEvent.change(panel.getByLabelText(V.sourcePath), { target: { value: ' orders/1.0.0 ' } })
  fireEvent.click(panel.getByText(V.sourceLayout))
  expect(await panel.findByText(/deployment.yaml/)).toBeTruthy()
  expect(panel.getByText(/共用版本目录里的 install\.sh 或 template\.json，二选一/)).toBeTruthy()
  expect(panel.getByText(/orders-db/)).toBeTruthy()
  expect(panel.getByText(/parameters\.json.*checks\.json/)).toBeTruthy()
  expect(posts).toHaveLength(0)
  fireEvent.click(panel.getByRole('button', { name: V.startImport }))
  await expectImported('v-1')
  expect(posts).toEqual([{ sourcePath: 'orders/1.0.0', requireSignature: false }])
})

function triggerClose(dialog: HTMLElement, via: 'cancel' | 'esc' | 'closeBtn') {
  if (via === 'cancel') {
    fireEvent.click(within(dialog).getByRole('button', { name: C.cancel }))
  } else if (via === 'esc') {
    fireEvent.keyDown(document.activeElement ?? dialog, {
      key: 'Escape',
      code: 'Escape',
      keyCode: 27,
    })
  } else {
    const closeBtn = dialog.querySelector<HTMLButtonElement>("button[aria-label='关闭窗口']")
    if (!closeBtn) throw new Error('missing modal close button')
    fireEvent.click(closeBtn)
  }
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

it.each(['cancel', 'esc', 'closeBtn'] as const)(
  '未修改时通过 %s 关闭直接退出并回焦到引入按钮（不弹离开确认）',
  async (via) => {
    mount()
    const { trigger, dialog } = await openImportDialog()
    triggerClose(dialog, via)
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(screen.queryByText(C.leaveTitle)).toBeNull()
    await waitFor(() => expect(document.activeElement).toBe(trigger))
  },
)

it.each(['cancel', 'closeBtn'] as const)(
  '有未保存草稿时通过 %s 触发离开确认：继续编辑保留输入，离开后回焦且重开干净',
  async (via) => {
    mount()
    const { trigger, dialog } = await openImportDialog()
    fireEvent.change(within(dialog).getByLabelText(V.sourcePath), {
      target: { value: 'draft/manifest.json' },
    })
    fireEvent.change(within(dialog).getByLabelText(V.publicKey), { target: { value: 'draft-pub' } })
    fireEvent.click(within(dialog).getByLabelText(V.requireSignature))

    triggerClose(dialog, via)
    const continueBtn = await screen.findByRole('button', { name: C.continueEditing })
    const confirmDialog = continueBtn.closest('[role="dialog"]') as HTMLElement
    expect(confirmDialog).toBeTruthy()
    expect(within(confirmDialog).getByText(C.leaveTitle)).toBeTruthy()
    await waitFor(() => expect(document.activeElement).toBe(continueBtn))

    // 继续编辑保留已填草稿，且焦点回到引入对话框内
    fireEvent.click(continueBtn)
    await waitFor(() =>
      expect(screen.queryByRole('button', { name: C.continueEditing })).toBeNull(),
    )
    await waitFor(() => expect(dialog.contains(document.activeElement)).toBe(true))
    expect(screen.getByRole('dialog', { name: V.importTitle })).toBeTruthy()
    expect((within(dialog).getByLabelText(V.sourcePath) as HTMLInputElement).value).toBe(
      'draft/manifest.json',
    )
    expect((within(dialog).getByLabelText(V.publicKey) as HTMLInputElement).value).toBe('draft-pub')
    expect((within(dialog).getByLabelText(V.requireSignature) as HTMLInputElement).checked).toBe(
      true,
    )

    // 再次尝试关闭并确认离开 -> 回焦到触发按钮
    triggerClose(dialog, via)
    const leaveBtn = await screen.findByRole('button', { name: C.leave })
    fireEvent.click(leaveBtn)
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    await waitFor(() => expect(document.activeElement).toBe(trigger))

    // 重开后字段与状态均为干净初态
    const { dialog: reopened } = await openImportDialog()
    expect((within(reopened).getByLabelText(V.sourcePath) as HTMLInputElement).value).toBe('')
    expect((within(reopened).getByLabelText(V.publicKey) as HTMLInputElement).value).toBe('')
    expect((within(reopened).getByLabelText(V.requireSignature) as HTMLInputElement).checked).toBe(
      false,
    )
  },
)

it('有未保存草稿时按 Esc 触发离开确认：继续编辑保稿、确认离开回焦且重开干净', async () => {
  mount()
  // 1) Esc -> 确认离开 -> 回焦到触发按钮 -> 重开干净
  const { trigger, dialog } = await openImportDialog()
  fireEvent.change(within(dialog).getByLabelText(V.sourcePath), {
    target: { value: 'draft/esc-leave.json' },
  })
  triggerClose(dialog, 'esc')
  const continueBtn = await screen.findByRole('button', { name: C.continueEditing })
  await waitFor(() => expect(document.activeElement).toBe(continueBtn))
  fireEvent.click(screen.getByRole('button', { name: C.leave }))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  await waitFor(() => expect(document.activeElement).toBe(trigger))

  // 2) 重开干净 -> Esc -> 继续编辑保留输入与弹窗（注：@rc-component/util 在 NODE_ENV=test 下 useId 固定返回 test-id，连续双 Esc 栈切换在真实浏览器验证）
  const { dialog: reopened } = await openImportDialog()
  expect((within(reopened).getByLabelText(V.sourcePath) as HTMLInputElement).value).toBe('')
  fireEvent.change(within(reopened).getByLabelText(V.sourcePath), {
    target: { value: 'draft/esc-stay.json' },
  })
  triggerClose(reopened, 'esc')
  const continueBtn2 = await screen.findByRole('button', { name: C.continueEditing })
  fireEvent.click(continueBtn2)
  await waitFor(() => expect(screen.queryByRole('button', { name: C.continueEditing })).toBeNull())
  await waitFor(() => expect(reopened.contains(document.activeElement)).toBe(true))
  expect((within(reopened).getByLabelText(V.sourcePath) as HTMLInputElement).value).toBe(
    'draft/esc-stay.json',
  )
})

it('清空草稿恢复初态后不误弹离开确认，关闭后焦点回到按钮', async () => {
  mount()
  const { trigger, dialog } = await openImportDialog()
  const input = within(dialog).getByLabelText(V.sourcePath)
  fireEvent.change(input, { target: { value: 'temp/path.json' } })
  fireEvent.change(input, { target: { value: '' } })
  triggerClose(dialog, 'cancel')
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(screen.queryByText(C.leaveTitle)).toBeNull()
  await waitFor(() => expect(document.activeElement).toBe(trigger))
})

it('保留 G05 字段 422 标红与首错聚焦，保留草稿，修正后打开新版本', async () => {
  let attempt = 0
  const { posts, expectImported } = mount(() => {
    attempt += 1
    if (attempt === 1) {
      return Response.json(
        {
          error: {
            code: 'VALIDATION_FAILED',
            message: '校验失败',
            details: {
              fields: [
                { field: 'sourcePath', message: '交付目录或清单非法' },
                { field: 'publicKeyBase64', message: '公钥格式无效' },
              ],
            },
          },
        },
        { status: 422 },
      )
    }
    return Response.json({ id: 'v-ok', version: '1.0.0' }, { status: 201 })
  })

  const { dialog } = await openImportDialog()
  const manifest = within(dialog).getByLabelText(V.sourcePath) as HTMLInputElement
  const pubKey = within(dialog).getByLabelText(V.publicKey) as HTMLInputElement
  fireEvent.change(manifest, { target: { value: '../bad/manifest.json' } })
  fireEvent.change(pubKey, { target: { value: 'bad-key' } })
  fireEvent.click(within(dialog).getByRole('button', { name: V.startImport }))

  await within(dialog).findByText('交付目录或清单非法')
  await within(dialog).findByText('公钥格式无效')
  await waitFor(() => expect(document.activeElement).toBe(manifest))
  expect(manifest.value).toBe('../bad/manifest.json')
  expect(pubKey.value).toBe('bad-key')

  fireEvent.change(manifest, { target: { value: '1.0.0/sample-erp/manifest-v2.json' } })
  fireEvent.change(pubKey, { target: { value: '' } })
  fireEvent.click(within(dialog).getByRole('button', { name: V.startImport }))

  await expectImported('v-ok')
  expect(posts).toHaveLength(2)
})

it('提交进行中禁止右上角关闭并保持对话框打开', async () => {
  let finish!: (res: Response) => void
  const { expectImported } = mount(
    () =>
      new Promise<Response>((resolve) => {
        finish = resolve
      }),
  )

  const { dialog } = await openImportDialog()
  fireEvent.change(within(dialog).getByLabelText(V.sourcePath), {
    target: { value: '1.0.0/sample-erp/manifest-v2.json' },
  })
  fireEvent.click(within(dialog).getByRole('button', { name: V.startImport }))

  await waitFor(() =>
    expect(
      (within(dialog).getByRole('button', { name: C.cancel }) as HTMLButtonElement).disabled,
    ).toBe(true),
  )
  expect(within(dialog).queryByRole('button', { name: '关闭窗口' })).toBeNull()
  fireEvent.keyDown(document.activeElement ?? dialog, {
    key: 'Escape',
    code: 'Escape',
    keyCode: 27,
  })
  expect(screen.getByRole('dialog', { name: V.importTitle })).toBeTruthy()

  finish(Response.json({ id: 'v-ok', version: '1.0.0' }, { status: 201 }))
  await expectImported('v-ok')
})

it('有工程读写权限时可以从可用版本直接部署，停用版本与只读用户没有入口', () => {
  const ready = { id: 'pv-1', product: 'erp', version: '1.0', serviceCount: 2 }
  const items = [ready, { ...ready, id: 'pv-2', version: '2.0', disabledAt: 'now' }]
  mount(undefined, undefined, {
    permissions: ['delivery.project:read', 'delivery.project:write'],
    items,
  })
  const start = screen.getByRole('link', { name: msg.delivery.create.deployVersion })
  expect(start.getAttribute('href')).toBe('/console/env/a/delivery/projects/new?versionId=pv-1')
  expect(screen.queryByRole('button', { name: V.import })).toBeNull()
  cleanup()
  mount(undefined, undefined, { permissions: ['delivery.project:read'], items })
  expect(screen.queryByRole('link', { name: msg.delivery.create.deployVersion })).toBeNull()
})

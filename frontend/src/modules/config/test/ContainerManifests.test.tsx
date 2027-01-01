// 容器清单的右栏结构（DESIGN.md「内容区与卡片」、页面设计「容器清单」）：没选服务时打开第一个；页签在右栏顶部，
// 内容直接铺满右栏（PaneFill），不再套一层卡片；修订历史是一张表，待确认的提议可以采用或忽略。
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { manifestKeys } from '@/domain/Manifests/requests'
import { readSlice } from '@/lib/transfer/digest'
import { stagedFile } from '@/testing/upload'
import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, expect, it, vi } from 'vitest'
import { msg } from '@/i18n'
import { PageMetaProvider, usePageMeta } from '@/lib/page/meta'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { ContainerManifestsPage } from '../pages/ContainerManifestsPage'

vi.mock('@/domain/Code/Code', () => import('@/testing/code'))

const F = msg.config.files
const M = F.manifests
const root = '/api/v1/environments/main'
const at = '2026-12-01T08:00:00Z'
const rev = (
  n: number,
  status: 'active' | 'pending' | 'superseded' | 'ignored',
  content: string,
) => ({
  id: 'r' + n,
  envId: 'main',
  product: 'erp',
  serviceName: 'billing',
  revision: n,
  status,
  content,
  sizeBytes: new TextEncoder().encode(content).length,
  contentSha256: 'x' + n,
  sourceKind: status === 'pending' ? 'version_baseline' : 'manual',
  sourceVersion: status === 'pending' ? 'billing 2.4.0' : undefined,
  createdAt: at,
})
const active = rev(2, 'active', 'kind: Deployment\n')
const pending = rev(3, 'pending', 'kind: Deployment # 2.4.0\n')
const old = rev(1, 'superseded', 'kind: Deployment # old\n')
const summaries = [
  { product: 'erp', serviceName: 'billing', activeId: active.id, activeNumber: 2, pendingCount: 1 },
  { product: 'erp', serviceName: 'orders', activeId: 'o1', activeNumber: 1, pendingCount: 0 },
]

/** 表头吸顶时组件库把表头单独画成一张表：取最后一张（表体）里有单元格的行 */
async function revisionRows() {
  const tables = await screen.findAllByRole('table', { name: F.revisions })
  return within(tables.at(-1)!)
    .getAllByRole('row')
    .filter((r) => within(r).queryAllByRole('cell').length > 0)
}

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

// 外壳已提供分组和菜单名，只检查页面补充的对象路径。
function ObjectPath() {
  const { extra } = usePageMeta()
  return <span data-testid="object-path">{extra.map((item) => item.label).join(' › ')}</span>
}

function mount(
  initial = '/console/env/main/config/manifests',
  history = [pending, active, old],
  canPlan = true,
  revisionRequest?: (request: RequestInit) => Response | undefined,
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.me, { user: { id: 'u', subjectType: 'user' } })
  client.setQueryData(envKeys.list, [{ id: 'main' }])
  client.setQueryData(authKeys.navigation('main'), {
    environmentId: 'main',
    permissions: [
      'config.file:read',
      'config.file:write',
      'delivery.project:read',
      ...(canPlan ? ['delivery.param:read'] : []),
    ],
  })
  const upload = stagedFile()
  const reads: string[] = []
  vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
    const path = new URL(url, 'http://fixture.invalid').pathname
    const receipt = upload.respond(path, init)
    if (receipt) return receipt
    const item = history.find(
      (r) => path === root + '/k8s/manifests/erp/billing/revisions/' + r.id + '/content',
    )
    if (item) {
      reads.push(item.id)
      return new Response(item.content, {
        headers: { 'Content-Type': 'application/yaml; charset=utf-8' },
      })
    }
    if (path === root + '/k8s/manifests/erp/billing/revisions') {
      const response = revisionRequest?.(init)
      if (response) return response
    }
    if (init.method !== 'GET') return Response.json({}, { status: 400 })
    if (path === root + '/k8s/manifests')
      return Response.json({ items: history.length ? summaries : [] })
    if (path === root + '/k8s/manifests/erp/billing/revisions')
      return Response.json({ items: history.map((r) => ({ ...r, content: undefined })) })
    return Response.json({}, { status: 404 })
  })
  const router = createMemoryRouter(
    [
      {
        path: '/console/env/:env/delivery/projects/planning',
        element: <h2>规划部署目标</h2>,
      },
      {
        path: '/console/env/:env/config/manifests',
        element: <ContainerManifestsPage />,
      },
      {
        path: '/console/env/:env/config/manifests/:product/:service',
        element: <ContainerManifestsPage />,
      },
    ],
    { initialEntries: [initial] },
  )
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <PageMetaProvider>
          <ObjectPath />
          <RouterProvider router={router} />
        </PageMetaProvider>
      </QueryClientProvider>
    </TestShell>,
  )
  return { router, client, upload, reads }
}

it('没选服务时打开左栏第一个；页签在右栏顶部，内容铺满右栏，不套第二层卡片', async () => {
  const { router } = mount()
  await waitFor(() =>
    expect(router.state.location.pathname).toBe('/console/env/main/config/manifests/erp/billing'),
  )
  const content = await screen.findByLabelText('billing', { selector: 'pre' })
  expect(screen.getByTestId('object-path').textContent).toBe('erp / billing')
  expect(content.textContent).toBe('kind: Deployment\n')
  expect(content.parentElement!.className).toMatch(/(^| )flex-1/)
  // 分栏卡片是唯一的卡片：右栏里没有再套一层 Panel
  expect(document.querySelectorAll('[data-panel=card]')).toHaveLength(1)
  const tabs = screen.getByRole('tablist')
  expect(
    within(tabs)
      .getAllByRole('tab')
      .map((t) => t.textContent),
  ).toEqual([M.content, M.preview, F.revisions + '3'])
  // 标题行写出服务、生效修订和待确认数，编辑在标题行右侧
  expect(screen.getByText(`${M.revLabel(2)} · ${M.status.active}`)).toBeTruthy()
  expect(screen.getByText(M.pendingNotice(2))).toBeTruthy()
  expect(screen.queryByText(M.needsAdoption)).toBeNull()
  expect(await screen.findByRole('button', { name: F.edit })).toBeTruthy()
})

it('修订历史是一张表：生效修订没有操作，待确认的提议可以查看、对比、采用、忽略', async () => {
  mount('/console/env/main/config/manifests/erp/billing')
  fireEvent.click(await screen.findByRole('tab', { name: new RegExp(F.revisions) }))
  const rows = await revisionRows()
  expect(rows.map((r) => within(r).getAllByRole('cell')[0].textContent)).toEqual(['R3', 'R2', 'R1'])
  expect(within(rows[1]).queryAllByRole('button')).toHaveLength(0)
  const first = within(rows[0])
  expect(first.getByText('billing 2.4.0')).toBeTruthy()
  expect(first.getByRole('button', { name: F.viewRevision })).toBeTruthy()
  expect(first.getByRole('button', { name: F.compare })).toBeTruthy()
  // 第三个以后收进“更多”
  fireEvent.click(first.getByRole('button', { name: msg.common.more }))
  expect(await screen.findByRole('menuitem', { name: M.adopt })).toBeTruthy()
  expect(screen.getByRole('menuitem', { name: M.ignore })).toBeTruthy()
})

it('从修订历史查看旧修订：回到内容页签，提示正在看的修订，可以回到当前', async () => {
  const { router } = mount('/console/env/main/config/manifests/erp/billing')
  fireEvent.click(await screen.findByRole('tab', { name: new RegExp(F.revisions) }))
  const last = (await revisionRows()).at(-1)!
  fireEvent.click(within(last).getByRole('button', { name: F.viewRevision }))
  await waitFor(() =>
    expect(new URLSearchParams(router.state.location.search).get('rev')).toBe('r1'),
  )
  expect((await screen.findByLabelText('billing', { selector: 'pre' })).textContent).toBe(
    'kind: Deployment # old\n',
  )
  // 看旧修订时不能编辑
  expect(screen.queryByRole('button', { name: F.edit })).toBeNull()
  fireEvent.click(screen.getByRole('button', { name: F.backCurrent }))
  await waitFor(() => expect(router.state.location.search).toBe(''))
  expect(await screen.findByRole('button', { name: F.edit })).toBeTruthy()
})

it('目录加载后修订状态已变化，正文和修订号都以本次读取的历史为准', async () => {
  const fresh = rev(4, 'active', 'kind: Service\n')
  mount(undefined, [fresh, pending, old])
  const content = await screen.findByLabelText('billing', { selector: 'pre' })
  expect(content.textContent).toBe(fresh.content)
  expect(screen.getByText(M.revLabel(4) + ' · ' + M.status.active)).toBeTruthy()
})
it('没有生效修订时优先查看最新待确认提议', async () => {
  mount(undefined, [rev(4, 'ignored', '已忽略'), pending, old])
  const content = await screen.findByLabelText('billing', { selector: 'pre' })
  expect(content.textContent).toBe(pending.content)
  expect(screen.getByText(M.needsAdoption)).toBeTruthy()
  expect(screen.getByRole('button', { name: M.adopt })).toBeTruthy()
})

it('空列表刷新失败时保留卡片，在卡片内重试后回到部署规划入口', async () => {
  const { client } = mount(undefined, [])
  await screen.findByText(M.emptyTitle)
  vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(
    Response.json({ error: { message: '读取失败' } }, { status: 500 }),
  )
  await act(() => client.refetchQueries({ queryKey: manifestKeys.list('main') }))
  const retry = await screen.findByRole('button', { name: msg.common.retry })
  expect(retry.closest('[data-panel=card]')).toBeTruthy()
  expect(screen.queryByText(M.emptyTitle)).toBeNull()
  fireEvent.click(retry)
  expect(await screen.findByRole('button', { name: M.plan })).toBeTruthy()
  expect(document.querySelectorAll('[data-panel=card]')).toHaveLength(1)
})

it.each([true, false])('清单从部署规划带入，规划可见 %s', async (canPlan) => {
  mount(undefined, [], canPlan)
  const title = await screen.findByText('还没有容器清单')
  expect(title.closest('[data-panel=card]')).toBeTruthy()
  expect(document.querySelectorAll('[data-panel=card]')).toHaveLength(1)
  expect(screen.getByTestId('object-path').textContent).toBe('')
  expect(screen.getByText(/在部署规划中选择产品版本/)).toBeTruthy()
  expect(screen.queryByRole('button', { name: '新建容器清单' })).toBeNull()
  const button = screen.queryByRole('button', { name: '前往部署规划' })
  if (!canPlan) {
    expect(button).toBeNull()
    return
  }
  fireEvent.click(button!)
  expect(await screen.findByText('规划部署目标')).toBeTruthy()
})

it('仅有已忽略的清单时，历史记录可读但不能据此另建现场清单', async () => {
  mount(undefined, [rev(3, 'ignored', '暂不用')])
  expect(await screen.findByText('暂不用')).toBeTruthy()
  fireEvent.click(screen.getByRole('button', { name: M.adopt }))
  expect(await screen.findByText(M.adoptTitle(3))).toBeTruthy()
  expect(screen.queryByRole('button', { name: F.edit })).toBeNull()
})

it.each([false, true])(
  '冲突刷新失败 %s 时保留草稿，核对现场修订后才能用新的编号保存',
  async (failRefresh) => {
    const history = [pending, active, old]
    const later = rev(4, 'active', 'kind: Deployment # other')
    const draft = 'kind: Deployment # my changes'
    const posts: unknown[] = []
    let rejectRead = false
    const { client, upload } = mount(undefined, history, true, (req) => {
      if (req.method === 'POST') {
        posts.push(JSON.parse(String(req.body)))
        if (posts.length === 1) {
          history.splice(0, history.length, later, pending, old)
          rejectRead = failRefresh
          return Response.json({ error: { message: '修订已变化' } }, { status: 409 })
        }
        const saved = rev(5, 'active', draft)
        history.splice(0, history.length, saved, pending, old)
        return Response.json(saved, { status: 201 })
      }
      if (rejectRead) return Response.json({ error: { message: '读取失败' } }, { status: 500 })
    })
    const precheck = ['main', 'delivery', 'precheck', 'project']
    client.setQueryData(precheck, {})
    fireEvent.click(await screen.findByRole('button', { name: F.edit }))
    const editor = () =>
      screen.getByLabelText('billing', { selector: 'textarea' }) as HTMLTextAreaElement
    fireEvent.change(editor(), { target: { value: draft } })
    const review = async (before: string) => {
      fireEvent.click(screen.getByRole('button', { name: F.save }))
      const dialog = within(await screen.findByRole('dialog'))
      expect(dialog.getByText(before.trim())).toBeTruthy()
      expect(dialog.getByText(draft)).toBeTruthy()
      fireEvent.click(dialog.getByRole('button', { name: F.save }))
    }
    await review(active.content)
    if (failRefresh) {
      const retry = await screen.findByRole('button', { name: msg.common.retry })
      expect(editor().value).toBe(draft)
      rejectRead = false
      fireEvent.click(retry)
    }
    const resume = await screen.findByRole('button', { name: F.rebaseLatest(M.revLabel(4)) })
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(editor().value).toBe(draft)
    expect(posts).toEqual([{ baseRevisionId: active.id, uploadId: 'upload-1' }])
    expect(screen.getByRole('button', { name: F.save }).hasAttribute('disabled')).toBe(true)
    fireEvent.click(screen.getByRole('button', { name: F.compareLatest }))
    const compare = within(await screen.findByRole('dialog'))
    expect(compare.getByText(later.content)).toBeTruthy()
    expect(compare.getByText(draft)).toBeTruthy()
    fireEvent.keyDown(document, { key: 'Escape' })
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    fireEvent.click(resume)
    await review(later.content)
    await waitFor(() =>
      expect(posts[1]).toEqual({ baseRevisionId: later.id, uploadId: 'upload-1' }),
    )
    expect((await screen.findByLabelText('billing', { selector: 'pre' })).textContent).toBe(draft)
    expect(upload.parts).toHaveLength(2)
    for (const part of upload.parts)
      expect(new TextDecoder().decode(await readSlice(part))).toBe(draft)
    expect(client.getQueryState(precheck)?.isInvalidated).toBe(true)
  },
)

it('大清单不预读正文，能直接下载脱敏副本或上传新修订，保存只发送基准和上传编号', async () => {
  const base = { ...active, sizeBytes: 1024 * 1024 * 8 + 1 }
  const history = [base, old]
  const content = 'kind: Deployment\r\n# 新的镜像\r\n'
  const saved = rev(4, 'active', content)
  const posts: unknown[] = []
  const { upload, reads } = mount(undefined, history, true, (req) => {
    if (req.method === 'POST') {
      posts.push(JSON.parse(String(req.body)))
      history.splice(0, history.length, saved, old)
      return Response.json({ ...saved, content: undefined }, { status: 201 })
    }
  })
  await screen.findByText(M.deferred)
  expect(reads).toEqual([])
  expect(screen.getByRole('link', { name: M.download }).getAttribute('href')).toContain(
    '/revisions/r2/content',
  )
  expect(screen.queryByRole('button', { name: F.edit })).toBeNull()
  fireEvent.click(screen.getByRole('button', { name: F.upload }))
  const modal = within(await screen.findByRole('dialog'))
  fireEvent.change(modal.getByLabelText(M.choose, { selector: 'input[type=file]' }), {
    target: { files: [new File([content], 'web.yaml')] },
  })
  fireEvent.click(modal.getByRole('button', { name: F.save }))
  expect((await screen.findByLabelText('billing', { selector: 'pre' })).textContent).toBe(content)
  expect(reads).toEqual([saved.id])
  expect(posts).toEqual([{ baseRevisionId: base.id, uploadId: 'upload-1' }])
  expect(new TextDecoder().decode(await readSlice(upload.parts[0]))).toBe(content)
})

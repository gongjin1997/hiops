import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { WorkflowsPage } from '../../pages/WorkflowsPage'
import { sameSteps } from '../../deploySteps/model'
import { page, resolveProject } from '../lookup'
import { ConfirmProvider } from '@/kit'

const perms = ['delivery.project:read', 'flow.workflow:read', 'flow.workflow:write']
const env = 'main'
const project = { id: 'p-1', name: '同名工程', product: 'demo', envId: env }
const step = {
  key: 'one',
  kind: 'delivery_plan' as const,
  deliveryProjectId: project.id,
  after: [],
}
const template = {
  id: 'f',
  revision: 2,
  name: '测试编排',
  createdAt: '',
  spec: { name: '测试编排', steps: [step] },
}
const reply = (items: unknown[], nextCursor?: string) => Response.json({ items, nextCursor })
const calls: URL[] = []
const writes: unknown[] = []
const signal = new AbortController().signal
const auth = (env: string, permissions = perms) => ({ environmentId: env, permissions })
function mount(
  respond: (url: URL, init: RequestInit) => Response | Promise<Response>,
  permissions = perms,
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.me, { user: { id: 'one' } })
  client.setQueryData(envKeys.list, [{ id: env }, { id: 'lab' }])
  for (const e of [env, 'lab']) client.setQueryData(authKeys.navigation(e), auth(e, permissions))
  vi.stubGlobal('fetch', async (path: string, init: RequestInit) => {
    const url = new URL(path, 'http://localhost')
    if (url.pathname.endsWith('/workflows'))
      return Response.json({
        templates: [
          { id: template.id, name: template.name, revision: 2, stepCount: 1, createdAt: '' },
        ],
        latestRuns: [],
      })
    if (url.pathname.endsWith('/workflows/templates/f/revisions/2')) return Response.json(template)
    if (url.pathname.endsWith('/workflows/templates')) {
      writes.push(JSON.parse(String(init.body)))
      return Response.json({ error: { message: 'stale' } }, { status: 409 })
    }
    if (!url.pathname.endsWith('/delivery/projects') || init.method !== 'GET')
      throw new Error('unexpected request')
    calls.push(url)
    return respond(url, init)
  })
  const router = createMemoryRouter(
    [{ path: '/console/env/:env/release/workflows', element: <WorkflowsPage /> }],
    { initialEntries: ['/console/env/main/release/workflows'] },
  )
  render(
    <QueryClientProvider client={client}>
      <TestShell>
        <ConfirmProvider>
          <RouterProvider router={router} />
        </ConfirmProvider>
      </TestShell>
    </QueryClientProvider>,
  )
  return { client, router }
}
async function open() {
  fireEvent.click(await screen.findByText('新建修订'))
  return within(await screen.findByRole('dialog'))
}
beforeEach(() => {
  calls.length = writes.length = 0
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

it.each(['actor', 'role', 'membership', 'env'])(
  '复核工程时切换 %s 不能把旧号提交到新环境',
  async (kind) => {
    let resolve!: (v: Response) => void
    const pending = new Promise<Response>((done) => {
      resolve = done
    })
    let active: AbortSignal | null | undefined
    const { client, router } = mount((_, init) => {
      if (calls.length === 1) return reply([project])
      active = init.signal
      return pending
    })
    const form = await open()
    await form.findByText(/同名工程/)
    fireEvent.click(form.getByText('保存'))
    await waitFor(() => expect(!!active).toBe(true))
    await act(async () => {
      if (kind === 'actor') client.setQueryData(authKeys.me, { user: { id: 'other' } })
      if (kind === 'role') client.setQueryData(authKeys.navigation(env), auth(env, perms.slice(1)))
      if (kind === 'membership') client.setQueryData(envKeys.list, [{ id: 'other' }])
      if (kind === 'env') await router.navigate('/console/env/lab/release/workflows')
    })
    await waitFor(() => expect(active?.aborted).toBe(true))
    await act(async () => {
      resolve(reply([project]))
      await pending
    })
    expect(writes).toHaveLength(0)
    expect(screen.queryByRole('dialog')).toBeNull()
  },
)
it('缺读取权限不取工程，已有绑定不能保存', async () => {
  mount(() => reply([]), perms.slice(1))
  const form = await open()
  fireEvent.click(form.getByText('保存'))
  await form.findByText(/需要当前环境的交付工程读取权限/)
  expect(calls).toEqual([])
  expect(writes).toEqual([])
})
it('选中与提交都按编号复查，可跨过同名首项，冲突保留原版和草稿', async () => {
  const cursor = 'opaque+/='
  mount((u) =>
    u.searchParams.get('cursor') ? reply([project]) : reply([{ ...project, id: 'p-12' }], cursor),
  )
  const form = await open()
  await form.findByText(/同名工程/)
  fireEvent.click(form.getByText('保存'))
  await form.findByText(/原模板已变更/)
  expect(calls.map((u) => u.searchParams.get('cursor'))).toEqual([null, cursor, null, cursor])
  expect(calls.every((u) => u.searchParams.get('q') === 'p-1')).toBe(true)
  expect(writes).toEqual([{ id: template.id, expectedRevision: 2, spec: template.spec }])
})

it.each(
  [[{ ...project, envId: 'other' }], [project, project], [{ ...project, id: '' }], [null]].map(
    (items) => ({ items }),
  ),
)('非法或错环境候选不进入结果 %#', async ({ items }) => {
  vi.stubGlobal('fetch', () => reply(items))
  await expect(page(env, '', [], signal)).rejects.toThrow()
})
it('首尾页相同游标不循环，模糊结果不能代替编号', async () => {
  const read = vi.fn(() => reply([project], 'same'))
  vi.stubGlobal('fetch', read)
  await expect(resolveProject(env, 'p', signal)).rejects.toThrow()
  expect(read).toHaveBeenCalledTimes(2)
})
it('按原步骤键及类型比对修订，错号和缺行均拒绝', () => {
  expect(sameSteps(template.spec.steps, [step])).toBe(true)
  expect(sameSteps(template.spec.steps, [{ ...step, key: 'other' }])).toBe(false)
  expect(sameSteps(template.spec.steps, [{ ...step, deliveryProjectId: 'p-2' }])).toBe(false)
  expect(sameSteps(template.spec.steps, [])).toBe(false)
})

import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { WorkflowsPage } from '../../pages/WorkflowsPage'
import { sameSteps } from '../../deploySteps/model'
import { page } from '../lookup'
import { ConfirmProvider } from '@/kit'

const perms = ['delivery.project:read', 'flow.workflow:read', 'flow.workflow:execute']
const env = 'main'
const project = {
  id: 'p-1',
  name: '同名工程',
  product: 'demo',
  envId: env,
  status: 'pending_acceptance',
}
const step = {
  key: 'one',
  kind: 'wait_acceptance' as const,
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
    if (url.pathname.endsWith('/workflows/runs') || url.pathname.endsWith('/workflows/templates')) {
      writes.push(JSON.parse(String(init.body)))
      return Response.json(
        {
          error: {
            code: 'VALIDATION_FAILED',
            message: '失效',
            details: {
              fields: [{ field: 'bindings.one.deliveryProjectId', message: '需重选本次工程' }],
            },
          },
        },
        { status: 422 },
      )
    }
    if (!url.pathname.endsWith('/delivery/projects') || init.method !== 'GET')
      throw new Error('unexpected request')
    calls.push(url)
    return respond(url, init)
  })
  const router = createMemoryRouter(
    [{ path: '/console/env/:env/apps/workflows', element: <WorkflowsPage /> }],
    { initialEntries: ['/console/env/main/apps/workflows'] },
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
  fireEvent.click(await screen.findByText('启动运行'))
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

it.each(['actor', 'role', 'execute', 'membership', 'env'])(
  '选工程时切换 %s 不沿用旧选择',
  async (kind) => {
    let resolve!: (v: Response) => void
    const pending = new Promise<Response>((done) => {
      resolve = done
    })
    let active: AbortSignal | null | undefined
    const { client, router } = mount((_, init) => {
      active = init.signal
      return pending
    })
    const form = await open()
    fireEvent.mouseDown(await form.findByRole('combobox', { name: '交付工程' }))
    await waitFor(() => expect(!!active).toBe(true))
    await act(async () => {
      if (kind === 'actor') client.setQueryData(authKeys.me, { user: { id: 'other' } })
      if (kind === 'role') client.setQueryData(authKeys.navigation(env), auth(env, perms.slice(1)))
      if (kind === 'execute')
        client.setQueryData(authKeys.navigation(env), auth(env, perms.slice(0, 2)))
      if (kind === 'membership') client.setQueryData(envKeys.list, [{ id: 'other' }])
      if (kind === 'env') await router.navigate('/console/env/lab/apps/workflows')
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
it('缺读取权限不取工程也不能提交', async () => {
  mount(() => reply([]), perms.slice(1))
  const form = await open()
  await form.findByText(/需要当前环境的交付工程读取权限/)
  expect(form.getByRole('button', { name: '启动运行' }).hasAttribute('disabled')).toBe(true)
  expect(calls).toEqual([])
  expect(writes).toEqual([])
})
it('修改编排不需要读取交付工程，模板中没有工程编号', async () => {
  mount(() => reply([]), ['flow.workflow:read', 'flow.workflow:write'])
  fireEvent.click(await screen.findByText('新建修订'))
  const dialog = within(await screen.findByRole('dialog'))
  await dialog.findByText(/启动时选择交付工程/)
  expect(dialog.queryByRole('combobox', { name: '交付工程' })).toBeNull()
  fireEvent.click(dialog.getByText('保存'))
  await waitFor(() =>
    expect(writes).toEqual([{ id: template.id, expectedRevision: 2, spec: template.spec }]),
  )
  expect(calls).toEqual([])
})
it('按实际选择区分同名工程，启动错误回到原字段并保留选择', async () => {
  mount(() =>
    reply([{ ...project, id: 'p-12' }, project, { ...project, id: 'old', status: 'abandoned' }]),
  )
  const form = await open()
  const input = await form.findByRole('combobox', { name: '交付工程' })
  const submit = form.getByRole('button', { name: '启动运行' })
  expect(submit.hasAttribute('disabled')).toBe(true)
  fireEvent.mouseDown(input)
  await screen.findByText(/已放弃的工程无法验收/)
  fireEvent.click(await screen.findByText(/同名工程.*待验收.*p-1$/))
  await waitFor(() => expect(submit.hasAttribute('disabled')).toBe(false))
  fireEvent.click(submit)
  await form.findByText('需重选本次工程')
  expect(form.getByText(/同名工程.*p-1$/)).toBeTruthy()
  expect(writes).toEqual([
    { template: template.id, revision: 2, bindings: { one: { deliveryProjectId: project.id } } },
  ])
  expect(calls).toHaveLength(1)
})

it.each(
  [[{ ...project, envId: 'other' }], [project, project], [{ ...project, id: '' }], [null]].map(
    (items) => ({ items }),
  ),
)('非法或错环境候选不进入结果 %#', async ({ items }) => {
  vi.stubGlobal('fetch', () => reply(items))
  await expect(page(env, '', '', signal, () => true)).rejects.toThrow()
})
it('按搜索词和游标加载候选，重复游标不可用', async () => {
  const read = vi.fn(() => reply([project], 'same'))
  vi.stubGlobal('fetch', read)
  await expect(page(env, ' erp ', 'next', signal, () => true)).resolves.toEqual({
    items: [project],
    nextCursor: 'same',
  })
  await expect(page(env, ' erp ', 'same', signal, () => true)).rejects.toThrow()
  expect(read.mock.calls[0]).toEqual([expect.stringContaining('q=erp'), expect.anything()])
})
it('按原步骤键及类型比对修订，错号和缺行均拒绝', () => {
  expect(sameSteps(template.spec.steps, [step])).toBe(true)
  expect(sameSteps(template.spec.steps, [{ ...step, key: 'other' }])).toBe(false)
  expect(sameSteps(template.spec.steps, [{ ...step, kind: 'checkpoint' }])).toBe(false)
  expect(sameSteps(template.spec.steps, [])).toBe(false)
})

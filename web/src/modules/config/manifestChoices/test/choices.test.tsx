import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { MemoryRouter } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import type { K8sManifestRevision } from '../../api'
import { readServices, useCreateScope } from '../../manifestCatalog'
import M from '../../manifestMessages.json'
import { ManifestPreviewPane } from '../../sections/ManifestPreview'
import { verifySnapshot } from '../preview'

const env = 'lab'
const service = 'web'
const grants = [
  'config.file:read',
  'delivery.project:read',
  'delivery.param:read',
  'config.file:write',
  'env.settings:read',
]
const nav = (permissions = grants) => ({ environmentId: env, permissions })
const active = {
  id: 'v1',
  version: '1.0',
  name: 'sample',
  scope: 'env_local',
  product: 'p',
  envId: env,
}
const detail = { ...active, services: [{ name: service, deployMode: 'container' }] }
const choice = { value: active.id, label: 'p · 1.0 · sample' }
const target = { env, service, revisionId: 'one' }
const selected = { ref: 'ref+ / 221', name: 'demo', product: 'p' }
const source = {
  product: 'p',
  name: 'demo',
  paramSnapshotId: 'ref-221',
  projectId: 'demo',
  envId: env,
}
const rev: K8sManifestRevision = {
  id: 'one',
  revision: 1,
  serviceName: service,
  envId: env,
  status: 'active',
  sourceKind: 'manual',
  contentSha256: '',
  content: '',
  createdAt: '',
}
const root = '/api/v1/environments/lab/k8s/manifests/web/preview'
const result = {
  objects: [],
  warnings: [],
  effectiveSpec: {},
  renderDigest: 'c'.repeat(64),
  redactedContent: '',
}
const options = { signal: new AbortController().signal, current: () => true }
const calls: URL[] = []
const respond = (data: unknown) => Promise.resolve(Response.json(data))
const incoming = () => {
  let finish!: (value: Response) => void
  const promise = new Promise<Response>((resolve) => {
    finish = resolve
  })
  return { promise, finish }
}
type Handler = (url: URL, init: RequestInit) => Promise<Response> | undefined
function mount(reply?: Handler, permissions = grants) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(authKeys.navigation(env), nav(permissions))
  client.setQueryData(authKeys.me, { user: { id: 'actor' } })
  client.setQueryData(envKeys.list, [{ id: env, appId: 'app' }])
  vi.stubGlobal(
    'fetch',
    vi.fn((path: string, init: RequestInit) => {
      const u = new URL(path, 'http://localhost')
      calls.push(u)
      const answer = reply?.(u, init)
      if (answer) return answer
      if (u.pathname === root + '/versions') return respond({ items: [active] })
      if (u.pathname === root + '/snapshots') return respond({ items: [source] })
      if (u.pathname === '/api/v1/system/product-versions/v1') return respond(detail)
      if (u.pathname === root) return respond(result)
      throw new Error('unexpected read')
    }),
  )
  function Scope() {
    const access = useCreateScope(env)
    return access.key ? <span>可创建</span> : null
  }
  render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <TestShell>
          <Scope />
          <ManifestPreviewPane
            env={env}
            revision={rev}
            revisions={[rev]}
            namespace="default"
            onSelect={() => undefined}
            failedTest={false}
          />
        </TestShell>
      </QueryClientProvider>
    </MemoryRouter>,
  )
  return client
}

beforeEach(() => {
  calls.length = 0
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})
const button = () => screen.getByRole<HTMLButtonElement>('button', { name: '预览' })

it.each(['config.file:read', 'delivery.project:read', 'delivery.param:read'])(
  '缺 %s 不读预览候选',
  (permission) => {
    mount(
      undefined,
      grants.filter((p) => p !== permission),
    )
    expect(screen.queryByRole('button', { name: '预览' })).toBeNull()
    expect(calls).toEqual([])
    if (permission !== 'delivery.param:read') expect(screen.queryByText('可创建')).toBeNull()
  },
)
it('缺配置写权仍可单独预览，缺参数读权仍可创建', async () => {
  const client = mount(
    undefined,
    grants.filter((p) => p !== 'config.file:write'),
  )
  await waitFor(() => expect(button().disabled).toBe(false))
  expect(screen.queryByText('可创建')).toBeNull()
  act(() => {
    client.setQueryData(
      authKeys.navigation(env),
      nav(grants.filter((p) => p !== 'delivery.param:read')),
    )
  })
  await screen.findByText('可创建')
  expect(screen.queryByRole('button', { name: '预览' })).toBeNull()
})

it.each(['read', 'app', 'user'])('复核版本期间变化 %s 时中止，迟回不得触发预览', async (mode) => {
  const delayed = incoming()
  let signal: AbortSignal | null | undefined
  const client = mount((u, init) => {
    if (u.pathname.endsWith('/v1')) {
      signal = init.signal
      return delayed.promise
    }
  })
  await waitFor(() => expect(button().disabled).toBe(false))
  fireEvent.click(button())
  await waitFor(() => expect(signal).toBeTruthy())
  act(() => {
    if (mode === 'read') client.setQueryData(authKeys.navigation(env), nav([]))
    if (mode === 'app') client.setQueryData(envKeys.list, [{ id: env, appId: 'new' }])
    if (mode === 'user') client.setQueryData(authKeys.me, { user: { id: 'other' } })
  })
  await waitFor(() => expect(signal?.aborted).toBe(true))
  await act(async () => {
    delayed.finish(Response.json(detail))
    await delayed.promise
  })
  expect(calls.some((u) => u.pathname === root)).toBe(false)
})

it('预览响应到达前撤权并恢复不会显示旧结果', async () => {
  const late = incoming()
  const client = mount((u) => (u.pathname === root ? late.promise : undefined))
  await waitFor(() => expect(button().disabled).toBe(false))
  fireEvent.click(button())
  await waitFor(() => expect(calls.at(-1)?.pathname).toBe(root))
  act(() => {
    client.setQueryData(authKeys.navigation(env), nav([]))
  })
  await waitFor(() => expect(screen.queryByText('可创建')).toBeNull())
  act(() => {
    client.setQueryData(authKeys.navigation(env), nav())
  })
  await act(async () => {
    late.finish(Response.json(result))
    await late.promise
  })
  await waitFor(() => expect(button().disabled).toBe(false))
  expect(screen.queryByText('渲染摘要')).toBeNull()
  expect(calls.filter((u) => u.pathname === root)).toHaveLength(1)
})

it.each([
  { id: 'other' },
  { envId: 'elsewhere' },
  { status: 'draft' },
  { product: 'new' },
  { version: '9' },
  { scope: 'platform', envId: 'lab' },
  { services: {} },
])('新建版本详情不一致 %#', async (patch) => {
  vi.stubGlobal('fetch', () => respond({ ...detail, ...patch }))
  await expect(readServices(env, choice, options.signal)).rejects.toThrow(M.changed)
})
it('只使用本版容器服务名，重名去重，过滤非容器和无效路径', async () => {
  const app = detail.services[0]
  vi.stubGlobal('fetch', () =>
    respond({
      ...detail,
      services: [
        app,
        app,
        { name: 'job', deployMode: 'template' },
        { ...app, name: '..' },
        { ...app, name: 'a/b' },
      ],
    }),
  )
  await expect(readServices(env, choice, options.signal)).resolves.toEqual(['web'])
})
it('current 不读工程，快照检索按原编号查到后页', async () => {
  const token = 'cursor + /'
  const read = vi.fn((url: string) => {
    const q = new URL(url, 'http://localhost').searchParams
    expect(q.get('q')).toBe('ref-221')
    expect(q.get('revisionId')).toBe('one')
    expect(q.get('versionId')).toBe(active.id)
    if (!q.has('cursor'))
      return respond({ items: [{ ...source, paramSnapshotId: 'more-ref-221' }], nextCursor: token })
    expect(q.get('cursor')).toBe(token)
    return respond({ items: [source] })
  })
  vi.stubGlobal('fetch', read)
  await verifySnapshot(target, active, { ...selected, ref: 'current' }, options)
  expect(read).not.toHaveBeenCalled()
  await verifySnapshot(target, active, { ...selected, ref: 'ref-221' }, options)
  expect(read).toHaveBeenCalledTimes(2)
})
it('失效快照或游标循环拒绝，不能静默改用当前参数', async () => {
  const read = vi.fn(() => respond({ items: [source], nextCursor: 'same' }))
  vi.stubGlobal('fetch', read)
  await expect(verifySnapshot(target, active, selected, options)).rejects.toThrow(M.snapshot)
  expect(read).toHaveBeenCalledTimes(2)
})

import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { MemoryRouter, useLocation } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys, loginUrl } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { msg } from '@/i18n'
import { appsKeys } from '../../../api'
import { StepFields } from '../../../sections/StepFields'
import M from '../../../stepMessages.json'
import { catalog, snapshots } from '@/domain/ManifestCandidates/catalog'
import { output } from '@/domain/ManifestCandidates/result'
import L from '@/domain/ManifestCandidates/messages.json'
import { findOption } from '@/testing/select'

const access = [
  'deploy.template:read',
  'config.file:read',
  'delivery.project:read',
  'delivery.param:read',
]
const nav = (permissions = access) => ({ environmentId: 'lab', permissions })
const url = '/console/env/lab/apps/templates/t/edit?tab=steps'
const env = '/api/v1/environments/lab'
const target = { env: 'lab', service: '服务 + 甲', revisionId: 'r-id' }
const root = env + '/k8s/manifests/' + encodeURIComponent(target.service)
const project = {
  projectId: 'p1',
  envId: 'lab',
  product: 'demo',
  name: '测试工程',
  paramSnapshotId: 'snap',
}
const v1 = { id: 'v1', product: 'demo', version: '1', scope: 'env_local', envId: 'lab' }
const v2 = { id: 'v2', product: 'demo', version: '2', scope: 'platform' }
const wrong = { id: 'else', product: 'other', version: '3', scope: 'platform' }
const revision = {
  envId: 'lab',
  id: target.revisionId,
  serviceName: target.service,
  sourceVersionId: v1.id,
  revision: 15,
  status: 'superseded',
}
const original = {
  serviceName: target.service,
  manifestRevisionId: target.revisionId,
  namespace: 'demo',
  replicas: 8,
  registryHost: 'example.invalid',
  spec: {},
  rolloutTimeoutSeconds: 180,
}
const controls = ['serviceName', 'manifestRevisionId'].map((key) => ({
  key,
  type: 'string',
  required: true,
}))
const marker = 'private-marker'
const result = {
  objects: [
    { kind: 'Deployment', name: 'sample', namespace: 'demo', replicas: 0, images: ['web:1'] },
    { kind: 'Service', name: 'api', namespace: 'demo', images: [] },
  ],
  renderDigest: 'a'.repeat(64),
  warnings: [
    { code: 'IMAGE_ARTIFACT_UNMATCHED', message: marker },
    { code: 'UNKNOWN', message: marker },
  ],
}
const list = (...items: object[]) => Response.json({ items })
const fail = (status: number, details: object = {}) =>
  Response.json({ error: { message: marker, details } }, { status })
const preview = root + '/preview'
type Reply = (path: string) => Response | Promise<Response> | undefined
function Location() {
  const location = useLocation()
  return <output>{location.pathname + location.search}</output>
}

function mount(
  reply: Reply = () => undefined,
  permissions = access,
  config: object = original,
  available = true,
) {
  const client = new QueryClient({
    defaultOptions: { queries: { staleTime: Infinity, retry: false } },
  })
  client.setQueryData(authKeys.navigation('lab'), nav(permissions))
  client.setQueryData(authKeys.me, { user: { id: 'u', subjectType: 'user' } })
  client.setQueryData(envKeys.list, [{ id: 'lab', appId: 'app' }])
  client.setQueryData(appsKeys.stepTypes('lab'), {
    items: [{ type: 'containerDeploy', available, inputFields: controls }],
  })
  const calls: string[] = []
  const posts: { url: string; body: object; signal: AbortSignal }[] = []
  vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
    const { pathname: path } = new URL(url, 'http://local')
    calls.push(init.method + ' ' + url)
    if (init.method === 'POST')
      posts.push({ url, body: JSON.parse(String(init.body)), signal: init.signal! })
    const custom = reply(path)
    if (custom) return custom
    if (path === root + '/revisions') return list({ ...revision, content: marker })
    if (path === preview + '/versions')
      return list({ ...v1, name: '' }, { ...v2, name: '', envId: '' })
    if (path === preview + '/snapshots')
      return list(
        project,
        { ...project, envId: 'b', paramSnapshotId: 'other-env' },
        { ...project, product: 'other', paramSnapshotId: 'other-product' },
      )
    if (path.startsWith('/api/v1/system/product-versions/')) {
      const version = path.endsWith('/v1') ? v1 : v2
      return Response.json({
        ...version,
        services: [{ name: target.service, deployMode: 'container' }],
      })
    }
    if (path === preview)
      return Response.json({
        ...result,
        redactedContent: marker,
        effectiveSpec: { hidden: marker },
      })
    return fail(404)
  })
  const update = vi.fn()
  const view = (cfg: object) => (
    <MemoryRouter initialEntries={[url]}>
      <TestShell>
        <QueryClientProvider client={client}>
          <Location />
          <StepFields
            step={{ key: 's', name: '容器部署', type: 'containerDeploy', config: { ...cfg } }}
            env="lab"
            readOnly={!permissions.includes('deploy.template:write')}
            params={[]}
            config={{ ...cfg }}
            issues={[]}
            fields={controls}
            update={update}
          />
        </QueryClientProvider>
      </TestShell>
    </MemoryRouter>
  )
  const { rerender } = render(view(config))
  return { calls, posts, client, update, change: (cfg: object) => rerender(view(cfg)) }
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

const click = async (name: string) => fireEvent.click(await screen.findByRole('button', { name }))
const open = () => click(L.open)
const close = () =>
  fireEvent.click(screen.getAllByRole('button', { name: msg.common.close }).at(-1)!)
const choose = async (field: string, value: string) => {
  const input = await screen.findByRole<HTMLInputElement>('combobox', { name: field })
  await waitFor(() => expect(input.disabled).toBe(false))
  fireEvent.mouseDown(input)
  fireEvent.click(await findOption(value))
}
const selectVersion = (v: typeof v1 | typeof v2 = v1) =>
  choose(M.kitVersion, v.product + ' · ' + v.version)
const snapshot = L.snapshot + ' · ' + project.name + ' · snap'
const start = () => click(L.render)
const ready = async (source = L.current) => {
  await open()
  await selectVersion()
  await choose(L.source, source)
}
const ns = (value: string) =>
  fireEvent.change(screen.getByLabelText(M.namespace), { target: { value } })

it('显式读取，当前参数仅预览四项，保留零副本且响应不进缓存或草稿', async () => {
  const { calls, posts, client, update } = mount()
  expect(calls).toEqual([])
  await ready()
  expect(posts).toEqual([])
  await start()
  await screen.findByText(result.renderDigest)
  expect(posts).toHaveLength(1)
  expect(posts[0].url).toBe(preview)
  expect(posts[0].body).toEqual({
    revisionId: 'r-id',
    versionId: 'v1',
    paramsRef: 'current',
    namespace: 'demo',
  })
  expect(within(screen.getByRole('table')).getByText('0')).toBeTruthy()
  expect(screen.getByText(L.notice)).toBeTruthy()
  expect(screen.getByText(L.unmatched)).toBeTruthy()
  expect(document.body.innerHTML).not.toContain(marker)
  const cache = JSON.stringify(
    client
      .getQueryCache()
      .getAll()
      .map((q) => q.state.data),
  )
  expect(cache).not.toContain(result.renderDigest)
  expect(cache).not.toContain(marker)
  close()
  expect(screen.queryByText(result.renderDigest)).toBeNull()
  expect(update).not.toHaveBeenCalled()
})

it('快照必须明确选择，切版本后清空来源，清空命名空间省略可选字段', async () => {
  const { posts } = mount()
  await ready(snapshot)
  ns('')
  await start()
  await screen.findByText(result.renderDigest)
  expect(posts[0].body).toEqual({ revisionId: 'r-id', versionId: 'v1', paramsRef: 'snap' })
  await selectVersion(v2)
  expect(screen.queryByText(result.renderDigest)).toBeNull()
  await start()
  expect(posts).toHaveLength(1)
  await choose(L.source, L.current)
  await start()
  await screen.findByText(result.renderDigest)
  expect(posts[1].body).toEqual({ revisionId: 'r-id', versionId: 'v2', paramsRef: 'current' })
})

it.each(access)('缺少 %s 不取任何预览数据', (missing) => {
  const { calls } = mount(
    undefined,
    access.filter((p) => p !== missing),
  )
  expect(screen.queryByRole('button', { name: L.open })).toBeNull()
  expect(calls).toEqual([])
})

it.each([
  { ...original, envId: 'else' },
  { ...original, serviceName: '../x' },
  { ...original, manifestRevisionId: '' },
])('错环境、路径或空修订不开放入口 %#', (config) => {
  const { calls } = mount(undefined, access, config)
  expect(screen.queryByText(L.open)).toBeNull()
  expect(calls).toEqual([])
})
it('步骤不可用不开放入口', () => {
  const { calls } = mount(undefined, access, original, false)
  expect(screen.queryByText(L.open)).toBeNull()
  expect(calls).toEqual([])
})

it.each([
  { envId: 'else' },
  { serviceName: 'else' },
  { id: '15' },
  { status: 'pending' },
  { status: 'ignored' },
])('已保存修订归属、编号或状态不符，停止读取 %#', async (patch) => {
  const { calls } = mount((path) =>
    path === root + '/revisions' ? list({ ...revision, ...patch }) : undefined,
  )
  await open()
  await screen.findByText(L.revision)
  expect(calls).toEqual(['GET ' + root + '/revisions'])
})

it('来源版本缺失时不放开其他产品', async () => {
  const { posts } = mount((path) => (path === preview + '/versions' ? fail(404) : undefined))
  await open()
  await screen.findByText(L.product)
  expect(posts).toEqual([])
})

it('只接受本环境就绪版本或平台版本，同产品和同环境快照可见', () => {
  expect(
    catalog(
      rows(
        v1,
        v2,
        wrong,
        { ...v1, id: 'bad', envId: 'other' },
        { ...v1, id: 'draft', status: 'draft' },
      ),
      'lab',
      v1.id,
    ).map((v) => v.id),
  ).toEqual(['v1', 'v2'])
  expect(
    snapshots(rows(project, { ...project, envId: 'other', paramSnapshotId: 'foreign' }), 'lab'),
  ).toEqual([{ product: 'demo', name: '测试工程', ref: 'snap' }])
})
function rows(...items: object[]) {
  return { items }
}

it.each([
  { id: 'else' },
  { envId: 'else' },
  { product: 'other' },
  { version: '2' },
  { status: 'pending' },
  { services: [{ name: target.service, deployMode: 'host' }] },
  { services: [{ name: 'else', deployMode: 'container' }] },
])('版本详情不符阻止预览 %#', async (patch) => {
  const { posts } = mount((path) =>
    path.endsWith('/product-versions/v1')
      ? Response.json({
          ...v1,
          services: [{ name: target.service, deployMode: 'container' }],
          ...patch,
        })
      : undefined,
  )
  await open()
  await selectVersion()
  await screen.findByText(L.version)
  await start()
  expect(posts).toEqual([])
})

it('仅有错属快照不默认采用当前参数，必须显式选用', async () => {
  const { posts } = mount((path) =>
    path === preview + '/snapshots'
      ? list({ ...project, envId: 'b' }, { ...project, product: 'other' })
      : undefined,
  )
  await open()
  await selectVersion()
  await screen.findByText(L.noSnapshot)
  await start()
  expect(posts).toEqual([])
  await choose(L.source, L.current)
  await start()
  await screen.findByText(result.renderDigest)
})

it('失效快照不换源，缺项和命名空间分别定位，屏蔽原错误', async () => {
  const { posts } = mount((path) =>
    path === preview
      ? fail(422, {
          fields: [
            { field: 'paramsRef', message: marker },
            { field: 'namespace', message: marker },
          ],
          missingParameters: [
            { name: 'APP_PORT', line: 3, column: 4 },
            { name: 'APP_PORT', line: 5, column: 6 },
            { name: '_PORT', line: 6, column: 7 },
            { name: marker, line: 7, column: 8 },
          ],
        })
      : undefined,
  )
  await ready(snapshot)
  await start()
  await screen.findByText(L.missing)
  expect(screen.getAllByText(/APP_PORT/)).toHaveLength(2)
  expect(screen.getByText(/^_PORT.*6, 7/)).toBeTruthy()
  expect(screen.getByText(L.namespace)).toBeTruthy()
  expect(document.body.innerHTML).not.toContain(marker)
  expect(posts).toHaveLength(1)
  expect(posts[0].body).toMatchObject({ paramsRef: 'snap' })
})

it.each([
  [403, L.denied],
  [404, L.unavailable],
  [500, L.failed],
  [422, L.cluster],
] as const)('预览 %i 清除上次成功与原始错误', async (status, message) => {
  const { posts } = mount((path) =>
    path === preview && posts.length > 1 ? fail(status, { field: 'cluster' }) : undefined,
  )
  await ready()
  await start()
  await screen.findByText(result.renderDigest)
  await start()
  await screen.findByText(message)
  expect(screen.queryByText(result.renderDigest)).toBeNull()
  expect(document.body.innerHTML).not.toContain(marker)
  expect(posts).toHaveLength(2)
})

it.each([
  { renderDigest: 'invalid' },
  { envId: 'b' },
  { revisionId: 'other' },
  { objects: null },
  { warnings: null },
  { objects: [{ ...result.objects[0], images: ['https://example.invalid/path'] }] },
  { objects: [{ ...result.objects[0], replicas: -1 }] },
])('异常摘要、归属或对象不渲染 %#', (patch) => {
  expect(() => output({ ...result, ...patch }, target, v1)).toThrow(L.invalid)
})

it.each(['命名空间', '来源', '版本', '修订', '撤权', '主体', '应用', '关闭'])(
  '%s 改变后丢弃旧响应',
  async (kind) => {
    let release!: (res: Response) => void
    const pending = new Promise<Response>((resolve) => {
      release = resolve
    })
    const { posts, client, update, change } = mount((path) =>
      path === preview ? pending : undefined,
    )
    await ready()
    await start()
    if (kind === '命名空间') ns('other')
    if (kind === '来源') await choose(L.source, snapshot)
    if (kind === '版本') await selectVersion(v2)
    if (kind === '修订') change({ ...original, manifestRevisionId: 'other' })
    if (kind === '撤权')
      act(() => {
        client.setQueryData(authKeys.navigation('lab'), nav(access.slice(0, -1)))
      })
    if (kind === '主体')
      act(() => {
        client.setQueryData(authKeys.me, { user: { id: 'other' } })
      })
    if (kind === '应用')
      act(() => {
        client.setQueryData(envKeys.list, [{ id: 'lab', appId: 'other' }])
      })
    if (kind === '关闭') close()
    await waitFor(() => expect(posts[0].signal.aborted).toBe(true))
    await act(async () => release(Response.json(result)))
    expect(screen.queryByText(result.renderDigest)).toBeNull()
    expect(update).not.toHaveBeenCalled()
    expect(posts).toHaveLength(1)
  },
)

it('当前 401 保留原地址，关闭后的迟回 401 不跳转', async () => {
  let release!: (res: Response) => void
  const pending = new Promise<Response>((resolve) => {
    release = resolve
  })
  const { posts } = mount((path) =>
    path === preview ? (posts.length === 1 ? pending : fail(401)) : undefined,
  )
  await ready()
  await start()
  close()
  await act(async () => release(fail(401)))
  expect(screen.getByText(url)).toBeTruthy()
  await ready()
  await start()
  await screen.findByText(loginUrl(url))
})

it('切换命名空间移除结果，无效值不请求', async () => {
  const { posts } = mount()
  await ready()
  await start()
  await screen.findByText(result.renderDigest)
  ns('BAD VALUE')
  await screen.findByText(L.namespace)
  expect(screen.queryByText(result.renderDigest)).toBeNull()
  await start()
  expect(posts).toHaveLength(1)
})

it('已选快照失效后保留提示，未自动换为当前参数', async () => {
  const { posts } = mount((path) =>
    path === preview ? fail(422, { field: 'paramsRef' }) : undefined,
  )
  await ready(snapshot)
  await start()
  await screen.findByText(L.parameters)
  expect(posts).toHaveLength(1)
  expect(posts[0].body).toMatchObject({ paramsRef: 'snap' })
  expect(
    screen.getByRole('combobox', { name: L.source }).closest('[title]')?.getAttribute('title'),
  ).toBe(snapshot)
})

it('预览后撤销权限清除结果，重新授权不恢复旧预览', async () => {
  const { client, calls, posts } = mount()
  await ready()
  await start()
  await screen.findByText(result.renderDigest)
  const n = calls.length
  act(() => {
    client.setQueryData(authKeys.navigation('lab'), nav(access.slice(0, -1)))
  })
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  act(() => {
    client.setQueryData(authKeys.navigation('lab'), nav())
  })
  await screen.findByRole('button', { name: L.open })
  expect(calls).toHaveLength(n)
  expect(posts).toHaveLength(1)
  expect(screen.queryByText(result.renderDigest)).toBeNull()
})

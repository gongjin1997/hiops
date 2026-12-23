import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { MemoryRouter } from '@/lib/router'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { manifestClusterState } from '@/lib/env/manifestCluster'
import { containerServices, visibleVersions } from '../manifestCatalog'
import type { K8sManifestRevision } from '../api'
import { ManifestPreviewPane } from '../sections/ManifestPreview'

const local = { id: 'v1', product: 'test', version: '1.2', scope: 'env_local', envId: 'lab' }
const platform = { ...local, id: 'v2', scope: 'platform', envId: '' }
const service = { name: 'web + 批次', deployMode: 'container' }
const detail = { ...local, services: [service, service, { name: 'job', deployMode: 'template' }] }
const revision: K8sManifestRevision = {
  id: 'r',
  status: 'active',
  serviceName: service.name,
  envId: 'lab',
  revision: 2,
  sourceKind: 'manual',
  content: 'unrendered',
  contentSha256: '',
  createdAt: '',
}
const path =
  '/api/v1/environments/lab/k8s/manifests/' + encodeURIComponent(service.name) + '/preview'
const answer = {
  objects: [
    {
      kind: 'Deployment',
      name: 'app',
      namespace: 'test',
      replicas: 0,
      images: ['init:1', 'web:2'],
    },
    { kind: 'Service', name: 'svc', namespace: 'test', images: [] },
  ],
  warnings: [
    { code: 'IMAGE_ARTIFACT_UNMATCHED', objectIndex: 0, imageIndex: 1, message: '核对镜像' },
  ],
  renderDigest: 'a'.repeat(64),
  effectiveSpec: { memory: '32Mi' },
  redactedContent: '已脱敏',
}
const cluster = {
  scope: 'lab',
  kind: 'k8s_cluster',
  source: 'environment',
  status: 'test_failed',
  enabled: true,
  configured: true,
}

describe('集群和服务候选', () => {
  it('环境相符且已登记时，即使测试失败也允许预览', () => {
    expect(manifestClusterState('lab', cluster)).toBe('ready')
    expect(manifestClusterState('lab', { ...cluster, enabled: false, configured: false })).toBe(
      'disabled',
    )
    expect(manifestClusterState('lab', { ...cluster, source: 'unconfigured' })).toBe('missing')
  })
  it('不沿用旧环境、其他集成或平台默认值', () => {
    expect(manifestClusterState('prod', cluster)).toBe('unknown')
    expect(manifestClusterState('lab', { ...cluster, kind: 'oci_registry' })).toBe('unknown')
    expect(manifestClusterState('lab', { ...cluster, source: 'platform' })).toBe('unknown')
    expect(manifestClusterState('lab')).toBe('unknown')
  })
  it('只在可见版本内匹配提议来源的产品', () => {
    const other = { ...platform, id: 'third', product: 'another' }
    const foreign = { ...local, id: 'fourth', envId: 'elsewhere' }
    expect(visibleVersions('lab', [local, platform, other, foreign], local.id)).toEqual([
      local,
      platform,
    ])
    expect(visibleVersions('lab', [local, platform, other, foreign])).toEqual([
      local,
      platform,
      other,
    ])
  })
  it('只允许选定版本里的容器服务，去重并排除过期详情', () => {
    expect(containerServices('lab', local, detail)).toEqual([service.name])
    expect(containerServices('lab', platform, detail)).toEqual([])
    expect(containerServices('lab', local, { ...detail, status: 'importing' })).toEqual([])
    expect(containerServices('lab', local, { ...detail, envId: 'alt' })).toEqual([])
    expect(containerServices('lab', local, { ...detail, product: 'other' })).toEqual([])
  })
})

const preview = vi.fn<(path: string, init: RequestInit) => Promise<Response>>()
function mount(selected = revision) {
  const client = new QueryClient({
    defaultOptions: { queries: { staleTime: Infinity, retry: false } },
  })
  client.setQueryData(authKeys.me, { user: { id: 'reader' } })
  client.setQueryData(envKeys.list, [{ id: 'lab', appId: 'app' }])
  client.setQueryData(authKeys.navigation('lab'), {
    environmentId: 'lab',
    permissions: ['delivery.project:read', 'delivery.param:read', 'config.file:read'],
  })
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <ManifestPreviewPane
            env="lab"
            revisions={[selected]}
            revision={selected}
            onSelect={() => {}}
            failedTest={false}
            namespace="test"
          />
        </MemoryRouter>
      </QueryClientProvider>
    </TestShell>,
  )
  return client
}

async function run() {
  const button = screen.getByRole('button', { name: '预览' }) as HTMLButtonElement
  await waitFor(() => expect(button.disabled).toBe(false))
  const count = preview.mock.calls.length
  fireEvent.click(button)
  await waitFor(() => expect(preview.mock.calls.length).toBe(count + 1))
}
const change = (value: string) =>
  fireEvent.change(screen.getByLabelText('命名空间'), { target: { value } })
beforeEach(() => {
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
  vi.stubGlobal('fetch', (uri: string, init: RequestInit) => {
    const u = new URL(uri, 'http://localhost')
    if (u.pathname === path + '/versions') return Response.json({ items: [{ ...local, name: '' }] })
    if (u.pathname === path + '/snapshots') return Response.json({ items: [] })
    if (u.pathname === '/api/v1/system/product-versions/v1') return Response.json(detail)
    return preview(uri, init)
  })
  preview.mockReset()
})
afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

describe('已存清单预览', () => {
  it('按路径段编码，不发正文，区分零副本与不适用，告警定位到第二个镜像', async () => {
    preview.mockResolvedValueOnce(Response.json(answer))
    const client = mount()
    expect(preview).not.toHaveBeenCalled()
    await run()
    await screen.findByText('渲染摘要')
    expect(preview).toHaveBeenCalledWith(
      path,
      expect.objectContaining({
        method: 'POST',
        body: JSON.stringify({ revisionId: 'r', versionId: 'v1', paramsRef: 'current' }),
      }),
    )
    expect(screen.getByText('0')).toBeTruthy()
    expect(screen.getAllByText('—')).toHaveLength(2)
    expect(screen.getByText('未匹配制品').parentElement?.parentElement?.textContent).toBe(
      'web:2未匹配制品',
    )
    expect(
      JSON.stringify(
        client
          .getQueryCache()
          .getAll()
          .map((q) => q.state.data),
      ),
    ).not.toContain(answer.renderDigest)
    expect(client.getMutationCache().getAll()).toHaveLength(0)
  })
  it('改动输入立即清除旧摘要，即使切回也不能恢复或被慢请求覆盖', async () => {
    let finish!: (value: Response) => void
    const delayed = new Promise<Response>((resolve) => {
      finish = resolve
    })
    preview.mockResolvedValueOnce(Response.json(answer)).mockReturnValueOnce(delayed)
    mount()
    await run()
    await screen.findByText('渲染摘要')
    change('manual')
    expect(screen.queryByText('渲染摘要')).toBeNull()
    await run()
    change('')
    change('manual')
    const init = preview.mock.calls[1]?.[1]
    expect(init?.signal?.aborted).toBe(true)
    await act(async () => {
      finish(Response.json(answer))
      await delayed
    })
    expect(screen.queryByText('渲染摘要')).toBeNull()
    expect(screen.queryByText('app')).toBeNull()
  })
  it('逐个标出同名缺参的原文行列', async () => {
    preview.mockResolvedValueOnce(
      Response.json(
        {
          error: {
            message: '缺参数',
            details: {
              fields: [{ field: 'paramsRef', message: '缺少变量' }],
              missingParameters: [
                { name: 'APP_PORT', line: 3, column: 2 },
                { name: 'APP_PORT', line: 3, column: 15 },
              ],
            },
          },
        },
        { status: 422 },
      ),
    )
    mount()
    await run()
    const alert = await screen.findByRole('alert')
    expect(alert.textContent).toContain('原文第 3 行，第 2 列')
    expect(alert.textContent).toContain('原文第 3 行，第 15 列')
    expect(screen.getAllByText('${APP_PORT}')).toHaveLength(2)
    expect(screen.queryByText('渲染摘要')).toBeNull()
  })
  it.each([403, 200])('不会在拒绝或无效摘要后保留上次结果（%i）', async (status) => {
    preview
      .mockResolvedValueOnce(Response.json(answer))
      .mockResolvedValueOnce(
        Response.json(
          status === 403
            ? { error: { message: '已失去权限' } }
            : { ...answer, renderDigest: 'bad' },
          { status },
        ),
      )
    mount()
    await run()
    await screen.findByText('渲染摘要')
    await run()
    await waitFor(() =>
      expect(
        screen.getByText(
          status === 403
            ? /缺少本环境的清单、交付工程或工程参数读取权限/
            : '预览结果缺少有效的渲染摘要，请重试。',
        ),
      ).toBeTruthy(),
    )
    expect(screen.queryByText('渲染摘要')).toBeNull()
    expect(screen.queryByText('app')).toBeNull()
  })
})

it.each(['pending', 'ignored'] as const)('不向预览接口提交未生效的修订 %s', async (status) => {
  mount({ ...revision, status })
  expect(await screen.findByText(/只能预览当前/)).toBeTruthy()
  expect(screen.queryByRole('button', { name: '预览' })).toBeNull()
  expect(preview).not.toHaveBeenCalled()
})

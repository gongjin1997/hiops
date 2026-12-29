import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { MemoryRouter, Route, Routes } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { ConfirmProvider } from '@/kit'
import { ServiceCatalogPage } from '../ServiceCatalogPage'

// 服务目录 › 现网实例 › 读集群规格（页面设计「服务目录」，P6-04）：容器实例按需从集群读运行规格，和台账对照；只读。
const version = {
  id: 'v1',
  product: 'erp',
  version: '1.0.0',
  services: [
    {
      name: 'gateway',
      app: 'gw',
      tier: 'M1',
      deployMode: 'container',
      defaultReplicas: 2,
      deployTimeoutSeconds: 600,
      checks: [],
    },
    {
      name: 'order',
      app: 'order',
      tier: 'M2',
      deployMode: 'host',
      defaultReplicas: 1,
      deployTimeoutSeconds: 600,
      checks: [],
    },
  ],
}
const ledger = {
  envId: 'lab',
  product: 'erp',
  version: '1.0.0',
  updatedAt: '2026-12-19T01:00:00Z',
  serviceName: 'gateway',
  targetKey: 'container:gateway',
  targetKind: 'container',
  runningReplicas: 2,
  runningSpec: {
    cpu: '500m',
    cpuLimit: '1',
    memory: '512Mi',
    memoryLimit: '1Gi',
    image: 'reg.local/gw:1.0.0',
  },
}
const hostRow = {
  ...ledger,
  serviceName: 'order',
  targetKey: 'host-1',
  targetKind: 'host',
  previousVersion: '0.9.0',
  templateRef: 'tpl-order',
  templateVersion: 'tpl-v2.3',
  artifactDigest: 'art-sha-1234567890abcdef',
  paramSnapshotDigest: 'param-sha-abcdef1234567890',
  lastExecutionId: 'run-host-123',
  lastCheckStatus: 'passed',
  lastCheckAt: '2026-12-20T07:05:00Z',
  runningSpec: undefined,
}
const live = {
  kind: 'Deployment',
  namespace: 'erp',
  name: 'gateway',
  generation: 3,
  readyReplicas: 2,
  desiredReplicas: 3,
  images: ['reg.local/gw:1.0.0', 'reg.local/agent:1.0'],
  runningSpec: {
    cpu: '500m',
    cpuLimit: '1',
    memory: '1Gi',
    memoryLimit: '2Gi',
    image: 'reg.local/gw:1.0.0',
  },
}
type Reply = () => Response
let reads: string[] = []
const inventories: string[] = []

function mount(opts: { cluster?: boolean; reply?: Reply } = {}) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  const perms = ['delivery.project:read', 'env.settings:read']
  client.setQueryData(authKeys.navigation('lab'), {
    environmentId: 'lab',
    permissions: perms,
    envPermissions: perms,
  })
  vi.stubGlobal('fetch', async (input: string) => {
    const url = new URL(input, 'http://localhost')
    const path = url.pathname.replace('/api/v1', '')
    if (path === '/environments/lab/integrations/k8s_cluster')
      return Response.json(
        opts.cluster === false
          ? {
              scope: 'lab',
              kind: 'k8s_cluster',
              source: 'unconfigured',
              enabled: false,
              configured: false,
              status: 'unconfigured',
            }
          : {
              scope: 'lab',
              kind: 'k8s_cluster',
              source: 'environment',
              enabled: true,
              configured: true,
              status: 'ok',
            },
      )
    if (path === '/environments/lab/product-versions')
      return Response.json({ items: [version], total: 1 })
    if (path === '/system/product-versions/v1') return Response.json(version)
    if (path === '/environments/lab/site/inventory') {
      inventories.push(url.search)
      return Response.json({ items: [ledger, hostRow] })
    }
    if (path.endsWith('/live-spec')) {
      reads.push(path.replace('/environments/lab', '') + url.search)
      return (opts.reply ?? (() => Response.json(live)))()
    }
    return Response.json({ items: [] })
  })
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <ConfirmProvider>
          <MemoryRouter initialEntries={['/console/env/lab/delivery/service-catalog']}>
            <Routes>
              <Route
                path="/console/env/:env/delivery/service-catalog"
                element={<ServiceCatalogPage />}
              />
            </Routes>
          </MemoryRouter>
        </ConfirmProvider>
      </QueryClientProvider>
    </TestShell>,
  )
}

async function openLive() {
  fireEvent.click(await screen.findByRole('tab', { name: /现网实例/ }))
  const row = (await screen.findByText('container:gateway')).closest('tr')!
  fireEvent.click(await within(row).findByRole('button', { name: '读集群规格' }))
  return within(await screen.findByRole('dialog'))
}

beforeEach(() => {
  inventories.length = 0
  reads = []
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

it('默认按服务名读 Deployment，副本和规格逐项与台账对照', async () => {
  mount()
  const dialog = await openLive()
  expect(dialog.getByText('集群里的运行规格 · gateway')).toBeTruthy()
  expect(dialog.getByLabelText<HTMLInputElement>('工作负载名称').value).toBe('gateway')
  fireEvent.click(dialog.getByRole('button', { name: '读取' }))
  expect(await dialog.findByText('就绪 2 / 期望 3')).toBeTruthy()
  expect(inventories).toEqual(['?product=erp'])
  expect(reads).toEqual(['/k8s/workloads/gateway/live-spec?kind=Deployment'])
  expect(dialog.getByText('Deployment/erp/gateway')).toBeTruthy()
  expect(dialog.getByText('reg.local/agent:1.0')).toBeTruthy()
  const verdict = (label: string) => {
    const cell = dialog.getByText(label, { selector: 'dt' }).parentElement!
    return within(cell).queryByText('与台账不同')
      ? 'differs'
      : within(cell).queryByText('与台账一致')
        ? 'same'
        : 'none'
  }
  expect(verdict('副本')).toBe('differs')
  expect(verdict('镜像')).toBe('same')
  expect(verdict('CPU 请求 / 上限')).toBe('same')
  expect(verdict('内存请求 / 上限')).toBe('differs')
  expect(dialog.getByText('台账：512Mi / 1Gi')).toBeTruthy()
})

it('换类型和命名空间再读；集群里没有时写明原因，字段不合规则时标在字段下面', async () => {
  let reply: Reply = () =>
    Response.json(
      { error: { code: 'NOT_FOUND', message: '集群中未找到工作负载 StatefulSet/data/gateway' } },
      { status: 404 },
    )
  mount({ reply: () => reply() })
  const dialog = await openLive()
  fireEvent.click(dialog.getByText('StatefulSet'))
  fireEvent.change(dialog.getByLabelText('命名空间'), { target: { value: ' data ' } })
  fireEvent.click(dialog.getByRole('button', { name: '读取' }))
  expect(await screen.findByText('集群中未找到工作负载 StatefulSet/data/gateway')).toBeTruthy()
  expect(reads).toEqual(['/k8s/workloads/gateway/live-spec?kind=StatefulSet&namespace=data'])

  reply = () =>
    Response.json(
      {
        error: {
          code: 'VALIDATION_FAILED',
          message: '请求字段校验失败',
          details: {
            fields: [
              {
                field: 'name',
                message: '工作负载名称只能用小写字母、数字、连字符和点，不超过 253 个字符',
              },
            ],
          },
        },
      },
      { status: 422 },
    )
  fireEvent.change(dialog.getByLabelText('工作负载名称'), { target: { value: 'Gate' } })
  fireEvent.click(dialog.getByRole('button', { name: '读取' }))
  expect(
    await dialog.findByText('工作负载名称只能用小写字母、数字、连字符和点，不超过 253 个字符'),
  ).toBeTruthy()
  expect(screen.queryByText('请求字段校验失败')).toBeNull()
  await waitFor(() => expect(reads).toHaveLength(2))
})

it('主机实例和没有登记集群的环境都没有这个操作', async () => {
  mount()
  fireEvent.click(await screen.findByRole('tab', { name: /现网实例/ }))
  await screen.findByText('container:gateway')
  fireEvent.click(screen.getAllByText('order')[0])
  const hostCell = (await screen.findByText('host-1')).closest('tr')!
  expect(within(hostCell).queryByRole('button', { name: '读集群规格' })).toBeNull()
  // 主机现网实例展示模板版本、最近执行记录链接和最近检查结果，且不凭空伪造未提供字段
  expect(within(hostCell).getByText('tpl-v2.3')).toBeTruthy()
  const execLink = within(hostCell).getByRole('link', { name: '执行记录' })
  expect(execLink.getAttribute('href')).toBe('/console/env/lab/ops/runs/run-host-123')
  expect(within(hostCell).getByText('通过')).toBeTruthy()
  cleanup()

  mount({ cluster: false })
  fireEvent.click(await screen.findByRole('tab', { name: /现网实例/ }))
  const row = (await screen.findByText('container:gateway')).closest('tr')!
  expect(within(row).queryByRole('button', { name: '读集群规格' })).toBeNull()
  expect(within(row).queryByRole('link', { name: '执行记录' })).toBeNull()
})

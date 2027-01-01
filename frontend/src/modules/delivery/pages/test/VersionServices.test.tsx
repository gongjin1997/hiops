import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { MemoryRouter, Route, Routes } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { ConfirmProvider } from '@/kit'
import { VersionDetailPage } from '../VersionDetailPage'

// 产品版本 › 现网实例 › 读集群规格（页面设计「产品版本」，P6-04）：容器实例按需从集群读运行规格，和已下发的规格对照，只读。
const version = {
  id: 'v1',
  manifestSha256: 'test',
  createdBy: 'a',
  createdAt: '2026-12-19T01:00:00Z',
  product: 'erp',
  version: '1.0.0',
  templates: { order: { name: '订单安装', version: '2.1', steps: ['准备目录', '启动应用'] } },
  services: [
    {
      name: 'gateway',
      app: 'gw',
      tier: 'M1',
      deployMode: 'container',
      defaultReplicas: 2,
      deployTimeoutSeconds: 600,
      checks: [
        {
          name: '启动就绪',
          kind: 'http',
          execution: 'platform',
          target: 'https://gateway/readiness',
          timeoutSeconds: 10,
        },
      ],
    },
    {
      name: 'order',
      app: 'order',
      tier: 'M2',
      deployMode: 'dual',
      templateRef: 'order-setup',
      containerManifest: 'order.yml',
      artifactRefs: ['order.jar'],
      defaultReplicas: 1,
      deployTimeoutSeconds: 600,
      checks: [
        {
          name: '订单进程',
          kind: 'process',
          execution: 'node',
          target: 'java',
          targetKind: 'host',
          timeoutSeconds: 15,
        },
        {
          name: '实例就绪',
          kind: 'workload',
          execution: 'platform',
          target: '',
          targetKind: 'container',
          timeoutSeconds: 10,
        },
        {
          name: '服务健康',
          kind: 'http',
          execution: 'platform',
          target: 'https://gateway/ready',
          expectedCode: 200,
          expectedContent: 'ready',
          retries: 2,
          intervalSeconds: 1,
          timeoutSeconds: 10,
        },
      ],
    },
  ],
}
const ledger = {
  envId: 'lab',
  product: 'erp',
  version: '1.0.0',
  updatedAt: '2026-12-19T01:00:00Z',
  serviceName: 'gateway',
  targetKey: 'container:erp/gateway',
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
  externalChanges: 2,
  project: { id: 'prj', name: '冬季交付', status: 'accepted', acceptedAt: '2026-12-18T01:00:00Z' },
  installation: {
    releaseId: 'patch',
    application: 'order',
    artifactName: '订单软件',
    artifactVersion: '2.1',
    artifactSha256: 'a'.repeat(64),
    configVersionId: 'pinned-17',
    configSha256: 'b'.repeat(64),
    installedAt: '2026-12-19T01:00:00Z',
  },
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
const report = {
  appliedRunId: 'run-c1',
  items: [
    {
      applied: {
        ...live,
        desiredReplicas: ledger.runningReplicas,
        runningSpec: ledger.runningSpec,
      },
      current: live,
      ready: false,
      failed: false,
    },
    {
      applied: { ...live, kind: 'StatefulSet', namespace: 'data', name: 'cache' },
      ready: false,
      failed: false,
    },
  ],
}
type Reply = () => Response
let reads: string[] = []
const inventories: string[] = []

function mount(
  opts: {
    tab?: string
    detail?: typeof version
    cluster?: boolean
    reply?: Reply
    canReview?: boolean
    config?: boolean
    scriptOnly?: boolean
    review?: (body: unknown) => void
  } = {},
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  const perms = [
    'delivery.project:read',
    'env.settings:read',
    'ops.record:read',
    'deploy.record:read',
  ]
  if (opts.config) perms.push('config.file:read')
  if (opts.canReview) perms.push('delivery.project:execute')
  client.setQueryData(authKeys.navigation('lab'), {
    environmentId: 'lab',
    permissions: perms,
    envPermissions: perms,
  })
  vi.stubGlobal('fetch', async (input: string, init?: RequestInit) => {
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
    if (path === '/system/product-versions/v1') return Response.json(opts.detail ?? version)
    if (path === '/environments/lab/site/inventory') {
      inventories.push(url.search)
      return Response.json({
        items: [ledger, opts.scriptOnly ? { ...hostRow, installation: undefined } : hostRow],
      })
    }
    if (path.endsWith('/inventory/changes')) {
      if (
        url.searchParams.get('serviceName') !== 'order' ||
        url.searchParams.get('targetKey') !== 'host-1'
      )
        return Response.json({}, { status: 400 })
      const events = [
        {
          id: 'r1',
          serviceName: 'order',
          sourceKind: 'release',
          runId: 'patch',
          summary: '紧急修复',
          at: '2026-12-19T01:00:00Z',
        },
        {
          id: 's2',
          sourceKind: 'deploy_stack',
          runId: 'run',
          stackId: 'stack',
          summary: '主机配置变更',
          at: '2026-12-18T01:00:00Z',
        },
      ]
      return Response.json({ items: events, total: 2, page: 1, pageSize: 20 })
    }
    if (path.endsWith('/inventory/acknowledge')) {
      opts.review?.(JSON.parse(String(init?.body)))
      return Response.json({ acknowledged: 1 })
    }
    if (path.endsWith('/live-spec')) {
      reads.push(path.replace('/environments/lab', '') + url.search)
      return (opts.reply ?? (() => Response.json(report)))()
    }
    return Response.json({ items: [] })
  })
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <ConfirmProvider>
          <MemoryRouter
            initialEntries={['/console/env/lab/delivery/versions/v1/' + (opts.tab || 'instances')]}
          >
            <Routes>
              <Route
                path="/console/env/:env/delivery/versions/:id/:tab"
                element={<VersionDetailPage />}
              />
            </Routes>
          </MemoryRouter>
        </ConfirmProvider>
      </QueryClientProvider>
    </TestShell>,
  )
}

async function openLive() {
  const row = (await screen.findByText('容器 · gateway')).closest('tr')!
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

it('点一次读取本服务的所有工作负载，各自和下发规格对比', async () => {
  mount()
  const dialog = await openLive()
  expect(dialog.getByText('集群里的运行规格 · gateway')).toBeTruthy()
  expect(dialog.queryByRole('textbox')).toBeNull()
  expect(await dialog.findByText('就绪 2 / 期望 3')).toBeTruthy()
  expect(inventories).toEqual(['?product=erp'])
  expect(reads).toEqual(['/k8s/workloads/erp/gateway/live-spec'])
  expect(dialog.getByText('Deployment/erp/gateway')).toBeTruthy()
  expect(dialog.getByText('未就绪')).toBeTruthy()
  expect(dialog.getByText('StatefulSet/data/cache')).toBeTruthy()
  expect(dialog.getByText('对象缺失')).toBeTruthy()
  expect(dialog.getByText('reg.local/agent:1.0')).toBeTruthy()
  const verdict = (label: string) => {
    const cell = dialog.getByText(label, { selector: 'dt' }).parentElement!
    return within(cell).queryByText('与下发不同')
      ? 'differs'
      : within(cell).queryByText('与下发一致')
        ? 'same'
        : 'none'
  }
  expect(verdict('副本')).toBe('differs')
  expect(verdict('镜像')).toBe('same')
  expect(verdict('CPU 请求/上限')).toBe('same')
  expect(verdict('内存请求/上限')).toBe('differs')
  expect(dialog.getByText('已下发 512Mi / 1Gi')).toBeTruthy()
})

it('刷新失败时清空旧结果，重试只读原产品和服务', async () => {
  let reply: Reply = () => Response.json(report)
  mount({ reply: () => reply() })
  const dialog = await openLive()
  await dialog.findByText('Deployment/erp/gateway')
  reply = () =>
    Response.json(
      {
        error: {
          code: 'VALIDATION_FAILED',
          message: '集群对象归属或修订已变化，请核对当前部署记录',
        },
      },
      { status: 422 },
    )
  fireEvent.click(dialog.getByRole('button', { name: '刷新' }))
  await dialog.findByText(/集群对象归属或修订已变化/)
  expect(dialog.queryByText('Deployment/erp/gateway')).toBeNull()
  reply = () =>
    Response.json({
      appliedRunId: 'run-c2',
      items: [{ applied: live, current: live, ready: true, failed: false }],
    })
  fireEvent.click(dialog.getByRole('button', { name: '重试' }))
  await dialog.findByText('已就绪')
  expect(reads).toEqual(Array(3).fill('/k8s/workloads/erp/gateway/live-spec'))
})

it('主机实例和没有登记集群的环境都没有这个操作', async () => {
  mount()
  const target = (await screen.findByText('容器 · gateway')).closest('tr')!
  expect(within(target).queryByText('gateway')).toBeNull()
  const hostCell = (await screen.findByText('host-1')).closest('tr')!
  expect(within(hostCell).getByText('order')).toBeTruthy()
  expect(within(hostCell).queryByRole('button', { name: '读集群规格' })).toBeNull()
  // 主机现网实例展示模板版本、最近执行记录链接和最近检查结果，且不凭空伪造未提供字段
  expect(within(hostCell).getByText('tpl-v2.3')).toBeTruthy()
  const execLink = within(hostCell).getByRole('link', { name: '执行记录' })
  expect(execLink.getAttribute('href')).toBe('/console/env/lab/ops/runs/run-host-123')
  expect(within(hostCell).getByText('通过')).toBeTruthy()
  cleanup()

  mount({ cluster: false })
  const row = (await screen.findByText('容器 · gateway')).closest('tr')!
  expect(within(row).queryByRole('button', { name: '读集群规格' })).toBeNull()
  expect(within(row).queryByRole('link', { name: '执行记录' })).toBeNull()
})

async function openHost() {
  fireEvent.click(await screen.findByRole('button', { name: 'host-1' }))
  const dialog = within(await screen.findByRole('dialog'))
  await dialog.findByText('紧急修复')
  return dialog
}

it('实例详情分开展示验收工程、安装制品和配置修订，读者可以追到来源但不能核对', async () => {
  mount()
  const dialog = await openHost()
  expect(dialog.getByText('0.9.0')).toBeTruthy()
  expect(dialog.getByRole('link', { name: '冬季交付' }).getAttribute('href')).toBe(
    '/console/env/lab/delivery/projects/prj/accept',
  )
  expect(dialog.getByText('pinned-17')).toBeTruthy()
  expect(dialog.queryByRole('link', { name: 'pinned-17' })).toBeNull()
  expect(dialog.getByRole('link', { name: '软件发布' }).getAttribute('href')).toBe(
    '/console/env/lab/apps/records/releases/patch',
  )
  expect(dialog.getByRole('link', { name: '部署堆栈' }).getAttribute('href')).toBe(
    '/console/env/lab/apps/records/stacks/stack',
  )
  expect(dialog.getByText('整台主机')).toBeTruthy()
  expect(dialog.queryByRole('checkbox')).toBeNull()
  expect(dialog.queryByRole('button', { name: '确认已核对' })).toBeNull()
})

it('只提交选中的变更，主机级记录在确认前说明共享范围', async () => {
  const review = vi.fn()
  mount({ canReview: true, review, config: true })
  const dialog = await openHost()
  expect(dialog.getByRole('link', { name: 'pinned-17' }).getAttribute('href')).toBe(
    '/console/env/lab/config/files?versionId=pinned-17',
  )
  const row = dialog.getByText('主机配置变更').closest('tr')!
  fireEvent.click(within(row).getByRole('checkbox'))
  fireEvent.click(await dialog.findByRole('button', { name: '确认已核对' }))
  await screen.findByText(/其中 1 条为主机级操作/)
  expect(review).not.toHaveBeenCalled()
  fireEvent.click(screen.getAllByRole('button', { name: '确认已核对' }).at(-1)!)
  await waitFor(() =>
    expect(review).toHaveBeenCalledWith({
      targetKey: 'host-1',
      serviceName: 'order',
      eventIds: ['s2'],
    }),
  )
})

it('版本页直接打开指定服务的检查与实例，查看定义时不请求现网台账', async () => {
  mount({ tab: 'services' })
  const gateway = await screen.findByText('gateway')
  const service = within(gateway.closest('tr')!)
  expect(Number.parseInt(gateway.closest('table')!.style.minWidth, 10)).toBeLessThanOrEqual(690)
  const live = service.getByRole('link', { name: /查看.*gateway.*现网实例/ })
  expect(live.getAttribute('href')).toBe(
    '/console/env/lab/delivery/versions/v1/instances?service=gateway',
  )
  expect(within(service.getByText('查看').closest('td')!).getByRole('link')).toBe(live)
  fireEvent.click(service.getByRole('button', { name: /展开服务详情/ }))
  expect(await screen.findByText('gw')).toBeTruthy()
  const checks = service.getByRole('link', { name: /查看 1 项.*gateway.*检查项/ })
  expect(checks.getAttribute('href')).toBe(
    '/console/env/lab/delivery/versions/v1/checks?service=gateway',
  )
  fireEvent.click(checks)
  expect(await screen.findByText('启动就绪')).toBeTruthy()
  expect(inventories).toEqual([])
  fireEvent.click(screen.getByRole('tab', { name: /现网实例/ }))
  expect(await screen.findByText('容器 · gateway')).toBeTruthy()
  expect(screen.queryByText('host-1')).toBeNull()
  expect(inventories).toEqual(['?product=erp'])
})

it('服务没有配置检查时不显示通向空检查页的链接，仍能查看现网实例', async () => {
  mount({
    tab: 'services',
    detail: { ...version, services: version.services.map((s) => ({ ...s, checks: [] })) },
  })
  const row = within((await screen.findByText('gateway')).closest('tr')!)
  expect(row.getByText('未配置')).toBeTruthy()
  expect(row.queryByRole('link', { name: /检查项/ })).toBeNull()
  expect(row.getByRole('link', { name: /现网实例/ })).toBeTruthy()
  expect(inventories).toEqual([])
})

it('只通过交付工程脚本安装时保留工程和执行入口，收起空的软件发布列和回执', async () => {
  mount({ tab: 'instances?service=order', scriptOnly: true })
  const row = within((await screen.findByText('host-1')).closest('tr')!)
  expect(row.getByText('1.0.0')).toBeTruthy()
  expect(row.getByRole('link', { name: '执行记录' })).toBeTruthy()
  expect(screen.queryByRole('columnheader', { name: '软件发布' })).toBeNull()
  const dialog = await openHost()
  expect(dialog.getByRole('link', { name: '冬季交付' })).toBeTruthy()
  expect(dialog.queryByText('软件发布回执')).toBeNull()
  expect(dialog.queryByText('回执时间')).toBeNull()
})

it('双模式服务只有主机实例时保留软件发布版本，不展示没有目标的集群操作', async () => {
  mount({ tab: 'instances?service=order' })
  const row = within((await screen.findByText('host-1')).closest('tr')!)
  expect(screen.getByRole('columnheader', { name: '软件发布' })).toBeTruthy()
  expect(row.getByRole('button', { name: '2.1' })).toBeTruthy()
  expect(screen.queryByRole('columnheader', { name: '操作' })).toBeNull()
  expect(screen.queryByRole('button', { name: '容器漂移检查' })).toBeNull()
  fireEvent.click(row.getByRole('button', { name: '2.1' }))
  expect(await screen.findByText('软件发布回执')).toBeTruthy()
})

it('版本缺少指定服务时不擅自改选，主动查看全部后才能读台账', async () => {
  mount({ tab: 'instances?service=unknown' })
  expect(await screen.findByText(/这个版本不包含/)).toBeTruthy()
  expect(inventories).toEqual([])
  fireEvent.click(screen.getByRole('button', { name: '全部服务' }))
  expect(await screen.findByText('容器 · gateway')).toBeTruthy()
  expect(screen.getByText('host-1')).toBeTruthy()
})

it('接口返回其他版本时不展示其服务，也不读取现网台账', async () => {
  mount({ tab: 'checks', detail: { ...version, id: 'v2' } })
  expect(await screen.findByText(/产品版本已变化/)).toBeTruthy()
  expect(screen.queryByText('启动就绪')).toBeNull()
  expect(inventories).toEqual([])
})

it('版本内核对双模式服务的主机模板和容器清单，步骤直接读取版本内容', async () => {
  mount({ tab: 'services' })
  const row = within((await screen.findByText('order')).closest('tr')!)
  fireEvent.click(row.getByRole('button', { name: /展开服务详情/ }))
  await screen.findByText(/订单安装 · 2.1/)
  expect(screen.getByText('order-setup')).toBeTruthy()
  expect(screen.getByText(/准备目录.*启动应用/)).toBeTruthy()
  expect(screen.getByText('order.jar')).toBeTruthy()
  expect(screen.getByText('order.yml')).toBeTruthy()
  expect(inventories).toEqual([])
})

it('筛到一个服务仍能区分主机、容器和共用的检查，重试按引入时的有效值显示', async () => {
  mount({ tab: 'checks?service=order' })
  const check = async (name: string) => within((await screen.findByText(name)).closest('tr')!)
  const host = await check('订单进程')
  const name = screen.getByText('订单进程')
  expect(Number.parseInt(name.closest('table')!.style.minWidth, 10)).toBeLessThanOrEqual(690)
  expect(host.getByText('节点侧')).toBeTruthy()
  expect(host.getByText('主机')).toBeTruthy()
  expect(host.getByText('超时 15 秒')).toBeTruthy()
  const container = await check('实例就绪')
  expect(container.getByText('平台侧')).toBeTruthy()
  expect(container.getByText('Kubernetes')).toBeTruthy()
  expect(container.getByText('已部署的工作负载')).toBeTruthy()
  const common = await check('服务健康')
  expect(common.getByText('主机或 Kubernetes')).toBeTruthy()
  expect(common.getByText('200 · ready')).toBeTruthy()
  expect(common.getByText(/每 1 秒重试，最多 2 次/)).toBeTruthy()
  expect(screen.queryByText('启动就绪')).toBeNull()
})

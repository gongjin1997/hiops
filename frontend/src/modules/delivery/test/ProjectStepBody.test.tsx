import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Route, Routes } from '@/lib/router'

import { TestShell } from '@/testing/shell'
import { stubPhone } from '@/testing/phone'
import Cluster from '@/domain/Cluster/messages.json'
import { msg } from '@/i18n'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { deliveryKeys, type DeliveryProject, type PlanItem } from '../api'
import { planRows } from '../util'
import R from '../planMessages.json'
import { ProjectDetailPage } from '../pages/ProjectDetailPage'
import { descValue } from '@/testing/descriptions'

const url = '/api/v1/environments/lab/delivery/projects/p1'
const outcome = {
  execution: 'agent',
  kind: 'tcp',
  target: 'not-for-display',
  message: 'not-for-display',
  latencyMs: 12,
}
const noRollback = '数据库不自动回退：版本未提供回退脚本'
const missing = '新版本已不包含：legacy，需人工下线'
const prompt = '版本未提供卸载脚本，请在主机手工处理后点击“确认已下线”'

function item(id: string, overrides: Partial<PlanItem>): PlanItem {
  return {
    id,
    projectId: 'p1',
    envId: 'lab',
    seq: 1,
    tier: 'M2',
    serviceName: id,
    targetKey: 'node-' + id,
    action: 'upgrade',
    targetKind: 'host',
    replicas: 1,
    checkStatus: 'pending',
    executionStatus: 'pending',
    attemptCount: 0,
    waived: false,
    durationMs: 0,
    ...overrides,
  }
}

const skip = { action: 'skip', executionStatus: 'skipped', checkStatus: 'skipped' }
const remove = { serviceName: 'web', action: 'remove', toVersion: '9.9.9' }
const manual = item('manual', {
  ...remove,
  fromVersion: '1.0.0',
  executionStatus: 'pending_manual_confirm',
  allowedActions: ['confirm-removed'],
  reason: prompt,
})
const removed = {
  ...manual,
  allowedActions: [],
  executionStatus: 'succeeded',
  checkStatus: 'skipped',
  waiveReason: '已核实服务停止',
}
const deletedService = item('legacy', {
  ...skip,
  targetKind: 'external',
  targetKey: 'service:legacy',
  warning: true,
  reason: missing,
})

function project(planItems: PlanItem[], overrides: Partial<DeliveryProject> = {}): DeliveryProject {
  return {
    id: 'p1',
    envId: 'lab',
    product: 'sample',
    name: '示例交付',
    scenario: 'upgrade',
    scenarioLabel: '升级',
    targetVersion: '9.9.9',
    targetVersionId: 'target',
    stageCount: 4,
    stageNumber: 3,
    stageLabel: '部署与调测',
    status: 'planned',
    currentStep: 'deploy_run',
    createdBy: 'tester',
    createdAt: '',
    updatedAt: '',
    planFrozen: false,
    readOnly: false,
    planDigest: 'sample-digest',
    planItems,
    allowedActions: ['stop'],
    stepTree: ['scene_confirm', 'precheck', 'deploy_run', 'verify'].map((key) => ({
      key,
      label: key,
      description: '',
      status: 'active',
      gateSatisfied: true,
    })),
    ...overrides,
  }
}

function renderProject(data: DeliveryProject, step = 'deploy_run', canExec = true, prod = false) {
  const client = new QueryClient({
    defaultOptions: { queries: { staleTime: Infinity, retry: false } },
  })
  client.setQueryData(
    envKeys.list,
    prod ? [{ id: 'lab', name: '生产区', class: 'production' }] : [],
  )
  client.setQueryData(authKeys.navigation('lab'), {
    permissions: canExec
      ? ['delivery.project:execute', 'delivery.param:read', 'ops.record:read']
      : ['delivery.project:read', 'delivery.param:read'],
  })
  client.setQueryData(deliveryKeys.project('lab', 'p1'), data)
  client.setQueryData(deliveryKeys.version('target'), { id: 'target', version: data.targetVersion })
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={[`/console/env/lab/delivery/projects/p1/${step}`]}>
          <Routes>
            <Route
              path="/console/env/:env/delivery/projects/:id/:step"
              element={<ProjectDetailPage />}
            />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>
    </TestShell>,
  )
  return client
}

let events: EventTarget
beforeEach(() => {
  // jsdom 不支持组件库测量滚动条所用的伪元素样式。
  const computedStyle = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => computedStyle(el))
  vi.stubGlobal(
    'fetch',
    vi.fn(async () =>
      Response.json(
        { error: { code: 'NOT_FOUND', message: '还没有做部署前检查' } },
        { status: 404 },
      ),
    ),
  )
  events = new EventTarget()
  vi.stubGlobal(
    'EventSource',
    class {
      addEventListener = events.addEventListener.bind(events)
      close() {}
    },
  )
})

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

const row = (name: RegExp) => screen.getByRole('row', { name })
/** 左栏步骤树里的各层，按步骤先后排；部署在前，调测在后 */
const tierLinks = (name = '') =>
  within(screen.getByRole('navigation', { name: '工程步骤' })).queryAllByRole('link', {
    name: new RegExp('^M\\d.*' + name),
  })
const pickTier = (name: string) => fireEvent.click(tierLinks(name)[0])
const confirmButton = () => screen.queryByRole('button', { name: '确认已下线' })

/** 最先要做的一项直接在行里，其余在“更多”里 */
async function pickRow(target: HTMLElement, label: string) {
  const shown = within(target).queryByRole('button', { name: label })
  if (shown) return fireEvent.click(shown)
  fireEvent.click(within(target).getByRole('button', { name: '更多' }))
  fireEvent.click(await screen.findByRole('menuitem', { name: label }))
}

describe('交付工程现场规划', () => {
  const key = 'site_plan_params'
  const label = msg.delivery.sitePlan
  function show(version = 'target') {
    const p = project([], { targetVersionId: version, currentStep: key })
    p.stepTree = p.stepTree!.map((s) =>
      s.key === 'deploy_run' ? { ...s, key, label: '现场规划' } : s,
    )
    return renderProject(p, key)
  }

  it.each(['snapshot', 'stale', 'otherProject', 'otherBatch', 'mixed'])(
    '冻结计划取执行快照，拒绝错配或泄露敏感值 %s',
    async (state) => {
      const p = project(
        [
          item('orders', { paramSnapshotId: 's1' }),
          ...(state === 'mixed'
            ? [item('other', { paramSnapshotId: 's2', serviceName: 'orders' })]
            : []),
        ],
        {
          currentStep: key,
          planFrozen: true,
          status: 'failed',
          paramSnapshotId: 's1',
          allowedActions: ['retry'],
        },
      )
      p.stepTree = p.stepTree!.map((s) =>
        s.key === 'deploy_run' ? { ...s, key, label: '部署规划' } : s,
      )
      const urls: string[] = []
      vi.mocked(fetch).mockImplementation(async (input) => {
        const url = String(input)
        urls.push(url)
        if (url.includes('/site/plan?'))
          return Response.json({
            projectId: state === 'otherProject' ? 'other' : p.id,
            product: p.product,
            versionId: p.targetVersionId,
            envId: p.envId,
            bindings: [{ serviceName: 'orders', hosts: ['new-node'] }],
            snapshot: {
              id: state === 'stale' ? 's2' : 's1',
              entries: [
                ...(state === 'mixed'
                  ? [
                      {
                        snapshotId: 's2',
                        scope: 'service',
                        serviceName: 'orders',
                        key: 'DB_HOST',
                        value: 'db-after-retry',
                      },
                    ]
                  : []),
                {
                  snapshotId: state === 'otherBatch' ? 'unused' : 's1',
                  scope: 'service',
                  serviceName: 'orders',
                  key: 'DB_HOST',
                  value: 'db-at-install',
                  sensitive: false,
                },
                {
                  scope: 'environment',
                  key: 'DB_PASSWORD',
                  snapshotId: 's1',
                  sensitive: true,
                  value: 'do-not-render',
                },
              ],
            },
          })
        return Response.json({ items: [] })
      })
      renderProject(p, key)
      expect(await screen.findByText(R.frozenPlan)).toBeTruthy()
      if (state === 'mixed') {
        expect(await screen.findByText('db-at-install')).toBeTruthy()
        expect(screen.queryByText('db-after-retry')).toBeNull()
        fireEvent.mouseDown(screen.getByRole('combobox', { name: R.snapshotTarget }))
        fireEvent.click(await screen.findByRole('option', { name: 'orders · node-other' }))
        expect(await screen.findByText('db-after-retry')).toBeTruthy()
        expect(screen.queryByText('db-at-install')).toBeNull()
      } else if (state === 'snapshot') {
        expect(screen.queryByLabelText(R.snapshotTarget)).toBeNull()
        expect(await screen.findByText('db-at-install')).toBeTruthy()
        expect(screen.getByText(msg.delivery.params.sensitive)).toBeTruthy()
      } else {
        expect(await screen.findByText(R.staleSnapshot)).toBeTruthy()
        expect(screen.queryByText('db-at-install')).toBeNull()
      }
      expect(screen.getByText('node-orders')).toBeTruthy()
      expect(screen.queryByText('new-node')).toBeNull()
      expect(screen.queryByText('do-not-render')).toBeNull()
      expect(urls.filter((u) => /running-specs|product-versions|manifests|groups/.test(u))).toEqual(
        [],
      )
      expect(urls.some((u) => u.includes('projectId=p1'))).toBe(true)
    },
  )

  it.each([
    ['container', true, 1],
    ['host', true, 0],
    ['container', false, 0],
  ] as const)(
    '规划只为有权核对的容器目标读取环境登记 %s %s',
    async (targetKind, canRead, count) => {
      const p = project([], { currentStep: key, allowedActions: ['plan'] })
      p.stepTree = p.stepTree!.map((s) =>
        s.key === 'deploy_run' ? { ...s, key, label: '现场规划' } : s,
      )
      let requests = 0
      vi.mocked(fetch).mockImplementation(async (input) => {
        const path = String(input)
        if (path.includes('/site/plan'))
          return Response.json({
            envId: 'lab',
            versionId: 'target',
            product: 'sample',
            projectId: 'p1',
            services: [
              {
                name: 'orders',
                targetKind,
                containerManifest: targetKind === 'container' ? 'app.yaml' : '',
                tier: 'M2',
              },
            ],
          })
        if (path.endsWith('/lab/integrations/k8s_cluster')) {
          requests++
          return Response.json({ scope: 'lab', kind: 'k8s_cluster', source: 'unconfigured' })
        }
        return Response.json(path.endsWith('/projects/p1') ? p : { items: [] })
      })
      const client = renderProject(p, key)
      act(() => {
        client.setQueryData(authKeys.navigation('lab'), {
          permissions: [
            'delivery.project:read',
            'delivery.param:read',
            ...(canRead ? ['env.settings:read'] : []),
          ],
        })
      })
      await screen.findByText('orders')
      const m = msg.config.files.manifests
      if (count) {
        expect(
          (await screen.findByRole('link', { name: m.manageCluster })).getAttribute('href'),
        ).toBe('/console/admin/environments/lab/k8s')
        expect(screen.getByText(m.clusterMissing)).toBeTruthy()
      } else expect(screen.queryByText(m.clusterMissing)).toBeNull()
      expect(requests).toBe(count)
    },
  )

  it.each(['registered', 'revoked', 'success'])(
    '容器目标原地登记，核对实际环境与权限 %s',
    async (outcome) => {
      const p = project([], { currentStep: key, allowedActions: ['plan'] })
      p.stepTree = p.stepTree!.map((s) =>
        s.key === 'deploy_run' ? { ...s, key, label: '现场规划' } : s,
      )
      const rights = [
        'delivery.project:read',
        'delivery.param:read',
        'delivery.param:write',
        'env.settings:read',
        'env.settings:write',
      ]
      const nav = {
        environmentId: 'lab',
        permissions: rights,
        envPermissions: rights,
        platformPermissions: [],
      }
      const writes: RequestInit[] = []
      const endpoint = '/api/v1/environments/lab/integrations/k8s_cluster'
      let reads = 0
      vi.mocked(fetch).mockImplementation(async (input, init) => {
        const u = new URL(String(input), 'http://localhost')
        if (u.pathname.endsWith('/me/navigation') && u.searchParams.get('environment') === 'lab')
          return Response.json(nav)
        if (u.pathname.endsWith('/site/plan'))
          return Response.json({
            envId: 'lab',
            versionId: 'target',
            product: 'sample',
            projectId: 'p1',
            services: [
              {
                name: 'gateway',
                targetKind: 'container',
                containerManifest: 'plan.yaml',
                tier: 'M2',
              },
            ],
          })
        if (u.pathname === endpoint) {
          if (init?.method === 'PUT') writes.push(init)
          else reads++
          const configured = (outcome === 'registered' && reads > 1) || !!writes.length
          return Response.json({
            scope: 'lab',
            kind: 'k8s_cluster',
            source: configured ? 'environment' : 'unconfigured',
            status: configured ? 'configured_untested' : 'unconfigured',
            configured,
            hasCredentials: configured,
            enabled: configured,
            config: { namespace: 'team' },
            updatedAt: configured ? '2026-12-16T09:00:00Z' : undefined,
          })
        }
        return Response.json(u.pathname.endsWith('/projects/p1') ? p : { items: [] })
      })
      const client = renderProject(p, key)
      act(() => {
        client.setQueryData(authKeys.me, { user: { id: 'current', isAdmin: false } })
        client.setQueryData(envKeys.list, [{ id: 'lab', name: '甲区' }])
        client.setQueryData(authKeys.navigation('lab'), nav)
      })
      fireEvent.click(await screen.findByRole('button', { name: Cluster.register }))
      const label = msg.admin.env.k8s.kubeconfigLabel
      if (outcome === 'registered') {
        await screen.findByText(Cluster.registered)
        expect(screen.queryByLabelText(label)).toBeNull()
        expect(writes).toHaveLength(0)
        return
      }
      fireEvent.change(await screen.findByLabelText(label), {
        target: { value: 'synthetic-config' },
      })
      if (outcome === 'revoked') {
        act(() => {
          client.setQueryData(authKeys.navigation('lab'), {
            ...nav,
            permissions: rights.slice(0, -1),
            envPermissions: rights.slice(0, -1),
          })
        })
        await waitFor(() => expect(screen.queryByLabelText(label)).toBeNull())
        expect(writes).toHaveLength(0)
        return
      }
      fireEvent.click(
        within(screen.getByRole('dialog')).getByRole('button', { name: Cluster.register }),
      )
      await screen.findByText(msg.admin.env.k8s.saved)
      await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
      expect(screen.queryByText(msg.config.files.manifests.clusterMissing)).toBeNull()
      expect(screen.getByText('plan.yaml')).toBeTruthy()
      expect(writes).toHaveLength(1)
      expect(new Headers(writes[0].headers).get('If-None-Match')).toBe('*')
      expect(JSON.parse(String(writes[0].body))).toMatchObject({
        enabled: true,
        config: { namespace: 'team' },
        credentials: { kubeconfig: 'synthetic-config' },
      })
      expect(reads).toBe(3)
    },
  )

  it('直接在工程里填写本版本的参数，按工程保存并重新核对', async () => {
    const p = project([], { currentStep: key, allowedActions: ['plan'] })
    p.stepTree = p.stepTree!.map((s) =>
      s.key === 'deploy_run' ? { ...s, key, label: '现场规划' } : s,
    )
    const writes: unknown[] = []
    vi.mocked(fetch).mockImplementation(async (input, init) => {
      if (String(input).includes('/site/plan')) {
        if (init?.method === 'PUT') writes.push(JSON.parse(String(init.body)))
        return Response.json({
          envId: 'lab',
          versionId: 'target',
          product: 'sample',
          projectId: 'p1',
          services: [
            {
              name: 'gateway',
              targetKind: 'container',
              containerManifest: 'gateway.yaml',
              tier: 'M2',
            },
          ],
          definitions: [
            { key: 'CLUSTER_NAME', scope: 'environment', type: 'string', required: true },
          ],
          parameters: writes.length
            ? [{ key: 'CLUSTER_NAME', scope: 'environment', value: 'test-ring' }]
            : [],
        })
      }
      return Response.json(String(input).endsWith('/projects/p1') ? p : { items: [] })
    })
    const client = renderProject(p, key)
    act(() => {
      client.setQueryData(authKeys.navigation('lab'), {
        permissions: ['delivery.project:read', 'delivery.param:read', 'delivery.param:write'],
      })
    })
    await screen.findByText('gateway.yaml')
    expect(screen.queryByText(label.noBinding)).toBeNull()
    const P = msg.delivery.params
    fireEvent.click(screen.getByText(P.tabs.environment))
    const row = (await screen.findByText('CLUSTER_NAME')).closest('tr')!
    fireEvent.click(within(row).getByRole('button', { name: P.edit }))
    const dialog = within(await screen.findByRole('dialog'))
    fireEvent.change(dialog.getByRole('textbox'), { target: { value: 'test-ring' } })
    fireEvent.click(dialog.getByRole('button', { name: msg.common.save }))
    await waitFor(() => expect(writes).toHaveLength(1))
    expect(writes[0]).toMatchObject({
      product: 'sample',
      projectId: 'p1',
      versionId: 'target',
      parameters: [{ key: 'CLUSTER_NAME', value: 'test-ring' }],
    })
    expect(await screen.findByText('test-ring')).toBeTruthy()
    expect(
      vi.mocked(fetch).mock.calls.some(([url]) => String(url).includes('/product-versions')),
    ).toBe(false)
  })

  it('读取中或失败时不当成没有规划，重试成功后再显示结果', async () => {
    let finish!: (r: Response) => void
    const pending = new Promise<Response>((resolve) => {
      finish = resolve
    })
    const load = vi
      .fn()
      .mockReturnValueOnce(pending)
      .mockImplementation(async () =>
        Response.json({
          envId: 'lab',
          product: 'sample',
          versionId: 'target',
          projectId: 'p1',
          services: [{ name: 'orders', targetKind: 'host', tier: 'M1' }],
          bindings: [{ serviceName: 'orders', hosts: ['app-01'] }],
        }),
      )
    vi.mocked(fetch).mockImplementation(async (input) =>
      String(input).includes('/site/plan?') ? load() : Response.json({ items: [] }),
    )
    show()
    await waitFor(() => expect(load).toHaveBeenCalledOnce())
    expect(screen.queryByText('app-01')).toBeNull()
    expect(screen.queryByText(label.noBinding)).toBeNull()
    await act(async () =>
      finish(
        Response.json({ error: { code: 'INTERNAL_ERROR', message: '读取失败' } }, { status: 500 }),
      ),
    )
    const retry = await screen.findByRole('button', { name: msg.common.retry })
    expect(screen.queryByText(label.noBinding)).toBeNull()
    expect(screen.queryByText(msg.common.staleRows)).toBeNull()
    fireEvent.click(retry)
    expect(await screen.findByText('app-01')).toBeTruthy()
    expect(screen.queryByRole('alert')).toBeNull()
    expect(
      vi.mocked(fetch).mock.calls.some(([url]) => /site\/plan\?.*projectId=p1/.test(String(url))),
    ).toBe(true)
    expect(
      vi.mocked(fetch).mock.calls.some(([url]) => String(url).includes('/product-versions')),
    ).toBe(false)
  })

  it('工程规划按服务显示服务端核对的全部目标问题，静态主机不能掩盖分组失效', async () => {
    const targets = [
      { name: 'api', targetKind: 'host', targetIssue: '服务 api 的动态分组已删除' },
      { name: 'ui', targetKind: 'host', targetIssue: '服务 ui 尚未选择目标主机' },
      { name: 'gateway', targetKind: 'container' },
    ]
    vi.mocked(fetch).mockImplementation(async () =>
      Response.json({
        envId: 'lab',
        product: 'sample',
        versionId: 'target',
        services: targets,
        bindings: [{ serviceName: 'api', hosts: ['node-a'] }],
      }),
    )
    show()
    expect(
      await screen.findByText(/服务 api 的动态分组已删除.*服务 ui 尚未选择目标主机/),
    ).toBeTruthy()
  })

  it.each([
    ['target', [], [], label.emptyPlan],
    ['target', [{ serviceName: 'api' }], ['缺少参数 PORT'], '缺少参数 PORT'],
    ['', [{ serviceName: 'api' }], [], label.noVersion],
  ] as const)(
    '未规划、校验失败或没有版本时写明原因 %#',
    async (version, bindings, validationErrors, expected) => {
      vi.mocked(fetch).mockImplementation(async () =>
        Response.json({
          envId: 'lab',
          product: 'sample',
          versionId: version,
          bindings,
          validationErrors,
        }),
      )
      show(version)
      expect(await screen.findByText(new RegExp(expected))).toBeTruthy()
    },
  )
})

describe('交付工程计划项', () => {
  it('只部署 M3 服务时写明按依赖并行', () => {
    renderProject(project([item('api', { tier: 'M3' }), item('job', { tier: 'M3' })]))
    expect(screen.getByText(msg.delivery.run.rule.M3)).toBeTruthy()
  })
  it('全部时写各层的先后，选中一层时写这一层怎么部署', () => {
    renderProject(project([item('core', { tier: 'M2' }), item('report', { tier: 'M3' })]))
    expect(screen.getByText(msg.delivery.run.order(['M2', 'M3']))).toBeTruthy()
    pickTier('核心')
    expect(screen.getByText(msg.delivery.run.rule.M2)).toBeTruthy()
    pickTier('外围')
    expect(screen.getByText(msg.delivery.run.rule.M3)).toBeTruthy()
  })
  it('左栏步骤树列出各层的进度和失败数，点一层只看这一层，点步骤回到全部', () => {
    renderProject(
      project([
        item('db', { tier: 'M1', executionStatus: 'succeeded', checkStatus: 'passed' }),
        item('core', { tier: 'M2', executionStatus: 'failed', lastError: '端口被占用' }),
        item('api', { tier: 'M2', executionStatus: 'succeeded' }),
        item('report', { tier: 'M3', executionStatus: 'cancelled' }),
        item('same', { ...skip, tier: 'M3' }),
      ]),
    )
    expect(tierLinks().map((a) => a.textContent)).toEqual([
      'M1 基础1 / 1 已完成',
      'M2 核心失败 1 1 / 2 失败',
      'M3 外围0 / 1 ',
      'M1 基础1 / 1 已完成',
      'M2 核心0 / 2 ',
      'M3 外围0 / 1 ',
    ])
    expect(screen.getByText(msg.delivery.run.order(['M1', 'M2', 'M3']))).toBeTruthy()
    pickTier('基础')
    expect(tierLinks('基础')[0].getAttribute('aria-current')).toBe('step')
    expect(screen.getByRole('heading', { name: 'deploy_run · M1 基础' })).toBeTruthy()
    expect(row(/node-db/)).toBeTruthy()
    expect(screen.queryByRole('row', { name: /node-core/ })).toBeNull()
    // 别的层失败了，在哪一层都看得见；点它回到全部
    fireEvent.click(screen.getByRole('button', { name: /查看 core node-core/ }))
    expect(document.activeElement).toBe(row(/node-core/))
    expect(tierLinks().some((a) => a.hasAttribute('aria-current'))).toBe(false)
    pickTier('外围')
    fireEvent.click(screen.getByRole('link', { name: /^deploy_run/ }))
    expect(screen.getByRole('heading', { name: 'deploy_run' })).toBeTruthy()
    expect(row(/node-db/)).toBeTruthy()
  })
  it('只需调测和跳过的层级不改变部署方式', () => {
    renderProject(
      project([
        item('api', { tier: 'M3' }),
        item('data', { ...skip, tier: 'M1' }),
        item('job', { tier: 'M2', action: 'check' }),
      ]),
    )
    expect(screen.getByText(msg.delivery.run.rule.M3)).toBeTruthy()
  })

  it.each([true, false])('按实例定位原执行的日志，读取权限为 %s', (allowed) => {
    renderProject(
      project([
        item('api', {
          executionStatus: 'succeeded',
          executionId: 'first-run',
          logTargetId: 'target:1',
        }),
        item('retry', {
          executionStatus: 'failed',
          executionId: 'second-run',
          logTargetId: 'prepare',
        }),
        item('unknown', { executionStatus: 'succeeded', executionId: 'first-run' }),
      ]),
      'deploy_run',
      allowed,
    )
    const href = (name: RegExp) =>
      within(row(name)).queryByRole('link', { name: '日志' })?.getAttribute('href')
    expect(href(/node-api/)).toBe(
      allowed ? '/console/env/lab/ops/runs/first-run?target=target%3A1' : undefined,
    )
    expect(href(/node-retry/)).toBe(
      allowed ? '/console/env/lab/ops/runs/second-run?target=prepare' : undefined,
    )
    expect(href(/node-unknown/)).toBeUndefined()
  })
  it('没有执行日志时，跨层的失败提示可以重复返回目标页', () => {
    const result = project([
      ...Array.from({ length: 22 }, (_, i) =>
        item('svc-' + i, { tier: 'M3', executionStatus: 'succeeded' }),
      ),
      item('retry', { tier: 'M1', executionStatus: 'failed', lastError: '检查服务端口' }),
    ])
    renderProject(result)
    pickTier('外围')
    const reveal = () =>
      fireEvent.click(screen.getByRole('button', { name: /查看 retry node-retry/ }))
    reveal()
    expect(document.activeElement).toBe(row(/node-retry/))
    fireEvent.click(screen.getByRole('button', { name: '下一页' }))
    expect(screen.queryByRole('row', { name: /node-retry/ })).toBeNull()
    reveal()
    expect(document.activeElement).toBe(row(/node-retry/))
  })

  it('执行蜂窝点击目标回到明细对应页，同一层不重复显示分层选项', async () => {
    renderProject(
      project(
        Array.from({ length: 27 }, (_, i) => item('svc-' + i, { executionStatus: 'succeeded' })),
      ),
    )
    expect(tierLinks()).toHaveLength(0)
    expect(screen.queryByText('node-svc-25')).toBeNull()
    fireEvent.click(screen.getByRole('radio', { name: '蜂窝视图' }))
    fireEvent.click(screen.getByRole('gridcell', { name: /node-svc-25/ }))
    expect(row(/node-svc-25/).getAttribute('aria-current')).toBe('true')
    expect(document.activeElement).toBe(row(/node-svc-25/))
    expect(screen.queryByText('node-svc-0')).toBeNull()
  })

  it('手机先展示当前步骤与各行耗时，展开后可以选择其他步骤', () => {
    stubPhone()
    renderProject(
      project([item('svc-phone', { executionStatus: 'succeeded', durationMs: 72000 })], {
        status: 'running',
      }),
    )
    const tree = screen.getByRole('button', { name: '工程步骤 · 执行中', expanded: false })
    expect(screen.getByText('1 分 12 秒')).toBeTruthy()
    expect(screen.queryByRole('navigation', { name: '工程步骤' })).toBeNull()
    fireEvent.click(tree)
    const nav = screen.getByRole('navigation', { name: '工程步骤' })
    expect(within(nav).getByText('scene_confirm')).toBeTruthy()
  })

  it('部署行直接显示本次执行耗时，尚未开始的行不能带出上次耗时', () => {
    renderProject(
      project([
        item('svc-visible', { executionStatus: 'succeeded', durationMs: 73200 }),
        item('svc-retry', { executionStatus: 'pending', durationMs: 137000 }),
        item('svc-fast', {
          executionStatus: 'succeeded',
          startedAt: '2026-05-04T04:01:00Z',
          finishedAt: '2026-05-04T04:01:00.150Z',
        }),
      ]),
    )
    expect(
      Number.parseInt(row(/svc-visible/).closest('table')!.style.minWidth, 10),
    ).toBeLessThanOrEqual(676)
    const host = within(row(/svc-visible/)).getByText('node-svc-visible')
    expect(host.closest('[title]')?.getAttribute('title')).toBe('svc-visible node-svc-visible')
    expect(host.dir).toBe('ltr')
    expect(row(/svc-visible/).textContent).toContain('1 分 13 秒')
    expect(row(/svc-retry/).textContent).not.toContain('2 分 17 秒')
    expect(row(/svc-fast/).textContent).toContain('0 秒')
  })

  it('调测按本轮发起时间显示，部分回执不停止计时，重测和最终回执替换上一次结果', async () => {
    vi.spyOn(Date, 'now').mockReturnValue(Date.parse('2026-05-04T04:02:05Z'))
    const source = item('svc-probe', {
      executionStatus: 'succeeded',
      durationMs: 23000,
      startedAt: '2026-05-04T04:00:00Z',
      finishedAt: '2026-05-04T04:00:23Z',
      checkStatus: 'running',
      checkDetails: {
        startedAt: '2026-05-04T04:01:00Z',
        checkedAt: '2026-05-04T04:01:02Z',
        checks: [],
      },
    })
    const state = project([source], { status: 'verifying', currentStep: 'verify' })
    const client = renderProject(state, 'verify')
    expect(
      Number.parseInt(row(/svc-probe/).closest('table')!.style.minWidth, 10),
    ).toBeLessThanOrEqual(676)
    expect(row(/svc-probe/).textContent).toContain('1 分 5 秒')
    expect(row(/svc-probe/).textContent).not.toContain('23 秒')
    const refresh = (update: Partial<PlanItem>) =>
      client.setQueryData(deliveryKeys.project('lab', 'p1'), {
        ...state,
        planItems: [{ ...source, ...update }],
      })
    const partial = {
      startedAt: '2026-05-04T04:01:05Z',
      checkedAt: '2026-05-04T04:01:20Z',
      totalChecks: 2,
      checks: [{ ...outcome, checkIndex: 0, name: 'a', passed: false }],
    }
    refresh({
      checkStatus: 'failed',
      checkDetails: {
        ...partial,
        // @ts-expect-error 模拟运行中收到不完整的第二条回执。
        checks: [...partial.checks, null],
      },
    })
    await waitFor(() => expect(within(row(/svc-probe/)).getByText('1 分')).toBeTruthy())
    refresh({
      checkStatus: 'failed',
      checkDetails: {
        ...partial,
        checks: [...partial.checks, { ...outcome, checkIndex: 1, name: 'b', passed: true }],
      },
    })
    await waitFor(() => expect(within(row(/svc-probe/)).getByText('15 秒')).toBeTruthy())
    refresh({ checkDetails: { startedAt: '2026-05-04T04:02:00Z', checks: [] } })
    await waitFor(() => expect(within(row(/svc-probe/)).getByText('5 秒')).toBeTruthy())
    refresh({
      checkStatus: 'passed',
      checkDetails: {
        startedAt: '2026-05-04T04:02:00Z',
        checkedAt: '2026-05-04T04:02:03Z',
        checks: [],
      },
    })
    await waitFor(() => expect(within(row(/svc-probe/)).getByText('3 秒')).toBeTruthy())
    refresh({ checkStatus: 'failed', checkDetails: { checks: [] } })
    await waitFor(() => expect(row(/svc-probe/).textContent).not.toContain('3 秒'))
    expect(row(/svc-probe/).textContent).not.toContain('23 秒')
  })

  it('工程展开行直接展示计划中保存的版本、单实例规格与总配额', async () => {
    renderProject(
      project([
        item('demo-plan', {
          replicas: 3,
          spec: { cpu: '375m', memoryLimit: '2Gi' },
          toVersion: '7.11.1',
        }),
      ]),
    )
    fireEvent.click(await screen.findByRole('button', { name: /展开计划明细/ }))
    expect(await screen.findByText(/CPU 375 毫核 · 内存限制 2 GiB/)).toBeTruthy()
    expect(screen.getByText(/CPU 1125 毫核 · 内存限制 6 GiB/)).toBeTruthy()
    expect(screen.getAllByText('7.11.1').length).toBeGreaterThan(0)
  })

  it.each([
    { title: '显式目标优先于上一版', target: '1.0', items: [], expected: ['1.0', '1.0'] },
    { title: '未指定时各自取上一版', target: '', items: [], expected: ['1.1', '1.2'] },
    {
      title: '按服务与主机匹配计划，其余实例保留上一版',
      target: '',
      expected: ['1.0', '1.2'],
      items: [
        item('other', {
          serviceName: 'worker',
          targetKey: 'host-a',
          action: 'rollback',
          toVersion: '0.8',
        }),
        item('first', {
          serviceName: 'web',
          targetKey: 'host-a',
          action: 'rollback',
          toVersion: '1.0',
        }),
      ],
    },
  ])('场景确认回滚到一列，$title', async ({ target, items, expected }) => {
    vi.mocked(fetch).mockResolvedValueOnce(
      Response.json({
        items: [
          {
            serviceName: 'web',
            targetKey: 'host-a',
            targetKind: 'host',
            port: 8011,
            version: '1.2',
            previousVersion: '1.1',
          },
          {
            serviceName: 'web',
            targetKind: 'host',
            targetKey: 'host-b',
            version: '1.3',
            previousVersion: '1.2',
          },
          { serviceName: 'web', targetKind: 'host', targetKey: 'host-c', version: '1.4' },
        ],
      }),
    )
    renderProject(
      project(items, {
        scenario: 'rollback',
        targetVersion: target,
        targetVersionId: target ? 'target' : '',
      }),
      'scene_confirm',
    )
    await screen.findByText('host-a:8011')
    expect(fetch).toHaveBeenCalledWith(
      '/api/v1/environments/lab/site/inventory?product=sample',
      expect.objectContaining({ method: 'GET' }),
    )
    const headers = screen.getAllByRole('columnheader').map((th) => th.textContent)
    const targets = [/host-a/, /host-b/].map(
      (host) => within(row(host)).getAllByRole('cell')[headers.indexOf('回滚到')].textContent,
    )
    expect(targets).toEqual(expected)
    expect(screen.queryByText('host-c') !== null).toBe(!!target)
  })

  it('计划预览展示实际执行的模板步骤', () => {
    const single = project(
      [item('order', { serviceName: 'web', action: 'install', toVersionId: 'v1' })],
      {
        rolloutPolicies: [
          {
            serviceName: 'web',
            action: 'install',
            toVersionId: 'v1',
            summary: '逐台安装',
            steps: ['检查依赖', '启动服务'],
            tier: 'M2',
            instanceCount: 1,
            batchSize: 1,
            maxConcurrency: 1,
            failureTolerancePercent: 0,
          },
        ],
      },
    )
    renderProject(single, 'precheck')
    fireEvent.click(within(row(/node-order/)).getByRole('button', { name: /展开计划明细/ }))
    expect(screen.getByText(/检查依赖.*启动服务/)).toBeTruthy()
  })

  it('同一服务按动作和版本编号展示分批策略，跳过的行不借用其他组', () => {
    const variants = [
      { action: 'rollback', toVersionId: 'v1', summary: '一版回滚策略' },
      { action: 'rollback', toVersionId: 'v2', summary: '二版回滚策略' },
      { action: 'remove', toVersionId: 'v1', summary: '一版下线策略' },
    ]
    const rolloutPolicies = variants.map((v) => ({
      ...v,
      serviceName: 'web',
      tier: 'M2',
      instanceCount: 1,
      batchSize: 1,
      maxConcurrency: 1,
      failureTolerancePercent: 0,
    }))
    const items = variants.map(({ action, toVersionId }, i) =>
      item('h' + i, {
        seq: i + 1,
        serviceName: 'web',
        action,
        toVersionId,
        scriptName: 'run',
      }),
    )
    items.push(item('h3', { ...skip, seq: 4, serviceName: 'web', toVersionId: 'v1' }))
    renderProject(project(items, { scenario: 'rollback', rolloutPolicies }), 'precheck')
    for (let i = 0; i < items.length; i++) {
      fireEvent.click(
        within(row(new RegExp('node-h' + i))).getByRole('button', { name: /展开计划明细/ }),
      )
      const shown = screen.queryAllByText(/版(回滚|下线)策略/)
      expect(shown.map((el) => el.textContent)).toEqual(
        i < variants.length ? [variants[i].summary] : [],
      )
      fireEvent.click(screen.getByRole('button', { name: /收起计划明细/ }))
    }
  })

  it('数据库、容器和带端口主机显示可读目标，定位仍用原始标识', () => {
    const rows = planRows(
      project([
        item('db', { targetKind: 'database', targetKey: 'database:orders/main-db' }),
        item('api', { targetKind: 'container', targetKey: 'container:orders/api' }),
        item('host', { targetKind: 'host', targetKey: '::1', port: 8011 }),
        item('raw', { targetKind: 'external', targetKey: 'container:orders/api' }),
        item('other', { targetKind: 'container', targetKey: 'container:orders/api' }),
        item('db', { targetKind: 'database', targetKey: 'database:orders/db' }),
        item('db', { targetKind: 'database', targetKey: 'database:orders/area/db' }),
        item('db', { targetKind: 'host', targetKey: 'db' }),
      ]),
    )
    expect(rows.map((r) => r.target)).toEqual([
      '数据库 · main-db',
      '容器',
      '[::1]:8011',
      'container:orders/api',
      '容器 · api',
      '数据库',
      '数据库 · area/db',
      'db',
    ])
    expect(rows[0].targetKey).toBe('database:orders/main-db')
    expect(rows[1].targetKey).toBe('container:orders/api')
  })

  it('计划项按自身标记区分人工回退、普通不变和扩容跳过，不解析说明文字', () => {
    const db = { ...skip, targetKind: 'database', serviceName: 'orders' }
    const rows = planRows(
      project(
        [
          item('a', { ...db, manualRollback: true, reason: '需要人工执行' }),
          item('b', { ...db, reason: noRollback }),
          item('c', { ...skip, warning: true, reason: '规划已移除实例' }),
          item('d', { ...skip, targetKind: 'external', reason: missing }),
        ],
        { skippedRollbackDatabases: ['orders'], warnings: [missing] },
      ),
    )
    expect(rows.map((r) => r.status)).toEqual(['skipped', 'unchanged', 'skipped', 'unchanged'])
    expect(rows[3].target).toBe('node-d')
  })

  it('逐项说明当前版本或跨版本链缺脚本，普通不变、取消和未开始各自计数', async () => {
    const db = {
      ...skip,
      targetKind: 'database',
      manualRollback: true,
      fromVersion: '1.2.0',
      toVersion: '1.0.0',
    }
    renderProject(
      project(
        [
          item('db-current', { ...db, reason: noRollback }),
          item('db-middle', { ...db, reason: noRollback + '（1.1.0）' }),
          item('unchanged', { ...skip, reason: '当前已是目标版本，无需回滚' }),
          item('stopped', {
            action: 'rollback',
            executionStatus: 'cancelled',
            toVersionId: 'target',
          }),
          item('waiting', {
            action: 'rollback',
            tier: 'M3',
            scriptName: 'undo-current.sql',
            toVersionId: 'target',
          }),
        ],
        {
          scenario: 'rollback',
          skippedRollbackDatabases: ['db-current', 'db-middle', 'db-current'],
        },
      ),
      'precheck',
    )

    expect(screen.getByRole('alert').textContent).toBe(
      '回滚不会回退以下数据库：db-current、db-middle',
    )
    expect(row(/db-current/).textContent).toContain(noRollback)
    expect(row(/db-middle/).textContent).toContain(noRollback + '（1.1.0）')
    expect(row(/db-middle/).textContent).toContain('已跳过')
    expect(row(/db-middle/).textContent).not.toMatch(/不变|成功|已取消|未开始/)
    expect(row(/unchanged/).textContent).toContain('不变')
    expect(row(/waiting/).textContent).toContain('undo-current.sql')
    expect(screen.getByText(/不变 1 项，跳过 2 项$/)).toBeTruthy()

    fireEvent.click(screen.getByRole('link', { name: /deploy_run/ }))
    const progress = await screen.findByRole('img', { name: /已跳过 2/ })
    expect(progress.getAttribute('aria-label')).toBe('已跳过 2、不变 1、已取消 1、未开始 1')
    expect(row(/db-current/).textContent).not.toMatch(/不变|成功|通过|已取消|未开始/)
    expect(row(/db-middle/).textContent).toContain(noRollback + '（1.1.0）')
    fireEvent.click(screen.getByRole('radio', { name: '蜂窝视图' }))
    const cell = screen.getByRole('gridcell', { name: /db-middle.*，已跳过/ })
    fireEvent.mouseEnter(cell)
    expect(screen.getByRole('grid').textContent).toContain(noRollback + '（1.1.0）')
    expect(screen.getByRole('gridcell', { name: /unchanged.*，不变/ })).toBeTruthy()
    expect(screen.getByRole('gridcell', { name: /stopped.*，已取消/ })).toBeTruthy()
    expect(screen.getByRole('button', { name: /已跳过\s*2/ })).toBeTruthy()
    pickTier('核心')
    expect(screen.getAllByRole('gridcell')).toHaveLength(4)
    expect(screen.getByRole('img', { name: /已跳过 2/ }).getAttribute('aria-label')).toBe(
      '已跳过 2、不变 1、已取消 1',
    )
  })

  it('只按主机展示卸载脚本来源，整服务缺失只显示下线警告及后端跳过记录', async () => {
    // 分栏卡片在 1280 宽视口的可用宽度，触发 DataTable 收起次要列。
    vi.spyOn(HTMLElement.prototype, 'clientWidth', 'get').mockReturnValue(700)
    renderProject(
      project(
        [
          item('a', { ...remove, fromVersion: '1.0.0', scriptName: 'clean-blue' }),
          item('b', { ...remove, fromVersion: '1.1.0', scriptName: 'clean-green' }),
          item('c', { ...remove, fromVersion: '1.2.0' }),
          deletedService,
        ],
        { warnings: [missing, missing] },
      ),
      'precheck',
    )
    const checkSources = () => {
      expect(row(/node-a/).textContent).toMatch(/1\.0\.0.*clean-blue/)
      expect(row(/node-b/).textContent).toMatch(/1\.1\.0.*clean-green/)
      expect(row(/node-b/).textContent).not.toMatch(/9\.9\.9|clean-blue/)
      expect(row(/node-c/).textContent).toContain('需手工下线')
      expect(row(/legacy/).textContent).toContain('已跳过')
      expect(row(/legacy/).textContent).not.toMatch(/service:legacy|不变|成功|通过/)
      expect(screen.getAllByRole('status').filter((el) => el.textContent === missing)).toHaveLength(
        1,
      )
      expect(confirmButton()).toBeNull()
    }
    checkSources()
    fireEvent.click(screen.getByRole('link', { name: /deploy_run/ }))
    await screen.findByRole('img', { name: /已跳过 1/ })
    checkSources()
    fireEvent.click(screen.getByRole('radio', { name: '蜂窝视图' }))
    expect(screen.getByRole('gridcell', { name: /legacy，已跳过/ })).toBeTruthy()
    for (const [host, source] of [
      [/node-a/, '现网版本 1.0.0 · 卸载脚本 clean-blue'],
      [/node-b/, '现网版本 1.1.0 · 卸载脚本 clean-green'],
    ] as const) {
      fireEvent.mouseEnter(screen.getByRole('gridcell', { name: host }))
      expect(screen.getByRole('grid').textContent).toContain(source)
      expect(screen.getByRole('grid').textContent).not.toContain('9.9.9')
    }
  })

  it('窄栏仍展示整链跳过理由，按真实状态拆分失败、取消、人工跳过与待核对', () => {
    vi.spyOn(HTMLElement.prototype, 'clientWidth', 'get').mockReturnValue(700)
    const reason = noRollback + '（1.1.0）'
    renderProject(
      project(
        [
          item('db', { ...skip, reason, targetKind: 'database', manualRollback: true }),
          item('aborted', { executionStatus: 'cancelled', allowedActions: ['skip'] }),
          item('failed', { executionStatus: 'failed', lastError: '执行异常' }),
          item('skipped', { executionStatus: 'skipped', waived: true, checkStatus: 'waived' }),
          item('unknown', { executionStatus: 'unconfirmed' }),
          manual,
        ],
        {
          summary: {
            totalItems: 6,
            executableItems: 5,
            skippedItems: 1,
            succeededItems: 0,
            failedItems: 1,
            cancelledItems: 1,
            runningItems: 0,
            unconfirmedItems: 1,
            waivedItems: 1,
            checksPassed: 1,
            checksFailed: 0,
            checksPending: 4,
            checksUnconfigured: 0,
            checksSkipped: 0,
            checksWaived: 0,
            canAccept: false,
          },
        },
      ),
    )
    expect(row(/node-db/).textContent).toContain(reason)
    expect(
      screen.getByRole('img', { name: '已跳过 2、已取消 1、失败 1、待核对 1、待人工确认 1' }),
    ).toBeTruthy()
    fireEvent.click(screen.getByRole('radio', { name: '蜂窝视图' }))
    const cancelled = screen.getByRole('button', { name: /已取消\s*1/ })
    fireEvent.click(cancelled)
    expect(cancelled.getAttribute('aria-pressed')).toBe('false')
    expect(screen.getByRole('button', { name: /已跳过\s*2/ }).getAttribute('aria-pressed')).toBe(
      'true',
    )
    expect(screen.getAllByRole('gridcell')).toHaveLength(6)
  })

  it.each<[boolean, boolean, PlanItem]>([
    [false, false, manual],
    [true, true, manual],
    [true, false, { ...manual, action: 'upgrade', allowedActions: [] }],
    [true, false, { ...manual, executionStatus: 'pending', allowedActions: [] }],
    [true, false, { ...manual, scriptName: 'uninstall', allowedActions: [] }],
    [true, false, { ...manual, waived: true, allowedActions: [] }],
  ])('限制确认入口，执行权限 %s，工程只读 %s，计划项 %#', (canExec, readOnly, planItem) => {
    renderProject(project([planItem], { readOnly }), 'deploy_run', canExec)
    expect(confirmButton()).toBeNull()
    expect(fetch).not.toHaveBeenCalled()
  })

  it('手工下线的理由选填，确认后重读详情，清除旧提示并保留其他服务的警告', async () => {
    const data = project([manual], { status: 'running', warnings: [missing] })
    const refreshed = { ...data, status: 'pending_acceptance', planItems: [removed] }
    vi.mocked(fetch)
      .mockResolvedValueOnce(Response.json(refreshed))
      .mockResolvedValueOnce(Response.json(refreshed))
    renderProject(data)
    expect(row(/node-manual/).textContent).toContain('需手工下线')
    expect(screen.getByRole('img', { name: '待人工确认 1' })).toBeTruthy()
    fireEvent.click(screen.getByRole('radio', { name: '蜂窝视图' }))
    expect(screen.getByRole('gridcell', { name: /web（node-manual），待人工确认/ })).toBeTruthy()
    expect(screen.getByRole('button', { name: /待人工确认\s*1/ })).toBeTruthy()
    fireEvent.click(screen.getByRole('radio', { name: '表格视图' }))
    fireEvent.click(screen.getByRole('button', { name: '确认已下线' }))
    const dialog = within(await screen.findByRole('dialog'))
    expect(dialog.getByText(/确认“web（node-manual）”/)).toBeTruthy()
    expect(dialog.getByPlaceholderText('可以不填；填了会记进审计日志')).toBeTruthy()
    expect(fetch).not.toHaveBeenCalled()
    fireEvent.change(dialog.getByRole('textbox'), { target: { value: ' 已核实服务停止 ' } })
    fireEvent.click(dialog.getByRole('button', { name: '确认已下线' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(fetch).toHaveBeenNthCalledWith(
      1,
      url + '/actions/confirm-removed',
      expect.objectContaining({
        method: 'POST',
        body: JSON.stringify({
          planItemId: 'manual',
          reason: '已核实服务停止',
          stepKey: 'deploy_run',
          expectedExecutionRunId: '',
          expectedVerifyRunId: '',
          expectedAttemptCount: 0,
        }),
      }),
    )
    expect(fetch).toHaveBeenNthCalledWith(2, url, expect.objectContaining({ method: 'GET' }))
    expect(confirmButton()).toBeNull()
    expect(row(/node-manual/).textContent).toContain('已核实服务停止')
    expect(screen.getByRole('img', { name: '成功 1' })).toBeTruthy()
    expect(screen.getByText(missing)).toBeTruthy()
    expect(document.body.textContent).not.toMatch(/确认已下线|需手工下线|待人工确认/)
    fireEvent.click(screen.getByRole('radio', { name: '蜂窝视图' }))
    fireEvent.mouseEnter(screen.getByRole('gridcell', { name: /web（node-manual），成功/ }))
    expect(screen.getByRole('grid').textContent).not.toContain(prompt)
    fireEvent.click(screen.getByRole('link', { name: /precheck/ }))
    await screen.findByText('计划预览')
    expect(row(/node-manual/).textContent).not.toMatch(/确认已下线|需手工下线|待人工确认/)
    fireEvent.click(screen.getByRole('link', { name: /verify/ }))
    await screen.findByText('查看检查项')
    expect(row(/node-manual/).textContent).not.toMatch(/确认已下线|需手工下线|待人工确认|通过/)
  })

  it.each([
    ['核对状态', 'reconcile'],
    ['确认成功', 'confirm-succeeded'],
    ['放弃处理', 'abandon-item'],
  ])('%s 带上打开弹窗时的步骤、运行和尝试次数', async (label, action) => {
    const target = item('api', {
      executionStatus: 'unconfirmed',
      executionId: 'run-2',
      allowedActions: ['reconcile', 'confirm-succeeded', 'abandon-item'],
      attemptCount: 3,
    })
    const data = project([target], { status: 'failed', executionRunId: 'run-2' })
    vi.mocked(fetch).mockImplementation(async () => Response.json(data))
    renderProject(data)
    await pickRow(row(/node-api/), label)
    const dialog = within(await screen.findByRole('dialog'))
    fireEvent.click(dialog.getByRole('button', { name: label }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(fetch).toHaveBeenNthCalledWith(
      1,
      url + '/actions/' + action,
      expect.objectContaining({ method: 'POST' }),
    )
    expect(JSON.parse(String(vi.mocked(fetch).mock.calls[0][1]?.body))).toEqual({
      planItemId: 'api',
      reason: '',
      stepKey: 'deploy_run',
      expectedExecutionRunId: 'run-2',
      expectedVerifyRunId: '',
      expectedAttemptCount: 3,
    })
  })

  it.each([
    ['核对状态', 'reconcile'],
    ['确认成功', 'confirm-succeeded'],
    ['放弃处理', 'abandon-item'],
  ])('%s 只处理本次分发，换制品或换尝试后旧确认失效', async (label, action) => {
    const snapshot = (id: string, attemptCount: number) =>
      project(
        [
          item('api', {
            executionStatus: 'unconfirmed',
            executionId: 'run-2',
            attemptCount: 3,
            allowedActions: ['reconcile', 'confirm-succeeded', 'abandon-item'],
            pendingPrerequisite: {
              kind: 'sendArtifact',
              name: '分发',
              targetId: id,
              attemptCount,
              filename: id + '.tgz',
              artifactId: 'bundle',
              count: 2,
            },
          }),
        ],
        { status: 'failed', executionRunId: 'run-2' },
      )
    const client = renderProject(snapshot('first', 1))
    const open = async () => {
      await pickRow(row(/node-api/), label)
      return within(await screen.findByRole('dialog'))
    }
    for (const [to, attempt] of [
      ['second', 1],
      ['second', 2],
    ] as const) {
      await open()
      client.setQueryData(deliveryKeys.project('lab', 'p1'), snapshot(to, attempt))
      await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    }
    expect(fetch).not.toHaveBeenCalled()
    vi.mocked(fetch).mockImplementation(async () => Response.json(snapshot('third', 1)))
    const dialog = await open()
    expect(dialog.getByText(/second\.tgz/)).toBeTruthy()
    expect(dialog.getByText(/共 2 个前置步骤待核对/)).toBeTruthy()
    expect(dialog.queryByText(/将更新现网台账|自动更新现网台账/)).toBeNull()
    fireEvent.click(dialog.getByRole('button', { name: label }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(fetch).toHaveBeenNthCalledWith(
      1,
      url + '/actions/' + action,
      expect.objectContaining({ method: 'POST' }),
    )
    expect(JSON.parse(String(vi.mocked(fetch).mock.calls[0][1]?.body))).toMatchObject({
      planItemId: 'api',
      expectedExecutionRunId: 'run-2',
      expectedAttemptCount: 3,
      expectedPrerequisiteTargetId: 'second',
      expectedPrerequisiteAttemptCount: 2,
    })
  })

  it('其他人已确认时，事件触发详情重读并收起仍打开的确认框', async () => {
    vi.mocked(fetch).mockResolvedValueOnce(Response.json(project([removed])))
    renderProject(project([manual], { status: 'running' }))
    fireEvent.click(screen.getByRole('button', { name: '确认已下线' }))
    await screen.findByRole('dialog')
    events.dispatchEvent(new MessageEvent('item.removed_confirmed', { data: '{}' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(confirmButton()).toBeNull()
    expect(fetch).toHaveBeenCalledTimes(1)
    expect(fetch).toHaveBeenCalledWith(url, expect.objectContaining({ method: 'GET' }))
  })
})

describe('交付工程调测豁免', () => {
  const failed = item('api', {
    allowedActions: ['waive'],
    executionStatus: 'failed',
    checkStatus: 'failed',
    waived: true,
    attemptCount: 2,
    waiveReason: '上次仅豁免执行',
    checkDetails: {
      checks: [
        { ...outcome, checkIndex: 0, name: '端口', passed: true },
        { ...outcome, checkIndex: 1, name: '订单进程', passed: false },
      ],
    },
  })
  const state = project([failed], {
    status: 'verify_failed',
    currentStep: 'verify',
    executionRunId: 'exe-1',
    verifyRunId: 'verify-1',
    allowedActions: ['verify'],
  })
  const button = () => within(row(/node-api/)).queryByRole('button', { name: '豁免' })

  it.each(['verify', 'deploy_run'])('%s 的新检查失败可以单独豁免并重读最新结果', async (step) => {
    const updated = {
      ...state,
      planItems: [{ ...failed, checkStatus: 'waived', allowedActions: [] }],
    }
    vi.mocked(fetch)
      .mockResolvedValueOnce(Response.json(updated))
      .mockResolvedValueOnce(Response.json(updated))
    renderProject(state, step)
    if (step === 'verify') {
      const line = row(/node-api/).textContent
      expect(line).toContain('不通过')
      // 原因在顶部写一次，行里不重复
      expect(screen.getByRole('alert').textContent).toContain('没有通过：订单进程')
      expect(line).not.toContain('订单进程')
      expect(line).not.toMatch(/上次仅豁免执行|not-for-display/)
    }
    fireEvent.click(button()!)
    const dialog = within(await screen.findByRole('dialog'))
    expect(dialog.getByText(/api（node-api）/)).toBeTruthy()
    expect(dialog.getByText(/只豁免本次调测/)).toBeTruthy()
    fireEvent.change(dialog.getByRole('textbox'), { target: { value: ' 已人工复核 ' } })
    fireEvent.click(dialog.getByRole('button', { name: '豁免' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(fetch).toHaveBeenNthCalledWith(
      1,
      url + '/actions/waive',
      expect.objectContaining({ method: 'POST' }),
    )
    expect(JSON.parse(String(vi.mocked(fetch).mock.calls[0][1]?.body))).toEqual({
      planItemId: 'api',
      reason: '已人工复核',
      stepKey: 'verify',
      expectedExecutionRunId: 'exe-1',
      expectedVerifyRunId: 'verify-1',
      expectedAttemptCount: 2,
    })
    expect(fetch).toHaveBeenNthCalledWith(2, url, expect.objectContaining({ method: 'GET' }))
    expect(button()).toBeNull()
  })

  it.each<[boolean, DeliveryProject]>([
    [false, state],
    [true, { ...state, readOnly: true }],
    [true, { ...state, planItems: [{ ...failed, allowedActions: undefined }] }],
    [
      true,
      { ...state, planItems: [{ ...failed, executionStatus: 'running', allowedActions: [] }] },
    ],
    [true, { ...state, planItems: [{ ...failed, action: 'skip', allowedActions: [] }] }],
    [true, { ...state, planItems: [{ ...failed, checkStatus: 'waived', allowedActions: [] }] }],
  ])('只读或当前检查已豁免不允许重复操作 %#', (canExec, data) => {
    renderProject(data, 'verify', canExec)
    expect(button()).toBeNull()
    expect(fetch).not.toHaveBeenCalled()
  })

  it.each([
    { action: 'install', executionStatus: 'succeeded' },
    { action: 'check', executionStatus: 'skipped' },
  ])('通用标记不代替本轮检查结论 $action', async (kind) => {
    renderProject({ ...state, planItems: [{ ...failed, ...kind }] }, 'verify')
    const line = row(/node-api/).textContent
    expect(line).toContain('不通过')
    expect(screen.getByRole('alert').textContent).toContain('没有通过：订单进程')
    expect(line).not.toMatch(/上次仅豁免执行|not-for-display/)
    fireEvent.click(button()!)
    expect(within(await screen.findByRole('dialog')).getByText(/只豁免本次调测/)).toBeTruthy()
  })

  it('只有内核取消状态可按已取消显示和跳过，未知值不能被当成有效结果', () => {
    renderProject(
      project(
        [
          item('aborted', { executionStatus: 'cancelled', allowedActions: ['skip'] }),
          item('old', { executionStatus: 'canceled' }),
          item('foreign', { executionStatus: 'success' }),
          item('warn', { executionStatus: 'succeeded_with_warnings' }),
        ],
        { status: 'stopped' },
      ),
    )
    expect(row(/node-aborted/).textContent).toContain('已取消')
    expect(within(row(/node-aborted/)).getByRole('button', { name: '跳过' })).toBeTruthy()
    expect(row(/node-old/).textContent).toContain('canceled')
    expect(row(/node-foreign/).textContent).toContain('success')
    expect(row(/node-warn/).textContent).toContain('有告警的成功')
    expect(screen.getAllByRole('button', { name: '跳过' })).toHaveLength(1)
    expect(fetch).not.toHaveBeenCalled()
  })

  const check = { action: 'check', executionStatus: 'skipped' }
  const checks = [
    item('api', { ...check, allowedActions: ['skip'] }),
    item('logs', { ...check, dependsOn: ['api'], checkStatus: 'passed' }),
    item('dns', { ...check, checkStatus: 'waived', waived: true }),
    item('worker', { ...check, checkStatus: 'skipped', waived: true }),
    item('queue', { ...check, checkStatus: 'unconfigured' }),
  ]
  const dialing = project(checks, {
    scenario: 'dialingTest',
    currentStep: 'execute',
    allowedActions: ['verify'],
    stepTree: project([]).stepTree?.map((node) =>
      node.key === 'deploy_run' ? { ...node, key: 'execute' } : node,
    ),
    summary: {
      totalItems: 5,
      executableItems: 0,
      skippedItems: 0,
      succeededItems: 0,
      failedItems: 0,
      cancelledItems: 0,
      runningItems: 0,
      unconfirmedItems: 0,
      waivedItems: 0,
      checksPassed: 1,
      checksFailed: 0,
      checksPending: 1,
      checksUnconfigured: 1,
      checksSkipped: 1,
      checksWaived: 1,
      canAccept: false,
    },
  })

  it('独立调测使用唯一调测入口，生产首次确认环境和版本，不出现部署策略', async () => {
    const state = { ...dialing, executionRevision: 'checked', allowedActions: ['verify'] }
    renderProject(state, 'execute', true, true)
    expect(screen.queryByRole('button', { name: '开始执行' })).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: '执行调测' }))
    const confirmation = within(await screen.findByRole('dialog'))
    expect(confirmation.queryByText(msg.delivery.detail.strategy)).toBeNull()
    expect(fetch).not.toHaveBeenCalled()
    const active = { ...state, planFrozen: true, status: 'verifying', allowedActions: ['stop'] }
    vi.mocked(fetch)
      .mockResolvedValueOnce(Response.json(active))
      .mockResolvedValueOnce(Response.json(active))
    fireEvent.change(confirmation.getByRole('textbox'), { target: { value: '生产区' } })
    fireEvent.click(confirmation.getByRole('button', { name: '执行调测' }))
    await waitFor(() => expect(screen.getByRole('button', { name: '停止执行' })).toBeTruthy())
    const request = vi.mocked(fetch).mock.calls[0]!
    expect(request[0]).toBe(url + '/actions/verify')
    expect(JSON.parse(String(request[1]?.body))).toEqual({
      confirmEnvironment: '生产区',
      expectedExecutionRevision: 'checked',
    })
  })

  it('独立调测失败后可以重测，选中一层时汇总只算这一层，别的层失败仍写在最上面', async () => {
    const data = {
      ...dialing,
      status: 'verify_failed',
      allowedActions: ['verify'],
      planItems: [
        item('api', { ...check, tier: 'M1', checkStatus: 'failed', allowedActions: ['waive'] }),
        item('worker', { ...check, tier: 'M3', checkStatus: 'passed' }),
      ],
      summary: {
        ...dialing.summary!,
        totalItems: 2,
        checksFailed: 1,
        checksPending: 0,
        checksSkipped: 0,
        checksWaived: 0,
        checksUnconfigured: 0,
      },
    }
    const active = { ...data, status: 'verifying', allowedActions: ['stop'] }
    vi.mocked(fetch)
      .mockResolvedValueOnce(Response.json(active))
      .mockResolvedValueOnce(Response.json(active))
    renderProject(data, 'execute')
    expect(row(/node-api/).textContent).toContain('不通过')
    expect(screen.getByText(/^通过率 50%/)).toBeTruthy()
    expect(tierLinks().map((a) => a.textContent)).toEqual([
      'M1 基础失败 1 0 / 1 失败',
      'M3 外围1 / 1 已完成',
    ])
    pickTier('外围')
    expect(screen.getByRole('heading', { name: /M3 外围/ })).toBeTruthy()
    expect(screen.queryByText('node-api')).toBeNull()
    expect(row(/node-worker/).textContent).toContain('通过')
    fireEvent.click(screen.getByRole('button', { name: /查看 api node-api/ }))
    const failedDetail = within(await screen.findByRole('dialog'))
    expect(failedDetail.getByText('node-api')).toBeTruthy()
    fireEvent.click(failedDetail.getByText('关闭'))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(screen.queryByRole('row', { name: /node-api/ })).toBeNull()
    expect(screen.getByText(/^通过率 100%/)).toBeTruthy()
    fireEvent.click(screen.getByRole('link', { name: /^deploy_run/ }))
    expect(screen.getByText(/^通过率 50%/)).toBeTruthy()
    expect(row(/node-api/)).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: '执行调测' }))
    await waitFor(() => expect(screen.queryByRole('button', { name: '执行调测' })).toBeNull())
    expect(fetch).toHaveBeenNthCalledWith(
      1,
      url + '/actions/verify',
      expect.objectContaining({ method: 'POST' }),
    )
    expect(screen.getByRole('button', { name: '停止执行' })).toBeTruthy()
  })

  it('调测页只突出当前操作，不在多个阶段重复开始执行', () => {
    renderProject(project([item('demo', {})], { allowedActions: ['start', 'verify'] }), 'verify')
    expect(screen.queryByRole('button', { name: '开始执行' })).toBeNull()
    expect(screen.getByRole('button', { name: '执行调测' }).classList.contains('bg-primary')).toBe(
      true,
    )
  })

  it('只调测时可以跳过待调测目标，不影响依赖服务，重读后按实际检查数计算通过率', async () => {
    const updated = {
      ...dialing,
      planItems: [
        {
          ...checks[0],
          checkStatus: 'skipped',
          waived: true,
          waiveReason: '临时维护',
          allowedActions: [],
        },
        ...checks.slice(1),
      ],
      summary: { ...dialing.summary, checksPending: 0, checksSkipped: 2, canAccept: true },
      allowedActions: ['verify'],
    }
    vi.mocked(fetch)
      .mockResolvedValueOnce(Response.json(updated))
      .mockResolvedValueOnce(Response.json(updated))
    renderProject(dialing, 'execute')
    expect(screen.getByText(/^通过率 50%/)).toBeTruthy()
    expect(screen.getByRole('img', { name: /豁免 1/ })).toBeTruthy()
    expect(screen.getByRole('img', { name: /不用检查 1/ })).toBeTruthy()
    expect(screen.getByRole('img', { name: /待检查 1/ })).toBeTruthy()
    expect(row(/node-api/).textContent).toContain('未调测')
    expect(row(/node-queue/).textContent).toContain('未配置检查')
    expect(row(/node-dns/).textContent).toContain('已豁免')
    expect(row(/node-worker/).textContent).toContain('已跳过')
    expect(screen.getAllByRole('button', { name: '跳过' })).toHaveLength(1)
    fireEvent.click(within(row(/node-api/)).getByRole('button', { name: '跳过' }))
    const dialog = within(await screen.findByRole('dialog'))
    expect(dialog.getByText(/跳过“api（node-api）”的调测/)).toBeTruthy()
    expect(dialog.getByText(/不再向这个目标派发检查/)).toBeTruthy()
    expect(dialog.queryByText(/下游服务/)).toBeNull()
    fireEvent.change(dialog.getByRole('textbox'), { target: { value: ' 临时维护 ' } })
    fireEvent.click(dialog.getByRole('button', { name: '跳过' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(fetch).toHaveBeenNthCalledWith(
      1,
      url + '/actions/skip',
      expect.objectContaining({ method: 'POST' }),
    )
    expect(JSON.parse(String(vi.mocked(fetch).mock.calls[0][1]?.body))).toEqual({
      planItemId: 'api',
      reason: '临时维护',
      stepKey: 'execute',
      expectedExecutionRunId: '',
      expectedVerifyRunId: '',
      expectedAttemptCount: 0,
    })
    expect(row(/node-api/).textContent).toContain('临时维护')
    expect(screen.queryByRole('button', { name: '跳过' })).toBeNull()
    expect(screen.getByText(/^通过率 100%/)).toBeTruthy()
    expect(screen.getByRole('img', { name: /(^|、)通过 1/ })).toBeTruthy()
    expect(screen.getByRole('img', { name: /不用检查 2/ })).toBeTruthy()
  })

  it('还没验收时列出要验收的明细，没通过的排最前', () => {
    renderProject(
      {
        ...dialing,
        planItems: [
          { ...checks[0], checkStatus: 'passed' },
          { ...checks[1], checkStatus: 'failed' },
        ],
        currentStep: 'accept',
        stepTree: project([]).stepTree?.map((node) =>
          node.key === 'deploy_run' ? { ...node, key: 'accept' } : node,
        ),
      },
      'accept',
    )
    expect(screen.getByRole('heading', { name: '服务部署与检查明细' })).toBeTruthy()
    const names = screen.getAllByRole('row').map((r) => r.textContent ?? '')
    const at = (key: string) => names.findIndex((text) => text.includes(key))
    expect(at(checks[1].targetKey)).toBeGreaterThan(0)
    expect(at(checks[1].targetKey)).toBeLessThan(at(checks[0].targetKey))
    expect(row(new RegExp(checks[1].targetKey)).textContent).toContain('不通过')
  })

  it('部署后没有检查项，回看调测不提供空命令，也不显示为通过', () => {
    renderProject(
      project([item('api', { executionStatus: 'succeeded', checkStatus: 'unconfigured' })], {
        status: 'pending_acceptance',
        currentStep: 'accept',
        allowedActions: ['accept'],
        summary: {
          ...dialing.summary!,
          totalItems: 1,
          checksPassed: 0,
          checksSkipped: 0,
          checksWaived: 0,
          checksPending: 0,
          checksUnconfigured: 1,
        },
      }),
      'verify',
    )
    expect(screen.queryByText(/^通过率/)).toBeNull()
    expect(screen.queryByRole('img', { name: /(^|、)通过/ })).toBeNull()
    expect(screen.getByRole('img', { name: /未配置检查 1/ })).toBeTruthy()
    expect(screen.queryByRole('button', { name: '执行调测' })).toBeNull()
  })

  it('全部豁免时只展示豁免数量，通过率没有分母', () => {
    renderProject(
      {
        ...dialing,
        planItems: [checks[2]],
        currentStep: 'verify',
        summary: {
          ...dialing.summary!,
          totalItems: 1,
          checksPassed: 0,
          checksPending: 0,
          checksSkipped: 0,
          checksUnconfigured: 0,
        },
      },
      'verify',
    )
    expect(screen.queryByText(/^通过率/)).toBeNull()
    expect(screen.queryByRole('img', { name: /(^|、)通过/ })).toBeNull()
    expect(screen.getByRole('img', { name: /豁免 1/ })).toBeTruthy()
    expect(screen.queryByRole('button', { name: '跳过' })).toBeNull()
  })

  it('跳过时确认具体目标和依赖，未开始执行也提交最初的编号与次数', async () => {
    const plans = [
      item('api', { allowedActions: ['skip'] }),
      item('worker', { dependsOn: ['api'] }),
    ]
    const data = project(plans)
    const updated = {
      ...data,
      planItems: [
        { ...plans[0], executionStatus: 'skipped', waived: true, allowedActions: [] },
        plans[1],
      ],
    }
    vi.mocked(fetch)
      .mockResolvedValueOnce(Response.json(updated))
      .mockResolvedValueOnce(Response.json(updated))
    renderProject(data)
    fireEvent.click(within(row(/node-api/)).getByRole('button', { name: '跳过' }))
    const dialog = within(await screen.findByRole('dialog'))
    expect(dialog.getByText(/跳过“api（node-api）”/)).toBeTruthy()
    expect(dialog.getByText(/下游服务.*worker/)).toBeTruthy()
    fireEvent.click(dialog.getByRole('button', { name: '跳过' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(fetch).toHaveBeenNthCalledWith(
      1,
      url + '/actions/skip',
      expect.objectContaining({ method: 'POST' }),
    )
    expect(JSON.parse(String(vi.mocked(fetch).mock.calls[0][1]?.body))).toEqual({
      planItemId: 'api',
      reason: '',
      stepKey: 'deploy_run',
      expectedExecutionRunId: '',
      expectedVerifyRunId: '',
      expectedAttemptCount: 0,
    })
    expect(within(row(/node-api/)).queryByRole('button', { name: '跳过' })).toBeNull()
  })

  it('只在确认期间重读工程，另一位操作员已豁免时自动收起', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
    try {
      vi.mocked(fetch).mockResolvedValueOnce(
        Response.json({
          ...state,
          planItems: [{ ...failed, checkStatus: 'waived', allowedActions: [] }],
        }),
      )
      renderProject(state, 'verify')
      await act(async () => {
        await vi.advanceTimersByTimeAsync(10000)
      })
      expect(fetch).not.toHaveBeenCalled()
      fireEvent.click(button()!)
      await screen.findByRole('dialog')
      await act(async () => {
        await vi.advanceTimersByTimeAsync(10000)
      })
      await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
      await act(async () => {
        await vi.advanceTimersByTimeAsync(20000)
      })
      expect(fetch).toHaveBeenCalledTimes(1)
      expect(fetch).toHaveBeenCalledWith(url, expect.objectContaining({ method: 'GET' }))
      expect(button()).toBeNull()
    } finally {
      vi.useRealTimers()
    }
  })

  it.each([
    { currentStep: 'precheck' },
    { verifyRunId: 'verify-2' },
    { executionRunId: 'exe-2' },
    { planItems: [{ ...failed, attemptCount: 3 }] },
    { planItems: [{ ...failed, checkStatus: 'waived', allowedActions: [] }] },
  ])('重读发现其他人已重试或处理，关闭未提交的对话框 %#', async (change) => {
    const client = renderProject(state, 'verify')
    fireEvent.click(button()!)
    await screen.findByRole('dialog')
    client.setQueryData(deliveryKeys.project('lab', 'p1'), { ...state, ...change })
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(fetch).not.toHaveBeenCalled()
  })
})

describe('首页人工下线定位', () => {
  const permissions = ['delivery.project:read', 'delivery.project:execute', 'observe.metric:read']
  const calls = () => vi.mocked(fetch).mock.calls
  const current = () => document.querySelector("tr[aria-current='true']")
  function open(data: DeliveryProject, opts: { readOnly?: boolean; query?: string } = {}) {
    vi.mocked(fetch).mockImplementation(async (input) => {
      const path = String(input)
      if (path.includes('me/navigation')) {
        return Response.json({
          environmentId: 'lab',
          permissions: opts.readOnly ? ['delivery.project:read'] : permissions,
        })
      }
      if (path === url) return Response.json(data)
      throw new Error(path)
    })
    // 普通工程缓存故意与当前行不同，深链必须重新读取。
    renderProject(project([removed]), 'deploy_run?' + (opts.query ?? 'item=manual'))
  }

  it('直接按本工程的下线资格定位，不翻查待办、打开确认框或提交命令', async () => {
    open(
      project([
        ...Array.from({ length: 23 }, (_, i) =>
          item('other' + i, { ...remove, executionStatus: 'pending_manual_confirm' }),
        ),
        manual,
      ]),
    )
    await waitFor(() => expect(current()?.textContent).toContain('node-manual'))
    expect(document.activeElement).toBe(current())
    expect(calls().some(([path]) => String(path).includes('/overview/attention'))).toBe(false)
    expect(calls().every(([, opts]) => opts?.method === 'GET')).toBe(true)
    expect(screen.queryByRole('dialog')).toBeNull()
  })

  it('台账不再匹配时，深链不突出旧行或显示该行的确认操作', async () => {
    open(project([{ ...manual, allowedActions: [] }]))
    await screen.findByText(/此下线事项已失效/)
    expect(current()).toBeNull()
    expect(confirmButton()).toBeNull()
    expect(calls().every(([, opts]) => opts?.method === 'GET')).toBe(true)
  })

  it.each([
    ['已完成', project([removed])],
    ['已豁免', project([{ ...manual, waived: true, allowedActions: [] }])],
    ['有脚本', project([{ ...manual, scriptName: 'uninstall', allowedActions: [] }])],
    ['跨环境', project([{ ...manual, envId: 'other' }])],
    ['其他工程', project([{ ...manual, projectId: 'p2' }])],
    ['非主机', project([{ ...manual, targetKind: 'container', allowedActions: [] }])],
    ['已验收', project([manual], { status: 'accepted' })],
  ] as const)('%s时不按服务名回退', async (_, data) => {
    open(data)
    await screen.findByText(/此下线事项已失效/)
    expect(current()).toBeNull()
    expect(confirmButton()).toBeNull()
    expect(calls().some(([path]) => String(path).includes('/overview/attention'))).toBe(false)
  })

  it('权限重新读取后为只读时不暴露确认操作', async () => {
    open(project([manual]), { readOnly: true })
    await screen.findByText(/当前仅可查看工程/)
    expect(current()).toBeNull()
    expect(confirmButton()).toBeNull()
    expect(calls().some(([path]) => String(path).includes('/overview/attention'))).toBe(false)
  })

  it.each(['item=manual&item=other', 'item=', 'item=not-found'])(
    '无效标识不选择任意行 %s',
    async (query) => {
      open(project([manual]), { query })
      await screen.findByText(/此下线事项已失效/)
      expect(current()).toBeNull()
      expect(screen.queryByRole('dialog')).toBeNull()
      expect(calls().every(([, opts]) => opts?.method === 'GET')).toBe(true)
    },
  )
})

describe('验收步骤报告同版本关联回读', () => {
  const accepted = () =>
    project([], {
      status: 'accepted',
      readOnly: true,
      currentStep: 'accept',
      acceptanceReportId: 'rep-1',
      stepTree: ['scene_confirm', 'precheck', 'deploy_run', 'verify', 'accept'].map((key) => ({
        key,
        label: key,
        description: '',
        status: 'done',
        gateSatisfied: true,
      })),
    })

  it('验收页分列显示已取消与失败，取消项不计入失败', () => {
    const data = project([item('abort', { executionStatus: 'cancelled' })], {
      status: 'stopped',
      currentStep: 'accept',
      stepTree: accepted().stepTree,
      summary: {
        totalItems: 1,
        executableItems: 1,
        skippedItems: 0,
        succeededItems: 0,
        failedItems: 0,
        cancelledItems: 1,
        runningItems: 0,
        unconfirmedItems: 0,
        waivedItems: 0,
        checksPassed: 0,
        checksFailed: 0,
        checksPending: 1,
        checksUnconfigured: 0,
        checksSkipped: 0,
        checksWaived: 0,
        canAccept: false,
        acceptBlocker: '存在 1 项已取消，请重试或核实后跳过',
      },
    })
    renderProject(data, 'accept')
    expect(descValue('失败')).toBe('0')
    expect(descValue('已取消')).toBe('1')
    expect(screen.queryByRole('button', { name: '验收' })).toBeNull()
  })

  it.each([{ id: 'not-current' }, { planDigest: 'wrong' }])(
    '工程只展示当前计划的封存报告 %o',
    async (mismatch) => {
      vi.mocked(fetch).mockResolvedValueOnce(
        Response.json({
          id: 'rep-1',
          projectId: 'p1',
          envId: 'lab',
          planDigest: 'sample-digest',
          reportDigest: 'old-report',
          snapshot: { items: [] },
          ...mismatch,
        }),
      )
      renderProject(accepted(), 'accept')
      await screen.findByText(/未能核对这条交付记录的验收报告/)
      expect(screen.queryByRole('button', { name: /导出报告|记录签收/ })).toBeNull()
      expect(screen.queryByText('old-report')).toBeNull()
    },
  )

  function signoffFixture(alreadySigned = false) {
    const data = accepted()
    const report = {
      id: 'rep-1',
      projectId: 'p1',
      envId: 'lab',
      product: 'sample',
      scenario: 'upgrade',
      version: '9.9.9',
      planDigest: 'sample-digest',
      reportDigest: 'report-digest',
      acceptedBy: '验收人',
      snapshot: { items: [] },
    }
    const requests: RequestInit[] = []
    let signature = {}
    vi.mocked(fetch).mockImplementation(async (input, init) => {
      const path = String(input)
      if (path === url + '/acceptance-report/signoff' && init?.method === 'POST') {
        requests.push(init)
        const { signedBy, signoffNote } = JSON.parse(String(init.body))
        const signedAt = '2026-12-20T07:10:00Z'
        if (alreadySigned) {
          signature = { signedBy: '客户乙', signoffNote: '同事已签收', signedAt }
          return Response.json({ error: '已完成客户签收' }, { status: 422 })
        }
        signature = { signedBy, signoffNote, signedAt }
        return Response.json({ ...report, ...signature })
      }
      if (path === url + '/acceptance-report') return Response.json({ ...report, ...signature })
      if (path === url) return Response.json(data)
      return Response.json({ items: [] })
    })
    renderProject(data, 'accept')
    return requests
  }

  it('签收按接口字段提交备注，重新打开的报告能读到备注，不能重复签收', async () => {
    const requests = signoffFixture()
    fireEvent.click(await screen.findByRole('button', { name: '记录签收' }))
    const dialog = within(await screen.findByRole('dialog'))
    const name = dialog.getByRole('textbox', { name: /签收人/ })
    const note = dialog.getByRole('textbox', { name: /签收说明/ })
    const submit = dialog.getByRole('button', { name: '记录签收' })
    expect(name.getAttribute('maxlength')).toBe('128')
    expect(note.getAttribute('maxlength')).toBe('500')
    fireEvent.change(name, { target: { value: '   ' } })
    fireEvent.click(submit)
    await dialog.findByText('请输入签收人')
    expect(requests).toHaveLength(0)
    fireEvent.change(name, { target: { value: '  客户甲 ' } })
    fireEvent.change(note, { target: { value: ' 业务回归已核对\n确认签收  ' } })
    fireEvent.click(submit)
    fireEvent.click(submit)
    await waitFor(() => expect(requests).toHaveLength(1))
    expect(JSON.parse(String(requests[0].body))).toEqual({
      signedBy: '客户甲',
      signoffNote: '业务回归已核对\n确认签收',
    })
    expect(new Headers(requests[0].headers).get('Idempotency-Key')).toBeTruthy()
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    const savedNote = await screen.findByText('业务回归已核对 确认签收')
    expect(savedNote.textContent).toBe('业务回归已核对\n确认签收')
    expect(savedNote.classList.contains('whitespace-pre-wrap')).toBe(true)
    expect(descValue('签收人')).toContain('客户甲')
    expect(requests).toHaveLength(1)
    expect(screen.queryByRole('button', { name: '记录签收' })).toBeNull()
  })

  it('另一位操作员先签收时回读当前报告，关闭表单且不重发', async () => {
    const requests = signoffFixture(true)
    fireEvent.click(await screen.findByRole('button', { name: '记录签收' }))
    const dialog = within(await screen.findByRole('dialog'))
    fireEvent.change(dialog.getByRole('textbox', { name: /签收人/ }), {
      target: { value: '客户甲' },
    })
    fireEvent.click(dialog.getByRole('button', { name: '记录签收' }))
    await screen.findByText('同事已签收')
    screen.getByText('客户乙')
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(requests).toHaveLength(1)
    expect(JSON.parse(String(requests[0].body))).toEqual({ signedBy: '客户甲' })
    expect(screen.queryByRole('button', { name: '记录签收' })).toBeNull()
  })

  it('验收步骤展示台账/现网入口、计划与清单摘要及固化服务部署明细', async () => {
    vi.mocked(fetch).mockImplementation(async (input) => {
      const path = String(input)
      if (path.endsWith('/acceptance-report')) {
        return Response.json({
          id: 'rep-1',
          projectId: 'p1',
          envId: 'lab',
          product: 'sample',
          scenario: 'upgrade',
          versionId: 'target',
          version: '9.9.9',
          manifestDigest: 'manifest-sha-88',
          planDigest: 'sample-digest',
          reportDigest: 'report-sha-88',
          executor: 'ops',
          acceptedBy: '审核人',
          acceptedAt: '2026-12-20T07:00:00Z',
          signedBy: '客户甲',
          signoffNote: '升级验收通过',
          snapshot: {
            waivers: [
              {
                id: 'sealed',
                stepKey: 'verify',
                reason: '封存豁免依据',
                actorId: 'ops',
                createdAt: '2026-12-20T06:55:00Z',
              },
            ],
            items: [
              item('web', {
                action: 'upgrade',
                fromVersion: '1.0.0',
                toVersion: '9.9.9',
                templateRef: 'tpl-web',
                templateVersion: 'tpl-v9',
                artifactDigest: 'art-digest-1234567890',
                executionStatus: 'succeeded',
                checkStatus: 'passed',
                executionId: 'exec-run-9',
                logTargetId: 'exec-target-9',
              }),
            ],
          },
        })
      }
      return Response.json({ items: [] })
    })

    const data = accepted()
    data.waivers = [
      {
        id: 'changed',
        envId: 'lab',
        projectId: 'p1',
        stepKey: 'verify',
        reason: '工程中的另一条豁免',
        actorId: 'tester',
        createdAt: '2026-12-20T06:55:00Z',
      },
    ]
    renderProject(data, 'accept')

    expect(await screen.findByText('升级验收通过')).toBeTruthy()
    expect(screen.getByText('封存豁免依据')).toBeTruthy()
    expect(screen.queryByText('工程中的另一条豁免')).toBeNull()
    expect(screen.getByRole('link', { name: '查看交付台账' }).getAttribute('href')).toBe(
      '/console/env/lab/delivery/projects/ledger',
    )
    expect(screen.getByRole('link', { name: '查看现网实例' }).getAttribute('href')).toBe(
      '/console/env/lab/delivery/versions/target/instances?service=web',
    )
    expect(screen.getByRole('link', { name: '日志' }).getAttribute('href')).toBe(
      '/console/env/lab/ops/runs/exec-run-9?target=exec-target-9',
    )
    fireEvent.click(screen.getByRole('button', { name: /展开计划明细/ }))
    expect(await screen.findByText('tpl-v9')).toBeTruthy()
    expect(screen.getByText('tpl-web')).toBeTruthy()
  })
})

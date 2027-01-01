import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { findOption } from '@/testing/select'
import { fieldEl } from '@/testing/field'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'

import { TestShell } from '@/testing/shell'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { msg } from '@/i18n'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { groupListKey } from '@/lib/query/hosts'
import { deliveryKeys } from '../../api'
import R from '../../planMessages.json'
import F from '../../sections/foundationMessages.json'
import DB from '@/domain/DatabaseSelect/messages.json'
import { Component } from '../../routes'
import { ConfirmProvider } from '@/kit'

const P = msg.delivery.params

type WriteReq = { method: string; path: string; body: Record<string, unknown> }

function mount(
  options: {
    tab?: 'plan' | 'environment' | 'service' | 'history'
    grants?: string[]
    validationErrors?: string[]
    outdated?: { service: string; versionId?: string; changed: string[] }[]
    withVersion?: boolean
    multiple?: boolean
    registeredPlan?: object
  } = {},
) {
  const qc = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity }, mutations: { retry: false } },
  })
  const env = 'lab'
  const perms = options.grants ?? [
    'delivery.param:read',
    'delivery.project:read',
    'delivery.param:write',
    'cmdb.asset:read',
    'env.settings:read',
  ]
  for (const e of ['lab', 'prod']) {
    qc.setQueryData(authKeys.navigation(e), {
      environmentId: e,
      permissions: perms,
      platformPermissions: [],
      envPermissions: perms,
    })
    const versions =
      options.withVersion === false ? [] : [{ id: 'pv-1', product: 'erp', version: '1.0.0' }]
    if (options.multiple) versions.push({ id: 'pv-2', product: 'erp', version: '2.0.0' })
    for (const version of versions)
      qc.setQueryData(deliveryKeys.versionPage(e, '', '', version.id), {
        items: [version],
        total: 1,
      })
    qc.setQueryData(deliveryKeys.versionPage(e), { items: versions, total: versions.length })
    qc.setQueryData(deliveryKeys.sitePlan(e, 'erp', 'pv-1'), {
      envId: e,
      product: 'erp',
      versionId: 'pv-1',
      bindings: [],
      parameters: [],
      services: [
        { name: 'order-api', tier: 'M2', targetKind: 'host', defaultReplicas: 2 },
        { name: 'auth-svc', tier: 'M1', targetKind: 'host', defaultReplicas: 1 },
      ],
      validationErrors: options.validationErrors,
      outdated: options.outdated,
    })
    qc.setQueryData(groupListKey(e), [])
  }
  qc.setQueryData(authKeys.me, { user: { id: 'u1', isAdmin: true } })
  qc.setQueryData(envKeys.list, [
    { id: 'lab', name: '测试环境' },
    { id: 'prod', name: '生产环境' },
  ])
  const reads: string[] = []
  const writes: WriteReq[] = []

  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: string, init?: RequestInit) => {
      const method = init?.method ?? 'GET'
      const url = new URL(input, 'http://localhost')
      const path = url.pathname + url.search
      if (method === 'GET') {
        reads.push(path)
        if (url.pathname.endsWith('/product-versions/sources')) return Response.json({ items: [] })
        if (options.registeredPlan && url.pathname.endsWith('/site/plan'))
          return Response.json(options.registeredPlan)
        if (url.pathname.endsWith('/database-connections/candidates')) {
          return Response.json({
            items: [
              { id: 'one', name: '现场甲' },
              { id: 'two', name: '现场乙' },
            ],
          })
        }
        if (url.pathname.endsWith('/plan/history')) {
          const older = url.searchParams.has('before')
          const paramKey = older ? 'OLDER_KEY' : 'LATEST_KEY'
          return Response.json({
            items: [
              {
                id: paramKey,
                envId: env,
                scope: 'environment',
                product: 'erp',
                category: 'site_plan',
                paramKey,
                sensitive: false,
                action: 'create',
                createdAt: '2026-01-01T00:00:00Z',
              },
            ],
            nextCursor: older || url.searchParams.has('q') ? undefined : 'older',
          })
        }
        return Response.json({ items: [] })
      }
      const body = JSON.parse(String(init?.body ?? '{}')) as Record<string, unknown>
      writes.push({ method, path, body })
      if (path.endsWith('/database-connections'))
        return Response.json(
          { id: 'db1', name: body.name, revision: 1, hasPassword: true },
          { status: 201 },
        )
      return Response.json({ id: 'saved-1', ...body }, { status: method === 'POST' ? 201 : 200 })
    }),
  )

  const router = createMemoryRouter(
    [{ path: '/console/env/:env/delivery/*', element: <Component /> }],
    {
      initialEntries: [
        `/console/env/${env}/delivery/projects/planning${options.tab && options.tab !== 'plan' ? '/' + options.tab : ''}`,
      ],
    },
  )
  render(
    <TestShell>
      <QueryClientProvider client={qc}>
        <ConfirmProvider>
          <RouterProvider router={router} />
        </ConfirmProvider>
      </QueryClientProvider>
    </TestShell>,
  )
  return {
    qc,
    router,
    reads,
    writes,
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

it('从现场规划交付时只带入当前环境、所选版本', async () => {
  mount({ grants: ['delivery.param:read', 'delivery.project:read', 'delivery.project:write'] })
  const link = await screen.findByRole('link', { name: '部署此版本' })
  expect(link.getAttribute('href')).toBe('/console/env/lab/delivery/projects/new?versionId=pv-1')
  expect(screen.queryByRole('link', { name: P.redeploy })).toBeNull()
})

describe('工程参数的部署规划与服务候选', () => {
  it.each(['history', 'service', 'environment', 'plan'] as const)(
    '%s 只订阅本页需要的版本、规划和分组',
    async (tab) => {
      const { qc } = mount({ tab })
      await screen.findByRole('radio', { name: new RegExp(P.tabs[tab]) })
      const active = (queryKey: readonly string[]) =>
        !!qc.getQueryCache().find({ queryKey, exact: true })?.isActive()
      const showPlan = tab !== 'history'
      const plans = () =>
        [deliveryKeys.versionPage('lab'), deliveryKeys.sitePlan('lab', 'erp', 'pv-1')].map(active)
      expect(plans()).toEqual(Array(2).fill(showPlan))
      expect(active(deliveryKeys.version('pv-1'))).toBe(false)
      expect(active(groupListKey('lab'))).toBe(tab === 'plan')
    },
  )

  it('部署后又改过参数时写明现网哪些服务还在用旧值，能只重新部署这几个；别的版本的不算', async () => {
    const outdated = [
      { service: 'auth-svc', versionId: 'pv-1', changed: ['DB_HOST'] },
      { service: 'order-api', versionId: 'pv-1', changed: ['DB_HOST', 'JVM_OPTS'] },
      { service: 'legacy', versionId: 'pv-0', changed: ['OLD_KEY'] },
    ]
    const text = P.outdated('DB_HOST、JVM_OPTS', 'auth-svc、order-api')
    mount({ tab: 'environment', outdated })
    expect(await screen.findByText(text)).toBeTruthy()
    expect(screen.queryByRole('link', { name: P.redeploy })).toBeNull()
    cleanup()
    mount({
      tab: 'service',
      outdated,
      grants: ['delivery.param:read', 'delivery.project:read', 'delivery.project:write'],
    })
    const link = await screen.findByRole('link', { name: P.redeploy })
    expect(screen.queryByRole('link', { name: msg.delivery.create.deployVersion })).toBeNull()
    expect(link.getAttribute('href')).toBe(
      '/console/env/lab/delivery/projects/new?versionId=pv-1&service=auth-svc&service=order-api',
    )
    cleanup()
    mount({ tab: 'environment', outdated: outdated.slice(2) })
    await screen.findByText(P.empty)
    expect(screen.queryByText(/OLD_KEY/)).toBeNull()
  })

  it.each(['versions', 'plan'])(
    '规划依赖读取失败时隐藏修改入口，重试成功后恢复 %s',
    async (kind) => {
      const { qc } = mount({
        tab: 'plan',
        grants: [
          'delivery.param:read',
          'delivery.param:write',
          'delivery.project:read',
          'delivery.project:write',
        ],
      })
      const key =
        kind === 'plan'
          ? deliveryKeys.sitePlan('lab', 'erp', 'pv-1')
          : deliveryKeys.versionPage('lab')
      const data = qc.getQueryData(key)
      expect(
        (await screen.findAllByRole('button', { name: P.editBinding })).length,
      ).toBeGreaterThan(0)
      await act(async () => {
        await qc
          .fetchQuery({
            queryKey: key,
            staleTime: 0,
            queryFn: async () => {
              throw new Error('read failed')
            },
          })
          .catch(() => {})
      })
      const retry = await screen.findByRole('button', { name: msg.common.retry })
      expect(screen.queryByRole('button', { name: P.editBinding })).toBeNull()
      expect(screen.queryByRole('link', { name: msg.delivery.create.deployVersion })).toBeNull()
      vi.mocked(fetch).mockResolvedValueOnce(Response.json(data))
      fireEvent.click(retry)
      await screen.findByText('order-api')
      expect(screen.getAllByRole('button', { name: P.editBinding }).length).toBeGreaterThan(0)
      expect(
        await screen.findByRole('link', { name: msg.delivery.create.deployVersion }),
      ).toBeTruthy()
    },
  )

  it.each([
    ['environment', '换产品'],
    ['plan', '换产品'],
    ['environment', '已有更新'],
    ['plan', '已有更新'],
  ] as const)('%s 编辑中规划%s时保留草稿并阻止跨版本或过期提交', async (tab, change) => {
    const { qc, writes } = mount({ tab })
    const field = { key: 'BATCH_SIZE', scope: 'environment', type: 'int', required: false }
    const details = {
      services: [{ name: 'order-api', tier: 'M2', targetKind: 'host', defaultReplicas: 2 }],
      definitions: [field],
    }
    const version = { id: 'pv-1', product: 'erp', version: '1.0.0' }
    act(() => {
      qc.setQueryData(deliveryKeys.sitePlan('lab', 'erp', version.id), {
        envId: 'lab',
        versionId: version.id,
        product: 'erp',
        ...details,
      })
    })
    const param = tab === 'environment'
    const row = (await screen.findByText(param ? field.key : 'order-api')).closest('tr')!
    const name = param ? P.edit : P.editBinding
    fireEvent.click(within(row).getByRole('button', { name }))
    const dialog = await screen.findByRole('dialog')
    const save = within(dialog).getByRole('button', { name: msg.common.save }) as HTMLButtonElement
    expect(save.disabled).toBe(false)
    if (param) fireEvent.change(fieldEl('value', dialog)!, { target: { value: '42' } })
    act(() => {
      const other = change === '换产品'
      const next = other ? { id: 'pv-2', product: 'crm', version: '2.0.0' } : version
      const updatedAt = '2026-01-01T12:00:00Z'
      qc.setQueryData(deliveryKeys.sitePlan('lab', next.product, next.id), {
        ...details,
        envId: 'lab',
        product: next.product,
        versionId: next.id,
        parameters: other ? [] : [{ ...field, value: '7', updatedAt }],
        bindings: other ? [] : [{ serviceName: 'order-api', hosts: [], replicas: 1, updatedAt }],
      })
      qc.setQueryData(deliveryKeys.versionPage('lab'), { items: [next], total: 1 })
    })
    await within(dialog).findByText(R.stale)
    expect(save.disabled).toBe(true)
    if (param) expect(fieldEl('value', dialog)!.value).toBe('42')
    fireEvent.click(save)
    expect(writes).toEqual([])
  })

  it('没有资产读取权限的会话不查询动态组', async () => {
    const { qc } = mount({ tab: 'plan', grants: ['delivery.param:read'] })
    await screen.findByRole('radio', { name: new RegExp(P.tabs.plan) })
    expect(
      qc
        .getQueryCache()
        .find({ queryKey: groupListKey('lab') })
        ?.isActive(),
    ).toBe(false)
  })

  it('参数历史按时间翻页，切换筛选时重置游标', async () => {
    const { router, reads } = mount({ tab: 'history' })
    fireEvent.click(await screen.findByRole('button', { name: msg.common.nextPage }))
    expect(await screen.findByText('OLDER_KEY')).toBeTruthy()
    expect(router.state.location.search).toContain('before=older')
    fireEvent.click(screen.getByRole('button', { name: msg.common.prevPage }))
    const latest = await screen.findByText('LATEST_KEY')
    expect(Number.parseInt(latest.closest('table')!.style.minWidth, 10)).toBeLessThanOrEqual(1006)
    fireEvent.click(screen.getByRole('button', { name: msg.common.nextPage }))
    expect(await screen.findByText('OLDER_KEY')).toBeTruthy()
    expect(screen.getByText('erp / ' + P.tabs.environment)).toBeTruthy()
    fireEvent.change(screen.getByPlaceholderText(P.historySearch), { target: { value: 'LATEST' } })
    fireEvent.click(screen.getByRole('button', { name: msg.common.query }))
    await waitFor(() => expect(router.state.location.search).toBe('?q=LATEST'))
    expect(await screen.findByText('LATEST_KEY')).toBeTruthy()
    expect(
      reads.some((path) => path.includes('/plan/history?') && path.includes('before=older')),
    ).toBe(true)
  })

  it('现网使用与规划相同的字段名称，多实例规格不一致时不展示单例值', async () => {
    const { qc } = mount({ tab: 'plan' })
    await screen.findByText('order-api')
    await waitFor(() =>
      expect(qc.isFetching({ queryKey: deliveryKeys.runningSpecs('lab', 'erp') })).toBe(0),
    )
    act(() => {
      qc.setQueryData(deliveryKeys.runningSpecs('lab', 'erp'), [
        {
          serviceName: 'order-api',
          runningReplicas: 2,
          mixed: false,
          runningSpec: { cpu: '500m', memory: '1Gi' },
        },
        { serviceName: 'auth-svc', runningReplicas: 7, mixed: true },
      ])
    })
    expect(await screen.findByText('2 个实例 · CPU 申请 500 毫核 · 内存申请 1 GiB')).toBeTruthy()
    expect(screen.getByText('7 个实例 · 各实例规格不同')).toBeTruthy()
  })

  async function batchDraft() {
    const { qc, writes } = mount()
    const key = deliveryKeys.sitePlan('lab', 'erp', 'pv-1')
    const plan = {
      envId: 'lab',
      product: 'erp',
      versionId: 'pv-1',
      services: [
        { name: 'api', targetKind: 'host', selectable: true },
        { name: 'host-peer', targetKind: 'host', defaultReplicas: 2 },
        { name: 'dual-peer', targetKind: 'host', selectable: true, defaultReplicas: 3 },
        { name: 'kube-peer', targetKind: 'container', defaultReplicas: 4 },
        { name: 'already', targetKind: 'host' },
        { name: 'schema', targetKind: 'database' },
        { name: 'outside', targetKind: 'external' },
      ],
      bindings: [
        {
          id: 'api-id',
          serviceName: 'api',
          targetKind: 'host',
          hosts: ['node-a'],
          dynamicGroupId: 'g-1',
          port: 8090,
          replicas: 7,
          spec: { cpu: '500m' },
          updatedAt: '2026-10-10T01:00:00Z',
        },
        { serviceName: 'already', hosts: ['node-b'] },
      ],
    }
    act(() => {
      qc.setQueryData(key, plan)
    })
    const row = (await screen.findByText('api')).closest('tr')!
    fireEvent.click(within(row).getByRole('button', { name: P.editBinding }))
    const dialog = within(await screen.findByRole('dialog'))
    const selectAll = () =>
      dialog.getByRole<HTMLButtonElement>('button', { name: msg.delivery.scene.selectAll })
    fireEvent.click(selectAll())
    expect(selectAll().disabled).toBe(true)
    return { dialog, selectAll, qc, key, plan, writes }
  }

  it.each(['host', 'container'] as const)(
    '%s 批量设置只复用目标，跳过已有规划和不支持的服务',
    async (kind) => {
      const { dialog, selectAll, writes } = await batchDraft()
      const host = kind === 'host'
      if (!host) {
        fireEvent.click(dialog.getByRole('radio', { name: msg.delivery.versions.mode.container }))
        expect(selectAll().disabled).toBe(false)
        fireEvent.click(selectAll())
      }
      fireEvent.click(dialog.getByRole('button', { name: msg.common.save }))
      await waitFor(() => expect(writes).toHaveLength(1))
      const target = {
        targetKind: kind,
        hosts: host ? ['node-a'] : [],
        dynamicGroupId: host ? 'g-1' : '',
      }
      const primary = {
        ...target,
        serviceName: 'api',
        replicas: 7,
        port: host ? 8090 : 0,
        spec: { cpu: '500m' },
      }
      const second = { ...target, createOnly: true }
      const dual = { ...second, serviceName: 'dual-peer', replicas: 3 }
      const [first, ...peers] = writes[0].body.bindings as unknown[]
      expect(first).toMatchObject(primary)
      expect(peers).toEqual(
        host
          ? [{ ...second, serviceName: 'host-peer', replicas: 2 }, dual]
          : [dual, { ...second, serviceName: 'kube-peer', replicas: 4 }],
      )
    },
  )

  it('其他人已绑定勾选的服务时整批停止保存', async () => {
    const { dialog, qc, key, plan, writes } = await batchDraft()
    act(() => {
      qc.setQueryData(key, {
        ...plan,
        bindings: [...plan.bindings, { serviceName: 'dual-peer', hosts: ['node-b'] }],
      })
    })
    await dialog.findByText(R.stale)
    const save = dialog.getByRole<HTMLButtonElement>('button', { name: msg.common.save })
    expect(save.disabled).toBe(true)
    fireEvent.click(save)
    expect(writes).toEqual([])
  })

  it('双模式服务只保存选中的目标，切换为 Kubernetes 后清除主机专用字段并保留规格', async () => {
    const { qc, writes } = mount()
    const version = { id: 'pv-1', product: 'erp', version: '1.0.0' }
    act(() => {
      qc.setQueryData(deliveryKeys.sitePlan('lab', version.product, version.id), {
        services: [
          {
            name: 'api',
            tier: 'M2',
            targetKind: 'host',
            selectable: true,
            defaultReplicas: 1,
            containerManifest: 'api.yaml',
          },
          { name: 'schema', tier: 'M1', targetKind: 'database', sqlFile: 'init.sql' },
          { name: 'docs', tier: 'M1', targetKind: 'external' },
        ],
        product: version.product,
        envId: 'lab',
        versionId: version.id,
        bindings: [
          {
            id: 'b-1',
            serviceName: 'api',
            targetKind: 'host',
            hosts: ['node-a'],
            port: 8090,
            replicas: 3,
            spec: { cpu: '500m' },
            updatedAt: '2026-10-10T01:00:00Z',
          },
        ],
      })
    })
    const row = (await screen.findByText('api')).closest('tr')!
    const identity = within(row).getAllByRole('cell')[0]!
    expect(within(identity).getByText('M2')).toBeTruthy()
    expect(within(identity).getByText(msg.delivery.versions.mode.host)).toBeTruthy()
    expect(parseInt(row.closest('table')!.style.minWidth, 10)).toBeLessThanOrEqual(690)
    expect(screen.getAllByRole('button', { name: P.editBinding })).toHaveLength(1)
    fireEvent.click(within(row).getByRole('button', { name: P.editBinding }))
    const dialog = within(await screen.findByRole('dialog'))
    expect(dialog.getByText(P.hosts)).toBeTruthy()
    fireEvent.click(dialog.getByRole('radio', { name: msg.delivery.versions.mode.container }))
    expect(dialog.queryByText(P.hosts)).toBeNull()
    expect(dialog.queryByText(P.group)).toBeNull()
    fireEvent.click(dialog.getByRole('button', { name: msg.common.save }))
    await waitFor(() => expect(writes).toHaveLength(1))
    expect(writes[0].body).toMatchObject({
      versionId: version.id,
      product: version.product,
      bindings: [
        {
          id: 'b-1',
          targetKind: 'container',
          serviceName: 'api',
          hosts: [],
          port: 0,
          dynamicGroupId: '',
          spec: { cpu: '500m' },
          replicas: 3,
        },
      ],
    })
  })

  it.each(['host', 'container'] as const)('%s 只展示对应部署方式和共享的服务参数', async (kind) => {
    const { qc } = mount({ tab: 'service' })
    act(() => {
      qc.setQueryData(deliveryKeys.sitePlan('lab', 'erp', 'pv-1'), {
        services: [{ name: 'api', targetKind: kind, selectable: true }],
        definitions: [
          ['JAVA_HOME', 'host'],
          ['POD_REGION', 'container'],
          ['DB_HOST', ''],
        ]
          .filter(([, targetKind]) => !targetKind || targetKind === kind)
          .map(([key, targetKind]) => ({
            key,
            scope: 'service',
            service: 'api',
            targetKind,
            type: 'string',
          })),
        envId: 'lab',
        product: 'erp',
        versionId: 'pv-1',
        bindings: [{ serviceName: 'api', targetKind: kind }],
        parameters: [
          {
            scope: 'service',
            service: 'api',
            key: 'JAVA_HOME',
            value: '/local/jdk',
            hasValue: true,
          },
        ],
      })
    })
    await screen.findByText('DB_HOST')
    expect(!!screen.queryByText('JAVA_HOME')).toBe(kind === 'host')
    expect(!!screen.queryByText('/local/jdk')).toBe(kind === 'host')
    expect(!!screen.queryByText('POD_REGION')).toBe(kind === 'container')
  })

  it('允许先改规格，提示未填参数并沿用版本默认实例数', async () => {
    const { writes, reads } = mount({ tab: 'plan', validationErrors: ['缺少环境参数 DB_PASSWORD'] })
    await screen.findByText(/DB_PASSWORD.*可以分几次保存/)
    const row = (await screen.findByText('order-api')).closest('tr')!
    fireEvent.click(within(row).getByRole('button', { name: P.editBinding }))
    const dialog = await screen.findByRole('dialog')
    fireEvent.click(within(dialog).getByRole('button', { name: P.spec }))
    const history = within(dialog).getByRole('combobox', { name: R.revision })
    fireEvent.mouseDown(history)
    await waitFor(() => {
      const path = reads.find((path) => path.includes('/plan/history?'))
      expect(path).toBeTruthy()
      const query = new URL(path!, location.origin).searchParams
      expect(Object.fromEntries(query)).toMatchObject({
        product: 'erp',
        category: 'spec',
        serviceName: 'order-api',
        key: R.resourceKey,
      })
    })
    fireEvent.keyDown(history, { key: 'Escape' })
    const amount = within(dialog).getByRole('textbox', { name: P.specCpuApply })
    fireEvent.change(amount, { target: { value: '375' } })
    await within(dialog).findByText(/750 毫核/)
    fireEvent.click(within(dialog).getByRole('button', { name: msg.common.save }))
    await waitFor(() => expect(writes).toHaveLength(1))
    expect(writes[0].body).toMatchObject({
      product: 'erp',
      versionId: 'pv-1',
      bindings: [
        {
          serviceName: 'order-api',
          replicas: 2,
          spec: { cpu: '375m' },
        },
      ],
    })
  })

  it.each(['plan', 'service', 'environment'] as const)(
    '有版本时 %s 只保留一张表，没有版本时引导引入版本',
    async (tab) => {
      const page = mount({ tab })
      await screen.findByRole('radio', { name: new RegExp(P.tabs[tab]) })
      expect(document.querySelectorAll('[data-table-frame=bare]')).toHaveLength(1)
      expect(page.reads.some((p) => p.includes('/delivery/params/'))).toBe(false)
      cleanup()
      mount({ tab, withVersion: false })
      expect(await screen.findByText(P.noVersionTitle)).toBeTruthy()
      expect(screen.queryByRole('button', { name: msg.delivery.versions.import })).toBeNull()
      expect(screen.getByText(msg.delivery.create.askAdmin)).toBeTruthy()
    },
  )
  it('新环境在现场规划引入产品后保留服务参数页签，按编号定位，不创建工程', async () => {
    const V = msg.delivery.versions
    const { router, writes, reads } = mount({
      tab: 'service',
      withVersion: false,
      grants: ['delivery.param:read', 'delivery.project:read', 'system.integration:write'],
    })
    fireEvent.click(await screen.findByRole('button', { name: V.import }))
    fireEvent.change(await screen.findByLabelText(V.sourcePath), {
      target: { value: 'order/manifest.json' },
    })
    fireEvent.click(screen.getByRole('button', { name: V.startImport }))
    await waitFor(() => expect(router.state.location.search).toBe('?versionId=saved-1'))
    expect(router.state.location.pathname).toMatch(/planning\/service$/)
    await waitFor(() => expect(reads.some((s) => s.includes('versionId=saved-1'))).toBe(true))
    expect(writes.map((w) => w.path)).toEqual(['/api/v1/system/product-versions/import'])
    expect(await screen.findByText(msg.delivery.sitePlan.unavailable)).toBeTruthy()
  })

  const databasePlan = {
    services: ['orders', 'stock'].map((name) => ({
      name,
      tier: 'M1',
      targetKind: 'database',
      connection: '业务库',
      sqlFile: name + '.sql',
    })),
    databases: [
      { name: '业务库', connection: '业务库', registered: false, revision: 0 },
      { name: '批量', connection: '现场乙', registered: true, revision: 4 },
    ],
  }
  const canRegister = [
    'delivery.param:read',
    'delivery.param:write',
    'env.settings:read',
    'env.settings:write',
  ]
  it('直接登记声明的连接，同名服务由重读后的规划匹配，密码不进入工程缓存和参数保存请求', async () => {
    const registeredPlan = {
      ...databasePlan,
      databases: databasePlan.databases.map((d) => ({ ...d, registered: true })),
    }
    const { qc, writes, reads } = mount({ grants: canRegister, registeredPlan })
    const key = deliveryKeys.sitePlan('lab', 'erp', 'pv-1')
    const other = deliveryKeys.sitePlan('prod', 'erp', 'pv-1')
    await act(async () => {
      qc.setQueryData(key, databasePlan)
    })
    const orders = within((await screen.findByText('orders')).closest('tr')!)
    expect(orders.getByText('业务库')).toBeTruthy()
    expect(orders.getByText('orders.sql')).toBeTruthy()
    fireEvent.click(await screen.findByRole('button', { name: DB.declared }))
    const editor = await screen.findByRole('dialog')
    expect(fieldEl('name', editor)?.value).toBe('业务库')
    expect(fieldEl('name', editor)?.readOnly).toBe(true)
    const values = {
      host: 'postgres.example.test',
      dbname: 'orders',
      username: 'app',
      password: 'synthetic-db-value',
    }
    for (const [key, value] of Object.entries(values))
      fireEvent.change(fieldEl(key, editor)!, { target: { value } })
    fireEvent.click(within(editor).getByRole('button', { name: msg.common.register }))
    await waitFor(() => expect(qc.getQueryData(key)).toEqual(registeredPlan))
    expect(qc.getQueryState(other)?.isInvalidated).toBe(false)
    expect(writes).toEqual([
      {
        method: 'POST',
        path: '/api/v1/environments/lab/database-connections',
        body: expect.objectContaining({ ...values, name: '业务库' }),
      },
    ])
    expect(reads.filter((p) => p.includes('/site/plan'))).toHaveLength(1)
    expect(screen.queryByRole('button', { name: DB.declared })).toBeNull()
    expect(screen.getByRole('button', { name: P.databasePlan(0) })).toBeTruthy()
    expect(screen.queryByText(R.databaseMissing)).toBeNull()
    expect(JSON.stringify(qc.getQueriesData({}))).not.toContain(values.password)
    expect(qc.getMutationCache().getAll()).toHaveLength(0)
  })
  it('多连接只列缺失项，环境权限撤回时关闭登记且不下发', async () => {
    const { qc, writes } = mount({ grants: canRegister })
    await act(async () => {
      qc.setQueryData(deliveryKeys.sitePlan('lab', 'erp', 'pv-1'), {
        ...databasePlan,
        databases: [
          ...databasePlan.databases,
          { name: '报表', connection: '报表', registered: false, revision: 0 },
        ],
      })
    })
    fireEvent.click(await screen.findByRole('button', { name: DB.declared }))
    const menu = within(await screen.findByRole('menu'))
    expect(menu.queryByText('批量')).toBeNull()
    fireEvent.click(menu.getByText('报表'))
    const dialog = await screen.findByRole('dialog')
    expect(fieldEl('name', dialog)?.value).toBe('报表')
    await act(async () => {
      qc.setQueryData(authKeys.navigation('lab'), {
        environmentId: 'lab',
        permissions: canRegister.slice(0, -1),
      })
    })
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(screen.queryByRole('button', { name: DB.declared })).toBeNull()
    expect(writes).toEqual([])
  })
  async function openDatabase(readOnly = false) {
    const ctx = mount({ tab: 'plan', grants: readOnly ? ['delivery.param:read'] : undefined })
    const key = deliveryKeys.sitePlan('lab', 'erp', 'pv-1')
    await act(async () => {
      ctx.qc.setQueryData(key, databasePlan)
    })
    fireEvent.click(await screen.findByRole('button', { name: P.databasePlan(1) }))
    const dialog = within(await screen.findByRole('dialog'))
    expect(screen.queryByRole('button', { name: DB.declared })).toBeNull()
    expect(dialog.getByText(R.databaseAll)).toBeTruthy()
    expect(dialog.getByText(['orders', 'stock'].join(msg.common.listSep))).toBeTruthy()
    return { ...ctx, dialog, key }
  }
  it('两个服务共用一个连接，产品共用的连接也可以在同一次保存中修改', async () => {
    const { dialog, writes, reads } = await openDatabase()
    const save = dialog.getByRole('button', { name: msg.common.save }) as HTMLButtonElement
    expect(save.disabled).toBe(true)
    expect(dialog.getAllByRole('combobox')).toHaveLength(2)
    expect(dialog.getByText('现场乙')).toBeTruthy()
    for (const label of ['业务库', '批量']) {
      fireEvent.mouseDown(dialog.getByRole('combobox', { name: label }))
      fireEvent.click(await findOption('现场甲'))
    }
    expect(reads.some((p) => p.includes('/environments/lab/database-connections/candidates'))).toBe(
      true,
    )
    fireEvent.click(save)
    await waitFor(() => expect(writes).toHaveLength(1))
    expect(writes[0]).toEqual({
      method: 'PUT',
      path: '/api/v1/environments/lab/site/plan',
      body: {
        product: 'erp',
        versionId: 'pv-1',
        databases: [
          { name: '业务库', connection: '现场甲', revision: 0 },
          { name: '批量', connection: '现场甲', revision: 4 },
        ],
      },
    })
  })
  it('登记变更后保留已选连接并阻止覆盖新规划', async () => {
    const { dialog, qc, key, writes } = await openDatabase()
    fireEvent.mouseDown(dialog.getByRole('combobox', { name: '业务库' }))
    fireEvent.click(await findOption('现场甲'))
    const save = dialog.getByRole('button', { name: msg.common.save }) as HTMLButtonElement
    expect(save.disabled).toBe(false)
    await act(async () => {
      qc.setQueryData(key, {
        ...databasePlan,
        databases: databasePlan.databases.map((d) => ({ ...d, revision: d.revision + 1 })),
      })
    })
    expect(await dialog.findByText(R.stale)).toBeTruthy()
    expect(save.disabled).toBe(true)
    expect(writes).toHaveLength(0)
  })
  it('只读用户可以核对用途和连接但不会请求候选', async () => {
    const { dialog, reads } = await openDatabase(true)
    expect(dialog.getByText(R.databaseMissing)).toBeTruthy()
    expect(dialog.getByText('现场乙')).toBeTruthy()
    expect(dialog.queryByRole('button', { name: msg.common.save })).toBeNull()
    expect(dialog.queryByRole('combobox')).toBeNull()
    expect(reads.some((p) => p.includes('database-connections'))).toBe(false)
  })

  it('主机和端口留在部署规划，服务参数只显示版本声明的字段', async () => {
    const { qc } = mount({ tab: 'service' })
    await act(async () => {
      qc.setQueryData(deliveryKeys.sitePlan('lab', 'erp', 'pv-1'), {
        services: [{ name: 'auth-svc', targetKind: 'host' }],
        definitions: [
          {
            scope: 'service',
            service: 'auth-svc',
            key: 'PORT',
            type: 'string',
            defaultValue: '5000',
          },
          { scope: 'service', service: 'auth-svc', key: 'MODE', type: 'string' },
        ],
        envId: 'lab',
        product: 'erp',
        versionId: 'pv-1',
        bindings: [
          {
            serviceName: 'auth-svc',
            hosts: ['node-a', 'node-b'],
            groupHosts: ['node-b', 'node-c'],
            port: 8080,
          },
          { serviceName: 'other', hosts: ['hidden-node'], port: 7070 },
        ],
        parameters: [
          { key: 'PORT', service: 'auth-svc', scope: 'service', value: '  ', hasValue: true },
          { key: 'MODE', service: 'auth-svc', scope: 'service', value: 'dev', hasValue: true },
        ],
      })
    })
    await screen.findByText('PORT')
    expect(screen.queryByText(/node-a|node-b|node-c|hidden-node|7070|8080/)).toBeNull()
    const port = within(screen.getByText('PORT').closest('tr')!)
    expect(port.getByText('5000')).toBeTruthy()
    expect(port.getByText(P.versionDefault)).toBeTruthy()
    expect(
      within(screen.getByText('MODE').closest('tr')!).getByText(msg.delivery.sections.planning),
    ).toBeTruthy()
    expect(port.getByRole('button', { name: P.edit })).toBeTruthy()
  })

  it('密文不预填同名建议值和旧默认值，留空仍按敏感参数提交', async () => {
    const { qc, writes } = mount({ tab: 'environment' })
    const row = { key: 'PRIVATE_VALUE', scope: 'environment' }
    await act(async () => {
      qc.setQueryData(deliveryKeys.sitePlan('lab', 'erp', 'pv-1'), {
        definitions: [
          { ...row, type: 'secret', defaultValue: 'old-value' },
          { ...row, key: 'REQUIRED', type: 'secret', required: true },
          { ...row, key: 'PRIVATE_DEFAULT', type: 'string', sensitive: true, hasDefault: true },
        ],
        envId: 'lab',
        product: 'erp',
        versionId: 'pv-1',
        parameters: [],
        suggestions: [
          { ...row, value: 'other-value', configSource: { id: 'protected', revision: 1 } },
        ],
      })
    })
    const entry = (await screen.findByText(row.key)).closest('tr')!
    expect(screen.queryByText(/old-value|other-value/)).toBeNull()
    expect(screen.queryByText(P.suggested)).toBeNull()
    expect(screen.queryByText(P.adoptCount(1))).toBeNull()
    expect(within(entry).getByText(P.notSet)).toBeTruthy()
    const required = screen.getByText('REQUIRED').closest('tr')!
    expect(required.parentElement?.firstElementChild).toBe(required)
    expect(within(required).getByText(P.needed)).toBeTruthy()
    expect(
      within(screen.getByText('PRIVATE_DEFAULT').closest('tr')!).getByText(P.sensitive),
    ).toBeTruthy()
    fireEvent.click(within(entry).getByRole('button', { name: P.edit }))
    const dialog = await screen.findByRole('dialog')
    expect(fieldEl('value', dialog)?.type).toBe('password')
    expect(fieldEl('value', dialog)?.value).toBe('')
    fireEvent.click(within(dialog).getByRole('button', { name: msg.common.save }))
    await waitFor(() => expect(writes).toHaveLength(1))
    expect(writes[0]!.body).toMatchObject({
      product: 'erp',
      versionId: 'pv-1',
      parameters: [{ ...row, sensitive: true, value: '' }],
    })
  })

  it('整组采用基础软件参数，先看同机范围和检查时间，保存只提交堆栈与服务', async () => {
    const { qc, writes } = mount({ tab: 'service' })
    await act(async () => {
      qc.setQueryData(deliveryKeys.sitePlan('lab', 'erp', 'pv-1'), {
        envId: 'lab',
        product: 'erp',
        versionId: 'pv-1',
        parameters: [],
        services: [{ name: 'order-api', tier: 'M2', targetKind: 'host', defaultReplicas: 1 }],
        bindings: [{ serviceName: 'order-api', hosts: ['node-a'], replicas: 1 }],
        definitions: ['REDIS_HOST', 'REDIS_PORT'].map((key) => ({
          key,
          scope: 'service',
          service: 'order-api',
          type: 'string',
        })),
        foundations: [
          {
            name: 'cache',
            host: 'node-a',
            software: 'Redis',
            version: '7.4.12',
            stackId: 's1',
            service: 'order-api',
            source: 'existing',
            localOnly: true,
            checkedAt: '2026-02-03T00:00:00Z',
            values: { REDIS_HOST: '127.0.0.1', REDIS_PORT: '6379' },
          },
        ],
      })
    })
    fireEvent.click(await screen.findByRole('button', { name: F.choose }))
    const dialog = within(await screen.findByRole('dialog'))
    expect(dialog.getByText('方案版本')).toBeTruthy()
    expect(dialog.getByText('7.4.12')).toBeTruthy()
    expect(dialog.getByText(/node-a.*仅限同一主机/)).toBeTruthy()
    expect(dialog.getByText('6379')).toBeTruthy()
    expect(dialog.getByText('127.0.0.1')).toBeTruthy()
    expect(dialog.getByText(F.verified)).toBeTruthy()
    expect(writes).toHaveLength(0)
    fireEvent.click(dialog.getByRole('button', { name: F.approve }))
    await waitFor(() => expect(writes).toHaveLength(1))
    expect(writes[0]?.body).toEqual({
      product: 'erp',
      versionId: 'pv-1',
      foundation: { stackId: 's1', service: 'order-api' },
    })
  })

  it('未绑定的版本参数从配置中心预填，标出未保存，修改框带上预填值', async () => {
    const { qc, writes } = mount({ tab: 'environment' })
    await act(async () => {
      qc.setQueryData(deliveryKeys.sitePlan('lab', 'erp', 'pv-1'), {
        services: [{ name: 'order-api', tier: 'M2', targetKind: 'host', defaultReplicas: 2 }],
        definitions: [{ key: 'SITE_TAG', scope: 'environment', type: 'string', required: true }],
        envId: 'lab',
        product: 'erp',
        versionId: 'pv-1',
        bindings: [],
        parameters: [],
        suggestions: [
          {
            key: 'SITE_TAG',
            scope: 'environment',
            value: 'blue',
            configSource: { id: 'site', revision: 1 },
          },
        ],
      })
    })
    const tag = await screen.findByText(P.suggested)
    const row = tag.closest('tr') as HTMLElement
    expect(within(row).getByText('blue')).toBeTruthy()
    fireEvent.click(within(row).getByRole('button', { name: P.edit }))
    const dialog = await screen.findByRole('dialog')
    expect((within(dialog).getByRole('textbox') as HTMLInputElement).value).toBe('blue')

    expect(within(dialog).getByText(P.fromConfig(1))).toBeTruthy()
    fireEvent.change(fieldEl('value', dialog)!, { target: { value: 'green' } })
    fireEvent.click(within(dialog).getByRole('button', { name: msg.common.save }))
    await waitFor(() => expect(writes).toHaveLength(1))
    expect(writes[0]!.body.parameters).toEqual([
      { key: 'SITE_TAG', scope: 'environment', service: '', value: 'green', sensitive: false },
    ])
  })

  it('部署目标页合并当前范围建议，保留数据库入口，排除密文、已保存值和非当前方式的参数', async () => {
    const { qc, writes } = mount({ tab: 'plan' })
    const site = { key: 'SITE_NAME', scope: 'environment' }
    const api = { service: 'api', scope: 'service' }
    const profile = { ...api, key: 'JAVA_PROFILE' }
    const saved = { ...api, key: 'PORT' }
    const secret = { ...api, key: 'PASSWORD' }
    const tag = { ...api, key: 'IMAGE_TAG' }
    const suggestions = [site, profile, saved, secret, tag].map((d, i) => ({
      ...d,
      value: ['east', 'onsite', '9080', 'do-not-show', 'ignore-image'][i],
      configSource: { id: d.key, revision: i + 1 },
    }))
    await act(async () => {
      qc.setQueryData(deliveryKeys.sitePlan('lab', 'erp', 'pv-1'), {
        ...databasePlan,
        envId: 'lab',
        product: 'erp',
        versionId: 'pv-1',
        definitions: [site, profile, saved, { ...secret, sensitive: true }],
        parameters: [{ ...saved, value: '8080' }],
        suggestions,
      })
    })
    expect(await screen.findByRole('button', { name: P.databasePlan(1) })).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: P.adoptCount(2) }))
    const confirm = within(await screen.findByRole('dialog'))
    for (const expected of ['east', 'onsite']) expect(confirm.getByText(expected)).toBeTruthy()
    expect(confirm.queryByText(/do-not-show|ignore-image|9080/)).toBeNull()
    expect(writes).toHaveLength(0)
    fireEvent.click(confirm.getByRole('button', { name: P.adopt }))
    await waitFor(() => expect(writes).toHaveLength(1))
    expect(writes[0]!.body.parameters).toEqual([
      { ...site, service: '', configSource: suggestions[0]!.configSource },
      { ...profile, configSource: suggestions[1]!.configSource },
    ])
  })

  it('按筛选批量确认，提交来源修订，保留手填和未选项', async () => {
    const { qc, writes } = mount({ tab: 'service' })
    const order = { service: 'order-api', scope: 'service' }
    const fields = [
      { ...order, key: 'DB_HOST' },
      { ...order, key: 'DB_PORT' },
      { ...order, key: 'DB_USER' },
      { ...order, key: 'MQ_HOST' },
    ]
    const sources = [
      { id: 'host', revision: 2 },
      { id: 'port', revision: 5, service: order.service },
      { id: 'user', revision: 3 },
      { id: 'mq', revision: 4 },
    ]
    await act(async () => {
      qc.setQueryData(deliveryKeys.sitePlan('lab', 'erp', 'pv-1'), {
        envId: 'lab',
        product: 'erp',
        versionId: 'pv-1',
        definitions: fields.map((r) => ({ ...r, type: 'string' })),
        parameters: [{ ...fields[2], value: 'written' }],
        suggestions: fields.map((r, i) => ({
          ...r,
          value: ['db.local', '5432', 'hidden', 'mq.local'][i],
          configSource: sources[i],
        })),
      })
    })
    await screen.findByRole('button', { name: P.adoptCount(3) })
    fireEvent.change(screen.getByPlaceholderText(P.search), { target: { value: 'DB_' } })
    fireEvent.click(screen.getByRole('button', { name: msg.common.query }))
    fireEvent.click(await screen.findByRole('button', { name: P.adoptCount(2) }))
    const dialog = await screen.findByRole('dialog')
    for (const text of ['db.local', '5432', P.fromConfig(2), P.fromConfig(5, order.service)])
      expect(within(dialog).getByText(text)).toBeTruthy()
    expect(within(dialog).queryByText(/hidden|written|mq.local/)).toBeNull()
    expect(writes).toHaveLength(0)
    fireEvent.click(within(dialog).getByRole('button', { name: P.adopt }))
    await waitFor(() => expect(writes).toHaveLength(1))
    expect(writes[0]!.body).toEqual({
      versionId: 'pv-1',
      product: 'erp',
      parameters: [
        { ...fields[0], configSource: sources[0] },
        { ...fields[1], configSource: sources[1] },
      ],
    })
  })
})

it('多版本先选择，切换规划分区保留明确的版本，不再读取列表第一版的现场数据', async () => {
  const { qc, router } = mount({ multiple: true })
  expect(await screen.findByText(P.selectVersion)).toBeTruthy()
  const firstActive = () =>
    qc
      .getQueryCache()
      .find({ queryKey: deliveryKeys.sitePlan('lab', 'erp', 'pv-1'), exact: true })
      ?.isActive()
  expect(firstActive()).toBe(false)
  fireEvent.mouseDown(screen.getByRole('combobox', { name: P.version }))
  fireEvent.click(await screen.findByText('erp · 2.0.0'))
  await waitFor(() => expect(router.state.location.search).toBe('?versionId=pv-2'))
  fireEvent.click(screen.getByRole('radio', { name: P.tabs.environment }))
  await waitFor(() =>
    expect(router.state.location.pathname).toBe(
      '/console/env/lab/delivery/projects/planning/environment',
    ),
  )
  expect(router.state.location.search).toBe('?versionId=pv-2')
  expect(firstActive()).toBe(false)
})
it('仅参数读取权限不显示工程列表或交付台账', async () => {
  mount({ grants: ['delivery.param:read'] })
  expect(await screen.findByRole('tab', { name: '现场规划' })).toBeTruthy()
  expect(screen.queryByRole('tab', { name: '工程列表' })).toBeNull()
  expect(screen.queryByRole('tab', { name: '交付台账' })).toBeNull()
})

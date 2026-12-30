import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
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
import { Component } from '../../routes'
import { ConfirmProvider } from '@/kit'

const P = msg.delivery.params

type WriteReq = { method: string; path: string; body: Record<string, unknown> }

function mount(
  options: {
    tab?: 'plan' | 'environment' | 'service' | 'history'
    grants?: string[]
    validationErrors?: string[]
    withVersion?: boolean
  } = {},
) {
  const qc = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity }, mutations: { retry: false } },
  })
  const env = 'lab'
  const perms = options.grants ?? [
    'delivery.param:read',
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
    qc.setQueryData(deliveryKeys.envVersions(e), { items: versions, total: versions.length })
    qc.setQueryData(deliveryKeys.sitePlan(e, 'erp', 'pv-1'), {
      envId: e,
      product: 'erp',
      versionId: 'pv-1',
      bindings: [],
      parameters: [],
      validationErrors: options.validationErrors,
    })
    qc.setQueryData(groupListKey(e), [])
  }
  qc.setQueryData(authKeys.me, { user: { id: 'u1', isAdmin: true } })
  qc.setQueryData(envKeys.list, [
    { id: 'lab', name: '测试环境' },
    { id: 'prod', name: '生产环境' },
  ])
  qc.setQueryData(deliveryKeys.version('pv-1'), {
    id: 'pv-1',
    product: 'erp',
    version: '1.0.0',
    services: [
      { name: 'order-api', tier: 'M2', deployMode: 'host', defaultReplicas: 2 },
      { name: 'auth-svc', tier: 'M1', deployMode: 'host', defaultReplicas: 1 },
    ],
    parameters: [],
  })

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
        if (url.pathname.endsWith('/plan/history')) {
          const older = url.searchParams.has('before')
          const paramKey = older ? 'OLDER_KEY' : 'LATEST_KEY'
          return Response.json({
            items: [
              {
                id: paramKey,
                envId: env,
                scope: env,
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
      return Response.json({ id: 'saved-1', ...body }, { status: method === 'POST' ? 201 : 200 })
    }),
  )

  const router = createMemoryRouter(
    [{ path: '/console/env/:env/delivery/*', element: <Component /> }],
    {
      initialEntries: [
        `/console/env/${env}/delivery/params${options.tab && options.tab !== 'plan' ? '/' + options.tab : ''}`,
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

describe('工程参数的部署规划与服务候选', () => {
  it.each(['history', 'service', 'environment', 'plan'] as const)(
    '%s 只订阅本页需要的版本、规划和分组',
    async (tab) => {
      const { qc } = mount({ tab })
      await screen.findByRole('tab', { name: new RegExp(P.tabs[tab]) })
      const active = (queryKey: readonly string[]) =>
        !!qc.getQueryCache().find({ queryKey, exact: true })?.isActive()
      const showPlan = tab !== 'history'
      const plans = () =>
        [
          deliveryKeys.envVersions('lab'),
          deliveryKeys.version('pv-1'),
          deliveryKeys.sitePlan('lab', 'erp', 'pv-1'),
        ].map(active)
      expect(plans()).toEqual(Array(3).fill(showPlan))
      expect(active(groupListKey('lab'))).toBe(tab === 'plan')
    },
  )

  it.each(['version', 'plan'])(
    '规划依赖读取失败时隐藏修改入口，重试成功后恢复 %s',
    async (kind) => {
      const { qc } = mount({ tab: 'plan' })
      const key =
        kind === 'plan' ? deliveryKeys.sitePlan('lab', 'erp', 'pv-1') : deliveryKeys.version('pv-1')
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
      vi.mocked(fetch).mockResolvedValueOnce(Response.json(data))
      fireEvent.click(retry)
      await screen.findByText('order-api')
      expect(screen.getAllByRole('button', { name: P.editBinding }).length).toBeGreaterThan(0)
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
      services: [{ name: 'order-api', tier: 'M2', deployMode: 'host', defaultReplicas: 2 }],
      parameters: [field],
    }
    const version = { id: 'pv-1', product: 'erp', version: '1.0.0' }
    act(() => {
      qc.setQueryData(deliveryKeys.version(version.id), { ...version, ...details })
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
      qc.setQueryData(deliveryKeys.version(next.id), { ...next, ...details })
      qc.setQueryData(deliveryKeys.sitePlan('lab', next.product, next.id), {
        envId: 'lab',
        product: next.product,
        versionId: next.id,
        parameters: other ? [] : [{ ...field, value: '7', updatedAt }],
        bindings: other ? [] : [{ serviceName: 'order-api', hosts: [], replicas: 1, updatedAt }],
      })
      qc.setQueryData(deliveryKeys.envVersions('lab'), { items: [next], total: 1 })
    })
    await within(dialog).findByText(R.stale)
    expect(save.disabled).toBe(true)
    if (param) expect(fieldEl('value', dialog)!.value).toBe('42')
    fireEvent.click(save)
    expect(writes).toEqual([])
  })

  it('没有资产读取权限的会话不查询动态组', async () => {
    const { qc } = mount({ tab: 'plan', grants: ['delivery.param:read'] })
    await screen.findByRole('tab', { name: new RegExp(P.tabs.plan) })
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
    expect(await screen.findByText('LATEST_KEY')).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: msg.common.nextPage }))
    expect(await screen.findByText('OLDER_KEY')).toBeTruthy()
    fireEvent.change(screen.getByPlaceholderText(P.search), { target: { value: 'LATEST' } })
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
    expect(await screen.findByText('2 个实例 · CPU 申请 500m · 内存申请 1Gi')).toBeTruthy()
    expect(screen.getByText('7 个实例 · 各实例规格不同')).toBeTruthy()
  })

  it('双模式服务只保存选中的目标，切换为 Kubernetes 后清除主机专用字段并保留规格', async () => {
    const { qc, writes } = mount()
    const version = { id: 'pv-1', product: 'erp', version: '1.0.0' }
    act(() => {
      qc.setQueryData(deliveryKeys.version(version.id), {
        ...version,
        services: [
          {
            name: 'api',
            tier: 'M2',
            deployMode: 'dual',
            defaultReplicas: 1,
            manifestFile: 'api.yaml',
          },
          { name: 'schema', tier: 'M1', deployMode: 'database', sqlFile: 'init.sql' },
          { name: 'docs', tier: 'M1', deployMode: 'none' },
        ],
      })
      qc.setQueryData(deliveryKeys.sitePlan('lab', version.product, version.id), {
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
      qc.setQueryData(deliveryKeys.version('pv-1'), {
        id: 'pv-1',
        product: 'erp',
        version: '1.0.0',
        services: [{ name: 'api', deployMode: 'dual' }],
        parameters: [
          ['JAVA_HOME', 'host'],
          ['POD_REGION', 'container'],
          ['DB_HOST', ''],
        ].map(([key, targetKind]) => ({
          key,
          scope: 'service',
          service: 'api',
          targetKind,
          type: 'string',
        })),
      })
      qc.setQueryData(deliveryKeys.sitePlan('lab', 'erp', 'pv-1'), {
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
    const { writes } = mount({ tab: 'plan', validationErrors: ['缺少环境参数 DB_PASSWORD'] })
    await screen.findByText(/可分次保存.*DB_PASSWORD/)
    const row = (await screen.findByText('order-api')).closest('tr')!
    fireEvent.click(within(row).getByRole('button', { name: P.editBinding }))
    const dialog = await screen.findByRole('dialog')
    fireEvent.click(within(dialog).getByRole('button', { name: P.spec }))
    const amount = within(dialog).getByRole('textbox', { name: P.specCpuApply })
    fireEvent.change(amount, { target: { value: '375' } })
    await within(dialog).findByText(/750m/)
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
      await screen.findByRole('tab', { name: new RegExp(P.tabs[tab]) })
      expect(document.querySelectorAll('[data-table-frame=bare]')).toHaveLength(1)
      expect(page.reads.some((p) => p.includes('/delivery/params/'))).toBe(false)
      cleanup()
      mount({ tab, withVersion: false })
      expect(await screen.findByText(P.noVersionTitle)).toBeTruthy()
    },
  )
  it('服务参数按当前版本的规划展示去重主机和端口，普通同名参数仍可改', async () => {
    const { qc } = mount({ tab: 'service' })
    await act(async () => {
      qc.setQueryData(deliveryKeys.version('pv-1'), {
        id: 'pv-1',
        product: 'erp',
        version: '1.0.0',
        services: [{ name: 'auth-svc', deployMode: 'host' }],
        parameters: [
          {
            scope: 'service',
            service: 'auth-svc',
            key: 'PORT',
            type: 'string',
            defaultValue: '5000',
          },
        ],
      })
      qc.setQueryData(deliveryKeys.sitePlan('lab', 'erp', 'pv-1'), {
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
        ],
      })
    })
    const rows = await screen.findAllByText(P.generated)
    expect(rows).toHaveLength(2)
    for (const tag of rows)
      expect(within(tag.closest('tr')!).queryByRole('button', { name: P.edit })).toBeNull()
    expect(screen.getByText('node-a、node-b、node-c')).toBeTruthy()
    expect(screen.getByText('8080')).toBeTruthy()
    expect(screen.queryByText(/hidden-node|7070/)).toBeNull()
    const port = within(screen.getByText('PORT').closest('tr')!)
    expect(port.getByText('5000')).toBeTruthy()
    expect(port.getByRole('button', { name: P.edit })).toBeTruthy()
  })

  it('密文不预填同名建议值和旧默认值，留空仍按敏感参数提交', async () => {
    const { qc, writes } = mount({ tab: 'environment' })
    const row = { key: 'PRIVATE_VALUE', scope: 'environment' }
    await act(async () => {
      qc.setQueryData(deliveryKeys.version('pv-1'), {
        id: 'pv-1',
        product: 'erp',
        version: '1.0.0',
        parameters: [
          { ...row, type: 'secret', defaultValue: 'old-value' },
          { ...row, key: 'PRIVATE_DEFAULT', type: 'string', sensitive: true, hasDefault: true },
        ],
      })
      qc.setQueryData(deliveryKeys.sitePlan('lab', 'erp', 'pv-1'), {
        envId: 'lab',
        product: 'erp',
        versionId: 'pv-1',
        parameters: [],
        suggestions: [{ ...row, value: 'other-value' }],
      })
    })
    const entry = (await screen.findByText(row.key)).closest('tr')!
    expect(screen.queryByText(/old-value|other-value/)).toBeNull()
    expect(screen.queryByText(P.suggested)).toBeNull()
    expect(within(entry).getByText(P.notSet)).toBeTruthy()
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

  it('未绑定的版本参数从配置中心预填，标出未保存，修改框带上预填值', async () => {
    const { qc } = mount({ tab: 'environment' })
    await act(async () => {
      qc.setQueryData(deliveryKeys.version('pv-1'), {
        id: 'pv-1',
        product: 'erp',
        version: '1.0.0',
        services: [{ name: 'order-api', tier: 'M2', deployMode: 'host', defaultReplicas: 2 }],
        parameters: [{ key: 'SITE_TAG', scope: 'environment', type: 'string', required: true }],
      })
      qc.setQueryData(deliveryKeys.sitePlan('lab', 'erp', 'pv-1'), {
        envId: 'lab',
        product: 'erp',
        versionId: 'pv-1',
        bindings: [],
        parameters: [],
        suggestions: [{ key: 'SITE_TAG', scope: 'environment', value: 'blue' }],
      })
    })
    const tag = await screen.findByText(P.suggested)
    const row = tag.closest('tr') as HTMLElement
    expect(within(row).getByText('blue')).toBeTruthy()
    fireEvent.click(within(row).getByRole('button', { name: P.edit }))
    const dialog = await screen.findByRole('dialog')
    expect((within(dialog).getByRole('textbox') as HTMLInputElement).value).toBe('blue')
  })
})

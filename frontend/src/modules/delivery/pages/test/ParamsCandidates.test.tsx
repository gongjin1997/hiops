// 服务参数和证书的服务字段给出已知服务候选，也能手填。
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
import { ParamsPage } from '../ParamsPage'
import { ConfirmProvider } from '@/kit'

const P = msg.delivery.params

type WriteReq = { method: string; path: string; body: Record<string, unknown> }

function mount(
  options: {
    tab?: 'plan' | 'environment' | 'service' | 'spec' | 'certs' | 'history'
    grants?: string[]
    validationErrors?: string[]
    withVersion?: boolean
    withCustomParams?: boolean
  } = {},
) {
  const qc = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity }, mutations: { retry: false } },
  })
  const env = 'lab'
  const perms = options.grants ?? [
    'delivery.param:read',
    'delivery.param:write',
    'delivery.param:reveal',
    'cmdb.asset:read',
    'env.settings:read',
  ]
  const hasCustom = options.withCustomParams !== false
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
    qc.setQueryData(deliveryKeys.globalParams(e), {
      items: hasCustom
        ? [
            {
              id: 'gp-1',
              appid: e,
              key: 'SITE_TAG',
              value: 'blue',
              sensitive: false,
              hasValue: true,
              updatedAt: '',
            },
          ]
        : [],
      truncated: false,
    })
    qc.setQueryData(deliveryKeys.serviceParams(e), {
      items: hasCustom
        ? [
            {
              id: 'sp-1',
              appid: e,
              mapping: 'custom-stack',
              key: 'LOG_LEVEL',
              value: 'info',
              sensitive: false,
              hasValue: true,
              updatedAt: '',
            },
            {
              id: 'sp-2',
              appid: e,
              mapping: 'auth-svc',
              key: 'JWT_SECRET',
              value: '',
              sensitive: true,
              hasValue: true,
              updatedAt: '',
            },
          ]
        : [],
      truncated: false,
    })
    qc.setQueryData(deliveryKeys.certs(e), [])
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
      { name: 'order-api', tier: 'M2', deployMode: 'template', defaultReplicas: 2 },
      { name: 'auth-svc', tier: 'M1', deployMode: 'template', defaultReplicas: 1 },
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
        if (url.pathname.endsWith('/params/history')) {
          const older = url.searchParams.has('before')
          const paramKey = older ? 'OLDER_KEY' : 'LATEST_KEY'
          return Response.json({
            items: [
              {
                id: paramKey,
                envId: env,
                scope: env,
                category: 'global',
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
      if (url.pathname.endsWith('/delivery/params/services') && body.key === 'bad key!') {
        return Response.json(
          {
            error: {
              code: 'VALIDATION_FAILED',
              message: '参数名格式不正确',
              details: { fields: [{ field: 'key', message: '参数名格式不正确' }] },
            },
          },
          { status: 422 },
        )
      }
      return Response.json({ id: 'saved-1', ...body }, { status: method === 'POST' ? 201 : 200 })
    }),
  )

  const router = createMemoryRouter(
    [{ path: '/console/env/:env/delivery/params/:tab', element: <ParamsPage /> }],
    { initialEntries: [`/console/env/${env}/delivery/params/${options.tab ?? 'plan'}`] },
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
  it.each(['history', 'certs', 'service', 'environment', 'spec', 'plan'] as const)(
    '%s 只订阅本页需要的版本、规划和分组',
    async (tab) => {
      const { qc } = mount({ tab })
      await screen.findByRole('tab', { name: new RegExp(P.tabs[tab]) })
      const active = (queryKey: readonly string[]) =>
        !!qc.getQueryCache().find({ queryKey, exact: true })?.isActive()
      const showPlan = tab !== 'certs' && tab !== 'history'
      const plans = () =>
        [
          deliveryKeys.envVersions('lab'),
          deliveryKeys.version('pv-1'),
          deliveryKeys.sitePlan('lab', 'erp', 'pv-1'),
        ].map(active)
      expect(plans()).toEqual(Array(3).fill(showPlan))
      expect(active(groupListKey('lab'))).toBe(tab === 'plan')
      if (tab === 'certs') {
        fireEvent.click(screen.getAllByRole('button', { name: P.addCert })[0])
        await screen.findByRole('dialog')
        expect(plans()).toEqual([true, true, true])
        expect(active(groupListKey('lab'))).toBe(false)
      }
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
    ['spec', '换产品'],
    ['environment', '已有更新'],
    ['plan', '已有更新'],
  ] as const)('%s 编辑中规划%s时保留草稿并阻止跨版本或过期提交', async (tab, change) => {
    const { qc, writes } = mount({ tab })
    const field = { key: 'BATCH_SIZE', scope: 'environment', type: 'int', required: false }
    const details = {
      services: [{ name: 'order-api', tier: 'M2', deployMode: 'template', defaultReplicas: 2 }],
      parameters: [field],
    }
    const version = { id: 'pv-1', product: 'erp', version: '1.0.0' }
    act(() => {
      qc.setQueryData(deliveryKeys.version(version.id), { ...version, ...details })
    })
    const param = tab === 'environment'
    const row = (await screen.findByText(param ? field.key : 'order-api')).closest('tr')!
    const name = param ? P.edit : tab === 'plan' ? P.editBinding : P.editSpec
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
      reads.some((path) => path.includes('/params/history?') && path.includes('before=older')),
    ).toBe(true)
  })

  it('现网使用与规划相同的字段名称，多实例规格不一致时不展示单例值', async () => {
    const { qc } = mount({ tab: 'spec' })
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

  it('允许先改规格，提示未填参数并沿用版本默认实例数', async () => {
    const { writes } = mount({ tab: 'spec', validationErrors: ['缺少环境参数 DB_PASSWORD'] })
    await screen.findByText(/DB_PASSWORD.*可以分几次保存/)
    const row = (await screen.findByText('order-api')).closest('tr')!
    fireEvent.click(within(row).getByRole('button', { name: P.editSpec }))
    const dialog = await screen.findByRole('dialog')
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

  it('现场时区显示并保存已有证书，只读用户没有登记或编辑按钮', async () => {
    const cert = {
      id: 'cert1',
      name: 'test-ca',
      subject: 'CN=example.invalid',
      serviceName: 'order-api',
      expiresAt: '2030-02-01T01:02:03Z',
      daysRemaining: 90,
      expiryStatus: 'ok',
      updatedAt: '2026-09-10T01:02:03.123456Z',
    }
    const { qc, writes } = mount({ tab: 'certs' })
    act(() => {
      qc.setQueryData(authKeys.bootstrap, { site: { timezone: 'Asia/Shanghai' } })
      qc.setQueryData(deliveryKeys.certs('lab'), [cert])
    })
    fireEvent.click(await screen.findByRole('button', { name: msg.common.edit }))
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByText(R.editCert)).toBeTruthy()
    expect((fieldEl('expiresAt', dialog) as HTMLInputElement).value).toBe('2030-02-01 09:02:03')
    fireEvent.click(within(dialog).getByRole('button', { name: msg.common.save }))
    await waitFor(() => expect(writes).toHaveLength(1))
    expect(writes[0].body).toMatchObject({
      id: cert.id,
      updatedAt: cert.updatedAt,
      name: cert.name,
      expiresAt: '2030-02-01T01:02:03.000Z',
    })
    cleanup()
    const viewer = mount({ tab: 'certs', grants: ['delivery.param:read'] })
    act(() => {
      viewer.qc.setQueryData(deliveryKeys.certs('lab'), [cert])
    })
    await screen.findByText(cert.name)
    expect(screen.queryByRole('button', { name: P.addCert })).toBeNull()
    expect(screen.queryByRole('button', { name: msg.common.edit })).toBeNull()
  })

  it('服务参数抽屉与证书抽屉均提供已知服务候选选择，同时保留无版本自定义资源栈输入能力', async () => {
    const { writes } = mount({ tab: 'service', withVersion: true })

    // 1. 服务参数抽屉：可选产品版本服务（auth-svc）和已有映射（custom-stack）
    fireEvent.click(await screen.findByRole('button', { name: P.addParam }))
    const svcDialog = await screen.findByRole('dialog')
    const mappingInput = fieldEl('mapping') as HTMLInputElement
    fireEvent.change(mappingInput, { target: { value: '' } })
    fireEvent.mouseDown(mappingInput)
    await waitFor(() =>
      expect(document.querySelector('[role="option"][title="auth-svc"]')).toBeTruthy(),
    )
    expect(document.querySelector('[role="option"][title="custom-stack"]')).toBeTruthy()
    fireEvent.click(document.querySelector('[role="option"][title="auth-svc"]') as HTMLElement)
    // 422 校验失败时走 useAction onError 标错并保留候选值，不抛出未捕获 Promise 拒绝
    fireEvent.change(fieldEl('key')!, { target: { value: 'bad key!' } })
    fireEvent.change(fieldEl('value')!, { target: { value: '8080' } })
    fireEvent.click(within(svcDialog).getByRole('button', { name: msg.common.create }))
    await waitFor(() => {
      const explain = svcDialog.querySelector('[data-field-error]')
      expect(explain?.textContent).toContain('参数名格式不正确')
    })
    expect(mappingInput.value).toBe('auth-svc')

    fireEvent.change(fieldEl('key')!, { target: { value: 'APP_PORT' } })
    fireEvent.click(within(svcDialog).getByRole('button', { name: msg.common.create }))

    await waitFor(() => expect(writes).toHaveLength(2))
    expect(writes[1]!.path).toBe('/api/v1/environments/lab/delivery/params/services')
    expect(writes[1]!.body).toMatchObject({ mapping: 'auth-svc', key: 'APP_PORT', value: '8080' })

    // 2. 证书抽屉：可从已知服务候选中点选关联服务
    fireEvent.click(screen.getByRole('tab', { name: new RegExp(P.tabs.certs) }))
    fireEvent.click((await screen.findAllByRole('button', { name: P.addCert }))[0])
    await screen.findByRole('dialog')
    const certSvcInput = fieldEl('serviceName') as HTMLInputElement
    fireEvent.mouseDown(certSvcInput)
    await waitFor(() =>
      expect(document.querySelector('[role="option"][title="order-api"]')).toBeTruthy(),
    )
    fireEvent.click(document.querySelector('[role="option"][title="order-api"]') as HTMLElement)
    expect(certSvcInput.value).toBe('order-api')

    // 3. 无产品版本时，服务参数仍可手填自定义资源栈标识保存
    cleanup()
    const noVer = mount({ tab: 'service', withVersion: false })
    fireEvent.click(await screen.findByRole('button', { name: P.addParam }))
    const customDialog = await screen.findByRole('dialog')
    fireEvent.change(fieldEl('mapping')!, { target: { value: 'edge-gateway' } })
    fireEvent.change(fieldEl('key')!, { target: { value: 'WORKERS' } })
    fireEvent.change(fieldEl('value')!, { target: { value: '4' } })
    fireEvent.click(within(customDialog).getByRole('button', { name: msg.common.create }))
    await waitFor(() => expect(noVer.writes).toHaveLength(1))
    expect(noVer.writes[0]!.body).toMatchObject({
      mapping: 'edge-gateway',
      key: 'WORKERS',
      value: '4',
    })
  })

  it('单表页签将工具栏收进 DataTable 消除嵌套纵滚，双表页签走 auto 高度且输入搜索不失焦', async () => {
    const singleCases: Array<{
      tab: 'plan' | 'environment' | 'service' | 'spec'
      withVersion: boolean
      withCustomParams: boolean
    }> = [
      { tab: 'plan', withVersion: true, withCustomParams: false },
      { tab: 'spec', withVersion: true, withCustomParams: false },
      { tab: 'service', withVersion: true, withCustomParams: false },
      { tab: 'environment', withVersion: true, withCustomParams: false },
      { tab: 'service', withVersion: false, withCustomParams: true },
      { tab: 'environment', withVersion: false, withCustomParams: true },
    ]
    for (const c of singleCases) {
      cleanup()
      mount(c)
      const cardBody = document.querySelector('[data-panel-body]') as HTMLElement
      expect(cardBody).toBeTruthy()
      expect(cardBody.children).toHaveLength(1)
      const frame = cardBody.firstElementChild as HTMLElement
      expect(frame.className).toMatch(/flex-1/)
      expect(
        frame.closest('[data-panel-body]')!.querySelector('[data-table-frame=bare]'),
      ).toBeTruthy()
    }

    // 双表场景（既有版本参数又有自定义参数）：内部表格置于 auto 高度容器，不带 fill 独立纵滚，且输入搜索过滤至 0 项不卸载工具栏
    for (const tab of ['service', 'environment'] as const) {
      cleanup()
      mount({ tab, withVersion: true, withCustomParams: true })
      const wraps = [...document.querySelectorAll<HTMLElement>('[data-table-frame=bare]')]
      expect(wraps).toHaveLength(2)
      for (const wrap of wraps) {
        expect(wrap.className).not.toMatch(/(^| )flex-1/)
      }
      if (tab === 'service') {
        // 敏感服务参数行（查看明文 + 修改 + 删除）按 max={2} 收敛为 1 个主操作 + 更多菜单，保持 1280 宽下无横向溢出且 3 项操作均可达
        const sensitiveRow = screen.getByText('JWT_SECRET').closest('tr') as HTMLElement
        expect(within(sensitiveRow).getByRole('button', { name: P.reveal })).toBeTruthy()
        expect(within(sensitiveRow).queryByRole('button', { name: P.edit })).toBeNull()
        fireEvent.click(within(sensitiveRow).getByRole('button', { name: msg.common.more }))
        const menu = await screen.findByRole('menu')
        expect(within(menu).getByText(P.edit)).toBeTruthy()
        expect(within(menu).getByText(msg.common.delete)).toBeTruthy()
        fireEvent.keyDown(menu, { key: 'Escape' })
        await waitFor(() => expect(screen.queryByRole('menu')).toBeNull())
      }
      const searchBox = screen.getByPlaceholderText(P.search) as HTMLInputElement
      act(() => searchBox.focus())
      expect(document.activeElement).toBe(searchBox)
      fireEvent.change(searchBox, { target: { value: 'no-match-keyword' } })
      fireEvent.keyDown(searchBox, { key: 'Enter' })
      expect(await screen.findByText(P.noMatch)).toBeTruthy()
      expect(document.activeElement).toBe(searchBox)
    }
  })

  it('只有实施级别时能改加密参数，不能看明文', async () => {
    mount({
      tab: 'service',
      withVersion: true,
      withCustomParams: true,
      grants: ['delivery.param:read', 'delivery.param:write', 'cmdb.asset:read'],
    })
    const row = screen.getByText('JWT_SECRET').closest('tr') as HTMLElement
    expect(within(row).getByRole('button', { name: P.edit })).toBeTruthy()
    expect(within(row).queryByRole('button', { name: P.reveal })).toBeNull()
  })

  it.each(['取消加密', '变更服务'])(
    '已有密文%s后要求重新填写，保存时刷新当前环境的预填建议',
    async (action) => {
      const { writes, reads, qc } = mount({
        tab: 'service',
        grants: ['delivery.param:read', 'delivery.param:write'],
      })
      const row = screen.getByText('JWT_SECRET').closest('tr')!
      fireEvent.click(within(row).getByRole('button', { name: P.edit }))
      const dialog = await screen.findByRole('dialog')
      expect(within(dialog).getByText(P.sensitiveHelp)).toBeTruthy()
      const moving = action === '变更服务'
      const change = (mapping: string) =>
        moving
          ? fireEvent.change(fieldEl('mapping', dialog)!, { target: { value: mapping } })
          : fireEvent.click(fieldEl('sensitive', dialog)!)
      change('other-svc')
      expect(within(dialog).queryByText(P.sensitiveHelp)).toBeNull()
      const save = () =>
        fireEvent.click(within(dialog).getByRole('button', { name: msg.common.save }))
      save()
      await waitFor(() =>
        expect(dialog.querySelector('[data-field-error]')?.textContent).toContain('重新填写'),
      )
      await waitFor(() => expect(document.activeElement).toBe(fieldEl('value', dialog)))
      expect(writes).toHaveLength(0)
      change('auth-svc')
      expect(within(dialog).getByText(P.sensitiveHelp)).toBeTruthy()
      expect(dialog.querySelector('[data-field-error]')).toBeNull()
      change('other-svc')
      fireEvent.change(fieldEl('value', dialog)!, { target: { value: 'replacement' } })
      save()
      await waitFor(() => expect(writes).toHaveLength(1))
      expect(writes[0]!.body).toMatchObject({
        mapping: moving ? 'other-svc' : 'auth-svc',
        key: 'JWT_SECRET',
        sensitive: moving,
        value: 'replacement',
      })
      await waitFor(() => expect(reads.some((path) => path.includes('/lab/site/plan?'))).toBe(true))
      expect(qc.getQueryState(deliveryKeys.sitePlan('prod', 'erp', 'pv-1'))?.isInvalidated).toBe(
        false,
      )
    },
  )

  it('服务参数按当前版本的规划展示去重主机和端口，普通同名参数仍可改', async () => {
    const { qc } = mount({ tab: 'service', withCustomParams: false })
    await act(async () => {
      qc.setQueryData(deliveryKeys.version('pv-1'), {
        id: 'pv-1',
        product: 'erp',
        version: '1.0.0',
        services: [{ name: 'auth-svc' }],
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
    const { qc, writes } = mount({ tab: 'environment', withCustomParams: false })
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

  it('加密保存开关即时切换输入方式并保留编辑值', async () => {
    const { writes } = mount({ tab: 'environment' })
    fireEvent.click(await screen.findByRole('button', { name: P.addParam }))
    const dialog = await screen.findByRole('dialog')
    fireEvent.change(fieldEl('key', dialog)!, { target: { value: 'LOCAL_KEY' } })
    const input = () => fieldEl('value', dialog)!
    expect(input().type).toBe('text')
    fireEvent.change(input(), { target: { value: 'sample' } })
    const toggle = () => fireEvent.click(fieldEl('sensitive', dialog)!)
    toggle()
    expect(input().type).toBe('password')
    expect(input().value).toBe('sample')
    toggle()
    expect(input().type).toBe('text')
    toggle()
    expect(input().type).toBe('password')
    fireEvent.click(within(dialog).getByRole('button', { name: msg.common.create }))
    await waitFor(() => expect(writes).toHaveLength(1))
    expect(writes[0]!.body).toMatchObject({ key: 'LOCAL_KEY', value: 'sample', sensitive: true })
  })

  it('D-02 版本参数没填时用同名自定义参数预填，标出未保存，修改框带上预填值', async () => {
    const { qc } = mount({ tab: 'environment' })
    await act(async () => {
      qc.setQueryData(deliveryKeys.version('pv-1'), {
        id: 'pv-1',
        product: 'erp',
        version: '1.0.0',
        services: [{ name: 'order-api', tier: 'M2', deployMode: 'template', defaultReplicas: 2 }],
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
    expect(await screen.findByText(P.customParamsNote)).toBeTruthy()
    const tag = await screen.findByText(P.suggested)
    const row = tag.closest('tr') as HTMLElement
    expect(within(row).getByText('blue')).toBeTruthy()
    fireEvent.click(within(row).getByRole('button', { name: P.edit }))
    const dialog = await screen.findByRole('dialog')
    expect((within(dialog).getByRole('textbox') as HTMLInputElement).value).toBe('blue')
  })
})

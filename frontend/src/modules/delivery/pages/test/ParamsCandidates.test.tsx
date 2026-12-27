// W09 回归测试：工程参数部署规划目标环境接入 RemoteSelect /deployment-targets 候选，服务参数与证书服务字段提供已知服务候选并保留 G05 表单绑定与自定义兼容。
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { fieldEl } from '@/testing/field'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'

import { TestShell } from '@/testing/shell'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { msg } from '@/i18n'
import { candidates as C } from '@/i18n/zh-CN/features/candidates'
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
    tab?: 'plan' | 'environment' | 'service' | 'spec' | 'certs'
    grants?: string[]
    withBinding?: boolean
    withVersion?: boolean
    withCustomParams?: boolean
    targetsStatus?: number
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
    qc.setQueryData(
      deliveryKeys.envVersions(e),
      options.withVersion === false ? [] : [{ id: 'pv-1', product: 'erp', version: '1.0.0' }],
    )
    qc.setQueryData(deliveryKeys.sitePlan(e, 'erp', 'pv-1'), {
      envId: e,
      product: 'erp',
      versionId: 'pv-1',
      bindings: options.withBinding
        ? [
            {
              product: 'erp',
              serviceName: 'order-api',
              targetEnvironment: 'legacy-zone',
              hosts: [],
              replicas: 2,
            },
          ]
        : [],
      parameters: [],
      certificates: [],
    })
    qc.setQueryData(groupListKey(e), [])
    qc.setQueryData(
      deliveryKeys.globalParams(e),
      hasCustom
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
    )
    qc.setQueryData(
      deliveryKeys.serviceParams(e),
      hasCustom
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
    )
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
  let forceTargets403 = options.targetsStatus === 403
  let forcePlan422Field: { field: string; message: string } | null = null

  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: string, init?: RequestInit) => {
      const method = init?.method ?? 'GET'
      const url = new URL(input, 'http://localhost')
      const path = url.pathname + url.search
      if (method === 'GET') {
        reads.push(path)
        if (url.pathname.endsWith('/deployment-targets')) {
          if (forceTargets403) {
            return Response.json(
              { error: { code: 'FORBIDDEN', message: 'denied' } },
              { status: 403 },
            )
          }
          const cursor = url.searchParams.get('cursor') ?? ''
          const q = url.searchParams.get('q') ?? ''
          if (url.pathname.includes('/environments/prod/')) {
            return Response.json({
              items: [{ id: 'prod-only', name: '生产专有目标', disabled: false }],
              nextCursor: '',
            })
          }
          if (q === 'east') {
            return Response.json({
              items: [{ id: 'east', name: '东区集群', description: '受保护目标', disabled: false }],
              nextCursor: '',
            })
          }
          if (!cursor) {
            return Response.json({
              items: [
                { id: 'staging', name: '预发布', disabled: false },
                {
                  id: 'archived-target',
                  name: '已归档目标',
                  disabled: true,
                  disabledReason: '目标已停用',
                },
              ],
              nextCursor: 'tgt-page-2',
            })
          }
          return Response.json({
            items: [{ id: 'east', name: '东区集群', description: '受保护目标', disabled: false }],
            nextCursor: '',
          })
        }
        return Response.json({ items: [] })
      }
      const body = JSON.parse(String(init?.body ?? '{}')) as Record<string, unknown>
      writes.push({ method, path, body })
      if (forcePlan422Field && url.pathname.endsWith('/site/plan')) {
        return Response.json(
          {
            error: {
              code: 'VALIDATION_FAILED',
              message: forcePlan422Field.message,
              details: { fields: [forcePlan422Field] },
            },
          },
          { status: 422 },
        )
      }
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
    setTargets403: (v: boolean) => {
      forceTargets403 = v
    },
    setPlan422Field: (f: { field: string; message: string } | null) => {
      forcePlan422Field = f
    },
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

describe('P5-25 W09 工程参数部署规划与服务候选回归', () => {
  it('仅调规格沿用版本默认实例数，未选目标不代填生产环境', async () => {
    const { writes } = mount({ tab: 'spec' })
    const row = (await screen.findByText('order-api')).closest('tr')!
    fireEvent.click(within(row).getByRole('button', { name: P.editSpec }))
    const dialog = await screen.findByRole('dialog')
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
          targetEnvironment: '',
          spec: { cpuApply: '375m' },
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
      updatedAt: '2026-09-10T01:02:03Z',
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

  it('部署规划目标环境从 /deployment-targets 分页检索选择并按 slug 提交，不静默预填 production，禁用项不可选', async () => {
    const { reads, writes } = mount({ tab: 'plan', withBinding: false })

    const editBtns = await screen.findAllByRole('button', { name: P.editBinding })
    fireEvent.click(editBtns[0]!)
    const dialog = await screen.findByRole('dialog')

    // 未规划服务不静默预填 production，展开下拉前不发请求
    expect(within(dialog).queryByText('production')).toBeNull()
    expect(reads.some((r) => r.includes('/deployment-targets'))).toBe(false)

    const targetInput = fieldEl('targetEnvironment') as HTMLInputElement
    fireEvent.mouseDown(targetInput)
    expect(await screen.findByRole('option', { name: '预发布' })).toBeTruthy()
    expect(screen.getByText('目标已停用')).toBeTruthy()
    const disabledOpt = document.querySelector('[role="option"][title="已归档目标"]') as HTMLElement
    expect(disabledOpt?.getAttribute('aria-disabled')).toBe('true')
    fireEvent.click(disabledOpt)

    // 游标翻页并选中第二页受保护目标
    fireEvent.click(await screen.findByRole('button', { name: msg.common.select.more }))
    await waitFor(() =>
      expect(document.querySelector('[role="option"][title="东区集群"]')).toBeTruthy(),
    )
    fireEvent.click(document.querySelector('[role="option"][title="东区集群"]') as HTMLElement)

    fireEvent.click(within(dialog).getByRole('button', { name: msg.common.save }))
    await waitFor(() => expect(writes).toHaveLength(1))
    expect(writes[0]!.method).toBe('PUT')
    expect(writes[0]!.path).toBe('/api/v1/environments/lab/site/plan')
    expect(writes[0]!.body).toMatchObject({
      product: 'erp',
      versionId: 'pv-1',
      bindings: [expect.objectContaining({ serviceName: 'order-api', targetEnvironment: 'east' })],
    })
  })

  it('缺少 env.settings:read 时回显既有目标且零越权请求，403 与切环境清空陈旧候选', async () => {
    const { qc, router, reads, setTargets403 } = mount({
      tab: 'plan',
      withBinding: true,
      grants: ['delivery.param:read', 'delivery.param:write', 'cmdb.asset:read'],
    })

    const editBtns = await screen.findAllByRole('button', { name: P.editBinding })
    fireEvent.click(editBtns[0]!)
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByText('legacy-zone')).toBeTruthy()

    fireEvent.mouseDown(fieldEl('targetEnvironment')!)
    expect(await screen.findByText(C.forbidden)).toBeTruthy()
    expect(reads.some((r) => r.includes('/deployment-targets'))).toBe(false)

    // 授予 env.settings:read 后读出测试环境目标，再模拟服务端 403 与切环境清空旧候选
    const beforeInput = fieldEl('targetEnvironment')
    await act(async () => {
      qc.setQueryData(authKeys.navigation('lab'), {
        environmentId: 'lab',
        permissions: [
          'delivery.param:read',
          'delivery.param:write',
          'cmdb.asset:read',
          'env.settings:read',
        ],
        platformPermissions: [],
        envPermissions: [
          'delivery.param:read',
          'delivery.param:write',
          'cmdb.asset:read',
          'env.settings:read',
        ],
      })
    })
    await waitFor(() => expect(screen.queryByText(C.forbidden)).toBeNull())
    expect(fieldEl('targetEnvironment')).not.toBe(beforeInput)
    fireEvent.mouseDown(fieldEl('targetEnvironment')!)
    expect(await screen.findByText('预发布')).toBeTruthy()

    // 翻页遇到服务端 403 立刻清空前页陈旧候选并提示无权限
    setTargets403(true)
    fireEvent.click(await screen.findByRole('button', { name: msg.common.select.more }))
    expect(await screen.findByText(C.forbidden)).toBeTruthy()
    expect(screen.queryByText('预发布')).toBeNull()

    // 撤销本地 env.settings:read 后立刻回到阻断态，不再发越权请求
    const countBeforeRevoke = reads.filter((r) => r.includes('/deployment-targets')).length
    setTargets403(false)
    await act(async () => {
      qc.setQueryData(authKeys.navigation('lab'), {
        environmentId: 'lab',
        permissions: ['delivery.param:read', 'delivery.param:write', 'cmdb.asset:read'],
        platformPermissions: [],
        envPermissions: ['delivery.param:read', 'delivery.param:write', 'cmdb.asset:read'],
      })
    })
    fireEvent.mouseDown(fieldEl('targetEnvironment')!)
    expect(await screen.findByText(C.forbidden)).toBeTruthy()
    expect(reads.filter((r) => r.includes('/deployment-targets')).length).toBe(countBeforeRevoke)

    await act(async () => {
      qc.setQueryData(authKeys.navigation('prod'), {
        environmentId: 'prod',
        permissions: [
          'delivery.param:read',
          'delivery.param:write',
          'cmdb.asset:read',
          'env.settings:read',
        ],
        platformPermissions: [],
        envPermissions: [
          'delivery.param:read',
          'delivery.param:write',
          'cmdb.asset:read',
          'env.settings:read',
        ],
      })
      await router.navigate('/console/env/prod/delivery/params/plan')
    })
    const prodEditBtns = await screen.findAllByRole('button', { name: P.editBinding })
    fireEvent.click(prodEditBtns[0]!)
    fireEvent.mouseDown(fieldEl('targetEnvironment')!)
    expect(await screen.findByText('生产专有目标')).toBeTruthy()
    expect(screen.queryByText('预发布')).toBeNull()
  })

  it('部署规划抽屉保留 G05 bindings[0].targetEnvironment 422 字段定位且保留已选目标，并支持按关键字检索', async () => {
    const { reads, writes, setPlan422Field } = mount({ tab: 'plan', withBinding: false })

    const editBtns = await screen.findAllByRole('button', { name: P.editBinding })
    fireEvent.click(editBtns[0]!)
    const dialog = await screen.findByRole('dialog')

    const targetInput = fieldEl('targetEnvironment') as HTMLInputElement
    fireEvent.mouseDown(targetInput)
    expect(await screen.findByText('预发布')).toBeTruthy()
    fireEvent.change(targetInput, { target: { value: 'east' } })
    await waitFor(() =>
      expect(reads.some((r) => r.includes('/deployment-targets') && r.includes('q=east'))).toBe(
        true,
      ),
    )
    expect(reads.filter((r) => r.includes('q=east')).every((r) => !r.includes('cursor='))).toBe(
      true,
    )
    await waitFor(() =>
      expect(document.querySelector('[role="option"][title="东区集群"]')).toBeTruthy(),
    )
    fireEvent.click(document.querySelector('[role="option"][title="东区集群"]') as HTMLElement)

    setPlan422Field({ field: 'bindings[0].targetEnvironment', message: '目标环境尚未完成接入' })
    fireEvent.click(within(dialog).getByRole('button', { name: msg.common.save }))
    await waitFor(() => expect(writes).toHaveLength(1))
    await waitFor(() => {
      const explain = document.querySelector('[data-field-error]')
      expect(explain?.textContent).toContain('目标环境尚未完成接入')
    })
    expect(dialog.querySelector('[data-select][title="东区集群"]')).toBeTruthy()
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
    fireEvent.click(within(svcDialog).getByRole('button', { name: msg.common.save }))
    await waitFor(() => {
      const explain = svcDialog.querySelector('[data-field-error]')
      expect(explain?.textContent).toContain('参数名格式不正确')
    })
    expect(mappingInput.value).toBe('auth-svc')

    fireEvent.change(fieldEl('key')!, { target: { value: 'APP_PORT' } })
    fireEvent.click(within(svcDialog).getByRole('button', { name: msg.common.save }))

    await waitFor(() => expect(writes).toHaveLength(2))
    expect(writes[1]!.path).toBe('/api/v1/environments/lab/delivery/params/services')
    expect(writes[1]!.body).toMatchObject({ mapping: 'auth-svc', key: 'APP_PORT', value: '8080' })

    // 2. 证书抽屉：可从已知服务候选中点选关联服务
    fireEvent.click(screen.getByRole('tab', { name: new RegExp(P.tabs.certs) }))
    fireEvent.click(await screen.findByRole('button', { name: P.addCert }))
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
    fireEvent.click(within(customDialog).getByRole('button', { name: msg.common.save }))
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
      await waitFor(() =>
        expect(document.querySelectorAll('[data-table-frame=bare]')).toHaveLength(1),
      )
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
        suggestions: [{ ...row, value: 'other-value', source: 'environment' }],
      })
    })
    const entry = (await screen.findByText(row.key)).closest('tr')!
    expect(screen.queryByText(/old-value|other-value/)).toBeNull()
    expect(screen.queryByText(P.suggested)).toBeNull()
    expect(within(entry).getByText(P.sensitive)).toBeTruthy()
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
    fireEvent.click(within(dialog).getByRole('button', { name: msg.common.save }))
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
        certificates: [],
        suggestions: [
          { key: 'SITE_TAG', scope: 'environment', value: 'blue', source: 'environment' },
        ],
      })
    })
    expect(await screen.findByText(P.twoStoresNote)).toBeTruthy()
    const tag = await screen.findByText(P.suggested)
    const row = tag.closest('tr') as HTMLElement
    expect(within(row).getByText('blue')).toBeTruthy()
    fireEvent.click(within(row).getByRole('button', { name: P.edit }))
    const dialog = await screen.findByRole('dialog')
    expect((within(dialog).getByRole('textbox') as HTMLInputElement).value).toBe('blue')
  })
})

import { afterEach, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Route, Routes } from '@/lib/router'
import { msg } from '@/i18n'
import { TestShell } from '@/testing/shell'
import { fieldEl } from '@/testing/field'
import { findOption } from '@/testing/select'
import { authKeys } from '@/lib/auth'
import { deliveryKeys } from '../../api'
import { ProjectCreatePage } from '../ProjectCreatePage'

const C = msg.delivery.create

function mount(
  empty = false,
  initial = '',
  state?: 'disabled' | 'mismatch' | 'missing' | 'import',
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  const items = ['deploy', 'upgrade', 'rollback'].map((code) => ({
    code,
    label: code,
    requiresVersion: code !== 'rollback',
    steps: [{ key: 'stage', label: '流程-' + code, description: '现场确认' }],
  }))
  client.setQueryData(deliveryKeys.scenarios('lab'), { items: empty ? [] : items })
  const version = {
    id: 'v',
    product: 'erp',
    version: '2.0',
    upgradeFrom: ['1.0'],
    upgradeAllowed: false,
    createdAt: '2026-10-11T12:00:00Z',
    services: [{ name: 'api' }, { name: 'web' }],
  }
  client.setQueryData(deliveryKeys.version('v'), version)
  client.setQueryData(deliveryKeys.versionPage('lab'), { items: [version] })
  client.setQueryData(authKeys.navigation('lab'), {
    permissions: state === 'import' ? ['system.integration:write'] : [],
  })
  const imported = { ...version, id: 'pv-2', product: 'order', version: '3.0.1' }
  const imports: unknown[] = []
  const reads: string[] = []
  const versionReads: string[] = []
  const writes: unknown[] = []
  vi.stubGlobal('fetch', async (url: string, init?: RequestInit) => {
    const path = new URL(url, location.origin).pathname
    if (path.endsWith('/product-versions/sources')) return Response.json({ items: [] })
    if (path.endsWith('/product-versions/import')) {
      imports.push(JSON.parse(String(init?.body)))
      return Response.json(imported, { status: 201 })
    }
    if (path.endsWith('/product-versions/pv-2')) return Response.json(imported)
    if (path.endsWith('/product-versions')) {
      versionReads.push(url)
      if (new URL(url, location.origin).searchParams.get('versionId') === imported.id)
        return Response.json({ items: [imported] })
      return Response.json({
        items:
          state === 'missing'
            ? []
            : [
                {
                  ...version,
                  disabledAt: state === 'disabled' ? 'now' : undefined,
                  product: state === 'mismatch' ? 'other' : version.product,
                },
              ],
      })
    }
    if (path.includes('/site/inventory')) {
      reads.push(path)
      return Response.json({ items: ['biz', 'erp'], total: 2 })
    }
    if (init?.method === 'POST') writes.push(JSON.parse(String(init.body)))
    return Response.json({ id: 'done' })
  })
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={['/console/env/lab/delivery/projects/new' + initial]}>
          <Routes>
            <Route path="/console/env/:env/delivery/projects/new" element={<ProjectCreatePage />} />
            <Route path="/console/env/:env/delivery/projects/done" element={null} />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>
    </TestShell>,
  )
  return { writes, reads, versionReads, imports }
}
afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

it('空场景不生成本地操作入口', () => {
  mount(true)
  expect(screen.queryByRole('button', { name: C.submit })).toBeNull()
  expect(screen.queryByRole('radio')).toBeNull()
})

it('按产品匹配现网版本，切换场景后要求重新选择，不混入隐藏字段', async () => {
  const { writes, reads } = mount()
  expect(screen.getByText('流程-deploy')).toBeTruthy()
  fireEvent.change(fieldEl('name')!, { target: { value: '回滚演练' } })
  fireEvent.mouseDown(fieldEl('targetVersionId')!)
  fireEvent.click(await findOption('erp 2.0'))
  fireEvent.click(screen.getByText('upgrade'))
  expect(screen.getByText('流程-upgrade')).toBeTruthy()
  fireEvent.mouseDown(fieldEl('targetVersionId')!)
  expect(await screen.findByText(C.cannotUpgrade, { exact: false })).toBeTruthy()
  fireEvent.keyDown(fieldEl('targetVersionId')!, { key: 'Escape' })
  expect(reads).toEqual([])
  fireEvent.click(screen.getByText('rollback'))
  const submit = screen.getByRole('button', { name: C.submit })
  await waitFor(() => expect(submit.hasAttribute('disabled')).toBe(false))
  expect(reads).toEqual(['/api/v1/environments/lab/site/inventory/products'])
  fireEvent.click(screen.getByText(C.submit))
  expect(await screen.findByText(C.productRequired)).toBeTruthy()
  expect(writes).toEqual([])
  fireEvent.mouseDown(fieldEl('product')!)
  fireEvent.click(await screen.findByText('biz'))
  fireEvent.click(screen.getByText(C.submit))
  await waitFor(() =>
    expect(writes).toEqual([{ name: '回滚演练', scenario: 'rollback', product: 'biz' }]),
  )
})

it('从产品版本进入只查询指定版本，默认填好工程名，等待主动创建', async () => {
  const { writes, versionReads } = mount(false, '?versionId=v')
  await waitFor(() => expect(fieldEl('name')?.value).toMatch(/^erp 2\.0 · deploy · /))
  expect(versionReads).toEqual(['/api/v1/environments/lab/product-versions?limit=20&versionId=v'])
  expect(writes).toEqual([])
  const name = fieldEl('name')?.value
  fireEvent.click(screen.getByRole('button', { name: C.submit }))
  await waitFor(() => expect(writes).toEqual([{ name, scenario: 'deploy', targetVersionId: 'v' }]))
})

it.each(['disabled', 'missing', 'mismatch'] as const)(
  '已选版本 %s 时不能创建，也不改选其他版本',
  async (state) => {
    const { writes } = mount(false, '?versionId=v', state)
    await screen.findByText(
      state === 'mismatch' ? msg.delivery.catalog.versionChanged : C.unavailable,
    )
    const action = screen.getByRole('button', { name: C.submit })
    expect(action.hasAttribute('disabled')).toBe(true)
    fireEvent.click(action)
    expect(writes).toEqual([])
  },
)

it('在新建工程内引入产品，重读新版本，保留手填名称和描述，等待用户创建', async () => {
  const V = msg.delivery.versions
  const { imports, writes, versionReads } = mount(false, '?versionId=v', 'import')
  await waitFor(() => expect(fieldEl('name')?.value).toMatch(/^erp/))
  fireEvent.change(fieldEl('name')!, { target: { value: '汉得产品交付' } })
  fireEvent.change(fieldEl('description')!, { target: { value: '测试环境' } })
  fireEvent.click(screen.getByRole('button', { name: V.import }))
  await screen.findByRole('dialog', { name: V.importTitle })
  fireEvent.change(screen.getByLabelText(V.sourcePath), {
    target: { value: ' order/manifest.json ' },
  })
  fireEvent.click(screen.getByRole('button', { name: V.startImport }))
  await waitFor(() => expect(versionReads.some((url) => url.includes('versionId=pv-2'))).toBe(true))
  expect(imports).toEqual([{ sourcePath: 'order/manifest.json', requireSignature: false }])
  expect(await screen.findByText('order')).toBeTruthy()
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(writes).toEqual([])
  fireEvent.click(screen.getByRole('button', { name: C.submit }))
  await waitFor(() =>
    expect(writes).toEqual([
      {
        name: '汉得产品交付',
        description: '测试环境',
        scenario: 'deploy',
        targetVersionId: 'pv-2',
      },
    ]),
  )
})

it('无版本引入权限时留在工程页选择已有版本', () => {
  mount()
  expect(screen.queryByRole('button', { name: msg.delivery.versions.import })).toBeNull()
  expect(screen.queryByRole('link', { name: msg.delivery.versions.import })).toBeNull()
  expect(screen.getByText(/请联系平台管理员/)).toBeTruthy()
})

it('重新部署只带受影响的服务，切换场景或改成全部后清除原范围', async () => {
  const { writes } = mount(false, '?versionId=v&service=api&service=web&service=api')
  expect(await screen.findByText(C.scopeOnly(['api', 'web']))).toBeTruthy()
  fireEvent.change(fieldEl('name')!, { target: { value: '更新参数' } })
  fireEvent.click(screen.getByRole('button', { name: C.submit }))
  await waitFor(() =>
    expect(writes).toEqual([
      {
        name: '更新参数',
        scenario: 'deploy',
        targetVersionId: 'v',
        selectedServices: ['api', 'web'],
      },
    ]),
  )
  cleanup()
  const next = mount(false, '?versionId=v&service=api')
  await screen.findByText(C.scopeOnly(['api']))
  fireEvent.click(screen.getByText('rollback'))
  fireEvent.click(screen.getByText('deploy'))
  await waitFor(() => expect(fieldEl('name')?.value).toContain('erp 2.0'))
  expect(screen.queryByText(C.scopeOnly(['api']))).toBeNull()
  fireEvent.click(screen.getByRole('button', { name: C.submit }))
  await waitFor(() => expect(next.writes).toHaveLength(1))
  expect(next.writes[0]).not.toHaveProperty('selectedServices')
})

it('指定了不存在的服务不能静默扩大范围，需手动改成全部', async () => {
  const { writes } = mount(false, '?versionId=v&service=missing')
  await screen.findByText(C.scopeInvalid)
  const submit = screen.getByRole('button', { name: C.submit })
  expect(submit.hasAttribute('disabled')).toBe(true)
  fireEvent.click(screen.getByRole('button', { name: C.scopeAll }))
  fireEvent.click(submit)
  await waitFor(() => expect(writes).toHaveLength(1))
  expect(writes[0]).not.toHaveProperty('selectedServices')
})

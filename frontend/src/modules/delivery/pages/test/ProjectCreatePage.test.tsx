import { afterEach, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Route, Routes } from '@/lib/router'
import { msg } from '@/i18n'
import { TestShell } from '@/testing/shell'
import { fieldEl } from '@/testing/field'
import { deliveryKeys } from '../../api'
import { ProjectCreatePage } from '../ProjectCreatePage'

const C = msg.delivery.create

function mount(empty = false, initial = '', state?: 'disabled' | 'mismatch' | 'missing') {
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
    services: [],
  }
  client.setQueryData(deliveryKeys.version('v'), version)
  client.setQueryData(deliveryKeys.versionPage('lab'), { items: [version] })
  const reads: string[] = []
  const versionReads: string[] = []
  const writes: unknown[] = []
  vi.stubGlobal('fetch', async (url: string, init?: RequestInit) => {
    const path = new URL(url, location.origin).pathname
    if (path.endsWith('/product-versions')) {
      versionReads.push(url)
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
  return { writes, reads, versionReads }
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
  fireEvent.click(await screen.findByText('erp · 2.0'))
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
  await waitFor(() => expect(fieldEl('name')?.value).toMatch(/^erp · 2.0 · deploy · /))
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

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

function mount(empty = false, query = '') {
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
  client.setQueryData(deliveryKeys.envVersions('lab'), { items: [version] })
  const reads: string[] = []
  const writes: unknown[] = []
  vi.stubGlobal('fetch', async (url: string, init?: RequestInit) => {
    const path = new URL(url, location.origin).pathname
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
        <MemoryRouter initialEntries={['/console/env/lab/delivery/projects/new' + query]}>
          <Routes>
            <Route path="/console/env/:env/delivery/projects/new" element={<ProjectCreatePage />} />
            <Route path="/console/env/:env/delivery/projects/done" element={null} />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>
    </TestShell>,
  )
  return { writes, reads }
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

it('从产品版本点过来时已经选好版本；没有这个版本就留空重选', async () => {
  const { writes } = mount(false, '?versionId=v')
  expect(screen.getByText('erp · 2.0', { exact: false, selector: 'span' })).toBeTruthy()
  fireEvent.change(fieldEl('name')!, { target: { value: '首次交付' } })
  fireEvent.click(screen.getByRole('button', { name: C.submit }))
  await waitFor(() =>
    expect(writes).toEqual([expect.objectContaining({ scenario: 'deploy', targetVersionId: 'v' })]),
  )
  cleanup()
  mount(false, '?versionId=gone')
  expect(screen.getByText(C.versionPlaceholder)).toBeTruthy()
})

it('从改过的参数点过来时只部署用旧值的服务，可以改成全部；换了场景不要版本时不带', async () => {
  const { writes } = mount(false, '?versionId=v&service=api&service=web')
  expect(screen.getByText(C.scopeOnly(['api', 'web']))).toBeTruthy()
  fireEvent.change(fieldEl('name')!, { target: { value: '更新参数' } })
  fireEvent.click(screen.getByRole('button', { name: C.submit }))
  await waitFor(() =>
    expect(writes).toEqual([expect.objectContaining({ selectedServices: ['api', 'web'] })]),
  )
  cleanup()
  const next = mount(false, '?versionId=v&service=api')
  fireEvent.click(screen.getByText('rollback'))
  expect(screen.queryByText(C.scopeOnly(['api']))).toBeNull()
  fireEvent.click(screen.getByText('deploy'))
  fireEvent.click(screen.getByRole('button', { name: C.scopeAll }))
  expect(screen.queryByText(C.scopeOnly(['api']))).toBeNull()
  fireEvent.change(fieldEl('name')!, { target: { value: '全部重装' } })
  fireEvent.click(screen.getByRole('button', { name: C.submit }))
  await waitFor(() => expect(next.writes).toHaveLength(1))
  expect(next.writes[0]).not.toHaveProperty('selectedServices')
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

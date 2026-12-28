import { afterEach, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Route, Routes } from '@/lib/router'
import { msg } from '@/i18n'
import { TestShell } from '@/testing/shell'
import { fieldEl } from '@/testing/field'
import { scenarioKey } from '@/lib/overview/projects'
import { deliveryKeys } from '../../api'
import { ProjectCreatePage } from '../ProjectCreatePage'

const C = msg.delivery.create

function mount(empty = false) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  const items = ['deploy', 'upgrade', 'rollback'].map((code) => ({
    code,
    label: code,
    requiresVersion: code !== 'rollback',
    steps: [{ key: 'stage', stage: '流程-' + code, description: '现场确认' }],
  }))
  client.setQueryData(scenarioKey('lab'), { items: empty ? [] : items })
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
  client.setQueryData(deliveryKeys.inventory('lab', '', ''), {
    items: [
      { product: 'erp', version: '1.5' },
      { product: 'biz', version: '1.0' },
    ],
  })
  const writes: unknown[] = []
  vi.stubGlobal('fetch', async (_: string, init?: RequestInit) => {
    if (init?.method === 'POST') writes.push(JSON.parse(String(init.body)))
    return Response.json({ id: 'done' })
  })
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={['/console/env/lab/delivery/projects/new']}>
          <Routes>
            <Route path="/console/env/:env/delivery/projects/new" element={<ProjectCreatePage />} />
            <Route path="/console/env/:env/delivery/projects/done" element={null} />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>
    </TestShell>,
  )
  return writes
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
  const writes = mount()
  expect(screen.getByText('流程-deploy')).toBeTruthy()
  fireEvent.change(fieldEl('name')!, { target: { value: '回滚演练' } })
  fireEvent.mouseDown(fieldEl('targetVersionId')!)
  fireEvent.click(await screen.findByText('erp · 2.0'))
  fireEvent.click(screen.getByText('upgrade'))
  expect(screen.getByText('流程-upgrade')).toBeTruthy()
  fireEvent.mouseDown(fieldEl('targetVersionId')!)
  expect(await screen.findByText(C.cannotUpgrade, { exact: false })).toBeTruthy()
  fireEvent.keyDown(fieldEl('targetVersionId')!, { key: 'Escape' })
  fireEvent.click(screen.getByText('rollback'))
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

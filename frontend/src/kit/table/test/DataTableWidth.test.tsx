import type { ReactNode } from 'react'
import { cleanup, render as mount } from '@testing-library/react'
import { MemoryRouter } from '@/lib/router'
import { afterEach, expect, it, vi } from 'vitest'

import { DataTable } from '@/kit'

vi.mock('@/lib/compat/useElementWidth', () => ({ useElementWidth: () => 733 }))
afterEach(cleanup)

it('每一列都写了宽度时，分完余量再加首末列的留白也不超过表格', () => {
  const wrapper = ({ children }: { children: ReactNode }) => <MemoryRouter>{children}</MemoryRouter>
  const { container } = mount(
    <DataTable
      columns={[
        { key: 'name', title: '名称', width: 116, maxWidth: 240, dataIndex: 'name' },
        { key: 'url', title: '地址', width: 220, maxWidth: 360, dataIndex: 'url' },
        { key: 'ops', title: '操作', width: 152 },
      ]}
      rowKey={(r) => r.name}
      data={[{ name: '收集存储', url: 'https://minio.example.com' }]}
      query={{ isLoading: false, isFetching: false, error: null, refetch: () => undefined }}
      empty={{ title: '没有存储' }}
    />,
    { wrapper },
  )
  const table = container.querySelector('table')!
  const total = [...table.querySelectorAll('col')].reduce(
    (sum, col) => sum + (parseFloat(col.style.width) || 0),
    0,
  )
  expect(parseFloat(table.style.minWidth)).toBeLessThanOrEqual(733)
  expect(total).toBeLessThanOrEqual(733)
})

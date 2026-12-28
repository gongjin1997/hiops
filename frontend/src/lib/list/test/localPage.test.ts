import { expect, it, vi } from 'vitest'
import { localPage } from '../index'

const rows = Array.from({ length: 45 }, (_, i) => i + 1)
const at = (page: number) => ({ page, pageSize: 20, setPage: vi.fn() })

it('按页切出这一段，总数是整份的条数', () => {
  expect(localPage(at(2), rows)).toMatchObject({ data: rows.slice(20, 40), total: 45, page: 2 })
  expect(localPage(at(3), rows).data).toEqual([41, 42, 43, 44, 45])
})

it('删掉几行或换了筛选以后，页码停在最后一页；没有数据时停在第 1 页', () => {
  expect(localPage(at(9), rows)).toMatchObject({ page: 3, data: [41, 42, 43, 44, 45] })
  expect(localPage(at(4), [])).toMatchObject({ page: 1, data: [], total: 0 })
  expect(localPage(at(1), undefined)).toMatchObject({ data: undefined, total: undefined })
})

import { expect, it, vi } from 'vitest'
import { localPage } from '../index'

const rows = Array.from({ length: 45 }, (_, i) => i + 1)
const at = (page: number, sort = '') => ({
  page,
  pageSize: 20,
  setPage: vi.fn(),
  sorting: { value: sort, onChange: vi.fn() },
})

it('按页切出这一段，总数是整份的条数', () => {
  expect(localPage(at(2), rows)).toMatchObject({ data: rows.slice(20, 40), total: 45, page: 2 })
  expect(localPage(at(3), rows).data).toEqual([41, 42, 43, 44, 45])
})

it('删掉几行或换了筛选以后，页码停在最后一页；没有数据时停在第 1 页', () => {
  expect(localPage(at(9), rows)).toMatchObject({ page: 3, data: [41, 42, 43, 44, 45] })
  expect(localPage(at(4), [])).toMatchObject({ page: 1, data: [], total: 0 })
  expect(localPage(at(1), undefined)).toMatchObject({ data: undefined, total: undefined })
})

it('先排再切页，没有值的始终在最后，地址里写错的字段照原来的顺序', () => {
  const hosts = [
    { ip: '10.0.0.10', seen: '2026-12-02T00:00:00Z' },
    { ip: '10.0.0.9' },
    { ip: '10.0.0.100', seen: '2026-12-09T00:00:00Z' },
  ]
  const fields = {
    ip: (h: (typeof hosts)[number]) => h.ip,
    seen: (h: (typeof hosts)[number]) => h.seen,
  }
  const order = (sort: string) =>
    localPage(at(1, sort), hosts, fields).data?.map((h) => h.ip.split('.').at(-1))
  expect(order('ip')).toEqual(['9', '10', '100'])
  expect(order('-ip')).toEqual(['100', '10', '9'])
  expect(order('seen')).toEqual(['10', '100', '9'])
  expect(order('-seen')).toEqual(['100', '10', '9'])
  expect(order('toString')).toEqual(['10', '9', '100'])
  expect(localPage(at(2, '-n'), rows, { n: (n: number) => n }).data?.[0]).toBe(25)
  // 没写能排的字段时，表头不出排序
  expect(localPage(at(1, 'ip'), hosts).sort).toBeUndefined()
})

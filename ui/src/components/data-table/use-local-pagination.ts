import * as React from 'react'
import { appConfig } from '@/config/app'

/**
 * 前端分页：数据一次拿全（几十到几百条）时，用它切出当前页，再把 pagination 交给 DataTable。
 *   const { rows, pagination } = useLocalPagination(filtered)
 *   <DataTable data={rows} pagination={pagination} />
 * 条件变了会自动回到第 1 页。
 */
export function useLocalPagination<T>(
  all: T[] | undefined,
  initialPageSize: number = appConfig.pagination.pageSize,
) {
  const [page, setPage] = React.useState(1)
  const [pageSize, setPageSize] = React.useState<number>(initialPageSize)
  const total = all?.length ?? 0
  // 条数变了（筛选、搜索）回到第一页；只比条数，调用方每次渲染给新数组也不会反复重置
  const [prevTotal, setPrevTotal] = React.useState(total)
  if (total !== prevTotal) {
    setPrevTotal(total)
    setPage(1)
  }
  const pages = Math.max(1, Math.ceil(total / pageSize))
  const current = Math.min(page, pages)
  return {
    rows: all?.slice((current - 1) * pageSize, current * pageSize),
    pagination: {
      page: current,
      pageSize,
      total,
      onChange: (p: number, s: number) => (setPage(p), setPageSize(s)),
    },
  }
}

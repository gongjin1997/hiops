import { useNavigate, useSearch } from '@tanstack/react-router'
import { useCallback } from 'react'
import { z } from 'zod'
import { appConfig } from '@/config/app'
import { usePreferences } from '@/stores/preferences'

/**
 * 列表页的查询参数保存在地址栏里：刷新、返回、分享链接都能还原筛选条件。
 *
 * 1. 路由里声明 validateSearch: listSearchSchema.extend({ status: z.array(z.string()).optional() })
 * 2. 页面里 const { search, setSearch, resetSearch } = useListParams<HostSearch>()
 */
export const listSearchSchema = z.object({
  page: z.coerce.number().int().min(1).catch(1).optional(),
  pageSize: z.coerce.number().int().min(1).max(500).catch(appConfig.pagination.pageSize).optional(),
  keyword: z.string().catch('').optional(),
  sort: z.string().optional().catch(undefined),
  order: z.enum(['asc', 'desc']).optional().catch(undefined),
})
export type ListSearch = z.infer<typeof listSearchSchema>

/** 多选筛选值：地址栏里单个值会被解析成字符串，这里统一转成数组 */
export const multiValue = z
  .union([z.array(z.string()), z.string()])
  .transform((v) => (Array.isArray(v) ? v : v ? [v] : []))
  .optional()
  .catch(undefined)

export function useListParams<S extends ListSearch>() {
  const search = useSearch({ strict: false } as never) as S
  const navigate = useNavigate()
  const defaultPageSize = usePreferences((s) => s.pageSize)

  /** 修改查询条件。除了翻页本身，任何条件变化都会回到第 1 页 */
  const setSearch = useCallback(
    (patch: Partial<S>) => {
      void navigate({
        to: '.',
        replace: true,
        search: (prev: Record<string, unknown>) => {
          const next: Record<string, unknown> = { ...prev, ...patch }
          if (!('page' in patch)) next.page = undefined
          for (const k of Object.keys(next)) {
            const v = next[k]
            if (v === undefined || v === '' || (Array.isArray(v) && v.length === 0)) delete next[k]
          }
          if (next.page === 1) delete next.page
          return next
        },
      } as never)
    },
    [navigate],
  )

  const resetSearch = useCallback(() => {
    void navigate({ to: '.', replace: true, search: {} } as never)
  }, [navigate])

  return {
    search,
    page: search.page ?? 1,
    pageSize: search.pageSize ?? defaultPageSize,
    setSearch,
    resetSearch,
  }
}

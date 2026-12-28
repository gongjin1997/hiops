// 列表状态（DESIGN.md「地址」「工具栏与筛选」「分页」）：关键字、筛选、页码写在查询串里，刷新和分享都能还原。
// ?q=&status=&page=2&pageSize=20；按时间增长的列表用游标 ?before=。
import { useCallback, useEffect, useMemo, useState } from 'react'
import { useSearchParams } from '@/lib/router'

export const PAGE_SIZES = [10, 20, 50, 100] as const
const DEFAULT_PAGE_SIZE = 20

export interface ListState {
  q: string
  page: number
  pageSize: number
  before: string
  filters: Record<string, string>
}

export interface ListStateApi extends ListState {
  setQ: (q: string) => void
  setFilter: (key: string, value: string | undefined | null) => void
  setPage: (page: number, pageSize?: number) => void
  setBefore: (cursor: string | undefined) => void
  reset: () => void
  /** 是否有任何筛选条件生效（决定“重置”是否出现、空态显示“未找到匹配的…”） */
  filtered: boolean
  /** 给接口用的查询参数 */
  query: Record<string, string | number>
}

/** 同一次操作里攒着的查询串 */
let batch: URLSearchParams | null = null

/**
 * 改查询串。点一次“查询”会连着改几个条件，路由的函数式更新拿到的是上次渲染时的地址，
 * 后一次会盖掉前一次；这里让同一次操作里的几次修改接着上一次的结果改。
 */
function editQuery(prev: URLSearchParams, edit: (p: URLSearchParams) => void): URLSearchParams {
  const next = new URLSearchParams(batch ?? prev)
  edit(next)
  if (!batch)
    queueMicrotask(() => {
      batch = null
    })
  batch = next
  return next
}

export function useListState(
  opts: {
    filterKeys?: string[]
  } = {},
): ListStateApi {
  const [sp, setSp] = useSearchParams()
  const keys = opts.filterKeys ?? []
  const keysSig = keys.join(',')

  const state: ListState = useMemo(() => {
    const filters: Record<string, string> = {}
    for (const f of keys) {
      const v = sp.get(f)
      if (v) filters[f] = v
    }
    const page = Math.max(1, Number(sp.get('page')) || 1)
    const ps = Number(sp.get('pageSize'))
    return {
      q: sp.get('q') ?? '',
      page,
      pageSize: (PAGE_SIZES as readonly number[]).includes(ps) ? ps : DEFAULT_PAGE_SIZE,
      before: sp.get('before') ?? '',
      filters,
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [sp, keysSig])

  const update = useCallback(
    (fn: (p: URLSearchParams) => void) => {
      setSp((prev) => editQuery(prev, fn), { replace: true })
    },
    [setSp],
  )

  const setOrDelete = (p: URLSearchParams, name: string, v: string | undefined | null) => {
    if (v === undefined || v === null || v === '') p.delete(name)
    else p.set(name, v)
  }

  const api: ListStateApi = {
    ...state,
    setQ: (q) =>
      update((p) => {
        setOrDelete(p, 'q', q.trim())
        p.delete('page')
        p.delete('before')
      }),
    setFilter: (key, value) =>
      update((p) => {
        setOrDelete(p, key, value ?? '')
        p.delete('page')
        p.delete('before')
      }),
    setPage: (page, pageSize) =>
      update((p) => {
        setOrDelete(p, 'page', page > 1 ? String(page) : '')
        if (pageSize !== undefined)
          setOrDelete(p, 'pageSize', pageSize !== DEFAULT_PAGE_SIZE ? String(pageSize) : '')
      }),
    setBefore: (cursor) => update((p) => setOrDelete(p, 'before', cursor ?? '')),
    reset: () =>
      update((p) => {
        for (const f of [...keys, 'q', 'page', 'before']) p.delete(f)
      }),
    filtered: !!state.q || Object.keys(state.filters).length > 0,
    query: {
      ...state.filters,
      ...(state.q ? { q: state.q } : {}),
      page: state.page,
      pageSize: state.pageSize,
    },
  }
  return api
}

/** 最后一页的内容被删光，或从过期链接打开时，按服务端给的总数回到有效页。 */
export function useLastPage(list: ListStateApi, total: number | undefined) {
  const last = total === undefined ? list.page : Math.max(1, Math.ceil(total / list.pageSize))
  useEffect(() => {
    if (list.page > last) list.setPage(last)
  }, [list, last])
}

/**
 * 整份数据已经在页面里的列表（DESIGN.md「分页」）：按地址里的页码切出当前页，展开到 DataTable 上。
 * 删掉几行或换了筛选以后页码可能超出，停在最后一页；`rows` 为空值表示还没拿到数据。
 */
export function localPage<T>(
  list: Pick<ListStateApi, 'page' | 'pageSize' | 'setPage'>,
  rows: T[] | undefined,
) {
  const page = Math.min(list.page, Math.max(1, Math.ceil((rows?.length ?? 0) / list.pageSize)))
  return {
    data: rows?.slice((page - 1) * list.pageSize, page * list.pageSize),
    total: rows?.length,
    page,
    pageSize: list.pageSize,
    onPageChange: list.setPage,
  }
}

/**
 * 游标翻页（DESIGN.md「分页」）：按时间持续增长的数据用“上一页、下一页”，不显示总页数。
 * 当前游标在地址里（?before=），走过的游标记在内存里，用来回到上一页；从分享的链接打开时“上一页”回到第一页。
 */
export function useCursorPager(
  list: Pick<ListStateApi, 'before' | 'setBefore'>,
  next: string | undefined,
) {
  const [stack, setStack] = useState<string[]>([])
  return {
    hasPrev: !!list.before,
    hasNext: !!next,
    onNext: () => {
      if (!next) return
      setStack((s) => [...s, list.before])
      list.setBefore(next)
    },
    onPrev: () => {
      const prev = stack[stack.length - 1] ?? ''
      setStack((s) => s.slice(0, -1))
      list.setBefore(prev || undefined)
    },
  }
}

/**
 * 游标翻页与时间窗查询串批量更新（DESIGN.md「分页」）：
 * - 切换筛选条件或回到第一页（paging=false）时清理 before/page；若处于相对时段，一并清理为翻页冻结的 from/to，下次请求重新现算；
 * - 翻到后续页（paging=true）时在同一条 URL 历史里写入冻结后的起止时间与游标，保证刷新与分享链接命中同一时间窗口。
 */
export function useWindowQuery(relative: boolean) {
  const [, setParams] = useSearchParams()
  return useCallback(
    (changes: Record<string, string | undefined>, paging = false) =>
      setParams(
        (prev) =>
          editQuery(prev, (next) => {
            if (!paging) {
              next.delete('before')
              next.delete('page')
              if (relative) {
                next.delete('from')
                next.delete('to')
              }
            }
            for (const [key, value] of Object.entries(changes)) {
              if (value) next.set(key, value)
              else next.delete(key)
            }
          }),
        { replace: true },
      ),
    [relative, setParams],
  )
}

/**
 * 换页或刷新时暂留同一范围内上一次确认的页面。错误和范围变化立即清空。
 * 只把返回值用于显示。游标、导出和行操作仍使用当前请求核实的数据。
 */
export function useDisplayedPage<T>(scope: string, current: T | undefined, fetching: boolean) {
  const [last, remember] = useState({ scope, page: current })
  const page = fetching && last.scope === scope ? last.page : current
  if (last.scope !== scope || last.page !== page) remember({ scope, page })
  return page
}

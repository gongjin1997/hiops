// 列表状态（DESIGN.md「地址」「工具栏与筛选」「分页」）：关键字、筛选、排序、页码写在查询串里，刷新和分享都能还原。
// ?q=&status=&sort=-createdAt&page=2&pageSize=20；按时间增长的列表用游标 ?before=。
import { useCallback, useMemo, useState } from 'react'
import { useSearchParams } from '@/lib/router'

export const PAGE_SIZES = [10, 20, 50, 100] as const

export interface ListState {
  q: string
  page: number
  pageSize: number
  /** 排序：字段名，降序前面加 - */
  sort: string
  before: string
  filters: Record<string, string>
}

export interface ListStateApi extends ListState {
  setQ: (q: string) => void
  setFilter: (key: string, value: string | undefined | null) => void
  setPage: (page: number, pageSize?: number) => void
  setSort: (sort: string) => void
  setBefore: (cursor: string | undefined) => void
  reset: () => void
  /** 是否有任何筛选条件生效（决定“重置”是否出现、空态显示“未找到匹配的…”） */
  filtered: boolean
  /** 给接口用的查询参数 */
  query: Record<string, string | number>
}

export function useListState(
  opts: {
    filterKeys?: string[]
    defaultPageSize?: number
    defaultSort?: string
    prefix?: string
  } = {},
): ListStateApi {
  const [sp, setSp] = useSearchParams()
  const pfx = opts.prefix ?? ''
  const keys = opts.filterKeys ?? []
  const keysSig = keys.join(',')
  const k = (name: string) => pfx + name

  const state: ListState = useMemo(() => {
    const filters: Record<string, string> = {}
    for (const f of keys) {
      const v = sp.get(k(f))
      if (v) filters[f] = v
    }
    const page = Math.max(1, Number(sp.get(k('page'))) || 1)
    const ps = Number(sp.get(k('pageSize')))
    return {
      q: sp.get(k('q')) ?? '',
      page,
      pageSize: (PAGE_SIZES as readonly number[]).includes(ps) ? ps : (opts.defaultPageSize ?? 20),
      sort: sp.get(k('sort')) ?? opts.defaultSort ?? '',
      before: sp.get(k('before')) ?? '',
      filters,
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [sp, keysSig, pfx, opts.defaultPageSize, opts.defaultSort])

  const update = useCallback(
    (fn: (p: URLSearchParams) => void) => {
      setSp(
        (prev) => {
          const next = new URLSearchParams(prev)
          fn(next)
          return next
        },
        { replace: true },
      )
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
        setOrDelete(p, k('q'), q.trim())
        p.delete(k('page'))
        p.delete(k('before'))
      }),
    setFilter: (key, value) =>
      update((p) => {
        setOrDelete(p, k(key), value ?? '')
        p.delete(k('page'))
        p.delete(k('before'))
      }),
    setPage: (page, pageSize) =>
      update((p) => {
        setOrDelete(p, k('page'), page > 1 ? String(page) : '')
        if (pageSize !== undefined)
          setOrDelete(
            p,
            k('pageSize'),
            pageSize !== (opts.defaultPageSize ?? 20) ? String(pageSize) : '',
          )
      }),
    setSort: (sort) =>
      update((p) => {
        setOrDelete(p, k('sort'), sort && sort !== opts.defaultSort ? sort : '')
        p.delete(k('page'))
      }),
    setBefore: (cursor) => update((p) => setOrDelete(p, k('before'), cursor ?? '')),
    reset: () =>
      update((p) => {
        for (const f of [...keys, 'q', 'page', 'before']) p.delete(k(f))
      }),
    filtered: !!state.q || Object.keys(state.filters).length > 0,
    query: {
      ...state.filters,
      ...(state.q ? { q: state.q } : {}),
      page: state.page,
      pageSize: state.pageSize,
      ...(state.sort ? { sort: state.sort } : {}),
    },
  }
  return api
}

/**
 * 游标翻页（DESIGN.md「分页」）：按时间持续增长的数据用“上一页、下一页”，不显示总页数。
 * 当前游标在地址里（?before=），走过的游标记在内存里，用来回到上一页；从分享的链接打开时“上一页”回到第一页。
 */
export function useCursorPager(list: ListStateApi, next: string | undefined) {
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
        (prev) => {
          const next = new URLSearchParams(prev)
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
          return next
        },
        { replace: true },
      ),
    [relative, setParams],
  )
}

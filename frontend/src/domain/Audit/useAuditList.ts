import { startTransition, useState } from 'react'

import { rangeToQuery } from '@/kit'
import { useSiteTimezone } from '@/lib/auth'
import { useCursorPager, useListState, useWindowQuery } from '@/lib/list'
import type { AuditEntry } from './Audit'
import type { AuditPageData } from './page'

type WindowFilter = { range?: string; from?: string; to?: string }
interface View {
  key: string
  window: { from?: string; to?: string }
  first?: string
  detail?: AuditEntry
  exportStatus: string
}

// 两个审计入口共用时间范围、翻页和刷新规则。相对时段在首次请求时固定，翻页不重新计算。
export function useAuditList(extraFilters: string[] = []) {
  const list = useListState({ filterKeys: [...extraFilters, 'outcome', 'range', 'from', 'to'] })
  const zone = useSiteTimezone()
  const [generation, setGeneration] = useState(0)
  const { range, from, to, ...fields } = list.filters
  const relative = range !== 'custom' && (!!range || !(from || to))
  const selected = range ?? (relative ? '7d' : 'custom')
  const key = JSON.stringify([
    list.q,
    fields,
    selected,
    !relative && from,
    !relative && to,
    zone,
    generation,
  ])
  const change = useWindowQuery(relative)
  function fresh(): View {
    const now = new Date()
    const window =
      !relative || (list.before && from && to)
        ? rangeToQuery('custom', from, to, '7d', zone)
        : selected === 'all'
          ? {}
          : {
              ...rangeToQuery(selected, undefined, undefined, '7d', zone, now),
              to: now.toISOString(),
            }
    return { key, window, exportStatus: '' }
  }
  // 换筛选条件时只重置本次查询，保留输入框焦点和打开的筛选面板。
  const [stored, setView] = useState(fresh)
  let view = stored
  if (view.key !== key) {
    view = fresh()
    setView(view)
  }
  const patch = (next: Partial<View>) => setView((v) => (v.key === key ? { ...v, ...next } : v))
  const refresh = () =>
    startTransition(() => {
      change({})
      setGeneration((n) => n + 1)
    })
  return {
    list,
    fields,
    view,
    patch,
    generation,
    change,
    refresh,
    query: { q: list.q || undefined, ...fields, ...view.window },
    first: list.before ? undefined : view.first,
    setBefore(before: string | undefined, first?: string) {
      patch({ first: before ? undefined : first, detail: undefined, exportStatus: '' })
      change({ before, ...(relative ? view.window : { from, to }), range: selected }, true)
    },
    controls: {
      filtered: !!(list.q || Object.values(fields).some(Boolean) || selected !== '7d'),
      onReset: list.reset,
      onRefresh: refresh,
      range: {
        allowAll: true,
        timezone: zone,
        range: relative ? range : 'custom',
        from: relative ? undefined : from,
        to: relative ? undefined : to,
        onChange: (v: WindowFilter) => change({ range: v.range, from: v.from, to: v.to }),
      },
    },
  }
}

export function useAuditPager(audit: ReturnType<typeof useAuditList>, data?: AuditPageData) {
  const pager = useCursorPager(
    {
      before: audit.list.before,
      setBefore: (before) => audit.setBefore(before, data?.first),
    },
    data?.next,
  )
  return data ? pager : { ...pager, hasPrev: false, hasNext: false }
}

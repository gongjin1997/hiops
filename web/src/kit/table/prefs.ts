import * as React from 'react'
import { clearPref, readPref, writePref } from '@/lib/prefs'

/* 每张表按 id 在本机记住显示哪些列、列的顺序和行高。只是界面偏好，不影响查询的数据。 */

export type Density = 'compact' | 'default' | 'loose'
export const DENSITIES: readonly Density[] = ['compact', 'default', 'loose']

export interface TablePrefs {
  /** 用户改过显示与否的列；没改过的按列定义（defaultHidden）走 */
  columns?: Record<string, boolean>
  /** 用户拖动后的列顺序；新增的列按代码里的位置插入 */
  order?: string[]
  density?: Density
}

const prefKey = (id: string) => `table.${id}`

function sanitize(raw: unknown): TablePrefs {
  if (!raw || typeof raw !== 'object') return {}
  const v = raw as Record<string, unknown>
  const out: TablePrefs = {}
  if (v.columns && typeof v.columns === 'object') {
    const columns: Record<string, boolean> = {}
    for (const [k, shown] of Object.entries(v.columns as Record<string, unknown>))
      if (typeof shown === 'boolean') columns[k] = shown
    out.columns = columns
  }
  if (Array.isArray(v.order)) out.order = v.order.filter((k): k is string => typeof k === 'string')
  if (typeof v.density === 'string' && (DENSITIES as readonly string[]).includes(v.density))
    out.density = v.density as Density
  return out
}

/** 没有 id 的表（详情里的子表、选择表）不存偏好，也不显示设置入口。 */
export function useTablePrefs(id: string | undefined) {
  const [prefs, setPrefs] = React.useState<TablePrefs>(() =>
    id ? sanitize(readPref<unknown>(prefKey(id), {})) : {},
  )
  const update = React.useCallback(
    (patch: Partial<TablePrefs>) =>
      setPrefs((prev) => {
        const next = { ...prev, ...patch }
        if (id) writePref(prefKey(id), next)
        return next
      }),
    [id],
  )
  const resetColumns = React.useCallback(
    () =>
      setPrefs((prev) => {
        const next: TablePrefs = { density: prev.density }
        if (id) {
          if (next.density) writePref(prefKey(id), next)
          else clearPref(prefKey(id))
        }
        return next
      }),
    [id],
  )
  return { prefs, update, resetColumns }
}

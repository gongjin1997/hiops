import type * as React from 'react'
import { msg } from '@/i18n'
import type { TablePrefs } from './prefs'

/* 列定义。首列（对象名称）和操作列固定显示、固定位置，其余列可以隐藏、调整顺序。 */

export interface Column<T> {
  key: string
  title: React.ReactNode
  /** 列设置里显示的列名；title 不是纯文字时要写 */
  label?: string
  /** 取哪个字段；数组是逐层往里取 */
  dataIndex?: keyof T | string | (string | number)[]
  /** 单元格内容；不写就直接显示字段的值 */
  // eslint-disable-next-line @typescript-eslint/no-explicit-any
  render?: (value: any, row: T, index: number) => React.ReactNode
  /** 宽度（像素）；没写的列平分剩下的宽度 */
  width?: number
  align?: 'left' | 'center' | 'right'
  /** 单行显示、放不下用省略号；默认是，操作列除外 */
  ellipsis?: boolean
  className?: string
  /** 服务端支持排序的字段名；不写则不能排序 */
  sortKey?: string
  /** 页面自己写的勾选列：手机卡片把它放在标题左边，不当成标题 */
  selection?: boolean
  /** 能否在列设置里隐藏 */
  hideable?: boolean
  /** 默认隐藏的次要列 */
  defaultHidden?: boolean
  /** 表格至少这么宽时才默认显示：宽屏多看几列，窄屏不挤。用户在列设置里选过的优先 */
  showFrom?: number
}

/** 操作列的 key。只认这两个：数据列常叫 action、op（审计动作、发布类型），不能被当成操作列。 */
const ACTION_KEYS = new Set(['ops', 'actions'])
export const isActionColumn = (c: { key: string }) => ACTION_KEYS.has(c.key)

/** 时间列宽：放得下完整的 YYYY-MM-DD HH:mm:ss */
export const TIME_WIDTH = 188
/** 没写宽度的列按这个宽度计入横向滚动的总宽 */
export const FALLBACK_WIDTH = 160

export const columnLabel = (c: { key: string; title: React.ReactNode; label?: string }) =>
  c.label ?? (typeof c.title === 'string' || typeof c.title === 'number' ? String(c.title) : c.key)

/** 一格的内容，没有值时写“—”。 */
export function cellOf<T>(c: Column<T>, row: T, index: number): React.ReactNode {
  const path = c.dataIndex
  let v: unknown = undefined
  if (path !== undefined && path !== null) {
    v = row
    for (const k of Array.isArray(path) ? path : [path])
      v =
        v === null || v === undefined
          ? undefined
          : (v as Record<string | number, unknown>)[k as string | number]
  }
  if (c.render) return c.render(v, row, index)
  return v === null || v === undefined || v === '' ? msg.common.empty : (v as React.ReactNode)
}

export interface ResolvedColumns<T> {
  /** 全部列，按用户的顺序 */
  ordered: Column<T>[]
  visible: Column<T>[]
  /** 能不能在列设置里调整 */
  adjustable: (key: string) => boolean
  isVisible: (key: string) => boolean
}

export function resolveColumns<T>(
  columns: Column<T>[],
  prefs: TablePrefs,
  /** 表格宽度；0 是量不到（测试环境），按够宽处理 */
  width = 0,
): ResolvedColumns<T> {
  const first = columns[0]
  const pinned = new Set<string>()
  if (first && !isActionColumn(first)) pinned.add(first.key)
  for (const c of columns) if (isActionColumn(c)) pinned.add(c.key)
  const adjustable = (key: string) =>
    !pinned.has(key) && columns.find((c) => c.key === key)?.hideable !== false

  // 中间的列按用户的顺序；代码里新加的列插在它前一列之后
  const middle = columns.filter((c) => !pinned.has(c.key))
  const byKey = new Map(middle.map((c) => [c.key, c]))
  const order = (prefs.order ?? []).filter((k) => byKey.has(k))
  for (let i = 0; i < middle.length; i++) {
    const key = middle[i].key
    if (order.includes(key)) continue
    const prev = middle
      .slice(0, i)
      .reverse()
      .find((c) => order.includes(c.key))
    order.splice(prev ? order.indexOf(prev.key) + 1 : 0, 0, key)
  }
  const head = first && pinned.has(first.key) && !isActionColumn(first) ? [first] : []
  const ordered = [
    ...head,
    ...order.map((k) => byKey.get(k) as Column<T>),
    ...columns.filter(isActionColumn),
  ]
  const isVisible = (key: string) => {
    if (!adjustable(key)) return true
    const c = columns.find((x) => x.key === key)
    return prefs.columns?.[key] ?? (!c?.defaultHidden && !(width && width < (c?.showFrom ?? 0)))
  }
  return { ordered, visible: ordered.filter((c) => isVisible(c.key)), adjustable, isVisible }
}

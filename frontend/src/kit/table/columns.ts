import type * as React from 'react'
import { msg } from '@/i18n'
import { isBlank } from '../display/blank'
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
  /** 内容长短不一的列（应用、制品、规则、地址）：表格有余量时从 width 放宽到这么宽，不让名称列独占 */
  maxWidth?: number
  align?: 'left' | 'center' | 'right'
  /** 能按这一列排序：写第一次点时的顺序，'name' 从小到大，'-startedAt' 从大到小（sort.tsx） */
  sort?: string
  /** 单行显示、放不下用省略号；默认是，操作列除外 */
  ellipsis?: boolean
  /** 页面自己写的勾选列：手机卡片把它放在标题左边，不当成标题 */
  selection?: boolean
  /**
   * 手机卡片里的位置：title 当标题（首列是序号、时间时用），corner 放在标题右边。
   * 不写时首列是标题，key 叫 status、state、st 的状态列放右边。
   */
  phone?: 'title' | 'corner' | 'field'
  /** 可有可无的列（说明、来源、耗时）：眼前的行一格都没有值时不占一列。操作列都没有可做的事时同样收起 */
  optional?: boolean
  /** 默认隐藏的次要列 */
  defaultHidden?: boolean
  /** 表格至少这么宽时才默认显示：宽屏多看几列，窄屏不挤。用户在列设置里选过的优先 */
  showFrom?: number
}

/** 操作列的 key。只认这两个：数据列常叫 action、op（审计动作、发布类型），不能被当成操作列。 */
const ACTION_KEYS = new Set(['ops', 'actions'])
export const isActionColumn = (c: { key: string }) => ACTION_KEYS.has(c.key)

/** 状态列的 key：手机卡片上状态不占一行，写在标题右边 */
const STATUS_KEYS = new Set(['status', 'state', 'st'])

/** 手机卡片的分工：勾选、标题、右上角的状态、操作，其余是一行一项的字段。 */
export function phoneSlots<T>(columns: Column<T>[]) {
  const check = columns.find((c) => c.selection)
  const action = columns.find(isActionColumn)
  const rest = columns.filter((c) => c !== check && c !== action)
  const title = rest.find((c) => c.phone === 'title') ?? rest[0]
  const corner =
    rest.find((c) => c !== title && c.phone === 'corner') ??
    rest.find((c) => c !== title && !c.phone && STATUS_KEYS.has(c.key))
  return { check, action, title, corner, fields: rest.filter((c) => c !== title && c !== corner) }
}

/** 时间列宽：放得下完整的 YYYY-MM-DD HH:mm:ss */
export const TIME_WIDTH = 188
/** 没写宽度的列按这个宽度计入横向滚动的总宽 */
export const FALLBACK_WIDTH = 160

/** 没写宽度的列先留到这么宽，再把多出来的分给别的列 */
export const COMFORT_WIDTH = 300

/**
 * 宽屏多出来的宽度怎么分：没写宽度的列先留够 COMFORT_WIDTH，再按差额分给写了 maxWidth 的列；
 * 还有余量就按各列宽度的比例一起放宽，名称和后面的状态不会隔着一大片空白。fixed（操作列）不放宽。
 * 只按表格宽度算，不看单元格内容，翻页和刷新时列宽不变。room 是勾选、展开以外的宽度；0 是量不到。
 */
export function columnWidths(
  columns: { width?: number; maxWidth?: number; fixed?: boolean }[],
  room: number,
): (number | undefined)[] {
  const base = columns.map((c) => c.width)
  const used = base.reduce<number>((sum, w) => sum + (w ?? COMFORT_WIDTH), 0)
  const want = columns.map((c) =>
    c.width !== undefined && c.maxWidth ? Math.max(0, c.maxWidth - c.width) : 0,
  )
  const need = want.reduce((a, b) => a + b, 0)
  const spare = room - used
  if (spare <= 0) return base
  const ratio = need ? Math.min(1, spare / need) : 0
  const grown = base.map((w, i) => (w === undefined ? w : w + Math.floor(want[i] * ratio)))
  const left = spare - need
  if (left <= 0) return grown
  const weight = columns.map((c, i) => (c.fixed ? 0 : (grown[i] ?? FALLBACK_WIDTH)))
  const total = weight.reduce((a, b) => a + b, 0)
  return grown.map((w, i) =>
    w === undefined ? w : w + (total ? Math.floor((left * weight[i]) / total) : 0),
  )
}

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

/** 去掉一格都没有值的可选列和操作列；还没有数据时照全列画表头。 */
export function usedColumns<T>(columns: Column<T>[], rows: { row: T }[]) {
  if (!rows.length) return columns
  return columns.filter(
    (c) =>
      !(c.optional || isActionColumn(c)) ||
      rows.some(({ row }, index) => !isBlank(cellOf(c, row, index))),
  )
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
  /** 勾选、展开和首末列留白占去的宽度，flex 是没写宽度的列至少多宽 */
  { extra = 0, flex = 0 } = {},
): ResolvedColumns<T> {
  const first = columns[0]
  const pinned = new Set<string>()
  if (first && !isActionColumn(first)) pinned.add(first.key)
  for (const c of columns) if (isActionColumn(c)) pinned.add(c.key)
  const adjustable = (key: string) => !pinned.has(key)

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
  const hidden = new Set(
    columns
      .filter((c) => c.defaultHidden || (width && width < (c.showFrom ?? 0)))
      .map((c) => c.key),
  )
  const isVisible = (key: string) => !adjustable(key) || (prefs.columns?.[key] ?? !hidden.has(key))
  // 到了 showFrom 还是放不下时，要求最宽的先收起，表格不为几像素横着滚；用户自己打开的列不动
  if (width) {
    let total = columns.reduce(
      (sum, c) => (isVisible(c.key) ? sum + (c.width ?? flex) : sum),
      extra,
    )
    const spare = columns
      .filter((c) => c.showFrom && isVisible(c.key) && prefs.columns?.[c.key] === undefined)
      .sort((a, b) => (b.showFrom ?? 0) - (a.showFrom ?? 0))
    for (const c of spare) {
      if (total <= width) break
      hidden.add(c.key)
      total -= c.width ?? flex
    }
  }
  return { ordered, visible: ordered.filter((c) => isVisible(c.key)), adjustable, isVisible }
}

import type { RowData } from '@tanstack/react-table'

declare module '@tanstack/react-table' {
  // eslint-disable-next-line @typescript-eslint/no-unused-vars
  interface ColumnMeta<TData extends RowData, TValue> {
    /** 列标题（列设置菜单、默认表头都用它） */
    title?: string
    /** 对齐 */
    align?: 'left' | 'center' | 'right'
    /** 固定在右侧（操作列） */
    sticky?: 'right' | 'left'
    /** 单元格 className */
    className?: string
    /** 表头 className */
    headerClassName?: string
    /** 不允许在列设置里隐藏 */
    alwaysVisible?: boolean
    /** 默认隐藏 */
    defaultHidden?: boolean
    /**
     * 合并单元格：返回这一格向下占几行。返回 0 表示被上面的格子合并掉、不渲染；1 或不写是正常一格。
     * 例如按“机房”分组的报表：每组第一行返回组的行数，其余行返回 0。
     */
    rowSpan?: (row: TData, index: number, rows: TData[]) => number
  }
}

export interface PaginationState {
  page: number
  pageSize: number
  total: number
  onChange: (page: number, pageSize: number) => void
  pageSizeOptions?: number[]
}

export interface SortingState {
  sort?: string
  order?: 'asc' | 'desc'
  onChange: (sort: string | undefined, order: 'asc' | 'desc' | undefined) => void
}

export interface SelectionState {
  selected: string[]
  onChange: (ids: string[]) => void
}

import { ChevronRight } from 'lucide-react'
import type * as React from 'react'
import { cn } from '@/lib/utils'
import { IconButton } from '../display/icon-button'

/** 表格的展开：每行下面的明细（render），或者带 children 的树形数据。 */
export interface Expansion<T> {
  /** 展开后显示的内容 */
  render?: (row: T) => React.ReactNode
  /** 这一行能不能展开，默认都能 */
  can?: (row: T) => boolean
  /** 按钮的名称，要写清展开什么、哪一行，如“展开计划明细 · web-01” */
  label?: (row: T, expanded: boolean) => string
  /** 树形数据：取下级 */
  children?: (row: T) => T[] | undefined
  /** 由页面控制展开哪些行 */
  expanded?: string[]
  onChange?: (keys: string[]) => void
  /** 一开始全部展开 */
  defaultAll?: boolean
}

/** 每行可以展开明细。 */
export function rowExpansion<T>({
  show,
  hide,
  name,
  render,
  can,
}: {
  show: string
  hide: string
  name: (row: T) => string
  render: (row: T) => React.ReactNode
  can?: (row: T) => boolean
}): Expansion<T> {
  return { render, can, label: (row, expanded) => `${expanded ? hide : show} · ${name(row)}` }
}

export function ExpandButton({
  expanded,
  label,
  onClick,
}: {
  expanded: boolean
  label: string
  onClick: () => void
}) {
  return (
    <IconButton
      size="sm"
      label={label}
      aria-expanded={expanded}
      icon={
        <ChevronRight
          aria-hidden
          className={cn('transition-transform duration-150', expanded && 'rotate-90')}
        />
      }
      onClick={(e) => {
        e.stopPropagation()
        onClick()
      }}
    />
  )
}

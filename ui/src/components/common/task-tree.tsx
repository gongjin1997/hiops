import { Check, ChevronRight, Pause, X } from 'lucide-react'
import * as React from 'react'
import { cn } from '@/lib/utils'
import { taskStatusLabel, type TaskStatus } from './task-status'

export interface TaskNode {
  id: string
  title: React.ReactNode
  status: TaskStatus
  /** 右侧计数，例如子任务完成数 [4, 4] 显示为 4 / 4 */
  progress?: [number, number]
  /** 右侧补充文字（耗时、负责人），progress 优先 */
  meta?: React.ReactNode
  children?: TaskNode[]
  /** 不能选中（例如只是分组标题） */
  disabled?: boolean
}

/** 第一层用带图标的圆圈，下层用小圆点，所有标记在同一条竖线上 */
function Marker({ status, depth }: { status: TaskStatus; depth: number }) {
  if (depth === 0) {
    return (
      <span
        className={cn(
          'relative z-[1] flex size-[18px] items-center justify-center rounded-full border-[1.5px] bg-card',
          status === 'done' && 'border-success bg-success text-success-foreground',
          status === 'failed' && 'border-destructive bg-destructive text-destructive-foreground',
          status === 'running' && 'border-primary/25',
          status === 'paused' && 'border-warning text-warning',
          (status === 'pending' || status === 'skipped') && 'border-border-strong',
        )}
      >
        {status === 'done' && <Check className="size-3" strokeWidth={3} />}
        {status === 'failed' && <X className="size-3" strokeWidth={3} />}
        {status === 'paused' && <Pause className="size-2.5" strokeWidth={3} />}
        {status === 'running' && (
          // 转动的弧线表示正在执行；系统“减少动态效果”时停住
          <span className="absolute -inset-[1.5px] animate-spin rounded-full border-[1.5px] border-transparent border-t-primary [animation-duration:1.1s]" />
        )}
      </span>
    )
  }
  const size = depth === 1 ? 'size-2' : 'size-1.5'
  return (
    <span className={cn('relative z-[1] flex items-center justify-center', size)}>
      {status === 'running' && (
        <span className="absolute inline-flex size-full animate-ping rounded-full bg-primary/50" />
      )}
      <span
        className={cn(
          'relative inline-flex size-full rounded-full',
          status === 'done' && 'bg-success',
          status === 'failed' && 'bg-destructive',
          status === 'running' && 'bg-primary',
          status === 'paused' && 'bg-warning',
          (status === 'pending' || status === 'skipped') && 'bg-border-strong',
        )}
      />
    </span>
  )
}

function flatten(
  nodes: TaskNode[],
  collapsed: Set<string>,
  depth = 0,
  out: Array<{ node: TaskNode; depth: number }> = [],
) {
  for (const n of nodes) {
    out.push({ node: n, depth })
    if (n.children?.length && !collapsed.has(n.id)) flatten(n.children, collapsed, depth + 1, out)
  }
  return out
}

/**
 * 任务树：部署流水线、审批流程、交付清单这类“有先后、有层级、每步有状态”的任务。
 * 所有状态标记串在一条竖线上；第一层可以折叠，选中的那一行高亮，键盘上下键移动。
 *
 *   <TaskTree nodes={pipeline} selected={id} onSelect={setId} />
 */
export function TaskTree({
  nodes,
  selected,
  onSelect,
  collapsible = true,
  className,
  'aria-label': ariaLabel = '任务步骤',
}: {
  nodes: TaskNode[]
  selected?: string
  onSelect?: (id: string, node: TaskNode) => void
  /** 第一层有子任务时可以折叠 */
  collapsible?: boolean
  className?: string
  'aria-label'?: string
}) {
  const [collapsed, setCollapsed] = React.useState<Set<string>>(new Set())
  const rows = flatten(nodes, collapsed)
  const listRef = React.useRef<HTMLUListElement>(null)

  const toggle = (id: string) =>
    setCollapsed((s) => {
      const next = new Set(s)
      if (next.has(id)) next.delete(id)
      else next.add(id)
      return next
    })

  const onKeyDown = (e: React.KeyboardEvent) => {
    if (e.key !== 'ArrowDown' && e.key !== 'ArrowUp') return
    const items = Array.from(
      listRef.current?.querySelectorAll<HTMLElement>('[data-tree-row]') ?? [],
    )
    const i = items.indexOf(document.activeElement as HTMLElement)
    const next =
      items[Math.min(items.length - 1, Math.max(0, i + (e.key === 'ArrowDown' ? 1 : -1)))]
    if (next) {
      e.preventDefault()
      next.focus()
    }
  }

  return (
    <ul
      ref={listRef}
      role="tree"
      aria-label={ariaLabel}
      className={cn('relative', className)}
      onKeyDown={onKeyDown}
    >
      {/* 贯穿所有标记的竖线 */}
      <span aria-hidden className="absolute bottom-4 left-[17px] top-4 w-px bg-border" />
      {rows.map(({ node, depth }) => {
        const hasChildren = !!node.children?.length
        const isCollapsed = collapsed.has(node.id)
        const isSelected = selected === node.id
        const muted = node.status === 'pending' || node.status === 'skipped'
        return (
          <li
            key={node.id}
            role="treeitem"
            aria-level={depth + 1}
            aria-selected={isSelected}
            aria-expanded={hasChildren ? !isCollapsed : undefined}
          >
            <button
              type="button"
              data-tree-row
              disabled={node.disabled && !(hasChildren && collapsible)}
              onClick={() => {
                if (hasChildren && collapsible && (node.disabled || !onSelect)) toggle(node.id)
                else if (!node.disabled) onSelect?.(node.id, node)
              }}
              title={taskStatusLabel[node.status]}
              className={cn(
                'group/row relative flex w-full items-center gap-3 rounded-md py-1.5 pl-2 pr-2.5 text-left outline-none transition-colors focus-visible:ring-[3px] focus-visible:ring-ring/20 disabled:cursor-default',
                depth === 0 ? 'min-h-9' : 'min-h-8',
                isSelected ? 'bg-accent' : 'hover:bg-accent/60',
              )}
            >
              <span className="flex w-[18px] shrink-0 justify-center">
                <Marker status={node.status} depth={depth} />
              </span>
              <span
                className={cn(
                  'min-w-0 flex-1 truncate',
                  depth === 0 ? 'text-sm font-medium' : depth === 1 ? 'text-sm' : 'text-13',
                  depth > 1 && 'pl-3',
                  muted && 'text-muted-foreground',
                  node.status === 'failed' && 'text-destructive',
                  isSelected && 'font-semibold text-foreground',
                )}
              >
                {node.title}
              </span>
              {node.progress ? (
                <span className="shrink-0 text-xs tabular-nums text-muted-foreground">
                  {node.progress[0]} / {node.progress[1]}
                </span>
              ) : (
                node.meta && (
                  <span className="shrink-0 text-xs tabular-nums text-muted-foreground">
                    {node.meta}
                  </span>
                )
              )}
              {hasChildren && collapsible && depth === 0 && (
                <span
                  role="presentation"
                  onClick={(e) => {
                    e.stopPropagation()
                    toggle(node.id)
                  }}
                  className="-mr-1 flex size-5 shrink-0 items-center justify-center rounded text-muted-foreground opacity-0 transition-opacity hover:bg-foreground/[0.06] hover:text-foreground group-hover/row:opacity-100 group-focus-visible/row:opacity-100"
                >
                  <ChevronRight
                    className={cn(
                      'size-3.5 transition-transform duration-200',
                      !isCollapsed && 'rotate-90',
                    )}
                  />
                </span>
              )}
            </button>
          </li>
        )
      })}
    </ul>
  )
}

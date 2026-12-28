import { CircleCheck, CircleX, Info, LoaderCircle, TriangleAlert } from 'lucide-react'
import type * as React from 'react'
import type { Hue } from '@/lib/kind'
import { statusOf, type StatusDomain, type Tone } from '@/lib/status'
import { cn } from '@/lib/utils'
import { hueSoft } from './hue'

/*
 * 状态怎么显示。颜色和文字都来自状态字典（lib/status），页面不写颜色；文字一律要有，不只靠颜色区分。
 * 表格和列表用圆点，对象标题旁和确认框用标签。
 */

const dot: Record<Tone, string> = {
  // 空心：没有结论的状态，和绿、蓝在色弱的人眼里也不会混
  neutral: 'border-[1.5px] border-muted-foreground/70',
  success: 'bg-success-dot',
  warning: 'bg-warning-dot',
  error: 'bg-destructive',
  processing: 'bg-info-dot',
}
const soft: Record<Tone, string> = {
  neutral: 'bg-fill text-foreground/75',
  success: 'bg-success-soft text-success',
  warning: 'bg-warning-soft text-warning',
  error: 'bg-destructive-soft text-destructive',
  processing: 'bg-info-soft text-info',
}
const icon: Record<Tone, React.ReactNode> = {
  neutral: <Info aria-hidden />,
  success: <CircleCheck aria-hidden />,
  warning: <TriangleAlert aria-hidden />,
  error: <CircleX aria-hidden />,
  processing: <LoaderCircle aria-hidden className="motion-safe:animate-spin" />,
}

/** 圆点本身；没有文字时要给 label。 */
export function ToneDot({
  tone,
  label,
  className,
}: {
  tone: Tone
  label?: string
  className?: string
}) {
  return (
    <span
      role={label ? 'img' : undefined}
      aria-label={label}
      title={label}
      data-tone={tone}
      className={cn('relative inline-flex size-2 shrink-0 rounded-full', dot[tone], className)}
    >
      {/* 进行中：外圈慢慢扩开，减少动态效果时不动 */}
      {tone === 'processing' && (
        <span
          className={cn(
            'absolute inset-0 rounded-full opacity-60 motion-safe:animate-ping motion-reduce:hidden',
            dot[tone],
          )}
        />
      )}
    </span>
  )
}

/** 状态点加文字：表格单元格、列表项。 */
export function StatusDot({
  tone,
  children,
  className,
}: {
  tone: Tone
  children: React.ReactNode
  className?: string
}) {
  return (
    <span className={cn('inline-flex min-w-0 max-w-full items-center gap-2', className)}>
      <ToneDot tone={tone} />
      <span className="min-w-0 truncate">{children}</span>
    </span>
  )
}

/** 按状态字典显示状态点：<Status domain="execution" value="running" /> */
export function Status({
  domain,
  value,
}: {
  domain: StatusDomain
  value: string | null | undefined
}) {
  const st = statusOf(domain, value)
  return <StatusDot tone={st.tone}>{st.label}</StatusDot>
}

/** 状态标签：对象标题旁、确认框、摘要栏。 */
export function StatusTag({
  tone,
  children,
  icon: withIcon = true,
}: {
  tone: Tone
  children: React.ReactNode
  icon?: boolean
}) {
  return (
    <span
      data-tone={tone}
      className={cn(
        'inline-flex h-6 max-w-full items-center gap-1 whitespace-nowrap rounded-md px-2 text-xs font-medium [&_svg]:size-3.5 [&_svg]:shrink-0',
        soft[tone],
      )}
    >
      {withIcon && icon[tone]}
      <span className="truncate">{children}</span>
    </span>
  )
}

/** 按状态字典显示状态标签。 */
export function StatusBadge({
  domain,
  value,
}: {
  domain: StatusDomain
  value: string | null | undefined
}) {
  const st = statusOf(domain, value)
  return <StatusTag tone={st.tone}>{st.label}</StatusTag>
}

/**
 * 分类标签：没有好坏之分的属性（类型、来源、架构）。可以带一个移除按钮。
 * hue 从分类字典取（lib/kind 的 hueOf），同一个取值在哪一页都是同一种颜色；不写就是灰的。
 */
export function Tag({
  children,
  hue,
  onRemove,
  removeLabel,
  className,
  title,
}: {
  children: React.ReactNode
  hue?: Hue
  onRemove?: () => void
  removeLabel?: string
  className?: string
  title?: string
}) {
  return (
    <span
      title={title}
      data-tag=""
      className={cn(
        'inline-flex h-[22px] max-w-full items-center gap-0.5 rounded px-1.5 align-middle text-xs',
        hue ? hueSoft[hue] : 'bg-tag text-foreground/85',
        onRemove && 'pr-0.5',
        className,
      )}
    >
      <span className="truncate">{children}</span>
      {onRemove && (
        <button
          type="button"
          aria-label={removeLabel}
          className="flex size-[18px] shrink-0 items-center justify-center rounded text-current opacity-70 transition-opacity hover:bg-foreground/10 hover:opacity-100"
          onClick={onRemove}
        >
          <svg viewBox="0 0 12 12" className="size-2.5" aria-hidden>
            <path
              d="M2 2l8 8M10 2l-8 8"
              stroke="currentColor"
              strokeWidth="1.5"
              strokeLinecap="round"
            />
          </svg>
        </button>
      )}
    </span>
  )
}

import { Check, Copy } from 'lucide-react'
import * as React from 'react'
import { Tooltip } from '@/components/ui/tooltip'
import { msg } from '@/i18n'
import { copyText } from '@/lib/compat/clipboard'
import {
  EMPTY,
  formatBytes,
  formatDuration,
  formatRelative,
  formatTime,
  middleEllipsis,
  timeHint,
} from '@/lib/format'
import { useDisplayTimezone } from '@/lib/format/site'
import { cn } from '@/lib/utils'

/* 数据怎么显示：时间、时长、大小、路径、等宽文字、可复制的编号、人。 */

type TimeInput = string | number | Date | null | undefined

/** 时间：默认完整时间；relative 时写“3 分钟前”，悬停看完整时间。 */
export function Time({ value, relative }: { value: TimeInput; relative?: boolean }) {
  const zone = useDisplayTimezone()
  const full = formatTime(value, zone)
  if (full === EMPTY) return <span>{EMPTY}</span>
  const hint = timeHint(value, zone, relative)
  const time = (
    <time className="whitespace-nowrap tabular-nums" dateTime={full}>
      {relative ? formatRelative(value, new Date(), zone) : full}
    </time>
  )
  return hint ? <Tooltip content={hint}>{time}</Tooltip> : time
}

export function Duration({ seconds }: { seconds: number | null | undefined }) {
  return <span className="tabular-nums">{formatDuration(seconds)}</span>
}

export function Bytes({ value }: { value: number | null | undefined }) {
  return <span className="tabular-nums">{formatBytes(value)}</span>
}

const mono = 'font-mono text-[0.92em]'

/** 路径、地址模板：放不下时在“/”“:”后面换行，始终显示全文。 */
export function PathText({ value }: { value: string | null | undefined }) {
  if (!value) return <span>{EMPTY}</span>
  const parts = value.match(/[^/:]*[/:]|[^/:]+$/g) ?? [value]
  return (
    <span className={cn(mono, 'break-words')}>
      {parts.map((p, i) => (
        <React.Fragment key={i}>
          {p}
          {i < parts.length - 1 && <wbr />}
        </React.Fragment>
      ))}
    </span>
  )
}

/** 等宽文字：地址、路径、命令。 */
export function Mono({ children, secondary }: { children: React.ReactNode; secondary?: boolean }) {
  return <span className={cn(mono, secondary && 'text-muted-foreground')}>{children ?? EMPTY}</span>
}

/** 复制按钮：点了变成对勾，1.5 秒后恢复；读屏能听到“已复制”。 */
export function CopyButton({
  value,
  label = msg.common.copy,
  className,
}: {
  value: string
  label?: string
  className?: string
}) {
  const [state, setState] = React.useState<'idle' | 'ok' | 'fail'>('idle')
  React.useEffect(() => {
    if (state === 'idle') return
    const t = window.setTimeout(() => setState('idle'), 1500)
    return () => window.clearTimeout(t)
  }, [state])
  const text =
    state === 'ok' ? msg.common.copied : state === 'fail' ? msg.common.errors.manualCopy : label
  return (
    <Tooltip content={text}>
      <button
        type="button"
        aria-label={label}
        data-copy-state={state}
        className={cn(
          'inline-flex size-6 shrink-0 items-center justify-center rounded text-muted-foreground transition-colors hover:bg-accent hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/50 [&_svg]:size-3.5',
          className,
        )}
        onClick={(e) => {
          e.stopPropagation()
          void copyText(value).then((ok) => setState(ok ? 'ok' : 'fail'))
        }}
      >
        {state === 'ok' ? <Check className="text-success" aria-hidden /> : <Copy aria-hidden />}
        <span role="status" className="sr-only">
          {state === 'idle' ? '' : text}
        </span>
      </button>
    </Tooltip>
  )
}

/** 编号、哈希：过长时中间省略，悬停看全文，旁边可以复制。 */
export function CopyText({
  value,
  head = 12,
  tail = 4,
  mono: isMono = true,
  display,
}: {
  value: string | null | undefined
  head?: number
  tail?: number
  mono?: boolean
  display?: React.ReactNode
}) {
  if (!value) return <span>{EMPTY}</span>
  const shown = display ?? middleEllipsis(value, head, tail)
  const text = <span className={cn('min-w-0 break-words', isMono && mono)}>{shown}</span>
  return (
    <span className="inline-flex max-w-full items-center gap-0.5 align-middle">
      {value !== shown ? <Tooltip content={value}>{text}</Tooltip> : text}
      <CopyButton value={value} />
    </span>
  )
}

/** 人：姓名；有登录名时跟在后面，字小一号。 */
export function Person({ name, username }: { name?: string | null; username?: string | null }) {
  const n = (name ?? '').trim()
  const u = (username ?? '').trim()
  if (!n && !u) return <span>{EMPTY}</span>
  return (
    <span>
      {n || u}
      {n && u && n !== u && <span className="ml-1.5 text-13 text-muted-foreground">{u}</span>}
    </span>
  )
}

/** 辅助说明：字段下的提示、列表项的第二行、单元格里的补充。 */
export function Hint({ children, className }: { children: React.ReactNode; className?: string }) {
  return <span className={cn('text-13 text-muted-foreground', className)}>{children}</span>
}

/** 句子里的次要文字、强调和错误文字。 */
export function Text({
  tone,
  strong,
  truncate,
  children,
  className,
  ...rest
}: {
  tone?: 'muted' | 'danger' | 'success'
  strong?: boolean
  truncate?: boolean
  children?: React.ReactNode
} & Omit<React.HTMLAttributes<HTMLSpanElement>, 'children'>) {
  return (
    <span
      {...rest}
      className={cn(
        tone === 'muted' && 'text-muted-foreground',
        tone === 'danger' && 'text-destructive',
        tone === 'success' && 'text-success',
        strong && 'font-medium',
        truncate && 'min-w-0 truncate',
        className,
      )}
    >
      {children}
    </span>
  )
}

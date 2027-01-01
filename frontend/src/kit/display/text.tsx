import { Check, Copy } from 'lucide-react'
import * as React from 'react'
import { Tooltip } from '@/components/ui/tooltip'
import { msg } from '@/i18n'
import { copyText } from '@/lib/compat/clipboard'
import {
  EMPTY,
  formatActorName,
  formatBytes,
  formatDuration,
  formatRelative,
  formatTime,
  middleEllipsis,
  secondsBetween,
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

// 可见的计时单元格共享一次时钟更新。界面切回前台时按实际时间恢复，不能累加秒数。
const subscribers = new Set<() => void>()
let clock = 0
let ticker: number | undefined

function updateClock() {
  clock = Date.now()
  subscribers.forEach((notify) => notify())
}

function restartClock() {
  if (ticker !== undefined) window.clearInterval(ticker)
  ticker = undefined
  if (document.hidden || !subscribers.size) return
  updateClock()
  ticker = window.setInterval(updateClock, 1000)
}

function followClock(notify: () => void) {
  subscribers.add(notify)
  if (subscribers.size === 1) {
    document.addEventListener('visibilitychange', restartClock)
    restartClock()
  }
  return () => {
    subscribers.delete(notify)
    if (subscribers.size) return
    document.removeEventListener('visibilitychange', restartClock)
    restartClock()
    clock = 0
  }
}

const readClock = () => clock

function RunningDuration({ since }: { since: TimeInput }) {
  const now = React.useSyncExternalStore(followClock, readClock)
  return <Duration seconds={secondsBetween(since, now)} />
}

export function Duration(props: { seconds: number | null | undefined } | { since: TimeInput }) {
  return 'since' in props ? (
    <RunningDuration since={props.since} />
  ) : (
    <span className="tabular-nums">{formatDuration(props.seconds)}</span>
  )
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

/**
 * 版本、IP、端口、状态码这些由数字和点组成的短值：正文的字体，数字等宽，成列时对得齐。
 * 等宽字体（Mono）只留给要照抄的东西：路径、命令、配置的键和值、编号、摘要。
 */
export function Digits({ children }: { children: React.ReactNode }) {
  return <span className="tabular-nums">{children ?? EMPTY}</span>
}

/** 等宽文字：要照抄的东西，路径、命令、配置的键和值。 */
export function Mono({ children, secondary }: { children: React.ReactNode; secondary?: boolean }) {
  return <span className={cn(mono, secondary && 'text-muted-foreground')}>{children ?? EMPTY}</span>
}

/** 复制按钮：点了变成对勾，1.5 秒后恢复；读屏能听到“已复制”。 */
export function CopyButton({ value, className }: { value: string; className?: string }) {
  const [state, setState] = React.useState<'idle' | 'ok' | 'fail'>('idle')
  React.useEffect(() => {
    if (state === 'idle') return
    const t = window.setTimeout(() => setState('idle'), 1500)
    return () => window.clearTimeout(t)
  }, [state])
  const text =
    state === 'ok'
      ? msg.common.copied
      : state === 'fail'
        ? msg.common.errors.manualCopy
        : msg.common.copy
  return (
    <Tooltip content={text}>
      <button
        type="button"
        aria-label={msg.common.copy}
        data-copy-state={state}
        className={cn(
          '-my-px inline-flex size-6 shrink-0 items-center justify-center rounded text-muted-foreground transition-colors hover:bg-fill hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring [&_svg]:size-3.5',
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

/** 编号、哈希：过长时中间省略，悬停看全文，旁边可以复制。全站一种长短（前 8 后 4），同一个编号在哪一页都对得上。 */
export function CopyText({
  value,
  head = 8,
  tail = 4,
  display,
  plain,
}: {
  value: string | null | undefined
  head?: number
  tail?: number
  display?: React.ReactNode
  /** IP 这类用正文的字体，数字等宽 */
  plain?: boolean
}) {
  if (!value) return <span>{EMPTY}</span>
  const shown = display ?? middleEllipsis(value, head, tail)
  // 已经截短的不再折行
  const cut = value !== shown
  const text = (
    <span
      className={cn(
        'min-w-0',
        cut ? 'whitespace-nowrap' : 'break-words',
        plain ? 'tabular-nums' : mono,
      )}
    >
      {shown}
    </span>
  )
  return (
    <span className="inline-flex max-w-full items-center gap-0.5 align-middle">
      {cut ? <Tooltip content={value}>{text}</Tooltip> : text}
      <CopyButton value={value} />
    </span>
  )
}

/** 人：姓名；有登录名时跟在后面，字小一号。 */
export function Person({ name, username }: { name?: string | null; username?: string | null }) {
  const u = (username ?? '').trim()
  const n = u ? name?.trim() : formatActorName(name)
  if (!n && !u) return <span>{EMPTY}</span>
  return (
    <span>
      {n || u}
      {n && u && n !== u && <span className="ml-1.5 text-13 text-muted-foreground">{u}</span>}
    </span>
  )
}

/** 窄表格里把操作人和完整时间排在同一列。 */
export function ActorTime({ actor, at }: { actor?: string | null; at: TimeInput }) {
  const name = formatActorName(actor)
  return (
    <span className="flex min-w-0 flex-col gap-1">
      <span className="truncate" title={name || undefined}>
        {name || EMPTY}
      </span>
      <span className="text-13 text-muted-foreground">
        <Time value={at} />
      </span>
    </span>
  )
}

/** 辅助说明：字段下的提示、列表项的第二行、单元格里的补充。 */
export function Hint({ children, className }: { children: React.ReactNode; className?: string }) {
  return <span className={cn('text-13 text-muted-foreground', className)}>{children}</span>
}

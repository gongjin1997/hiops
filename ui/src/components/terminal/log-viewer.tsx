import {
  ArrowDown,
  ChevronDown,
  ChevronUp,
  Copy,
  Download,
  Maximize2,
  Minimize2,
  Search,
  WrapText,
  X,
} from 'lucide-react'
import * as React from 'react'
import { Tooltip } from '@/components/ui/tooltip'
import { useCopy } from '@/hooks/use-copy'
import { cn } from '@/lib/utils'
import {
  detectLevel,
  parseAnsi,
  readable,
  type AnsiSegment,
  type AnsiStyle,
  type LogLevel,
} from './ansi'
import { terminalFont, terminalTheme as t } from './palette'

type LevelFilter = 'all' | 'warn' | 'error'

const levelColor: Record<LogLevel, string> = {
  trace: t.brightBlack,
  debug: t.brightBlack,
  info: t.green,
  warn: t.yellow,
  error: t.red,
  fatal: t.brightRed,
}
const levelRank: Record<LogLevel, number> = {
  trace: 0,
  debug: 1,
  info: 2,
  warn: 3,
  error: 4,
  fatal: 5,
}

// 行首时间戳：2026-12-21 11:26:02.123 / 11:26:02 / [11:26:02]
const TS_RE =
  /^\[?(\d{4}-\d{2}-\d{2}[ T])?\d{2}:\d{2}:\d{2}(?:[.,]\d{1,6})?(?:Z|[+-]\d{2}:?\d{2})?\]?/

interface Line {
  /** 堆栈等续写行沿用上一行等级，计数时不算 */
  cont?: boolean
  raw: string
  /** 这一行开始前、结束后的样式和等级：前面没变的行不用重新解析 */
  before: Context
  after: Context
  plain: string
  level?: LogLevel
  segments: AnsiSegment[]
}

interface Context {
  state: AnsiStyle
  last?: LogLevel
}
const start: Context = { state: {} }

function parseLine(raw: string, before: Context): Line {
  const r = parseAnsi(raw, before.state)
  const plain = r.segments.map((x) => x.text).join('')
  // 堆栈、换行续写的行沿用上一行的等级，筛选“错误”时不会把堆栈丢掉
  const cont = /^(\s+|at |caused by|Caused by|\.\.\. \d+ more)/.test(plain)
  const level = detectLevel(plain) ?? (cont ? before.last : undefined)
  const after: Context =
    r.state === before.state && (cont || level === before.last)
      ? before
      : { state: r.state, last: cont ? before.last : level }
  const colored = r.segments.some((x) => Object.keys(x.style).length > 0)
  const segments = colored ? colorLevelToken(r.segments, level) : decoratePlain(plain, level)
  return { raw, plain, cont, level, segments, before, after }
}

/** 逐行解析，记住上次的结果：日志在涨的时候，前面没变的行直接用。from 是第一行的行号（从 0 起） */
function createLineParser() {
  let old: { from: number; lines: Line[] } = { from: 0, lines: [] }
  return (raws: string[], from: number): Line[] => {
    let ctx = start
    const lines = raws.map((raw, i) => {
      const known = old.lines[i + from - old.from]
      if (!i && known) ctx = known.before // 前面的丢掉以后，颜色接着原来的
      const line = known?.raw === raw && known.before === ctx ? known : parseLine(raw, ctx)
      ctx = line.after
      return line
    })
    old = { from, lines }
    return lines
  }
}

function toStyle(s: AnsiStyle): React.CSSProperties | undefined {
  if (!Object.keys(s).length) return undefined
  const bg = s.inverse ? (s.fg ?? t.foreground) : s.bg
  const fg = s.inverse ? (s.bg ?? t.background) : (s.fg ?? (bg && t.foreground))
  return {
    color: fg && readable(fg, bg),
    backgroundColor: bg,
    fontWeight: s.bold ? 600 : undefined,
    opacity: s.dim ? 0.65 : undefined,
    fontStyle: s.italic ? 'italic' : undefined,
    textDecoration:
      [s.underline && 'underline', s.strike && 'line-through'].filter(Boolean).join(' ') ||
      undefined,
  }
}

const LEVEL_TOKEN =
  /\b(TRACE|DEBUG|INFO|NOTICE|WARN(?:ING)?|ERROR|ERR|FATAL|CRIT(?:ICAL)?|PANIC)\b/i

/** 带颜色的行里，程序没给等级字样上色时补上 */
function colorLevelToken(segs: AnsiSegment[], level?: LogLevel): AnsiSegment[] {
  if (!level) return segs
  let pos = 0
  for (let i = 0; i < segs.length; i++) {
    const seg = segs[i]!
    if (pos > 40) break
    if (!seg.style.fg) {
      const m = LEVEL_TOKEN.exec(seg.text)
      if (m) {
        return [
          ...segs.slice(0, i),
          { text: seg.text.slice(0, m.index), style: seg.style },
          {
            text: m[0],
            style: { ...seg.style, fg: levelColor[level], bold: levelRank[level] >= 3 },
          },
          { text: seg.text.slice(m.index + m[0].length), style: seg.style },
          ...segs.slice(i + 1),
        ]
      }
    }
    pos += seg.text.length
  }
  return segs
}

/** 没带颜色的普通日志：时间戳变暗、等级上色 */
function decoratePlain(plain: string, level?: LogLevel): AnsiSegment[] {
  const out: AnsiSegment[] = []
  let rest = plain
  const ts = TS_RE.exec(rest)
  if (ts) {
    out.push({ text: ts[0], style: { fg: t.muted } })
    rest = rest.slice(ts[0].length)
  }
  if (level) {
    const m = LEVEL_TOKEN.exec(rest)
    if (m && m.index < 40) {
      out.push({ text: rest.slice(0, m.index), style: {} })
      out.push({ text: m[0], style: { fg: levelColor[level], bold: levelRank[level] >= 3 } })
      rest = rest.slice(m.index + m[0].length)
    }
  }
  const body: AnsiStyle =
    level === 'error' || level === 'fatal'
      ? { fg: '#f5c2bd' }
      : level === 'debug' || level === 'trace'
        ? { fg: t.muted }
        : {}
  out.push({ text: rest, style: body })
  return out
}

function highlight(text: string, q: string, key: string): React.ReactNode {
  if (!q) return text
  const lower = text.toLowerCase()
  const parts: React.ReactNode[] = []
  let i = 0
  let at = lower.indexOf(q)
  while (at >= 0) {
    if (at > i) parts.push(text.slice(i, at))
    parts.push(
      <mark
        key={`${key}-${at}`}
        className="rounded-sm text-inherit"
        style={{ backgroundColor: 'rgba(233, 196, 106, 0.38)', color: 'inherit' }}
      >
        {text.slice(at, at + q.length)}
      </mark>,
    )
    i = at + q.length
    at = lower.indexOf(q, i)
  }
  if (i < text.length) parts.push(text.slice(i))
  return parts
}

/** 一行。日志在涨的时候，前面没变的行不重画 */
const LogRow = React.memo(function LogRow({
  line: l,
  n,
  query,
  current,
  wrap,
}: {
  line: Line
  n: number
  query: string
  current: boolean
  wrap: boolean
}) {
  return (
    <div
      data-n={n}
      className={cn(
        'flex px-0 hover:bg-white/[0.035]',
        (l.level === 'error' || l.level === 'fatal') && 'bg-[rgba(242,115,107,0.07)]',
        current && 'bg-[rgba(233,196,106,0.12)]',
      )}
    >
      <span
        className="w-12 shrink-0 select-none pr-3 text-right tabular-nums"
        style={{ color: t.gutter }}
        aria-hidden
      >
        {n}
      </span>
      <span
        className={cn(
          'min-w-0 flex-1 pr-4',
          wrap ? 'whitespace-pre-wrap break-all' : 'whitespace-pre',
        )}
      >
        {l.segments.map((s, i) => (
          <span key={i} style={toStyle(s.style)}>
            {highlight(s.text, query, `${n}-${i}`)}
          </span>
        ))}
        {!l.plain && ' '}
      </span>
    </div>
  )
})

/**
 * 日志查看：黑底、按 xterm-256color 显示 ANSI 颜色；没有颜色的普通日志按等级自动上色，时间戳变暗。
 * 搜索（回车 / 上下跳转）、按等级过滤、自动换行、跟随最新、复制、下载、全屏。
 * 实时日志直接往 lines 里追加；用户往上翻时停止跟随，底部提示有多少新日志。
 *
 *   <LogViewer title="order-service" lines={lines} live />
 */
export function LogViewer({
  lines: rawLines,
  first = 0,
  title,
  live,
  status,
  height = 420,
  maxLines = 5000,
  className,
  downloadUrl,
  empty,
  notice,
  toolbarExtra,
}: {
  lines: string[]
  /** 前面已经丢掉多少行，行号接着往下数 */
  first?: number
  title?: React.ReactNode
  /** 实时日志：标题旁显示“实时”，默认跟随最新 */
  live?: boolean
  /** 标题旁的状态文字，例如“连接已断开” */
  status?: React.ReactNode
  /** 数字是像素；'fill' 撑满父容器 */
  height?: number | 'fill'
  /** 最多保留多少行，超过从头丢弃 */
  maxLines?: number
  className?: string
  /** 下载完整日志的地址；不传就没有下载按钮 */
  downloadUrl?: string
  /** 还没有日志时显示什么 */
  empty?: React.ReactNode
  /** 日志上方的一行说明，例如“前面的太长，这里只有最后一段” */
  notice?: React.ReactNode
  toolbarExtra?: React.ReactNode
}) {
  const [wrap, setWrap] = React.useState(true)
  const [follow, setFollow] = React.useState(true)
  const [level, setLevel] = React.useState<LevelFilter>('all')
  const [q, setQ] = React.useState('')
  const [searchOpen, setSearchOpen] = React.useState(false)
  const [hit, setHit] = React.useState(0)
  const [full, setFull] = React.useState(false)
  const total = first + rawLines.length
  const [seen, setSeen] = React.useState(total)
  const bodyRef = React.useRef<HTMLDivElement>(null)
  const { copy, copied } = useCopy()

  const offset = first + Math.max(0, rawLines.length - maxLines)
  const [parse] = React.useState(createLineParser)
  const parsed = React.useMemo(
    () => parse(rawLines.length > maxLines ? rawLines.slice(-maxLines) : rawLines, offset),
    [parse, rawLines, maxLines, offset],
  )

  const shown = parsed
    .map((line, i) => ({ line, n: i + 1 + offset }))
    .filter(
      ({ line: l }) =>
        level === 'all' || (l.level && levelRank[l.level] >= (level === 'warn' ? 3 : 4)),
    )
  const query = q.trim().toLowerCase()
  const hits = query
    ? shown.filter((l) => l.line.plain.toLowerCase().includes(query)).map((l) => l.n)
    : []
  const counts = {
    warn: parsed.filter((l) => !l.cont && l.level === 'warn').length,
    error: parsed.filter((l) => !l.cont && l.level && levelRank[l.level] >= 4).length,
  }

  // 跟随最新：有新行时滚到底
  React.useLayoutEffect(() => {
    const el = bodyRef.current
    if (el && follow && !query) el.scrollTop = el.scrollHeight
  }, [rawLines, follow, query, level, wrap])
  const fresh = follow ? 0 : Math.max(0, total - seen)

  const jump = (dir: 1 | -1) => {
    if (!hits.length) return
    const next = (hit + dir + hits.length) % hits.length
    setHit(next)
    setFollow(false)
    bodyRef.current?.querySelector(`[data-n="${hits[next]}"]`)?.scrollIntoView({ block: 'center' })
  }

  const btn =
    'flex size-7 items-center justify-center rounded-md text-[--term-muted] transition-colors hover:bg-white/[0.08] hover:text-[--term-fg] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-white/30 aria-pressed:bg-white/[0.1] aria-pressed:text-[--term-fg]'

  const panel = (
    <div
      className={cn(
        'flex flex-col overflow-hidden rounded-lg border border-black/40 shadow-sm',
        full && 'fixed inset-3 z-50 rounded-xl shadow-2xl md:inset-6',
        height === 'fill' && !full && 'h-full min-h-[280px]',
        className,
      )}
      style={
        {
          backgroundColor: t.background,
          color: t.foreground,
          '--term-fg': t.foreground,
          '--term-muted': t.muted,
        } as React.CSSProperties
      }
      role="region"
      aria-label={typeof title === 'string' ? `${title} 日志` : '日志'}
    >
      {/* 工具栏：和日志同一块深色面板，不另起白色标题栏 */}
      <div className="flex min-h-10 shrink-0 flex-wrap items-center gap-x-3 gap-y-1 border-b border-white/[0.07] px-3 py-1.5 text-xs">
        <div className="flex min-w-0 items-center gap-2">
          {live && (
            <span className="relative flex size-2">
              <span
                className="absolute inline-flex size-full animate-ping rounded-full opacity-60"
                style={{ backgroundColor: t.green }}
              />
              <span
                className="relative inline-flex size-2 rounded-full"
                style={{ backgroundColor: t.green }}
              />
            </span>
          )}
          {title && (
            <span className="truncate font-medium" style={{ fontFamily: terminalFont }}>
              {title}
            </span>
          )}
          {status && <span style={{ color: t.muted }}>{status}</span>}
        </div>
        {(counts.warn + counts.error > 0 || level !== 'all') && (
          <div
            className="flex items-center rounded-md bg-white/[0.05] p-0.5"
            role="radiogroup"
            aria-label="按等级过滤"
          >
            {(
              [
                ['all', '全部', parsed.length],
                ['warn', '警告以上', counts.warn + counts.error],
                ['error', '错误', counts.error],
              ] as const
            ).map(([v, label, n]) => (
              <button
                key={v}
                type="button"
                role="radio"
                aria-checked={level === v}
                onClick={() => setLevel(v)}
                className={cn(
                  'rounded px-2 py-0.5 transition-colors',
                  level === v
                    ? 'bg-white/[0.12] text-[--term-fg]'
                    : 'text-[--term-muted] hover:text-[--term-fg]',
                )}
              >
                {label}
                <span className="ml-1 tabular-nums opacity-70">{n}</span>
              </button>
            ))}
          </div>
        )}
        <div className="ml-auto flex items-center gap-0.5">
          {searchOpen ? (
            <div className="mr-1 flex h-7 items-center gap-1 rounded-md bg-white/[0.06] pl-2 pr-0.5 ring-1 ring-white/10 focus-within:ring-white/25">
              <Search className="size-3.5 shrink-0" style={{ color: t.muted }} />
              <input
                autoFocus
                value={q}
                onChange={(e) => {
                  setQ(e.target.value)
                  setHit(0)
                }}
                onKeyDown={(e) => {
                  if (e.key === 'Enter') jump(e.shiftKey ? -1 : 1)
                  if (e.key === 'Escape') {
                    setQ('')
                    setSearchOpen(false)
                  }
                }}
                placeholder="搜索日志"
                aria-label="搜索日志"
                className="w-32 bg-transparent text-xs text-[--term-fg] outline-none placeholder:text-[--term-muted] sm:w-40"
              />
              <span className="min-w-10 text-right tabular-nums" style={{ color: t.muted }}>
                {query ? `${hits.length ? hit + 1 : 0}/${hits.length}` : ''}
              </span>
              <button type="button" className={btn} aria-label="上一个" onClick={() => jump(-1)}>
                <ChevronUp className="size-3.5" />
              </button>
              <button type="button" className={btn} aria-label="下一个" onClick={() => jump(1)}>
                <ChevronDown className="size-3.5" />
              </button>
              <button
                type="button"
                className={btn}
                aria-label="关闭搜索"
                onClick={() => {
                  setQ('')
                  setSearchOpen(false)
                }}
              >
                <X className="size-3.5" />
              </button>
            </div>
          ) : (
            <Tooltip content="搜索（Ctrl + F）">
              <button
                type="button"
                className={btn}
                aria-label="搜索"
                onClick={() => setSearchOpen(true)}
              >
                <Search className="size-3.5" />
              </button>
            </Tooltip>
          )}
          <Tooltip content={wrap ? '不换行' : '自动换行'}>
            <button
              type="button"
              className={btn}
              aria-label="自动换行"
              aria-pressed={wrap}
              onClick={() => setWrap((w) => !w)}
            >
              <WrapText className="size-3.5" />
            </button>
          </Tooltip>
          <Tooltip content={follow ? '停止跟随' : '跟随最新'}>
            <button
              type="button"
              className={btn}
              aria-label="跟随最新"
              aria-pressed={follow}
              onClick={() => {
                setFollow((f) => !f)
                setSeen(total)
              }}
            >
              <ArrowDown className="size-3.5" />
            </button>
          </Tooltip>
          <Tooltip content={copied ? '已复制' : '复制全部'}>
            <button
              type="button"
              className={btn}
              aria-label="复制全部"
              onClick={() => copy(shown.map((l) => l.line.plain).join('\n'))}
            >
              <Copy className="size-3.5" />
            </button>
          </Tooltip>
          {downloadUrl && (
            <Tooltip content="下载全部">
              <a className={btn} aria-label="下载全部" href={downloadUrl} download>
                <Download className="size-3.5" />
              </a>
            </Tooltip>
          )}
          {toolbarExtra}
          <Tooltip content={full ? '退出全屏' : '全屏'}>
            <button
              type="button"
              className={btn}
              aria-label={full ? '退出全屏' : '全屏'}
              onClick={() => setFull((f) => !f)}
            >
              {full ? <Minimize2 className="size-3.5" /> : <Maximize2 className="size-3.5" />}
            </button>
          </Tooltip>
        </div>
      </div>

      {notice && (
        <div
          className="shrink-0 border-b border-white/[0.07] px-3 py-1.5 text-xs"
          style={{ color: t.muted }}
        >
          {notice}
        </div>
      )}
      <div className="relative min-h-0 flex-1">
        <div
          ref={bodyRef}
          tabIndex={0}
          aria-label="日志内容"
          onKeyDown={(e) => {
            // 焦点在日志里时 Ctrl/⌘+F 打开日志内搜索，而不是浏览器整页搜索
            if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'f') {
              e.preventDefault()
              setSearchOpen(true)
            } else if (e.key === 'Escape' && full) setFull(false)
          }}
          className={cn(
            'term-scroll overflow-auto py-2 text-code leading-5 focus-visible:outline-none',
            // 撑满模式下内容不参与撑高，外框多高就显示多高
            height === 'fill' || full ? 'absolute inset-0' : 'h-full',
          )}
          style={{
            fontFamily: terminalFont,
            maxHeight: height === 'fill' || full ? undefined : height,
          }}
          onScroll={(e) => {
            const el = e.currentTarget
            const atBottom = el.scrollHeight - el.scrollTop - el.clientHeight < 24
            if (atBottom && !follow) {
              setFollow(true)
              setSeen(total)
            } else if (!atBottom && follow) {
              setFollow(false)
              setSeen(total)
            }
          }}
        >
          {shown.length === 0 ? (
            <div className="px-4 py-8 text-center text-xs" style={{ color: t.muted }}>
              {parsed.length
                ? '没有这个等级的日志'
                : (empty ?? (live ? '等待日志输出…' : '没有日志'))}
            </div>
          ) : (
            shown.map(({ line, n }) => (
              <LogRow
                key={n}
                line={line}
                n={n}
                query={query}
                current={!!query && hits[hit] === n}
                wrap={wrap}
              />
            ))
          )}
        </div>
        {fresh > 0 && (
          <button
            type="button"
            onClick={() => {
              setFollow(true)
              setSeen(total)
            }}
            className="absolute bottom-3 left-1/2 flex -translate-x-1/2 items-center gap-1.5 rounded-full px-3 py-1 text-xs font-medium shadow-lg"
            style={{ backgroundColor: t.foreground, color: t.background }}
          >
            <ArrowDown className="size-3.5" />
            {fresh} 行新日志
          </button>
        )}
      </div>
    </div>
  )

  return full ? (
    <>
      <div className="fixed inset-0 z-50 bg-black/50" onClick={() => setFull(false)} aria-hidden />
      {panel}
    </>
  ) : (
    panel
  )
}

// 日志（DESIGN.md「代码与日志」）：查找、换行、跟随、复制、下载全部、全屏；错误行、警告行着色；大日志先载入最后 2,000 行。
// 终端控制码按 xterm-256color 显示（ansi.ts）；查找、复制、下载用的都是去掉控制码后的文字。
import { useMemo, useRef, useState, type CSSProperties, type ReactNode } from 'react'

import { Copy, Download, Maximize, Minimize, Search } from 'lucide-react'
import { msg } from '@/i18n'
import { createAnsiParser, type AnsiLine, type AnsiStyle } from './ansi'
import { useLogWindow } from './useLogWindow'
import s from './log.module.css'
import { copyText } from '@/lib/compat/clipboard'
import { useDark } from '@/lib/theme'
import { Button, IconButton, Input, Switch, toast } from '@/kit'

export type LogLevel = 'error' | 'warn' | 'system' | 'info'
export interface LogLine {
  text: string
  level?: LogLevel
}

const ERR = /\b(error|fatal|failed|failure|exception|panic)\b|错误|失败|异常/i
const WARN = /\b(warn|warning)\b|警告/i

/** 没有标级别的行按关键字判断错误、警告（看去掉控制码后的文字：颜色码会和后面的单词连在一起）。 */
export function toLogLines(text: string, system?: (line: string) => boolean): LogLine[] {
  const parse = createAnsiParser()
  return text
    .replace(/\r\n/g, '\n')
    .split('\n')
    .map((t) => {
      const plain = parse(t).text
      return {
        text: t,
        level: system?.(plain)
          ? 'system'
          : ERR.test(plain)
            ? 'error'
            : WARN.test(plain)
              ? 'warn'
              : 'info',
      }
    })
}

const spanStyle = (st: AnsiStyle): CSSProperties => ({
  color: st.color,
  backgroundColor: st.background,
  fontWeight: st.bold ? 600 : undefined,
  fontStyle: st.italic ? 'italic' : undefined,
  textDecorationLine:
    [st.underline && 'underline', st.strike && 'line-through'].filter(Boolean).join(' ') ||
    undefined,
})

/** 一行的内容：先按查找命中切开，再按颜色切开，命中跨过两种颜色时两段都标出来。 */
function renderLine(line: AnsiLine, pattern: RegExp | null): ReactNode {
  const marks = (
    text: string,
    from: number,
    hits: [number, number][],
    key: string,
  ): ReactNode[] => {
    const out: ReactNode[] = []
    let at = 0
    for (const [a, b] of hits) {
      const start = Math.max(0, a - from)
      const end = Math.min(text.length, b - from)
      if (end <= start) continue
      if (start > at) out.push(text.slice(at, start))
      out.push(<mark key={`${key}-${start}`}>{text.slice(start, end)}</mark>)
      at = end
    }
    if (at < text.length) out.push(text.slice(at))
    return out
  }
  const hits: [number, number][] = []
  if (pattern) {
    let at = 0
    line.text.split(pattern).forEach((part, i) => {
      if (i % 2) hits.push([at, at + part.length])
      at += part.length
    })
  }
  if (!line.spans) return hits.length ? marks(line.text, 0, hits, 'm') : line.text || ' '
  let from = 0
  return line.spans.map((sp, i) => {
    const body = hits.length ? marks(sp.text, from, hits, String(i)) : sp.text
    from += sp.text.length
    return sp.style ? (
      <span key={i} style={spanStyle(sp.style)}>
        {body}
      </span>
    ) : (
      <span key={i}>{body}</span>
    )
  })
}

export interface LogViewerProps {
  lines: LogLine[]
  /** 执行中：默认跟随最新，到终态后停止 */
  running?: boolean
  /** 到达终态后最后一行写明结果和退出码 */
  endNote?: ReactNode
  hasEarlier?: boolean
  onLoadEarlier?: () => void
  loadingEarlier?: boolean
  filename?: string
  bordered?: boolean
  /** 工具条左侧的额外内容（如主机名） */
  title?: ReactNode
  /** 没有日志时正文里的说明；不传时执行中写“加载中”，否则写“暂无日志” */
  empty?: ReactNode
  ariaLabel: string
}

export function LogViewer({
  lines,
  running,
  endNote,
  hasEarlier,
  onLoadEarlier,
  loadingEarlier,
  filename = 'log.txt',
  bordered,
  title,
  empty,
  ariaLabel,
}: LogViewerProps) {
  const composing = useRef(false)
  const [q, setQ] = useState('')
  const [wrap, setWrap] = useState(true)
  const [full, setFull] = useState(false)
  const dark = useDark()
  const query = q.trim()
  const pattern = useMemo(
    () => (query ? new RegExp('(' + query.replace(/[.*+?^${}|[\]\\]/g, '\\$&') + ')', 'iu') : null),
    [query],
  )
  // 颜色会延续到后面的行，所以从第一行起按顺序解析；没有控制码的行直接沿用原文字
  const shown = useMemo(() => {
    const parse = createAnsiParser(dark)
    return lines.map((line) => parse(line.text))
  }, [lines, dark])
  const hits = useMemo(() => {
    const out: number[] = []
    if (pattern)
      shown.forEach((line, i) => {
        if (pattern.test(line.text)) out.push(i)
      })
    return out
  }, [shown, pattern])
  const { scroll, header, rows, view, onScroll, onKeyDown, earlier, follow, next } = useLogWindow(
    lines,
    running,
    wrap,
    query,
    hits,
  )
  const current = hits[view.cursor]
  const loading = view.first === 0 && !!loadingEarlier
  const all = () => shown.map((line) => line.text).join('\n')
  const copy = async () => {
    if (await copyText(all())) void toast.success(msg.common.copied)
    else void toast.error(msg.common.errors.operationFailed(0))
  }
  const download = () => {
    const url = URL.createObjectURL(new Blob([all()], { type: 'text/plain;charset=utf-8' }))
    const a = document.createElement('a')
    a.href = url
    a.download = filename
    a.click()
    URL.revokeObjectURL(url)
  }

  return (
    <div
      className={[s.box, bordered ? s.bordered : '', full ? s.full : ''].join(' ')}
      onKeyDown={(e) => {
        if (full && e.key === 'Escape') {
          e.stopPropagation()
          setFull(false)
        }
      }}
    >
      <div className={s.bar}>
        {title}
        <Input
          size="sm"
          wrapperClassName={s.search}
          leading={<Search aria-hidden />}
          placeholder={msg.common.logSearch}
          aria-label={msg.common.logSearch}
          clearable
          onCompositionStart={() => {
            composing.current = true
          }}
          onCompositionEnd={(e) => {
            composing.current = false
            setQ(e.currentTarget.value)
          }}
          onChange={(e) => {
            if (!composing.current) setQ(e.target.value)
          }}
          onEnter={(e) => {
            if (composing.current || e.nativeEvent.isComposing) return
            e.preventDefault()
            next(e.shiftKey)
          }}
        />
        {query && (
          <span
            className="min-w-[44px] whitespace-nowrap text-13 tabular-nums text-muted-foreground"
            aria-live="polite"
          >
            {hits.length ? `${view.cursor + 1} / ${hits.length}` : '0 / 0'}
          </span>
        )}
        <label className="inline-flex items-center gap-2 whitespace-nowrap text-13 text-muted-foreground">
          <Switch size="sm" checked={wrap} onChange={setWrap} />
          {msg.common.logWrap}
        </label>
        {running !== undefined && (
          <label className="inline-flex items-center gap-2 whitespace-nowrap text-13 text-muted-foreground">
            <Switch size="sm" checked={view.follow} onChange={follow} />
            {msg.common.logFollow}
          </label>
        )}
        <div className="ml-auto flex items-center gap-0.5">
          <IconButton
            size="sm"
            label={msg.common.copy}
            icon={<Copy aria-hidden />}
            onClick={() => void copy()}
          />
          <IconButton
            size="sm"
            label={msg.common.logDownload}
            icon={<Download aria-hidden />}
            onClick={download}
          />
          <IconButton
            size="sm"
            label={full ? msg.common.exitFullscreen : msg.common.fullscreen}
            icon={full ? <Minimize aria-hidden /> : <Maximize aria-hidden />}
            onClick={() => setFull((v) => !v)}
          />
        </div>
      </div>
      <div
        ref={scroll}
        className={[s.scroll, wrap ? s.wrapOn : ''].join(' ')}
        onScroll={onScroll}
        onKeyDown={onKeyDown}
        role="log"
        aria-label={ariaLabel}
        aria-live={running && view.follow ? 'polite' : 'off'}
        tabIndex={0}
      >
        <div ref={header} className="pt-2">
          {(view.first > 0 || (hasEarlier && onLoadEarlier)) && (
            <div className="flex justify-center px-0 pb-2 pt-1">
              <Button
                variant="outline"
                size="sm"
                aria-label={msg.common.logEarlier}
                aria-busy={loading}
                loading={loading}
                disabled={loading}
                onClick={() => {
                  scroll.current?.focus({ preventScroll: true })
                  earlier(onLoadEarlier)
                }}
              >
                {msg.common.logEarlier}
              </Button>
            </div>
          )}
        </div>
        {lines.length === 0 && (
          <div className={s.empty}>
            {empty ?? (running ? msg.common.loading : msg.common.logEmpty)}
          </div>
        )}
        <div aria-hidden="true" style={{ height: view.before }} />
        <div ref={rows}>
          {lines.slice(view.from, view.to).map((line, index) => {
            const i = view.from + index
            const level =
              line.level === 'error'
                ? s.err
                : line.level === 'warn'
                  ? s.warn
                  : line.level === 'system'
                    ? s.sys
                    : ''
            const hit = !!pattern?.test(shown[i].text)
            return (
              <div
                key={i}
                data-ln={i}
                aria-current={i === current || undefined}
                className={[s.ln, level, hit ? s.hit : '', i === current ? s.cur : ''].join(' ')}
              >
                <span className="min-w-[52px] flex-none select-none pl-1 pr-3 text-right text-muted-foreground">
                  {i + 1}
                </span>
                <span className={s.c}>{renderLine(shown[i], hit ? pattern : null)}</span>
              </div>
            )
          })}
        </div>
        <div aria-hidden="true" style={{ height: view.after }} />
        {endNote && <div className={s.end}>{endNote}</div>}
      </div>
    </div>
  )
}

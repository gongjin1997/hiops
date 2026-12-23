import { AlertCircle, Braces, CheckCircle2 } from 'lucide-react'
import * as React from 'react'
import { Button } from '@/components/ui/button'
import { cn } from '@/lib/utils'
import { highlightCode, type TokenKind } from './code-highlight'
import { CopyButton } from './misc'

const tone: Record<TokenKind, string | undefined> = {
  plain: undefined,
  key: 'text-info',
  string: 'text-success',
  number: 'text-warning',
  keyword: 'text-primary-hover',
  comment: 'text-muted-foreground italic',
  prompt: 'text-muted-foreground',
  flag: 'text-info',
}

/** 找出 JSON 的错误位置（第几行），浏览器的报错信息里有 position */
function jsonError(text: string): { message: string; line?: number } | null {
  if (!text.trim()) return null
  try {
    JSON.parse(text)
    return null
  } catch (e) {
    const msg = e instanceof Error ? e.message : String(e)
    const m = /position (\d+)/.exec(msg)
    const line = m ? text.slice(0, Number(m[1])).split('\n').length : undefined
    return { message: line ? `第 ${line} 行格式不对` : 'JSON 格式不对', line }
  }
}

/**
 * 轻量代码编辑器：行号、语法着色（json / yaml / shell / ini）、Tab 缩进、JSON 校验和一键格式化。
 * 用透明的 textarea 叠在着色层上，输入法、撤销、复制都是浏览器原生的，Chrome 88 能用。
 * 不是完整的 IDE：没有自动补全和多光标，需要的项目再按需引入 Monaco 或 CodeMirror。
 */
export function CodeEditor({
  value,
  onChange,
  language = 'json',
  minRows = 8,
  maxHeight = 420,
  readOnly,
  className,
  'aria-label': ariaLabel = '代码',
  'aria-invalid': ariaInvalid,
}: {
  value: string
  onChange?: (v: string) => void
  language?: 'json' | 'yaml' | 'shell' | 'ini' | 'text'
  minRows?: number
  maxHeight?: number
  readOnly?: boolean
  className?: string
  'aria-label'?: string
  'aria-invalid'?: boolean
}) {
  const taRef = React.useRef<HTMLTextAreaElement>(null)
  const preRef = React.useRef<HTMLPreElement>(null)
  const gutterRef = React.useRef<HTMLDivElement>(null)
  const lines = React.useMemo(() => highlightCode(value, language), [value, language])
  const err = language === 'json' ? jsonError(value) : null
  const rows = Math.max(minRows, lines.length)
  const escaped = React.useRef(false)

  const syncScroll = () => {
    const ta = taRef.current
    if (!ta) return
    if (preRef.current) {
      preRef.current.scrollTop = ta.scrollTop
      preRef.current.scrollLeft = ta.scrollLeft
    }
    if (gutterRef.current) gutterRef.current.scrollTop = ta.scrollTop
  }

  const format = () => {
    try {
      onChange?.(JSON.stringify(JSON.parse(value), null, 2))
    } catch {
      /* 有错误时按钮是禁用的 */
    }
  }

  const onKeyDown = (e: React.KeyboardEvent<HTMLTextAreaElement>) => {
    if (readOnly) return
    const ta = e.currentTarget
    // Tab 插入两个空格；Esc 之后再按 Tab 会离开编辑器（不困住键盘用户）
    if (e.key === 'Tab' && !e.shiftKey && !escaped.current) {
      e.preventDefault()
      const { selectionStart: s, selectionEnd: en } = ta
      const next = `${value.slice(0, s)}  ${value.slice(en)}`
      onChange?.(next)
      requestAnimationFrame(() => ta.setSelectionRange(s + 2, s + 2))
    } else if (e.key === 'Escape') {
      escaped.current = true
    } else {
      escaped.current = false
    }
    if (e.key === 'Enter') {
      // 回车时保持上一行的缩进
      const s = ta.selectionStart
      const lineStart = value.lastIndexOf('\n', s - 1) + 1
      const indent = /^\s*/.exec(value.slice(lineStart, s))?.[0] ?? ''
      const extra = /[{[:]\s*$/.test(value.slice(lineStart, s)) ? '  ' : ''
      if (indent || extra) {
        e.preventDefault()
        const ins = `\n${indent}${extra}`
        onChange?.(value.slice(0, s) + ins + value.slice(ta.selectionEnd))
        requestAnimationFrame(() => ta.setSelectionRange(s + ins.length, s + ins.length))
      }
    }
  }
  const lineH = 20
  const height = Math.min(maxHeight, rows * lineH + 16)

  return (
    <div
      className={cn(
        'overflow-hidden rounded-lg border bg-muted/40 focus-within:ring-2 focus-within:ring-ring/30',
        (ariaInvalid || err) && 'border-destructive/70',
        className,
      )}
    >
      <div className="flex items-center gap-2 border-b px-3 py-1.5 text-xs text-muted-foreground">
        <span className="uppercase">{language}</span>
        {language === 'json' && value.trim() && (
          <span
            className={cn('flex items-center gap-1', err ? 'text-destructive' : 'text-success')}
            role="status"
          >
            {err ? <AlertCircle className="size-3.5" /> : <CheckCircle2 className="size-3.5" />}
            {err ? err.message : '格式正确'}
          </span>
        )}
        <span className="ml-auto flex items-center gap-1">
          {language === 'json' && !readOnly && (
            <Button variant="quiet" size="xs" onClick={format} disabled={!!err || !value.trim()}>
              <Braces />
              格式化
            </Button>
          )}
          <CopyButton text={value} />
        </span>
      </div>
      <div className="relative flex font-mono text-code" style={{ height }}>
        <div
          ref={gutterRef}
          aria-hidden
          className="w-10 shrink-0 select-none overflow-hidden border-r bg-muted/50 py-2 pr-2 text-right tabular-nums text-muted-foreground/70"
          style={{ lineHeight: `${lineH}px` }}
        >
          {Array.from({ length: rows }, (_, i) => (
            <div
              key={i}
              className={cn(err?.line === i + 1 && 'bg-destructive-soft text-destructive')}
            >
              {i + 1}
            </div>
          ))}
        </div>
        <div className="relative min-w-0 flex-1">
          <pre
            ref={preRef}
            aria-hidden
            className="pointer-events-none absolute inset-0 m-0 overflow-hidden whitespace-pre px-3 py-2"
            style={{ lineHeight: `${lineH}px` }}
          >
            <code>
              {lines.map((tokens, i) => (
                <React.Fragment key={i}>
                  {i > 0 && '\n'}
                  {tokens.map((t, j) => (
                    <span key={j} className={tone[t.kind]}>
                      {t.text}
                    </span>
                  ))}
                </React.Fragment>
              ))}
              {'\n'}
            </code>
          </pre>
          <textarea
            ref={taRef}
            value={value}
            readOnly={readOnly}
            spellCheck={false}
            autoCapitalize="off"
            autoComplete="off"
            aria-label={ariaLabel}
            aria-invalid={ariaInvalid || !!err || undefined}
            wrap="off"
            onChange={(e) => onChange?.(e.target.value)}
            onScroll={syncScroll}
            onKeyDown={onKeyDown}
            className="absolute inset-0 size-full resize-none overflow-auto whitespace-pre bg-transparent px-3 py-2 text-transparent caret-foreground outline-none selection:bg-primary/25"
            style={{ lineHeight: `${lineH}px`, WebkitTextFillColor: 'transparent' }}
          />
        </div>
      </div>
    </div>
  )
}

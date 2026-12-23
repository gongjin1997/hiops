import { Check, Copy } from 'lucide-react'
import * as React from 'react'
import { toast } from 'sonner'
import { Badge, StatusDot, type BadgeProps } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Tooltip } from '@/components/ui/tooltip'
import { usePermission } from '@/hooks/use-permission'
import { useCopy } from '@/hooks/use-copy'
import type { Dict } from '@/lib/dict'
import { errorMessage } from '@/lib/http/types'
import type { PermissionRequirement } from '@/lib/permission'
import { cn } from '@/lib/utils'
import { terminalFont, terminalTheme } from '@/components/terminal/palette'
import { highlightCode, type TokenKind } from './code-highlight'

/* ---------- 权限控制 ---------- */
/**
 * 有权限才渲染：<Can perm="host:delete"><Button>删除</Button></Can>
 * fallback 可以放禁用状态的按钮。
 */
export function Can({
  perm,
  mode,
  children,
  fallback = null,
}: {
  perm: PermissionRequirement
  mode?: 'any' | 'all'
  children: React.ReactNode
  fallback?: React.ReactNode
}) {
  return <>{usePermission(perm, mode) ? children : fallback}</>
}

/* ---------- 字典标签 ---------- */
/** 用字典渲染状态：<DictBadge dict={hostStatus} value={row.status} /> */
export function DictBadge<V extends string | number>({
  dict,
  value,
  display = 'badge',
  ...rest
}: { dict: Dict<V>; value: V | null | undefined; display?: 'badge' | 'dot' } & Omit<
  BadgeProps,
  'tone'
>) {
  if (value === null || value === undefined) return <span className="text-muted-foreground">-</span>
  if (display === 'dot') return <StatusDot tone={dict.tone(value)}>{dict.label(value)}</StatusDot>
  return (
    <Badge tone={dict.tone(value)} {...rest}>
      {dict.label(value)}
    </Badge>
  )
}

/* ---------- 复制 ---------- */
export function CopyButton({
  text,
  className,
  label = '复制',
}: {
  /** 要现取的内容（密码）传函数，点的时候才去取 */
  text: string | (() => Promise<string>)
  className?: string
  label?: string
}) {
  const { copied, copy } = useCopy()
  return (
    <Tooltip content={copied ? '已复制' : label}>
      <Button
        variant="ghost"
        size="icon-xs"
        className={cn('text-muted-foreground', className)}
        aria-label={label}
        onClick={(e) => {
          e.stopPropagation()
          if (typeof text === 'string') void copy(text)
          else
            text().then(
              (v) => copy(v),
              (err) => toast.error(errorMessage(err)),
            )
        }}
      >
        {copied ? <Check className="text-success" /> : <Copy />}
      </Button>
    </Tooltip>
  )
}

/**
 * 带复制按钮的文本，例如 IP、ID。复制按钮悬停或键盘聚焦时才出现。
 * floating：按钮浮在文字右侧、不占位置，适合放在一行元信息里，保证和旁边文字的间距不变。
 */
export function Copyable({
  text,
  children,
  className,
  mono,
  floating,
}: {
  text: string
  children?: React.ReactNode
  className?: string
  mono?: boolean
  floating?: boolean
}) {
  return (
    <span className={cn('group relative inline-flex min-w-0 items-center gap-0.5', className)}>
      {/* mono：IP、单号、编码这类机器读的值用等宽字体，等宽字看着偏大，缩一点和正文齐 */}
      <span className={cn('truncate', mono && 'font-mono text-[0.93em]')}>{children ?? text}</span>
      <CopyButton
        text={text}
        className={cn(
          'size-6 opacity-0 transition-opacity focus-visible:opacity-100 group-hover:opacity-100 [&_svg]:size-3.5',
          floating && 'absolute -right-7 top-1/2 -translate-y-1/2',
        )}
      />
    </span>
  )
}

/* ---------- 省略文字 ---------- */
/** 超出宽度省略，悬停显示全文 */
export function Ellipsis({
  children,
  lines = 1,
  className,
}: {
  children: React.ReactNode
  lines?: 1 | 2 | 3
  className?: string
}) {
  const text = typeof children === 'string' ? children : undefined
  const el = (
    <span
      className={cn(lines === 1 ? 'block truncate' : 'block overflow-hidden', className)}
      style={
        lines > 1
          ? { display: '-webkit-box', WebkitLineClamp: lines, WebkitBoxOrient: 'vertical' }
          : undefined
      }
    >
      {children}
    </span>
  )
  return text && text.length > 12 ? <Tooltip content={text}>{el}</Tooltip> : el
}

/* ---------- 代码块 ---------- */
const lightTone: Record<TokenKind, string | undefined> = {
  plain: undefined,
  key: 'text-info',
  string: 'text-success',
  number: 'text-warning',
  keyword: 'text-primary-hover', // 跟着深浅色变；原来写死的颜色在深色底上看不清
  comment: 'text-muted-foreground italic',
  prompt: 'text-muted-foreground select-none',
  flag: 'text-info',
}
const darkTone: Record<TokenKind, string | undefined> = {
  plain: undefined,
  key: terminalTheme.blue,
  string: terminalTheme.green,
  number: terminalTheme.yellow,
  keyword: terminalTheme.magenta,
  comment: terminalTheme.muted,
  prompt: terminalTheme.muted,
  flag: terminalTheme.cyan,
}

/**
 * 代码块：带语言标签、复制按钮和简单着色（json / yaml / ini / bash）。
 * 命令行、脚本用 tone="dark"，和终端、日志同一套黑底配色。
 */
export function CodeBlock({
  code,
  language,
  className,
  maxHeight = 360,
  tone = 'light',
}: {
  code: string
  language?: string
  className?: string
  maxHeight?: number
  tone?: 'light' | 'dark'
}) {
  const lines = React.useMemo(() => highlightCode(code, language), [code, language])
  const dark = tone === 'dark'
  return (
    <div
      className={cn(
        'relative overflow-hidden rounded-lg border',
        dark ? 'border-black/40' : 'bg-muted/50',
        className,
      )}
      style={
        dark
          ? { backgroundColor: terminalTheme.background, color: terminalTheme.foreground }
          : undefined
      }
    >
      <div
        className={cn(
          'flex items-center justify-between border-b px-3 py-1.5 text-xs',
          dark ? 'border-white/10' : 'text-muted-foreground',
        )}
        style={dark ? { color: terminalTheme.muted } : undefined}
      >
        <span>{language ?? '文本'}</span>
        <CopyButton
          text={code}
          className={dark ? 'text-inherit hover:bg-white/10 hover:text-white' : undefined}
        />
      </div>
      <pre
        className={cn('overflow-auto p-3 text-code leading-5', dark ? 'term-scroll' : 'font-mono')}
        style={{ maxHeight, fontFamily: dark ? terminalFont : undefined }}
      >
        <code>
          {lines.map((tokens, i) => (
            <React.Fragment key={i}>
              {i > 0 && '\n'}
              {tokens.map((t, j) =>
                t.kind === 'plain' ? (
                  t.text
                ) : dark ? (
                  <span
                    key={j}
                    style={{
                      color: darkTone[t.kind],
                      fontStyle: t.kind === 'comment' ? 'italic' : undefined,
                    }}
                  >
                    {t.text}
                  </span>
                ) : (
                  <span key={j} className={lightTone[t.kind]}>
                    {t.text}
                  </span>
                ),
              )}
            </React.Fragment>
          ))}
        </code>
      </pre>
    </div>
  )
}

/* ---------- 区块标题 ---------- */
export function SectionTitle({
  children,
  actions,
  className,
}: {
  children: React.ReactNode
  actions?: React.ReactNode
  className?: string
}) {
  return (
    <div className={cn('flex items-center justify-between gap-3', className)}>
      <h2 className="text-15 font-semibold">{children}</h2>
      {actions && <div className="flex items-center gap-2">{actions}</div>}
    </div>
  )
}

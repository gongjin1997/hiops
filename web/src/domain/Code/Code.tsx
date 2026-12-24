// 代码编辑、只读代码、对比、代码块（DESIGN.md「代码与日志」）。CodeMirror 按需加载，不进主包。
import { lazy, Suspense, useEffect, useId, useRef, useState, type ReactNode } from 'react'

import { Copy, Maximize, Minimize } from 'lucide-react'
import { msg } from '@/i18n'
import type { CodeLanguage } from './languages'
import M from './resizeMessages.json'
import s from './code.module.css'
import { copyText } from '@/lib/compat/clipboard'
import { IconButton, toast } from '@/kit'

const EditorImpl = lazy(() => import('./CodeEditorImpl'))
const DiffImpl = lazy(() => import('./DiffViewerImpl'))

export type { CodeLanguage }

const LANG_NAME: Record<CodeLanguage, string> = {
  shell: 'Shell',
  python: 'Python',
  yaml: 'YAML',
  json: 'JSON',
  sql: 'SQL',
  text: 'Text',
}

function useCopy() {
  return async (text: string) => {
    if (await copyText(text)) void toast.success(msg.common.copied)
    else void toast.error(msg.common.errors.operationFailed(0))
  }
}

interface EditorProps {
  value: string
  onChange?: (v: string) => void
  language: CodeLanguage
  placeholder?: string
  ariaLabel: string
  /** 最小高 240，可以拖高；在抽屉和编辑页里填满剩余高度 */
  minHeight?: number
  fill?: boolean
  onSave?: () => void
  readOnly?: boolean
}

type FrameProps = Pick<EditorProps, 'readOnly' | 'fill' | 'language' | 'ariaLabel'> & {
  children: ReactNode
  text: string
  minHeight: number
}

function Frame({ children, readOnly, fill, language, text, ariaLabel, minHeight }: FrameProps) {
  const [full, setFull] = useState(false)
  const [resized, setResized] = useState<number>()
  const editorId = useId()
  const adjustable = !readOnly && !fill && !full
  const height = Math.max(minHeight, resized ?? minHeight)
  const drag = useRef<{ id: number; y: number; height: number } | null>(null)
  useEffect(() => {
    if (!adjustable) drag.current = null
  }, [adjustable])
  const copy = useCopy()
  useEffect(() => {
    if (!full) return
    const onKey = (e: KeyboardEvent) => e.key === 'Escape' && !e.defaultPrevented && setFull(false)
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [full])
  return (
    <div
      className={[
        'relative flex min-h-0 flex-col overflow-hidden rounded-md border border-border-strong bg-card',
        readOnly ? 'border-border bg-muted' : '',
        fill ? s.fill : '',
        full ? s.full : '',
        adjustable ? s.adjustable : '',
      ].join(' ')}
      onKeyDown={(e) => {
        // 抽屉中的 Esc 先交给查找栏和全屏编辑器，避免一并关闭抽屉。
        if (full && e.key === 'Escape') {
          e.stopPropagation()
          if (!e.defaultPrevented) setFull(false)
        }
      }}
    >
      <div className={s.tools}>
        <span className="mr-1 text-13 text-muted-foreground">{LANG_NAME[language]}</span>
        <IconButton
          size="sm"
          label={msg.common.copy}
          icon={<Copy aria-hidden />}
          onClick={() => void copy(text)}
        />
        <IconButton
          size="sm"
          label={full ? msg.common.exitFullscreen : msg.common.fullscreen}
          icon={full ? <Minimize aria-hidden /> : <Maximize aria-hidden />}
          onClick={() => setFull((v) => !v)}
        />
      </div>
      <div id={editorId} className={s.editor} style={adjustable ? { height } : undefined}>
        {children}
      </div>
      {adjustable && (
        <div
          className={s.resize}
          role="separator"
          tabIndex={0}
          aria-label={ariaLabel + ' · ' + M.resize}
          aria-controls={editorId}
          aria-orientation="horizontal"
          aria-valuemin={minHeight}
          aria-valuenow={height}
          aria-valuetext={height + M.unit}
          title={M.hint}
          onPointerDown={(e) => {
            if (e.button !== 0 || drag.current) return
            e.preventDefault()
            e.currentTarget.setPointerCapture(e.pointerId)
            e.currentTarget.focus({ preventScroll: true })
            drag.current = { id: e.pointerId, y: e.clientY, height }
          }}
          onPointerMove={(e) => {
            const start = drag.current
            if (start?.id !== e.pointerId) return
            setResized(Math.max(minHeight, Math.round(start.height + e.clientY - start.y)))
          }}
          onPointerUp={(e) => {
            if (drag.current?.id === e.pointerId) drag.current = null
          }}
          onLostPointerCapture={(e) => {
            if (drag.current?.id === e.pointerId) drag.current = null
          }}
          onPointerCancel={(e) => {
            if (drag.current?.id !== e.pointerId) return
            setResized(drag.current.height)
            drag.current = null
          }}
          onKeyDown={(e) => {
            if (e.key === 'Escape' && drag.current) {
              e.stopPropagation()
              setResized(drag.current.height)
              e.currentTarget.releasePointerCapture(drag.current.id)
              drag.current = null
            } else if (!drag.current && ['ArrowUp', 'ArrowDown', 'Home'].includes(e.key)) {
              e.preventDefault()
              const next = height + (e.key === 'ArrowDown' ? 20 : -20)
              setResized(e.key === 'Home' ? undefined : Math.max(minHeight, next))
            }
          }}
        />
      )}
    </div>
  )
}

/** 代码编辑器：Shell、Python、YAML、JSON、SQL 高亮；查找；JSON 和 YAML 的语法错误画波浪线；Ctrl / ⌘ + S 保存。 */
export function CodeEditor({
  value,
  onChange,
  language,
  placeholder,
  ariaLabel,
  minHeight = 240,
  fill,
  onSave,
  readOnly,
}: EditorProps) {
  return (
    <Frame
      readOnly={readOnly}
      fill={fill}
      language={language}
      text={value}
      ariaLabel={ariaLabel}
      minHeight={minHeight}
    >
      <Suspense
        fallback={
          <div className="min-h-[120px] rounded-md border bg-muted" style={{ minHeight }} />
        }
      >
        <EditorImpl
          value={value}
          onChange={onChange}
          language={language}
          readOnly={readOnly}
          placeholder={placeholder ?? msg.common.codePlaceholder}
          ariaLabel={ariaLabel}
          minHeight={fill || readOnly ? minHeight : 0}
          onSave={onSave}
        />
      </Suspense>
    </Frame>
  )
}

/** 只读代码：fill-1 底、1px color-border。 */
export function CodeViewer({
  value,
  language,
  ariaLabel,
  minHeight = 120,
  fill,
}: {
  value: string
  language: CodeLanguage
  ariaLabel: string
  minHeight?: number
  fill?: boolean
}) {
  return (
    <CodeEditor
      value={value}
      language={language}
      ariaLabel={ariaLabel}
      minHeight={minHeight}
      fill={fill}
      readOnly
    />
  )
}

/** 对比：参数历史、配置文件修订、模板版本，以及保存前的“当前修改差异”。 */
export function DiffViewer({
  before,
  after,
  language = 'text',
  fill,
}: {
  before: string
  after: string
  language?: CodeLanguage
  fill?: boolean
}) {
  const [wide, setWide] = useState(() => window.matchMedia('(min-width: 1200px)').matches)
  useEffect(() => {
    const mq = window.matchMedia('(min-width: 1200px)')
    const on = () => setWide(mq.matches)
    mq.addEventListener('change', on)
    return () => mq.removeEventListener('change', on)
  }, [])
  return (
    <div
      className={[
        'relative flex min-h-0 flex-col overflow-hidden rounded-md border border-border-strong bg-card',
        'border-border bg-muted',
        fill ? s.fill : '',
      ].join(' ')}
      style={{ minHeight: 240 }}
    >
      <Suspense fallback={<div className="min-h-[120px] rounded-md border bg-muted" />}>
        <DiffImpl before={before} after={after} language={language} sideBySide={wide} />
      </Suspense>
    </div>
  )
}

/** 代码块：命令、短片段（不用编辑器），右上角复制。 */
export function CodeBlock({ children, copyText }: { children: string; copyText?: string }) {
  const copy = useCopy()
  return (
    <pre className="relative m-0 whitespace-pre-wrap rounded-md border bg-muted px-3 py-2 font-mono text-xs [overflow-wrap:anywhere]">
      {children}
      <span className="absolute right-1 top-1">
        <IconButton
          size="sm"
          label={msg.common.copy}
          icon={<Copy aria-hidden />}
          onClick={() => void copy(copyText ?? children)}
        />
      </span>
    </pre>
  )
}

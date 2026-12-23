import { Check, Loader2, Pencil } from 'lucide-react'
import * as React from 'react'
import { Select, type SelectOption } from '@/components/ui/select'
import { cn } from '@/lib/utils'

type Value = string | number | null | undefined

export interface EditableCellProps<V extends Value> {
  value: V
  /** 保存：返回 Promise 时显示保存中，抛错时留在编辑状态并显示错误 */
  onSave: (value: V) => void | Promise<unknown>
  type?: 'text' | 'number' | 'select'
  options?: SelectOption[]
  /** 校验：返回错误文字表示不通过 */
  validate?: (value: V) => string | undefined
  /** 显示时的格式 */
  format?: (value: V) => React.ReactNode
  placeholder?: string
  disabled?: boolean
  /** 列名，读屏用 */
  label?: string
  align?: 'left' | 'right'
  className?: string
}

/**
 * 表格里的可编辑单元格：点一下或按回车进入编辑，回车或点别处保存，Esc 取消。
 * 校验不通过时边框标红、悬停看原因，留在编辑状态；保存失败也一样。
 *
 *   cell: ({ row }) => (
 *     <EditableCell value={row.original.cpu} type="number" onSave={(v) => save(row.original.id, { cpu: v })} />
 *   )
 */
export function EditableCell<V extends Value>({
  value,
  onSave,
  type = 'text',
  options,
  validate,
  format,
  placeholder = '点击填写',
  disabled,
  label,
  align = 'left',
  className,
}: EditableCellProps<V>) {
  const [editing, setEditing] = React.useState(false)
  const [draft, setDraft] = React.useState<string>('')
  const [error, setError] = React.useState<string>()
  const [saving, setSaving] = React.useState(false)
  const [savedFlash, setSavedFlash] = React.useState(false)
  const inputRef = React.useRef<HTMLInputElement>(null)
  const displayRef = React.useRef<HTMLButtonElement>(null)
  const errId = React.useId()

  const start = () => {
    if (disabled) return
    setDraft(value == null ? '' : String(value))
    setError(undefined)
    setEditing(true)
  }

  React.useEffect(() => {
    if (editing && type !== 'select') {
      inputRef.current?.focus()
      inputRef.current?.select()
    }
  }, [editing, type])

  const parse = (raw: string): V => {
    if (type === 'number') return (raw.trim() === '' ? null : Number(raw)) as V
    return raw as V
  }

  const commit = async (raw = draft) => {
    const next = parse(raw)
    if (type === 'number' && next !== null && Number.isNaN(next as number)) {
      setError('请输入数字')
      return
    }
    const msg = validate?.(next)
    if (msg) {
      setError(msg)
      return
    }
    if (next === value || String(next ?? '') === String(value ?? '')) {
      setEditing(false)
      return
    }
    try {
      setSaving(true)
      await onSave(next)
      setEditing(false)
      setSavedFlash(true)
      setTimeout(() => setSavedFlash(false), 1200)
      requestAnimationFrame(() => displayRef.current?.focus())
    } catch (e) {
      setError(e instanceof Error ? e.message : '保存失败')
    } finally {
      setSaving(false)
    }
  }

  const cancel = () => {
    setEditing(false)
    setError(undefined)
    requestAnimationFrame(() => displayRef.current?.focus())
  }

  if (editing && type === 'select') {
    return (
      <div className={cn('-my-1', className)} onClick={(e) => e.stopPropagation()}>
        <Select
          value={draft || undefined}
          options={options ?? []}
          size="sm"
          defaultOpen
          aria-label={label}
          onOpenChange={(open) => !open && !saving && setEditing(false)}
          onChange={(v) => {
            setDraft(v ?? '')
            void commit(v ?? '')
          }}
        />
      </div>
    )
  }

  if (editing) {
    return (
      <div className={cn('relative -my-1', className)} onClick={(e) => e.stopPropagation()}>
        <input
          ref={inputRef}
          value={draft}
          inputMode={type === 'number' ? 'decimal' : undefined}
          aria-label={label}
          aria-invalid={!!error || undefined}
          aria-describedby={error ? errId : undefined}
          disabled={saving}
          onChange={(e) => {
            setDraft(e.target.value)
            if (error) setError(undefined)
          }}
          onKeyDown={(e) => {
            if (e.key === 'Enter') {
              e.preventDefault()
              void commit()
            } else if (e.key === 'Escape') {
              e.preventDefault()
              cancel()
            }
          }}
          onBlur={() => {
            if (!saving) void commit()
          }}
          className={cn(
            'h-8 w-full min-w-20 rounded-md border bg-background px-2 text-sm tabular-nums outline-none transition-shadow focus:ring-2 focus:ring-ring/30',
            align === 'right' && 'text-right',
            error ? 'border-destructive focus:ring-destructive/30' : 'border-input',
          )}
        />
        {saving && (
          <Loader2 className="absolute right-2 top-2 size-4 animate-spin text-muted-foreground" />
        )}
        {error && (
          // 错误提示浮在输入框下方，不撑开行高
          <div
            role="alert"
            id={errId}
            className="absolute left-0 top-full z-10 mt-1 whitespace-nowrap rounded-md bg-destructive px-2 py-1 text-xs text-destructive-foreground shadow-pop"
          >
            {error}
          </div>
        )}
      </div>
    )
  }

  const display =
    value == null || value === ''
      ? null
      : format
        ? format(value)
        : type === 'select'
          ? (options?.find((o) => o.value === value)?.label ?? String(value))
          : String(value)

  return (
    <button
      ref={displayRef}
      type="button"
      disabled={disabled}
      aria-label={label ? `${label}：${display ?? '空'}，按回车编辑` : undefined}
      onClick={(e) => {
        e.stopPropagation()
        start()
      }}
      className={cn(
        'group/edit -mx-1.5 flex w-[calc(100%+0.75rem)] min-w-0 items-center gap-1.5 rounded-md px-1.5 py-1 text-left transition-colors',
        'hover:bg-accent focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/40 disabled:cursor-default disabled:hover:bg-transparent',
        align === 'right' && 'justify-end text-right',
        className,
      )}
    >
      <span className={cn('min-w-0 truncate', display == null && 'text-muted-foreground/70')}>
        {display ?? placeholder}
      </span>
      {savedFlash ? (
        <Check
          className={cn('size-3.5 shrink-0 text-success', align === 'right' && 'order-first')}
          aria-label="已保存"
        />
      ) : (
        !disabled && (
          // 右对齐（数字）时笔放在左边，数字和表头一样贴右边
          <Pencil
            className={cn(
              'size-3.5 shrink-0 text-muted-foreground opacity-0 transition-opacity group-hover/edit:opacity-100 group-focus-visible/edit:opacity-100',
              align === 'right' && 'order-first',
            )}
          />
        )
      )}
    </button>
  )
}

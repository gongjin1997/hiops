import { Upload, X } from 'lucide-react'
import * as React from 'react'
import { Button, type ButtonProps } from '@/components/ui/button'
import { msg } from '@/i18n'
import { cn } from '@/lib/utils'
import { useDisabled } from '../controls/disabled'
import { IconButton } from '../display/icon-button'

export interface FileButtonProps extends Omit<ButtonProps, 'onClick' | 'type' | 'asChild'> {
  /** 只接受的类型，如 ".json,application/json" */
  accept?: string
  /** 选中一个文件后立即回调；同一个文件可以再选一次 */
  onPick: (file: File) => void
  /** 文件框的名称，默认取按钮文字 */
  inputLabel?: string
  inputId?: string
  /** 图标，默认是上传；传 null 不显示 */
  icon?: React.ReactNode
}

/** 按钮选本地文件：选中就回调，用于“导入”“读取文件”这类选完立刻处理的操作。 */
export const FileButton = React.forwardRef<HTMLButtonElement, FileButtonProps>(
  (
    {
      accept,
      onPick,
      inputLabel,
      inputId,
      disabled: own,
      loading,
      children,
      icon,
      variant = 'outline',
      ...button
    },
    ref,
  ) => {
    const input = React.useRef<HTMLInputElement>(null)
    const disabled = useDisabled(own)
    return (
      <span className="inline-flex">
        <input
          ref={input}
          type="file"
          id={inputId}
          accept={accept}
          tabIndex={-1}
          disabled={disabled || loading}
          aria-label={inputLabel ?? (typeof children === 'string' ? children : undefined)}
          className="sr-only"
          onChange={(e) => {
            const file = e.target.files?.[0]
            e.target.value = ''
            if (file) onPick(file)
          }}
        />
        <Button
          {...button}
          ref={ref}
          variant={variant}
          disabled={disabled}
          loading={loading}
          onClick={() => input.current?.click()}
        >
          {icon === undefined ? <Upload aria-hidden /> : icon}
          {children ?? msg.common.file.choose}
        </Button>
      </span>
    )
  },
)
FileButton.displayName = 'FileButton'

export interface FileFieldProps {
  value?: File | null
  onChange?: (file: File | undefined) => void
  accept?: string
  disabled?: boolean
  'aria-label'?: string
  'aria-invalid'?: boolean
  id?: string
  /** 文件名后面的补充说明，如大小限制 */
  extra?: React.ReactNode
}

/** 表单里的文件字段：按钮加已选的文件名，可以移除。 */
export const FileField = React.forwardRef<HTMLButtonElement, FileFieldProps>(
  ({ value, onChange, accept, disabled, id, extra, ...rest }, ref) => (
    <div className="flex flex-wrap items-center gap-2 text-sm">
      <FileButton
        ref={ref}
        accept={accept}
        disabled={disabled}
        inputLabel={rest['aria-label']}
        inputId={id}
        aria-invalid={rest['aria-invalid']}
        onPick={(f) => onChange?.(f)}
      >
        {value ? msg.common.file.change : msg.common.file.choose}
      </FileButton>
      {value ? (
        <>
          <span className="min-w-0 truncate" title={value.name}>
            {value.name}
          </span>
          <IconButton
            size="sm"
            label={msg.common.file.remove}
            icon={<X aria-hidden />}
            disabled={disabled}
            onClick={() => onChange?.(undefined)}
          />
        </>
      ) : (
        <span className="text-muted-foreground">{msg.common.file.none}</span>
      )}
      {extra}
    </div>
  ),
)
FileField.displayName = 'FileField'

/** 拖放区：把文件拖进来，或点里面的按钮选。读屏和键盘只走按钮。 */
export function FileDrop({
  onPick,
  busy,
  over: overText,
  children,
}: {
  onPick: (files: File[]) => void
  busy?: boolean
  /** 拖到上面时显示的文字 */
  over: React.ReactNode
  children: React.ReactNode
}) {
  const [over, setOver] = React.useState(false)
  const hasFile = (e: React.DragEvent) => Array.from(e.dataTransfer.types).includes('Files')
  return (
    <div
      data-file-drop=""
      className={cn(
        'relative rounded-xl border border-dashed border-border-strong bg-muted/50 px-6 py-8 transition-colors',
        over && 'border-ring bg-primary-soft',
      )}
      onDragOver={(e) => {
        if (busy || !hasFile(e)) return
        e.preventDefault()
        setOver(true)
      }}
      onDragLeave={(e) => {
        if (!e.currentTarget.contains(e.relatedTarget as Node | null)) setOver(false)
      }}
      onDrop={(e) => {
        if (busy || !hasFile(e)) return
        e.preventDefault()
        setOver(false)
        onPick(Array.from(e.dataTransfer.files))
      }}
    >
      <div className={cn(over && 'invisible')}>{children}</div>
      {over && (
        <div className="pointer-events-none absolute inset-0 flex items-center justify-center text-sm font-medium">
          {overText}
        </div>
      )}
    </div>
  )
}

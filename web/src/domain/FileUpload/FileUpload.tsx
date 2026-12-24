import { useId, useRef, useState, type CSSProperties, type DragEvent } from 'react'
import { Button } from '@/kit'
import { CircleAlert, CircleCheck, CircleStop, FileText, LoaderCircle, Upload } from 'lucide-react'
import { msg } from '@/i18n'
import { formatBytes } from '@/lib/format'
import { useElementWidth, widthBand } from '@/lib/compat/useElementWidth'
import { fileKey, useFileUpload, type FileUploadProps, type UploadItem } from './useFileUpload'
import t from './i18n/zh-CN/fileUpload.json'
import s from './fileUpload.module.css'

export type { FileUploadProps, UploadItem, UploadRequest } from './useFileUpload'

function FileState({ item }: { item: UploadItem<unknown> }) {
  const { file, status, percent } = item
  const sending = status === 'sending'
  const failed = status === 'failed' || status === 'invalid'
  const label = sending && percent === 100 ? t.pending : t[status]
  const Icon = failed ? CircleAlert : status === 'uploaded' ? CircleCheck : CircleStop

  return (
    <div className={s.state}>
      {sending && percent === undefined && (
        <LoaderCircle size={14} className={s.spinner} aria-hidden />
      )}
      {!sending && <Icon size={14} aria-hidden />}
      <span role="status" aria-atomic="true">
        <span className="sr-only">{file.name} </span>
        {label}
      </span>
      {percent !== undefined && (
        <>
          <div
            className={s.track}
            role="progressbar"
            aria-label={file.name}
            aria-valuemin={0}
            aria-valuemax={100}
            aria-valuenow={percent}
          >
            <span style={{ width: `${percent}%` }} />
          </div>
          <span className="tabular-nums">{percent}%</span>
        </>
      )}
    </div>
  )
}

/** DESIGN.md「表格」。传输由调用方提供，切换环境、目标或表单时用 key 隔离会话。 */
export function FileUpload<T = unknown>(props: FileUploadProps<T>) {
  const { items, hint, disabled, notice, add, abort, retry, remove } = useFileUpload(props)
  const picker = useRef<HTMLInputElement>(null)
  const trigger = useRef<HTMLButtonElement>(null)
  const root = useRef<HTMLElement>(null)
  const width = useElementWidth(root)
  const hintId = useId()
  const noticeId = useId()
  const [dragging, setDragging] = useState(false)
  const compact = props.variant === 'button'

  function dragOver(event: DragEvent) {
    event.preventDefault()
    if (!event.dataTransfer.types.includes('Files')) return
    event.dataTransfer.dropEffect = disabled ? 'none' : 'copy'
    setDragging(!disabled)
  }

  function drop(event: DragEvent) {
    event.preventDefault()
    event.stopPropagation()
    setDragging(false)
    add(Array.from(event.dataTransfer.files))
  }

  function setTrigger(node: HTMLButtonElement | null) {
    trigger.current = node
    const ext = props.triggerRef
    if (typeof ext === 'function') ext(node)
    else if (ext && 'current' in ext) ext.current = node
  }

  const choose = {
    ref: setTrigger,
    disabled: !!disabled,
    onClick: () => picker.current?.click(),
    'aria-describedby': `${hintId} ${noticeId}`,
  }

  return (
    <section
      aria-label={t.title}
      className={s.root}
      ref={root}
      data-width={widthBand(width, [
        [320, 'xs'],
        [560, 'sm'],
      ] as const)}
      style={width ? ({ '--upload-width': `${width}px` } as CSSProperties) : undefined}
    >
      <input
        hidden
        type="file"
        ref={picker}
        accept={props.accept}
        multiple={props.multiple ?? true}
        disabled={!!disabled}
        onChange={(event) => {
          const files = Array.from(event.currentTarget.files ?? [])
          event.currentTarget.value = ''
          add(files)
        }}
      />
      <div
        className={s.picker}
        data-dragging={dragging || undefined}
        onDragOver={dragOver}
        onDragLeave={(event) => {
          if (!(
            event.relatedTarget instanceof Node && event.currentTarget.contains(event.relatedTarget)
          ))
            setDragging(false)
        }}
        onDrop={drop}
      >
        {compact ? (
          <Button variant="outline" type="button" {...choose}>
            {t.choose}
          </Button>
        ) : (
          <button type="button" className={s.zone} aria-label={t.drop} {...choose}>
            <Upload size={24} aria-hidden />
            <span>{t.drop}</span>
            <span id={hintId} className={s.hint}>
              {hint}
            </span>
          </button>
        )}
        {compact && (
          <p id={hintId} className={s.hint}>
            {hint}
          </p>
        )}
      </div>
      <p id={noticeId} role="status" className={s.notice}>
        {disabled || notice}
      </p>
      {!!items.length && (
        <ul className="mt-2">
          {items.map((item) => {
            const { file, status } = item
            const sending = status === 'sending'
            return (
              <li key={fileKey(file)} className={s.file} data-state={status} tabIndex={-1}>
                <FileText className="text-muted-foreground" size={16} aria-hidden />
                <div className={s.meta}>
                  <bdi title={file.name} className="min-w-0 [overflow-wrap:anywhere]">
                    {file.name}
                  </bdi>
                  <span className="whitespace-nowrap text-13 tabular-nums text-muted-foreground">
                    {formatBytes(file.size)}
                  </span>
                </div>
                <FileState item={item} />
                <div className={s.actions}>
                  {sending ? (
                    <Button
                      variant="link"
                      aria-label={`${t.abort} ${file.name}`}
                      onClick={(event) => {
                        event.currentTarget.closest('li')?.focus()
                        abort(item)
                      }}
                    >
                      {t.abort}
                    </Button>
                  ) : (
                    <>
                      {(status === 'failed' || status === 'stopped') && (
                        <Button
                          variant="link"
                          aria-label={`${msg.common.retry} ${file.name}`}
                          disabled={!!disabled}
                          onClick={(event) => {
                            event.currentTarget.closest('li')?.focus()
                            retry(item)
                          }}
                        >
                          {msg.common.retry}
                        </Button>
                      )}
                      <Button
                        variant="link"
                        aria-label={`${msg.common.remove} ${file.name}`}
                        onClick={(event) => {
                          const row = event.currentTarget.closest('li')
                          const adjacent = row?.nextElementSibling ?? row?.previousElementSibling
                          ;(
                            adjacent?.querySelector<HTMLButtonElement>('button:enabled') ??
                            trigger.current
                          )?.focus()
                          remove(item)
                        }}
                      >
                        {msg.common.remove}
                      </Button>
                    </>
                  )}
                </div>
                {item.error && (
                  <p className={s.issue} role="alert">
                    {item.error}
                  </p>
                )}
              </li>
            )
          })}
        </ul>
      )}
    </section>
  )
}

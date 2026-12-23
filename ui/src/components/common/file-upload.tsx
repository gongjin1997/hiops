import { FileText, RotateCw, UploadCloud, X } from 'lucide-react'
import * as React from 'react'
import { toast } from 'sonner'
import { Button } from '@/components/ui/button'
import { formatBytes } from '@/lib/format'
import { errorMessage } from '@/lib/http/types'
import { cn, uid } from '@/lib/utils'

export interface UploadItem {
  id: string
  name: string
  size: number
  status: 'uploading' | 'done' | 'error'
  /** 0 到 100，upload 报告了进度才有 */
  percent?: number
  /** 图片的本地预览地址（只在当前页面有效） */
  thumb?: string
  /** 上传成功后服务端返回的地址或 id */
  url?: string
  error?: string
}

export type UploadFn = (
  file: File,
  onProgress: (percent: number) => void,
) => Promise<{ url: string }>

/**
 * 文件上传：拖拽或点击选择，校验类型和大小，逐个上传并显示进度。
 * 失败的可以单独重试；listType="picture" 时图片显示缩略图，点开能放大看。
 * upload 由业务提供，一般是 (file, onProgress) => http.upload('/files', file, { onProgress })
 */
export function FileUpload({
  value = [],
  onChange,
  upload,
  accept,
  maxSize = 20 * 1024 * 1024,
  maxCount = 10,
  multiple = true,
  disabled,
  hint,
  listType = 'text',
  onPreview,
  className,
}: {
  value?: UploadItem[]
  onChange?: (items: UploadItem[]) => void
  upload: UploadFn
  /** 例如 ".xlsx,.csv" 或 "image/*" */
  accept?: string
  maxSize?: number
  maxCount?: number
  multiple?: boolean
  disabled?: boolean
  hint?: React.ReactNode
  /** text 一行一个文件；picture 图片显示缩略图 */
  listType?: 'text' | 'picture'
  /** 点缩略图时调用，例如打开 ImagePreview */
  onPreview?: (item: UploadItem) => void
  className?: string
}) {
  const fileMap = React.useRef(new Map<string, File>())
  const inputRef = React.useRef<HTMLInputElement>(null)
  const [dragging, setDragging] = React.useState(false)
  const itemsRef = React.useRef(value)
  React.useEffect(() => {
    itemsRef.current = value
  }, [value])

  const update = (items: UploadItem[]) => {
    itemsRef.current = items
    onChange?.(items)
  }

  const matchAccept = (file: File) => {
    if (!accept) return true
    return accept.split(',').some((rule) => {
      const r = rule.trim().toLowerCase()
      if (r.startsWith('.')) return file.name.toLowerCase().endsWith(r)
      if (r.endsWith('/*')) return file.type.startsWith(r.slice(0, -1))
      return file.type === r
    })
  }

  const handleFiles = (list: FileList | null) => {
    if (!list || disabled) return
    const files = Array.from(list)
    const room = maxCount - itemsRef.current.length
    if (room <= 0) {
      toast.error(`最多上传 ${maxCount} 个文件`)
      return
    }
    for (const file of files.slice(0, room)) {
      if (!matchAccept(file)) {
        toast.error(`「${file.name}」的格式不支持`)
        continue
      }
      if (file.size > maxSize) {
        toast.error(`「${file.name}」超过 ${formatBytes(maxSize)}`)
        continue
      }
      const item: UploadItem = {
        id: uid('f'),
        name: file.name,
        size: file.size,
        status: 'uploading',
        percent: 0,
        thumb:
          file.type.startsWith('image/') && listType === 'picture'
            ? URL.createObjectURL(file)
            : undefined,
      }
      fileMap.current.set(item.id, file)
      update([...itemsRef.current, item])
      start(item.id, file)
    }
  }

  const patch = (id: string, p: Partial<UploadItem>) =>
    update(itemsRef.current.map((x) => (x.id === id ? { ...x, ...p } : x)))

  function start(id: string, file: File) {
    upload(file, (percent) =>
      patch(id, { percent: Math.max(0, Math.min(100, Math.round(percent))) }),
    )
      .then(({ url }) => {
        fileMap.current.delete(id)
        patch(id, { status: 'done', url, percent: 100, error: undefined })
      })
      .catch((e) => patch(id, { status: 'error', error: errorMessage(e, '上传失败') }))
  }

  const retry = (id: string) => {
    const file = fileMap.current.get(id)
    if (!file) {
      toast.error('找不到原文件，请重新选择')
      return
    }
    patch(id, { status: 'uploading', percent: 0, error: undefined })
    start(id, file)
  }

  const remove = (f: UploadItem) => {
    if (f.thumb) URL.revokeObjectURL(f.thumb)
    fileMap.current.delete(f.id)
    update(itemsRef.current.filter((x) => x.id !== f.id))
  }

  return (
    <div className={cn('space-y-2', className)}>
      <div
        role="button"
        tabIndex={disabled ? -1 : 0}
        aria-disabled={disabled}
        onClick={() => inputRef.current?.click()}
        onKeyDown={(e) => (e.key === 'Enter' || e.key === ' ') && inputRef.current?.click()}
        onDragOver={(e) => {
          e.preventDefault()
          setDragging(true)
        }}
        onDragLeave={() => setDragging(false)}
        onDrop={(e) => {
          e.preventDefault()
          setDragging(false)
          handleFiles(e.dataTransfer.files)
        }}
        className={cn(
          'flex cursor-pointer flex-col items-center justify-center gap-1.5 rounded-lg border border-dashed border-input bg-card px-4 py-6 text-center transition-colors hover:border-primary/60 hover:bg-primary-soft/30 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/30',
          dragging && 'border-primary bg-primary-soft/40',
          disabled && 'pointer-events-none opacity-60',
        )}
      >
        <UploadCloud className="size-6 text-muted-foreground" />
        <div className="text-sm">
          <span className="font-medium text-primary">点击选择</span>或把文件拖到这里
        </div>
        <div className="text-xs text-muted-foreground">
          {hint ?? `单个文件不超过 ${formatBytes(maxSize)}${accept ? `，支持 ${accept}` : ''}`}
        </div>
        <input
          ref={inputRef}
          type="file"
          hidden
          accept={accept}
          multiple={multiple}
          onChange={(e) => {
            handleFiles(e.target.files)
            e.target.value = ''
          }}
        />
      </div>
      {value.length > 0 && listType === 'picture' && (
        <ul className="grid grid-cols-[repeat(auto-fill,minmax(96px,1fr))] gap-2">
          {value.map((f) => (
            <li
              key={f.id}
              className="group relative aspect-square overflow-hidden rounded-md border bg-muted"
            >
              {f.thumb || f.url ? (
                <button
                  type="button"
                  className="size-full"
                  aria-label={`查看 ${f.name}`}
                  onClick={() => onPreview?.(f)}
                  disabled={!onPreview}
                >
                  <img src={f.thumb ?? f.url} alt="" className="size-full object-cover" />
                </button>
              ) : (
                <div className="flex size-full flex-col items-center justify-center gap-1 p-2 text-center text-xs text-muted-foreground">
                  <FileText className="size-5" />
                  <span className="line-clamp-2 break-all">{f.name}</span>
                </div>
              )}
              {f.status === 'uploading' && (
                <div className="absolute inset-0 flex flex-col items-center justify-center gap-1.5 bg-black/45 text-xs text-white">
                  {f.percent ?? 0}%
                  <div className="h-1 w-3/5 overflow-hidden rounded-full bg-white/30">
                    <div
                      className="h-full bg-white transition-[width]"
                      style={{ width: `${f.percent ?? 0}%` }}
                    />
                  </div>
                </div>
              )}
              {f.status === 'error' && (
                <div className="absolute inset-0 flex flex-col items-center justify-center gap-1 bg-destructive/80 p-1 text-center text-xs text-white">
                  <span className="line-clamp-2">{f.error}</span>
                  <button
                    type="button"
                    onClick={() => retry(f.id)}
                    className="inline-flex items-center gap-1 rounded px-1.5 py-0.5 font-medium underline-offset-2 hover:underline"
                  >
                    <RotateCw className="size-3" />
                    重试
                  </button>
                </div>
              )}
              <button
                type="button"
                aria-label={`移除 ${f.name}`}
                onClick={() => remove(f)}
                className="absolute right-1 top-1 flex size-6 items-center justify-center rounded-full bg-black/55 text-white opacity-0 transition-opacity focus-visible:opacity-100 group-hover:opacity-100 [@media(hover:none)]:opacity-100"
              >
                <X className="size-3.5" />
              </button>
            </li>
          ))}
        </ul>
      )}
      {value.length > 0 && listType === 'text' && (
        <ul className="space-y-1.5">
          {value.map((f) => (
            <li
              key={f.id}
              className="relative flex items-center gap-2.5 overflow-hidden rounded-md border bg-card px-3 py-2 text-sm"
            >
              <FileText
                className={cn(
                  'size-4 shrink-0',
                  f.status === 'error' ? 'text-destructive' : 'text-muted-foreground',
                )}
              />
              <div className="min-w-0 flex-1">
                <div className="truncate">{f.name}</div>
                <div
                  className={cn(
                    'text-xs tabular-nums',
                    f.status === 'error' ? 'text-destructive' : 'text-muted-foreground',
                  )}
                  aria-live="polite"
                >
                  {f.status === 'error'
                    ? f.error
                    : f.status === 'uploading'
                      ? `上传中 ${f.percent ?? 0}%`
                      : formatBytes(f.size)}
                </div>
              </div>
              {f.status === 'error' && (
                <Button variant="ghost" size="xs" onClick={() => retry(f.id)}>
                  <RotateCw />
                  重试
                </Button>
              )}
              <Button
                variant="ghost"
                size="icon-xs"
                aria-label={`移除 ${f.name}`}
                onClick={() => remove(f)}
              >
                <X />
              </Button>
              {f.status === 'uploading' && (
                <div
                  role="progressbar"
                  aria-label={`${f.name} 上传进度`}
                  aria-valuenow={f.percent ?? 0}
                  aria-valuemin={0}
                  aria-valuemax={100}
                  className="absolute inset-x-0 bottom-0 h-0.5 bg-muted"
                >
                  <div
                    className="h-full bg-primary transition-[width] duration-200"
                    style={{ width: `${f.percent ?? 0}%` }}
                  />
                </div>
              )}
            </li>
          ))}
        </ul>
      )}
    </div>
  )
}

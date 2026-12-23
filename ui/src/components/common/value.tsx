import { Eye, EyeOff } from 'lucide-react'
import { useState } from 'react'
import { toast } from 'sonner'
import { CopyButton } from '@/components/common/misc'
import { Button } from '@/components/ui/button'
import { Tooltip } from '@/components/ui/tooltip'
import { errorMessage } from '@/lib/http'

export const linkClass =
  'rounded-sm text-foreground underline decoration-foreground/25 underline-offset-4 transition-colors hover:decoration-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/40'

/** 网址点开，其他的直接显示，都能复制 */
export function Value({ text }: { text: string }) {
  return (
    <span className="inline-flex max-w-full items-center gap-1">
      {/^https?:\/\//.test(text) ? (
        <a
          className={`${linkClass} min-w-0 break-all`}
          href={text}
          target="_blank"
          rel="noreferrer"
        >
          {text}
        </a>
      ) : (
        <span className="min-w-0 break-all">{text}</span>
      )}
      <CopyButton text={text} className="-my-1 shrink-0" />
    </span>
  )
}

/** 密码：平时不显示，点了才向平台要，平台会记一条操作记录 */
export function Secret({ get }: { get: () => Promise<string> }) {
  const [value, setValue] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const read = async () => value ?? (await get())
  const toggle = async () => {
    if (value !== null) return setValue(null)
    setBusy(true)
    try {
      setValue(await read())
    } catch (e) {
      toast.error(errorMessage(e))
    } finally {
      setBusy(false)
    }
  }
  const label = value === null ? '显示' : '隐藏'
  return (
    <span className="inline-flex max-w-full items-center gap-1">
      <span className={value === null ? undefined : 'min-w-0 break-all font-mono text-code'}>
        {value ?? '••••••••'}
      </span>
      <Tooltip content={label}>
        <Button
          variant="ghost"
          size="icon-xs"
          className="-my-1 shrink-0 text-muted-foreground"
          aria-label={label}
          loading={busy}
          onClick={() => void toggle()}
        >
          {!busy && (value === null ? <Eye /> : <EyeOff />)}
        </Button>
      </Tooltip>
      <CopyButton text={read} className="-my-1 shrink-0" />
    </span>
  )
}

/** 列表里的名称：点它进详情，不另放“查看” */
export const nameClass =
  'block max-w-[260px] truncate rounded-sm text-left font-medium text-foreground underline-offset-4 hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/40'

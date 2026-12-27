import * as React from 'react'
import { msg } from '@/i18n'
import { cn } from '@/lib/utils'
import { CopyButton } from './text'

/** 可能很长的原文（配置值、连接串）：先显示 4 行，超出时可以展开；旁边有复制按钮。 */
export function LongValue({ text }: { text: string }) {
  const ref = React.useRef<HTMLDivElement>(null)
  const [open, setOpen] = React.useState(false)
  const [long, setLong] = React.useState(false)
  React.useLayoutEffect(() => {
    const el = ref.current
    if (el && !open) setLong(el.scrollHeight > el.clientHeight + 1)
  }, [text, open])
  return (
    <div className="flex min-w-0 items-start gap-1">
      <div className="min-w-0 flex-1">
        <div
          ref={ref}
          className={cn(
            'whitespace-pre-wrap break-all font-mono text-code',
            !open && 'line-clamp-4',
          )}
        >
          {text}
        </div>
        {long && (
          <button
            type="button"
            aria-expanded={open}
            onClick={() => setOpen(!open)}
            className="mt-1 rounded text-13 text-muted-foreground underline decoration-foreground/30 underline-offset-4 hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/50"
          >
            {open ? msg.common.collapse : msg.common.expand}
          </button>
        )}
      </div>
      <CopyButton value={text} />
    </div>
  )
}

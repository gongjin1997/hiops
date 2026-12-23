import { ChevronRight } from 'lucide-react'
import * as React from 'react'
import { cn } from '@/lib/utils'

/** 收起的一段内容：表单里不常改的“高级设置”、只在需要时看的历史数据。收起时内容也留在页面里，表单照样取值和校验。 */
export function Disclosure({
  label,
  open,
  onOpenChange,
  defaultOpen = false,
  lazy,
  children,
}: {
  label: React.ReactNode
  open?: boolean
  onOpenChange?: (open: boolean) => void
  defaultOpen?: boolean
  /** 第一次展开时才渲染（内容要读接口的） */
  lazy?: boolean
  children: React.ReactNode
}) {
  const id = React.useId()
  const [own, setOwn] = React.useState(defaultOpen)
  const shown = open ?? own
  const seen = React.useRef(shown)
  if (shown) seen.current = true
  return (
    <div className="mb-4">
      <button
        type="button"
        aria-expanded={shown}
        aria-controls={id}
        onClick={() => {
          setOwn(!shown)
          onOpenChange?.(!shown)
        }}
        className="-ml-1.5 inline-flex h-8 items-center gap-1.5 rounded-md px-1.5 text-sm font-medium text-muted-foreground transition-colors hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/50"
      >
        <ChevronRight
          className={cn('size-4 transition-transform duration-150', shown && 'rotate-90')}
          aria-hidden
        />
        {label}
      </button>
      <div id={id} hidden={!shown} className="pt-3">
        {(!lazy || seen.current) && children}
      </div>
    </div>
  )
}

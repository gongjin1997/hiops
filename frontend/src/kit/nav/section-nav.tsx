import * as React from 'react'
import { Tooltip } from '@/components/ui/tooltip'
import { usePhone } from '@/lib/compat/useMedia'
import { Link } from '@/lib/router'
import type { Tone } from '@/lib/status'
import { cn } from '@/lib/utils'
import { ToneDot } from '../display/status'
import { useEdgeFade } from '../layout/edge-fade'
import { sideRow, sideRowOn } from './side-list'

export interface SectionNavItem {
  key: string
  label: React.ReactNode
  to: string
  /** 分区的状态，如集成配置的“未配置”“测试通过” */
  status?: { tone: Tone; label: string }
}
interface Group {
  title?: React.ReactNode
  items: SectionNavItem[]
}

function Extras({ item }: { item: SectionNavItem }) {
  return (
    <>
      {item.status && (
        <Tooltip content={item.status.label}>
          <span className="inline-flex">
            <ToneDot tone={item.status.tone} label={item.status.label} />
          </span>
        </Tooltip>
      )}
    </>
  )
}

/** 一个对象的分区超过 6 个或需要分组时，用左栏的竖排导航；选中的分区写进地址。手机上改成横向滚动的一行。 */
export function SectionNav({
  groups,
  active,
  label,
}: {
  groups: Group[]
  active: string
  label: string
}) {
  const phone = usePhone()
  const strip = React.useRef<HTMLElement>(null)
  const list = groups.filter((g) => g.items.length > 0)
  const itemKeys = phone && JSON.stringify(list.map((g) => g.items.map((it) => it.key)))
  const fade = useEdgeFade(strip, itemKeys)
  React.useLayoutEffect(() => {
    const el = strip.current
    if (!phone || !el) return
    const on = el.querySelector<HTMLElement>('[aria-current="page"]')
    if (!on) return
    // 只滚动当前行。宽度不变时保留用户手动选择的滚动位置。
    let last: number | undefined
    const align = () => {
      const target = Math.max(0, on.offsetLeft - (el.clientWidth - on.offsetWidth) / 2)
      if (last !== target) el.scrollLeft = target
      last = target
    }
    align()
    // 状态点、字体等稍后加载时，即使导航本身没变宽，前面的链接也可能变宽。
    if (typeof ResizeObserver === 'undefined') return
    const observer = new ResizeObserver(align)
    observer.observe(el)
    el.querySelectorAll('a').forEach((link) => observer.observe(link))
    return () => observer.disconnect()
  }, [active, phone, itemKeys])
  if (phone)
    return (
      <nav
        ref={strip}
        style={fade}
        aria-label={label}
        className="scrollbar-none relative flex items-center gap-1 overflow-x-auto border-b px-3 py-2"
      >
        {list.map((g, gi) => (
          <React.Fragment key={gi}>
            {gi > 0 && <span aria-hidden className="mx-1 h-4 w-px shrink-0 bg-border" />}
            {g.items.map((it) => (
              <Link
                key={it.key}
                to={it.to}
                aria-current={it.key === active ? 'page' : undefined}
                className={cn(
                  'flex h-8 shrink-0 items-center gap-1.5 rounded-md px-2.5 text-13 text-muted-foreground',
                  it.key === active && 'bg-selected font-medium text-foreground',
                )}
              >
                {it.label}
                <Extras item={it} />
              </Link>
            ))}
          </React.Fragment>
        ))}
      </nav>
    )
  return (
    <nav aria-label={label} className="flex flex-col gap-3 p-2">
      {list.map((g, gi) => (
        <div key={gi}>
          {g.title && (
            <div className="px-2.5 pb-1 pt-1 text-xs font-medium text-muted-foreground">
              {g.title}
            </div>
          )}
          <div className="space-y-px">
            {g.items.map((it) => (
              <Link
                key={it.key}
                to={it.to}
                aria-current={it.key === active ? 'page' : undefined}
                className={cn(
                  sideRow,
                  'h-9 px-2.5 outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring',
                  it.key === active && sideRowOn,
                )}
              >
                <span className="min-w-0 flex-1 truncate">{it.label}</span>
                <Extras item={it} />
              </Link>
            ))}
          </div>
        </div>
      ))}
    </nav>
  )
}

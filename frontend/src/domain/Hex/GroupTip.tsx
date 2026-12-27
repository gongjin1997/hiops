import { useLayoutEffect, useRef } from 'react'
import { createPortal } from 'react-dom'
import { msg } from '@/i18n'
import type { GroupSummary } from './aggregate'
import t from './i18n/zh-CN/hex.json'
import s from './hex.module.css'

export function groupDescription(item: GroupSummary, names: Map<string, string>, unit: string) {
  const parts = [
    item.group.name,
    names.get(item.state) ?? t.unknown,
    msg.common.totalOf(String(item.group.items.length), unit),
  ]
  for (const [key, label] of names) {
    parts.push(`${label} ${item.counts.get(key) ?? 0} ${unit}`)
  }
  if (item.selected) parts.push(msg.common.selected(String(item.selected), unit))
  return parts.join(msg.common.listSep)
}

/** 卡片的滚动区可能仅有一行，使用视口坐标使汇总浮层不被裁切。 */
export function GroupTip({
  anchor,
  item,
  names,
  unit,
}: {
  anchor: SVGElement
  item: GroupSummary
  names: Map<string, string>
  unit: string
}) {
  const ref = useRef<HTMLDivElement>(null)
  useLayoutEffect(() => {
    const tip = ref.current
    if (!tip) return
    const place = () => {
      const box = anchor.getBoundingClientRect()
      // 视口矩形已含 CSS 缩放，写回 fixed 定位时换算到浮层自身的坐标系。
      const rect = tip.getBoundingClientRect()
      const scale = rect.width / tip.offsetWidth || 1
      const maxLeft = window.innerWidth - rect.width - 8
      const maxTop = window.innerHeight - rect.height - 8
      const x = box.right + 8 <= maxLeft ? box.right + 8 : box.left - rect.width - 8
      const y =
        x >= 8 ? box.top : box.bottom + 8 <= maxTop ? box.bottom + 8 : box.top - rect.height - 8
      tip.style.left = `${Math.max(8, Math.min(x, maxLeft)) / scale}px`
      tip.style.top = `${Math.max(8, Math.min(y, maxTop)) / scale}px`
    }
    place()
    window.addEventListener('scroll', place, true)
    window.addEventListener('resize', place)
    return () => {
      window.removeEventListener('scroll', place, true)
      window.removeEventListener('resize', place)
    }
  }, [anchor, item, names])

  return createPortal(
    <div ref={ref} className={`${s.tip} ${s.groupTip}`} role="tooltip">
      <div className="flex items-center gap-2 font-semibold">{item.group.name}</div>
      <div className="mt-0.5 text-13 text-muted-foreground">
        {msg.common.totalOf(String(item.group.items.length), unit)}
      </div>
      <dl className={s.counts}>
        {Array.from(names, ([key, label]) => (
          <div key={key}>
            <dt>{label}</dt>
            <dd>
              {item.counts.get(key) ?? 0} {unit}
            </dd>
          </div>
        ))}
      </dl>
      {item.selected > 0 && (
        <div className="mt-0.5 text-13 text-muted-foreground">
          {t.selection} {item.selected} {unit}
        </div>
      )}
      <div className="mt-2 border-t pt-2 text-13 text-muted-foreground">{t.inspect}</div>
    </div>,
    document.body,
  )
}

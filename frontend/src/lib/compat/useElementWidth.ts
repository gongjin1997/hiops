// 容器查询（@container）要到 Chrome 105 才有。需要按元素自身宽度换排版的组件，用这个钩子量出宽度，
// 再写成 data-width 之类的属性交给样式（DESIGN.md「浏览器基线」）。量不到时（未挂载、测试环境）返回 0。
import { useLayoutEffect, useState, type RefObject } from 'react'

export interface ElementSize {
  width: number
  height: number
}

/** 元素自身的宽高（随尺寸变化更新）；量不到时为 0。 */
export function useElementSize(ref: RefObject<HTMLElement | null>): ElementSize {
  const [size, setSize] = useState<ElementSize>({ width: 0, height: 0 })
  useLayoutEffect(() => {
    const el = ref.current
    if (!el) return
    const apply = (width: number, height: number) =>
      setSize((prev) =>
        prev.width === Math.round(width) && prev.height === Math.round(height)
          ? prev
          : { width: Math.round(width), height: Math.round(height) },
      )
    const box = el.getBoundingClientRect()
    apply(box.width, box.height)
    if (typeof ResizeObserver === 'undefined') return
    const observer = new ResizeObserver((entries) => {
      const rect = entries[0]?.contentRect
      if (rect) apply(rect.width, rect.height)
    })
    observer.observe(el)
    return () => observer.disconnect()
  }, [ref])
  return size
}

export function useElementWidth(ref: RefObject<HTMLElement | null>): number {
  return useElementSize(ref).width
}

/** 宽度落在哪一档：width 为 0（量不到）时返回 undefined，按最宽的排版显示。 */
export function widthBand<T extends string>(
  width: number,
  bands: readonly (readonly [max: number, name: T])[],
): T | undefined {
  if (!width) return undefined
  for (const [max, name] of bands) if (width <= max) return name
  return undefined
}

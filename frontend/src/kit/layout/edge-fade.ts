import * as React from 'react'

/**
 * 横向滚动的一行（页签、手机上的分区导航）：哪一头还有没露出来的，哪一头就渐隐，看得出能滚。
 * 滚动条是藏起来的，不渐隐时最后一项正好切在边上，像是没有别的了。
 */
export function useEdgeFade(ref: React.RefObject<HTMLElement | null>, deps: unknown) {
  const [edge, setEdge] = React.useState({ left: false, right: false })
  React.useEffect(() => {
    const el = ref.current
    if (!el) return
    const read = () => {
      const left = el.scrollLeft > 1
      const right = el.scrollLeft + el.clientWidth < el.scrollWidth - 1
      setEdge((prev) => (prev.left === left && prev.right === right ? prev : { left, right }))
    }
    read()
    el.addEventListener('scroll', read, { passive: true })
    const observer = typeof ResizeObserver === 'undefined' ? null : new ResizeObserver(read)
    observer?.observe(el)
    return () => {
      el.removeEventListener('scroll', read)
      observer?.disconnect()
    }
  }, [ref, deps])
  if (!edge.left && !edge.right) return undefined
  const image = `linear-gradient(to right, transparent, black ${edge.left ? 32 : 0}px, black calc(100% - ${edge.right ? 32 : 0}px), transparent)`
  return { WebkitMaskImage: image, maskImage: image } as React.CSSProperties
}

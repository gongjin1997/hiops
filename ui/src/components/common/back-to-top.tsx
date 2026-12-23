import { ArrowUp } from 'lucide-react'
import * as React from 'react'
import { cn } from '@/lib/utils'

/**
 * 回到顶部：页面往下滚超过 threshold 后出现在右下角。主布局里放了一个，页面不用再加。
 * 系统设置了减少动态效果时直接跳到顶部，不做平滑滚动。
 */
export function BackToTop({
  threshold = 600,
  className,
}: {
  threshold?: number
  className?: string
}) {
  const [show, setShow] = React.useState(false)
  React.useEffect(() => {
    let raf = 0
    const onScroll = () => {
      cancelAnimationFrame(raf)
      raf = requestAnimationFrame(() => setShow(window.scrollY > threshold))
    }
    onScroll()
    window.addEventListener('scroll', onScroll, { passive: true })
    return () => {
      cancelAnimationFrame(raf)
      window.removeEventListener('scroll', onScroll)
    }
  }, [threshold])
  return (
    <button
      type="button"
      aria-label="回到顶部"
      tabIndex={show ? 0 : -1}
      aria-hidden={!show}
      onClick={() => {
        const reduce = window.matchMedia('(prefers-reduced-motion: reduce)').matches
        window.scrollTo({ top: 0, behavior: reduce ? 'auto' : 'smooth' })
        document.getElementById('main')?.focus({ preventScroll: true })
      }}
      className={cn(
        'fixed bottom-6 right-6 z-30 flex size-10 items-center justify-center rounded-full border bg-card text-muted-foreground shadow-pop transition-[opacity,transform] duration-200 hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/50 motion-reduce:transition-none',
        show ? 'translate-y-0 opacity-100' : 'pointer-events-none translate-y-2 opacity-0',
        className,
      )}
    >
      <ArrowUp className="size-4" />
    </button>
  )
}

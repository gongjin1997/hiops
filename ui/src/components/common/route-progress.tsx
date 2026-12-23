import { useRouterState } from '@tanstack/react-router'
import * as React from 'react'
import { cn } from '@/lib/utils'

/**
 * 顶部路由进度条：切换页面、懒加载页面代码时出现。
 * 等 150ms 才显示，快速切换时不会闪一下。
 */
export function RouteProgress() {
  const loading = useRouterState({ select: (s) => s.status === 'pending' || s.isLoading })
  const [show, setShow] = React.useState(false)
  React.useEffect(() => {
    if (!loading) return
    const t = window.setTimeout(() => setShow(true), 150)
    return () => {
      window.clearTimeout(t)
      setShow(false)
    }
  }, [loading])
  return (
    <div
      aria-hidden
      className={cn(
        'pointer-events-none fixed inset-x-0 top-0 z-[100] h-0.5 overflow-hidden transition-opacity duration-300',
        loading && show ? 'opacity-100' : 'opacity-0',
      )}
    >
      <div className="h-full w-2/5 animate-route-progress rounded-full bg-primary" />
    </div>
  )
}

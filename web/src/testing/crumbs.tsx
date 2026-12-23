// 测试用：页面不放标题，对象名写进页头面包屑（usePageCrumbs）。测试不挂外壳，
// 用 WithCrumbs 把页面补充的面包屑渲染出来，就能断言“页面告诉了用户当前对象是谁”。
import type { ReactNode } from 'react'
import { PageMetaProvider, usePageMeta } from '@/lib/page/meta'

function CrumbProbe() {
  const { extra } = usePageMeta()
  return (
    <nav aria-label="crumbs">
      {extra.map((c, i) => (
        <span key={i}>{c.label}</span>
      ))}
    </nav>
  )
}

export function WithCrumbs({ children }: { children: ReactNode }) {
  return (
    <PageMetaProvider>
      {children}
      <CrumbProbe />
    </PageMetaProvider>
  )
}

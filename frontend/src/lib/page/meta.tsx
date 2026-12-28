// 页面元信息：面包屑的对象与子页，文档标题（DESIGN.md「外壳」「文案」）。
// 外壳按导航清单生成“分组 / 页面”，对象详情页再用 usePageCrumbs 补上“对象 / 子页”。
import { createContext, useContext, useEffect, useMemo, useState, type ReactNode } from 'react'

export interface Crumb {
  label: string
  /** 有地址的面包屑是链接；最后一项总是当前页的 h1，不是链接 */
  to?: string
  /** 点开是同组的页面（“资产管理”下的主机资产、执行节点…），当前页打勾 */
  menu?: { label: string; to: string; current: boolean }[]
}

interface Ctx {
  extra: Crumb[]
  setExtra: (c: Crumb[]) => void
}

const PageMetaContext = createContext<Ctx>({ extra: [], setExtra: () => {} })

export function PageMetaProvider({ children }: { children: ReactNode }) {
  const [extra, setExtra] = useState<Crumb[]>([])
  const value = useMemo(() => ({ extra, setExtra }), [extra])
  return <PageMetaContext.Provider value={value}>{children}</PageMetaContext.Provider>
}

export const usePageMeta = () => useContext(PageMetaContext)

/** 页面补充面包屑（对象名、子页）。层级最多 4 级：分组 / 页面 / 对象 / 子页。 */
export function usePageCrumbs(crumbs: (Crumb | null | undefined | false)[]) {
  const { setExtra } = useContext(PageMetaContext)
  const key = JSON.stringify(crumbs)
  useEffect(() => {
    setExtra(crumbs.filter(Boolean) as Crumb[])
    return () => setExtra([])
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key, setExtra])
}

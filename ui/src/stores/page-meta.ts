import { create } from 'zustand'

/** 当前页面给面包屑的补充信息：详情页把“主机详情”换成具体名称，例如 web-prod-01 */
export const usePageMeta = create<{ crumb?: string; setCrumb: (c?: string) => void }>((set) => ({
  crumb: undefined,
  setCrumb: (crumb) => set({ crumb }),
}))

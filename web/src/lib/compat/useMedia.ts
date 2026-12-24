// 按视口宽度切换排版的钩子（DESIGN.md「窄屏与手机」）。外壳和底座里少数要换结构（不只是换样式）的地方用它：
// 手机上分栏改成上下排、表格不钉列、工具栏换成两行。只换样式的，底座和外壳直接写 @media，不用这个钩子；
// 业务样式不写像素，改用外壳挂在 <html> 上的 data-hi-flow、data-hi-phone 两个标记（见 useViewportMarks）。
import { useEffect, useLayoutEffect, useState } from 'react'

/** 手机的断点：视口窄于 768（DESIGN.md「窄屏与手机」的最后一档）。样式里的 @media (max-width: 767px) 与它对应。 */
export const PHONE_QUERY = '(max-width: 767px)'

const read = (query: string) =>
  typeof window !== 'undefined' &&
  typeof window.matchMedia === 'function' &&
  window.matchMedia(query).matches

/** 媒体查询是否命中，随视口变化更新；没有 matchMedia（部分测试环境）时为 false。 */
export function useMedia(query: string): boolean {
  const [match, setMatch] = useState(() => read(query))
  useEffect(() => {
    if (typeof window.matchMedia !== 'function') return
    const mq = window.matchMedia(query)
    const on = () => setMatch(mq.matches)
    on()
    mq.addEventListener?.('change', on)
    return () => mq.removeEventListener?.('change', on)
  }, [query])
  return match
}

/** 视口是不是手机宽度（窄于 768）。 */
export const usePhone = () => useMedia(PHONE_QUERY)

/** 不撑满视口的排版：视口矮于 600 或窄于 768 时，卡片按内容高度、内容区整体滚动（DESIGN.md「内容区与卡片」兜底、DESIGN.md「窄屏与手机」）。
 *  样式里的 @media (max-height: 599px), (max-width: 767px) 与它对应。 */
export const FLOW_QUERY = '(max-height: 599px), (max-width: 767px)'
export const useFlowLayout = () => useMedia(FLOW_QUERY)

/** 把当前视口档位挂到 <html> 上，供业务样式按档位改排而不必写断点像素（DESIGN.md「窄屏与手机」）：
 *  data-hi-flow 对应 FLOW_QUERY（卡片按内容高度、整页滚动），data-hi-phone 对应 PHONE_QUERY。
 *  业务样式写成 :global([data-hi-flow]) .x { … }。挂在 <html> 上，抽屉、弹窗这类挂到 body 的内容也能用。外壳调用一次。 */
export function useViewportMarks() {
  const flow = useFlowLayout()
  const phone = usePhone()
  useLayoutEffect(() => {
    const root = document.documentElement
    root.toggleAttribute('data-hi-flow', flow)
    root.toggleAttribute('data-hi-phone', phone)
  }, [flow, phone])
  useLayoutEffect(
    () => () => {
      document.documentElement.removeAttribute('data-hi-flow')
      document.documentElement.removeAttribute('data-hi-phone')
    },
    [],
  )
}

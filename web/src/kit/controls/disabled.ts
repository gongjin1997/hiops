import { createContext, useContext } from 'react'

/** 整张表单或整块内容是否不可编辑（提交中、只读）。输入、选择、开关、按钮都跟着它。 */
export const DisabledContext = createContext(false)

/** 控件自己写了 disabled 就以自己为准，没写时跟随所在的表单。 */
export function useDisabled(own: boolean | undefined): boolean {
  const inherited = useContext(DisabledContext)
  return own ?? inherited
}

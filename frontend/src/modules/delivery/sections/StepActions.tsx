import { createContext, type ReactNode, useContext } from 'react'
import { createPortal } from 'react-dom'

/**
 * 步骤自己的提交动作（生成计划、重新调测、验收、登记）画在卡片头右侧，和“开始执行”“重试失败项”同一个位置，
 * 换一步按钮不换地方。动作的状态和确认框留在步骤里，只把按钮送过去；没有卡片头时画在内容里。
 */
const Slot = createContext<HTMLElement | null>(null)

export const StepActionSlot = Slot.Provider

export function StepActions({ children }: { children: ReactNode }) {
  const slot = useContext(Slot)
  if (slot) return createPortal(children, slot)
  return <div className="flex flex-wrap items-center justify-end gap-2">{children}</div>
}

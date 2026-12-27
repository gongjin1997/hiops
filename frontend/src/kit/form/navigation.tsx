import * as React from 'react'
import { msg } from '@/i18n'
import { useBlocker } from '@/lib/router'
import { useConfirm } from '../feedback/confirm'

const leaveQuestion = {
  title: msg.common.leaveTitle,
  content: msg.common.leaveBody,
  okText: msg.common.leave,
  cancelText: msg.common.continueEditing,
  warning: true,
}

const Drafts = React.createContext<Set<() => void> | null>(null)

/** React Router 只能同时使用一个离开拦截器。页面和弹层在同一处确认，允许离开时再取消在途请求。 */
export function FormNavigation({ children }: { children: React.ReactNode }) {
  const [drafts] = React.useState(() => new Set<() => void>())
  const confirm = useConfirm()
  const blocker = useBlocker(
    ({ currentLocation, nextLocation }) =>
      drafts.size > 0 && currentLocation.pathname !== nextLocation.pathname,
  )
  React.useEffect(() => {
    if (blocker.state !== 'blocked') return
    // 保存和跳转在同一次更新里完成时，最后一个草稿可能已经撤下。
    if (!drafts.size) return blocker.proceed()
    const request = new AbortController()
    void confirm({ ...leaveQuestion, signal: request.signal }).then((ok) => {
      if (request.signal.aborted) return
      if (!ok) return blocker.reset()
      for (const leave of drafts) leave()
      blocker.proceed()
    })
    return () => request.abort()
  }, [blocker, confirm, drafts])
  return <Drafts.Provider value={drafts}>{children}</Drafts.Provider>
}

/** 只在有草稿时监听刷新和关页。Chrome 88 还需显式写入 returnValue。 */
export function useUnsavedGuard(dirty: boolean, onLeave?: () => void) {
  const drafts = React.useContext(Drafts)
  const leave = React.useRef(onLeave)
  React.useLayoutEffect(() => {
    leave.current = onLeave
  })
  React.useLayoutEffect(() => {
    if (!dirty) return
    const cancel = () => leave.current?.()
    drafts?.add(cancel)
    const beforeUnload = (event: BeforeUnloadEvent) => {
      event.preventDefault()
      event.returnValue = true
    }
    window.addEventListener('beforeunload', beforeUnload)
    return () => {
      drafts?.delete(cancel)
      window.removeEventListener('beforeunload', beforeUnload)
    }
  }, [dirty, drafts])
}

/** 只在用户输入或确认选择时标记，避免把初值和异步回填算作未保存的修改。 */
export function useDraftChanges(open = true) {
  const [dirty, setDirty] = React.useState(false)
  if (!open && dirty) setDirty(false)
  const markDirty = React.useCallback(() => setDirty(true), [])
  return { dirty, markDirty }
}

/** 关闭抽屉或对话框前：有修改时先确认。 */
export function useCloseGuard(dirty: boolean, onClose: () => void) {
  const confirm = useConfirm()
  return async () => {
    if (dirty && !(await confirm(leaveQuestion))) return
    onClose()
  }
}

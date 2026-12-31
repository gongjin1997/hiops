import type * as React from 'react'
import { toast as sonner } from 'sonner'

interface Message {
  content: React.ReactNode
  key?: string
  /** 秒；不写时成功 3 秒，出错 5 秒，带下一步的 8 秒 */
  duration?: number
  /** 做完以后通常接着做的那一步 */
  action?: { label: string; onClick: () => void }
}
export type ToastContent = React.ReactNode | Message

/** 屏幕顶部的一句提示。写操作成功或失败时用；同一个 key 的提示原地更新，不会堆成一串。 */
function show(
  kind: 'success' | 'error' | 'info' | 'warning',
  input: ToastContent,
  seconds?: number,
) {
  const o: Message =
    input !== null && typeof input === 'object' && 'content' in input
      ? input
      : { content: input as React.ReactNode }
  const duration = seconds ?? o.duration ?? (o.action && 8)
  // 容器是“空闲时再读”，出错要让读屏软件马上读出来
  sonner[kind](kind === 'error' ? <span role="alert">{o.content}</span> : o.content, {
    id: o.key,
    action: o.action,
    duration:
      duration === undefined
        ? kind === 'error'
          ? 5000
          : 3000
        : duration === 0
          ? Infinity
          : duration * 1000,
  })
}

export const toast = {
  success: (c: ToastContent, seconds?: number) => show('success', c, seconds),
  error: (c: ToastContent, seconds?: number) => show('error', c, seconds),
  info: (c: ToastContent, seconds?: number) => show('info', c, seconds),
  warning: (c: ToastContent, seconds?: number) => show('warning', c, seconds),
  destroy: (key?: string) => void sonner.dismiss(key),
}

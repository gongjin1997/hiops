import type * as React from 'react'
import { toast as sonner } from 'sonner'

type Content = React.ReactNode | { content: React.ReactNode; key?: string; duration?: number }

/** 屏幕顶部的一句提示。写操作成功或失败时用；同一个 key 的提示原地更新，不会堆成一串。 */
function show(kind: 'success' | 'error' | 'info' | 'warning', input: Content, seconds?: number) {
  const o =
    input !== null && typeof input === 'object' && 'content' in input
      ? input
      : { content: input as React.ReactNode, key: undefined, duration: undefined }
  const duration = seconds ?? o.duration
  // 容器是“空闲时再读”，出错要让读屏软件马上读出来
  sonner[kind](kind === 'error' ? <span role="alert">{o.content}</span> : o.content, {
    id: o.key,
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
  success: (c: Content, seconds?: number) => show('success', c, seconds),
  error: (c: Content, seconds?: number) => show('error', c, seconds),
  info: (c: Content, seconds?: number) => show('info', c, seconds),
  warning: (c: Content, seconds?: number) => show('warning', c, seconds),
  destroy: (key?: string) => void sonner.dismiss(key),
}

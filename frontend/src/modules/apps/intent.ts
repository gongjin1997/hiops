import { useRef } from 'react'
import { newIdempotencyKey } from '@/lib/request/client'

// 同一次提交即使响应丢失也复用原键。成功后、切换来源或更改请求体才开始下一次提交。
export function useIntent() {
  const last = useRef<{ input: string; key: string } | null>(null)
  return {
    key: (...parts: unknown[]) => {
      const input = JSON.stringify(parts)
      if (last.current?.input !== input) last.current = { input, key: newIdempotencyKey() }
      return last.current.key
    },
    reset: () => {
      last.current = null
    },
  }
}

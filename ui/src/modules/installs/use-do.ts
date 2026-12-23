import { useCallback } from 'react'
import { useRefresh } from '@/hooks/use-refresh'
import { act } from '@/lib/act'

/** 对一套安装做一件事，页面跟着刷新。返回做成了没有 */
export function useDo() {
  const refresh = useRefresh()
  return useCallback(
    async (f: () => Promise<unknown>) => {
      const ok = await act(f)
      await refresh('install', 'installs')
      return ok
    },
    [refresh],
  )
}

import { MutationCache, QueryCache, QueryClient } from '@tanstack/react-query'
import { toast } from 'sonner'
import { ApiError, errorMessage } from './http/types'

declare module '@tanstack/react-query' {
  interface Register {
    defaultError: Error
    queryMeta: { silent?: boolean }
    mutationMeta: { silent?: boolean; successMessage?: string }
  }
}

function shouldToast(error: unknown, silent?: boolean) {
  if (silent) return false
  if (error instanceof ApiError) return !error.silent
  return !(error instanceof DOMException && error.name === 'AbortError')
}

/**
 * 全局 QueryClient：
 * - 接口错误统一弹提示（meta.silent 或 opts.silent 可关闭）
 * - mutation 成功时如果配置了 meta.successMessage 会弹成功提示
 * - 4xx 不重试
 */
export const queryClient = new QueryClient({
  queryCache: new QueryCache({
    onError: (error, query) => {
      // 只在已有数据的后台刷新失败时提示，首次加载失败交给页面自己的错误状态展示
      if (query.state.data !== undefined && shouldToast(error, query.meta?.silent))
        toast.error(errorMessage(error))
    },
  }),
  mutationCache: new MutationCache({
    onError: (error, _v, _c, mutation) => {
      if (shouldToast(error, mutation.meta?.silent)) toast.error(errorMessage(error))
    },
    onSuccess: (_d, _v, _c, mutation) => {
      if (mutation.meta?.successMessage) toast.success(mutation.meta.successMessage)
    },
  }),
  defaultOptions: {
    queries: {
      staleTime: 1000,
      refetchOnWindowFocus: false,
      retry: (count, error) => {
        if (error instanceof ApiError && error.status >= 400 && error.status < 500) return false
        return count < 1
      },
    },
    mutations: { retry: false },
  },
})

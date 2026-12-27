// 服务端状态（DESIGN.md「目录与依赖方向」「数据层」）：TanStack Query 的默认策略。
// - 4xx 不重试（权限、校验、冲突重试也没用）；网络错误和 5xx 重试 2 次。
// - 查询键以环境 ID 开头，切换环境时旧环境的缓存自然不会串到新环境（DESIGN.md「数据层」）。
// - 窗口重新获得焦点不自动刷新：需要刷新的页面按 8.5 自己设置轮询间隔。
import { QueryClient } from '@tanstack/react-query'
import { isApiError } from '@/lib/request/errors'

export function createQueryClient(): QueryClient {
  return new QueryClient({
    defaultOptions: {
      queries: {
        staleTime: 15_000,
        gcTime: 5 * 60_000,
        refetchOnWindowFocus: false,
        retry: (count, err) => {
          if (isApiError(err) && err.status >= 400 && err.status < 500) return false
          return count < 2
        },
      },
      mutations: { retry: false },
    },
  })
}

// 单页应用只有一个服务端状态缓存，非组件的时间格式化也读取其中的现场设置。
export const appQueryClient = createQueryClient()

/** 轮询间隔（DESIGN.md「刷新与实时数据」）：执行详情 2–5 秒，有进行中数据的列表 15 秒，运维总览 30 秒。 */
export const REFRESH = {
  progress: 300,
  execution: 3_000,
  activeList: 15_000,
  overview: 30_000,
} as const

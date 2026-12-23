// U-11：本环境主机列表（GET /hosts）只有这一份查询。资产管理、主机选择器和部署参数
// 的主机取值共用同一个查询键和同一份缓存，缓存里放的都是接口原样返回的结果。
import { envApi } from '@/lib/env'
import { api } from '@/lib/request/client'

export const hostListKey = (env: string) => [env, 'assets', 'hosts'] as const

export function hostListQuery<T>(env: string) {
  return {
    queryKey: hostListKey(env),
    queryFn: ({ signal }: { signal: AbortSignal }) =>
      api.get<{ items: T[] | null; total: number }>(envApi(env, '/hosts'), { signal }),
    staleTime: 15_000,
  }
}

import { useQuery } from '@tanstack/react-query'
import { envApi } from '@/lib/env'
import { api } from '@/lib/request/client'
import { appsKeys, type DeployTemplate } from '../api'
import { hasRevision, useAppId, validVersion } from '../versions/requests'
import M from './messages.json'

type Result = {
  items: (DeployTemplate & { envId?: string; appId?: string })[]
  page?: number
  pageSize?: number
  total?: number
  tabTotal?: number
}

const count = (n: unknown): n is number =>
  typeof n === 'number' && Number.isSafeInteger(n) && n >= 0

export function selectable(row: DeployTemplate) {
  return typeof row.version === 'string' && validVersion(row.version) && hasRevision(row.revision)
}

// 独立查询键。搜索和换页只影响打开的选择器，不替换运行组页签或成员的已选模板。
export function useCandidates(env: string, page: number, pageSize: number, q: string) {
  const app = useAppId(env)
  const params = { page, pageSize, q: q || undefined }
  return useQuery({
    queryKey: [...appsKeys.templates(env), app, 'member-candidates', params],
    gcTime: 0,
    staleTime: 0,
    retry: false,
    refetchOnWindowFocus: false,
    queryFn: async ({ signal }) => {
      const result = await api.get<Result>(envApi(env, '/deploy/templates'), {
        query: params,
        signal,
      })
      const { items, total, tabTotal } = result
      if (
        !Array.isArray(items) ||
        !items.every(
          (t) =>
            typeof t?.id === 'string' &&
            t.id.trim() &&
            typeof t.name === 'string' &&
            t.name.trim() &&
            (t.envId === undefined || t.envId === env) &&
            (t.appId === undefined || t.appId === app),
        ) ||
        new Set(items.map((t) => t.id)).size !== items.length ||
        (result.page !== undefined && result.page !== page) ||
        (result.pageSize !== undefined && result.pageSize !== pageSize)
      )
        throw new Error(M.invalid)
      if (result.page === undefined && result.pageSize === undefined) {
        const keyword = q.toLowerCase()
        return {
          items: items.filter(
            (t) =>
              !keyword ||
              t.name.toLowerCase().includes(keyword) ||
              (typeof t.version === 'string' && t.version.toLowerCase().includes(keyword)),
          ),
        }
      }
      if (
        !count(total) ||
        !count(tabTotal) ||
        total > tabTotal ||
        (!q && total !== tabTotal) ||
        result.page === undefined ||
        result.pageSize === undefined ||
        items.length !== Math.min(pageSize, Math.max(0, total - (page - 1) * pageSize))
      )
        return { items }
      return { items, total }
    },
  })
}

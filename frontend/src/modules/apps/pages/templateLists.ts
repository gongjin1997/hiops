import { useLayoutEffect, useRef } from 'react'
import { useQuery } from '@tanstack/react-query'
import { envApi } from '@/lib/env'
import { useListState } from '@/lib/list'
import { api } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import { appsKeys, type DeployTemplate, type RunGroup } from '../api'
import M from './templateListMessages.json'

type Params = { page: number; pageSize: number; q?: string; limit?: number }
type Reply<T> = { items: T[]; page?: number; pageSize?: number; total?: number; tabTotal?: number }
type Page<T> = Pick<Reply<T>, 'items' | 'total' | 'tabTotal'>

const count = (n: unknown): n is number =>
  typeof n === 'number' && Number.isSafeInteger(n) && n >= 0

function readPage<T extends DeployTemplate | RunGroup>(
  raw: Reply<T> | T[],
  { page, pageSize, q }: Params,
  templates: boolean,
): Page<T> {
  const data = Array.isArray(raw) ? { items: raw } : raw
  if (!Array.isArray(data?.items)) throw new Error(M.unavailable)
  const { items, total, tabTotal } = data
  // 旧端忽略分页和搜索，仅能在已返回记录内过滤，不能据此计算总数。
  if (data.page === undefined && data.pageSize === undefined) {
    const keyword = q?.toLowerCase()
    return {
      items: keyword
        ? items.filter(
            (r) =>
              r.name.toLowerCase().includes(keyword) ||
              (templates && 'version' in r && r.version?.toLowerCase().includes(keyword)),
          )
        : items,
    }
  }
  if (
    (data.page !== undefined && data.page !== page) ||
    (data.pageSize !== undefined && data.pageSize !== pageSize)
  ) {
    throw new Error(M.unavailable)
  }
  if (data.page === undefined || data.pageSize === undefined) return { items }
  if (!count(total) || !count(tabTotal) || (q ? total > tabTotal : total !== tabTotal))
    return { items }
  const remaining = Math.max(0, total - (page - 1) * pageSize)
  if (items.length !== Math.min(remaining, pageSize)) return { items }
  return { items, total, tabTotal }
}

function usePage<T extends DeployTemplate | RunGroup>(
  env: string,
  app: string | undefined,
  kind: 'templates' | 'run-groups',
  params: Params,
  enabled: boolean,
) {
  const templates = kind === 'templates'
  const key = templates ? appsKeys.templates(env) : appsKeys.runGroups(env)
  const query = useQuery({
    enabled,
    queryKey: [...key, app, 'page', params],
    queryFn: async ({ signal }) => {
      const raw = await api.get<Reply<T> | T[]>(envApi(env, '/deploy/' + kind), {
        query: params,
        signal,
      })
      return readPage(raw, params, templates)
    },
    staleTime: 0,
    gcTime: 0,
    retry: false,
    refetchOnWindowFocus: false,
  })
  return { query, data: query.isSuccess ? query.data : undefined }
}

/** 部署模板、运行分组两张列表（各自一个菜单，D51）：只读本页的那张；运行分组页可写时另读模板候选，给新成员一个默认模板 */
export function useTemplateLists(
  env: string,
  app: string | undefined,
  kind: 'templates' | 'run-groups',
  canWrite: boolean,
) {
  const list = useListState()
  const { page, pageSize } = list
  const q = list.q.trim()
  const params = { page, pageSize, q: q || undefined }
  const basic = kind === 'templates'
  // 运行组的成员候选独立于列表的搜索和页码，沿用原来的 200 条范围。
  // 旧端只识别 limit，漏传会把运行组可选模板从 200 条缩至 50 条。
  const candidates = { page: 1, pageSize: 200, limit: 200 }
  const templates = usePage<DeployTemplate>(
    env,
    app,
    'templates',
    basic ? params : candidates,
    basic || canWrite,
  )
  const groups = usePage<RunGroup>(env, app, 'run-groups', params, !basic)
  const active = basic ? templates : groups
  const error = active.query.error
  const denied = isApiError(error) && [401, 403, 404].includes(error.status)
  const total = active.data?.total
  const last = total === undefined ? undefined : Math.max(1, Math.ceil(total / pageSize))
  const outside = last !== undefined && page > last
  useLayoutEffect(() => {
    if (outside && !active.query.isFetching) list.setPage(last)
  }, [active.query.isFetching, last, list, outside])

  // 工具栏可能在切换菜单或环境后才提交防抖中的输入。
  const mounted = useRef(false)
  useLayoutEffect(() => {
    mounted.current = true
    return () => {
      mounted.current = false
    }
  }, [])
  const search = {
    value: q,
    onChange: (value: string) => {
      if (mounted.current) list.setQ(value)
    },
  }
  const pagination = {
    page,
    pageSize,
    total,
    onPageChange: list.setPage,
    noFoot: total === undefined || outside,
  }
  return {
    templates,
    groups,
    list,
    search,
    pagination,
    denied,
    limited: !!active.data && total === undefined,
  }
}

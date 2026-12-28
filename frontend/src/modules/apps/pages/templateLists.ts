import { useLayoutEffect, useRef } from 'react'
import { useQuery } from '@tanstack/react-query'
import { envApi } from '@/lib/env'
import { useListState } from '@/lib/list'
import { api } from '@/lib/request/client'
import { appsKeys, type DeployTemplate, type RunGroup } from '../api'
import M from './templateListMessages.json'
import { inScope } from '../stackTemplates/requests'
import { hasRevision, useAppId, validVersion } from '../versions/requests'

type Rows = { templates: DeployTemplate; 'run-groups': RunGroup }
type Params = { page: number; pageSize: number; q?: string }
type Page<T> = { items: T[]; page: number; pageSize: number; total: number; tabTotal: number }

const count = (n: unknown): n is number =>
  typeof n === 'number' && Number.isSafeInteger(n) && n >= 0

export function selectable(row: DeployTemplate) {
  return typeof row.version === 'string' && validVersion(row.version) && hasRevision(row.revision)
}

export function useDeployPage<K extends keyof Rows>(
  env: string,
  kind: K,
  params: Params,
  enabled = true,
) {
  const app = useAppId(env)
  const key = kind === 'templates' ? appsKeys.templates(env) : appsKeys.runGroups(env)
  const query = useQuery({
    enabled,
    queryKey: [...key, app, 'page', params],
    queryFn: async ({ signal }) => {
      const data = await api.get<Page<Rows[K]>>(envApi(env, '/deploy/' + kind), {
        query: params,
        signal,
      })
      const { page, pageSize, q } = params
      if (
        !Array.isArray(data?.items) ||
        !inScope(data, env, app) ||
        data.page !== page ||
        data.pageSize !== pageSize
      )
        throw new Error(M.unavailable)
      const { items, total, tabTotal } = data
      if (
        !count(total) ||
        !count(tabTotal) ||
        (q ? total > tabTotal : total !== tabTotal) ||
        items.length !== Math.min(pageSize, Math.max(0, total - (page - 1) * pageSize)) ||
        items.some(
          (t) =>
            typeof t?.id !== 'string' ||
            !t.id.trim() ||
            typeof t.name !== 'string' ||
            !t.name.trim() ||
            !inScope(t, env, app),
        ) ||
        new Set(items.map((t) => t.id)).size !== items.length
      )
        throw new Error(M.unavailable)
      return data
    },
    staleTime: 0,
    gcTime: 0,
    retry: false,
    refetchOnWindowFocus: false,
  })
  return { query, data: query.isSuccess ? query.data : undefined }
}

export function useTemplateList<K extends keyof Rows>(env: string, kind: K) {
  const list = useListState()
  const { page, pageSize } = list
  const q = list.q.trim()
  const active = useDeployPage(env, kind, { page, pageSize, q: q || undefined })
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
  return { active, list, search, pagination }
}

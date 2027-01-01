import { validSegment } from '@/lib/request/identifiers'
import { useQuery } from '@tanstack/react-query'
import type { DeploymentPage } from '@/api/schema'
import { envApi } from '@/lib/env'
import type { ListState } from '@/lib/list'
import { listInterval } from '@/lib/executions/state'
import { api } from '@/lib/request/client'
import { appsKeys } from './api'
import type { Access } from './publish/catalog/access'
import { check, fresh, unique } from './publish/catalog/data'
import L from './publish/catalog/messages.json'

type Filters = Pick<ListState, 'filters' | 'before' | 'q'>

export function readPage(s: Access, value: DeploymentPage, { filters, before }: Filters) {
  const next = value?.nextCursor
  if (
    !Array.isArray(value?.items) ||
    (next !== undefined && (typeof next !== 'string' || !next || next === before)) ||
    value.items.some(
      (r) =>
        r?.envId !== s.env ||
        !validSegment(r.id) ||
        !['template', 'run-group', 'release'].includes(r.kind) ||
        (r.kind === 'release' &&
          (!r.application || !Number.isSafeInteger(r.nodeCount) || r.nodeCount < 0)) ||
        (filters.kind && filters.kind !== r.kind) ||
        (filters.application && (r.kind !== 'release' || filters.application !== r.application)) ||
        (filters.serviceName && (r.kind === 'release' || filters.serviceName !== r.serviceName)) ||
        (filters.status && filters.status !== r.status),
    )
  )
    throw new Error(L.invalid)
  // 组合模板与模板共用堆栈编号空间，软件发布单独编号。
  unique(value.items, (r) => (r.kind === 'release' ? 'release:' : 'stack:') + r.id)
  return value
}

export function useRecords(s: Access, { filters, q, before }: Filters) {
  const params = { limit: 20, ...filters, q, before }
  return useQuery<DeploymentPage>({
    ...fresh,
    refetchInterval: (q) => !q.state.error && listInterval(q.state.data?.items),
    queryKey: [...appsKeys.records(s.env), s.key, params],
    queryFn: async ({ signal }) => {
      check(s, signal)
      const result = await api.get<DeploymentPage>(envApi(s.env, '/deploy/records'), {
        query: params,
        signal,
        expectedStatus: 200,
      })
      check(s, signal)
      return readPage(s, result, { filters, q, before })
    },
  })
}

import { useQuery } from '@tanstack/react-query'
import type {
  FoundationCatalog,
  FoundationMedia,
  FoundationMediaInput,
  FoundationSetup,
  FoundationPlan,
  FoundationRemoval,
  FoundationStart,
  FoundationReadiness,
  StackRecord,
} from '@/api/schema'
import { envApi } from '@/lib/env'
import { api, enc } from '@/lib/request/client'
import { listInterval } from '@/lib/executions/state'
import { errorText } from '@/lib/query/action'
import { isApiError } from '@/lib/request/errors'
import { msg } from '@/i18n'
import { scriptQueries } from '@/domain/Scripts/registry'
import { appsKeys } from '../api'

const path = (env: string) => envApi(env, '/deploy/foundations')
const key = (env: string) => [env, 'apps', 'foundations'] as const
export const refresh = (env: string) =>
  [key(env), appsKeys.records(env), [env, 'delivery', 'site-plan']] as const
export const setupRefresh = (env: string) => [key(env), ...scriptQueries(env)] as const
export const useFoundations = (env: string) =>
  useQuery({
    queryKey: key(env),
    queryFn: ({ signal }) => api.get<FoundationCatalog>(path(env), { signal }),
    refetchInterval: (q) => listInterval(q.state.data?.instances),
  })
export const setup = (env: string, body: FoundationSetup, idempotencyKey: string) =>
  api.post<FoundationPlan>(path(env), body, { idempotencyKey })
const mediaPath = (env: string, plan: string) => path(env) + '/' + enc(plan) + '/media'
export const addMedia = (
  env: string,
  plan: string,
  body: FoundationMediaInput,
  idempotencyKey: string,
) => api.post<FoundationMedia>(mediaPath(env, plan), body, { idempotencyKey })
export const archiveMedia = (env: string, plan: string, id: string, idempotencyKey: string) =>
  api.delete<FoundationRemoval>(mediaPath(env, plan) + '/' + enc(id), { idempotencyKey })
export const useReadiness = (
  env: string,
  plan: string,
  host: string,
  action: FoundationStart['action'],
) =>
  useQuery({
    queryKey: [...key(env), 'readiness', plan, host, action],
    enabled: !!host,
    staleTime: 0,
    gcTime: 0,
    retry: false,
    queryFn: ({ signal }) =>
      api.get<FoundationReadiness>(path(env) + '/' + enc(plan) + '/readiness', {
        query: { host, action },
        signal,
      }),
    refetchInterval: (q) => (!q.state.error && q.state.data?.ready === false ? 3000 : false),
  })
export const launch = (env: string, body: FoundationStart, idempotencyKey: string) =>
  api.post<StackRecord>(path(env) + '/instances', body, { idempotencyKey })
export const archive = (
  env: string,
  kind: 'plan' | 'instance',
  id: string,
  idempotencyKey: string,
) =>
  api.delete<FoundationRemoval>(path(env) + (kind === 'plan' ? '/' : '/instances/') + enc(id), {
    idempotencyKey,
  })

export const problem = (error: unknown) =>
  isApiError(error) && error.fieldErrors.length
    ? error.fieldErrors.map((f) => f.message).join(msg.common.listSep)
    : error
      ? errorText(error)
      : undefined

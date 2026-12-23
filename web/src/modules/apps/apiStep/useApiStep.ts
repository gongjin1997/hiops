import { useQuery, useQueryClient } from '@tanstack/react-query'
import { authKeys, useNavigation, type Me } from '@/lib/auth'
import { envApi, envKeys, type Environment } from '@/lib/env'
import { api, enc } from '@/lib/request/client'
import { isApiError, type FieldError } from '@/lib/request/errors'
import { appsKeys, type StepTypeDescriptor, type TemplateStep, type TemplateParam } from '../api'
import { apiRegistered, scopedRules, SEND, type APICallRule } from './rules'
import { protectedRequest, requestData, validateRequest } from './input'
import L from './messages.json'

interface Props {
  env: string
  steps: TemplateStep[]
  registry?: StepTypeDescriptor[]
  scope: string
  readOnly?: boolean
  component?: boolean
  editing: boolean
}

export function useApiStep({ env, steps, registry, scope, readOnly, component, editing }: Props) {
  const client = useQueryClient()
  const actor = client.getQueryData<Me>(authKeys.me)?.user?.id
  const nav = useNavigation(env)
  const perms = new Set(!nav.error && nav.data?.environmentId === env ? nav.data.permissions : [])
  const registered = apiRegistered(registry?.find((d) => d.type === SEND))
  const canWrite =
    !readOnly &&
    perms.has('deploy.template:write') &&
    (!component || perms.has('deploy.component:write'))
  const canRead = perms.has('env.settings:read')
  const manage =
    canRead && perms.has('env.settings:write') && perms.has('system.environment:read')
      ? '/console/admin/environments/' + enc(env) + '/apicall'
      : undefined
  const existing = steps.filter((step) => step.type === SEND)
  const enabled = registered && canRead && canWrite && (editing || !!existing.length)
  const environments = useQuery({
    queryKey: envKeys.list,
    enabled,
    staleTime: 60_000,
    retry: false,
    queryFn: ({ signal }) => api.get<Environment[]>('/environments', { signal }),
  })
  const app =
    !environments.error && Array.isArray(environments.data)
      ? environments.data.find((item) => item.id === env)?.appId
      : undefined
  const context = JSON.stringify([env, app, actor, scope, enabled])
  const candidates = useQuery({
    queryKey: [env, 'apps', 'sendAPI', context],
    enabled: enabled && !!app,
    retry: false,
    gcTime: 0,
    staleTime: 0,
    refetchOnWindowFocus: true,
    queryFn: async ({ signal }) => {
      const data = await api.get<{ items: APICallRule[] }>(envApi(env, '/api-call-rules'), {
        signal,
      })
      if (!Array.isArray(data.items) || !app) throw new Error(L.loadError)
      return { rules: scopedRules(data.items, app), empty: !data.items.length }
    },
  })
  const loading = enabled && (environments.isLoading || candidates.isFetching)
  const failure = environments.error || candidates.error
  const rules = enabled && !failure && !loading ? (candidates.data?.rules ?? []) : []
  const problem = readOnly
    ? L.readonly
    : !canWrite
      ? L.noWrite
      : !canRead
        ? L.denied
        : !registered
          ? L.unsupported
          : loading
            ? L.loading
            : failure
              ? isApiError(failure) && failure.status === 403
                ? L.denied
                : isApiError(failure) && [401, 404].includes(failure.status)
                  ? L.offline
                  : L.loadError
              : !app
                ? L.app
                : candidates.data?.empty
                  ? L.missing
                  : !rules.some((r) => r.usable)
                    ? L.invalidRule
                    : undefined
  const guard = (step: TemplateStep) =>
    step.type === SEND ? protectedRequest(step, component) || problem : undefined
  const warning = existing.map(guard).find(Boolean)
  const validate = (params: TemplateParam[]) =>
    steps.flatMap((step, i): FieldError[] => {
      if (step.type !== SEND) return []
      const blocked = guard(step)
      const data = requestData(step, component)
      if (blocked || !data)
        return [{ field: 'steps[' + i + '].type', message: blocked || L.legacy }]
      return validateRequest(step, i, data, rules, params, !!component)
    })
  const retry = () => {
    if (!canWrite || !canRead || loading) return
    if (!registered) void client.invalidateQueries({ queryKey: appsKeys.stepTypes(env) })
    else if (!app || environments.error) void environments.refetch()
    else void candidates.refetch()
  }
  const rejected = (error: unknown) => {
    if (!existing.length || !isApiError(error)) return
    if ([401, 403, 404].includes(error.status)) {
      void client.invalidateQueries({ queryKey: authKeys.navigation(env) })
      retry()
    } else if (
      error.status === 422 &&
      error.fieldErrors.some((f) => {
        const m = /^steps\[(\d+)\]\.(?:config\.)?(apiUrl|ruleId|authType)$/.exec(f.field)
        return m && steps[Number(m[1])]?.type === SEND
      })
    )
      retry()
  }
  return {
    component: !!component,
    hasApi: !!existing.length,
    rejected,
    context,
    registered,
    rules,
    manage,
    loading,
    problem,
    guard,
    warning,
    validate,
    retry,
    canWrite,
    canRead,
  }
}
export type ApiStepState = ReturnType<typeof useApiStep>

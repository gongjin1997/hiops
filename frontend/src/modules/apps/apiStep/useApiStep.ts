import type { DeployStepType, TemplateParam } from '@/api/schema'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { authKeys, useNavigation, type Me } from '@/lib/auth'
import { envApi } from '@/lib/env'
import { api, enc } from '@/lib/request/client'
import { isApiError, type FieldError } from '@/lib/request/errors'
import { stepTypesKey } from '@/lib/query/steps'
import type { TemplateStep } from '../api'
import { stepType } from '../hostOperations/declarations'
import { scopedRules, SEND, type RuleRow } from './rules'
import { protectedRequest, requestData, validateRequest } from './input'
import L from './messages.json'

interface Props {
  env: string
  steps: TemplateStep[]
  registry?: DeployStepType[]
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
  const registered = !!stepType(registry, SEND)?.available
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
  const context = JSON.stringify([env, actor, scope, enabled])
  const candidates = useQuery({
    queryKey: [env, 'apps', 'sendAPI', context],
    enabled,
    retry: false,
    gcTime: 0,
    staleTime: 0,
    refetchOnWindowFocus: true,
    queryFn: async ({ signal }) => {
      const data = await api.get<{ items: RuleRow[] }>(envApi(env, '/api-call-rules'), {
        signal,
      })
      return { rules: scopedRules(data.items), empty: !data.items.length }
    },
  })
  const loading = enabled && candidates.isFetching
  const failure = candidates.error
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
        return [{ field: 'steps[' + i + '].type', message: blocked || L.invalid }]
      return validateRequest(step, i, data, rules, params, !!component)
    })
  const retry = () => {
    if (!canWrite || !canRead || loading) return
    if (!registered) void client.invalidateQueries({ queryKey: stepTypesKey(env) })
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

import { useQuery, useQueryClient } from '@tanstack/react-query'
import { authKeys, type Me, type Navigation } from '@/lib/auth'
import { envKeys, type Environment } from '@/lib/env'
import { appsKeys, readStepTypes, type StepTypeDescriptor, type TemplateStep } from '../api'
import { unavailable } from '../hostOperations/validate'
import { declaredFields } from '../stepInputs'

export function stackScope(env: string, target?: Environment, user?: Me['user'], nav?: Navigation) {
  if (
    !user?.id?.trim() ||
    !target?.appId?.trim() ||
    target.id !== env ||
    nav?.environmentId !== env ||
    !nav.permissions?.includes('deploy.template:read') ||
    !nav.permissions.includes('deploy.stack:execute')
  )
    return
  return JSON.stringify([env, target.appId, target.class, target.name, user.id, user.subjectType])
}

// 已停用、未知和旧自定义步骤即使标记禁用也不能绕过检查。有效的禁用步骤不要求就绪。
export function missingConditions(steps: TemplateStep[], items?: StepTypeDescriptor[]) {
  if (!items || unavailable(steps, items)) return true
  return steps.some((step) => {
    if (step.disable !== undefined && typeof step.disable !== 'boolean') return true
    if (step.disable) return false
    const d = items.find((item) => item.type === step.type)
    if (!d || typeof d.available !== 'boolean' || d.deprecated) return true
    if (!d.available) return false // 明确缺条件的步骤由页面单独列出原因
    return (
      !!d.unavailableReason ||
      ((step.type === 'sendAPI' || step.type === 'updateConfig') && !declaredFields(d))
    )
  })
}

export function useStackConditions(
  env: string,
  app: string,
  scope: string,
  templateId: string,
  version: string | undefined,
  revision: string | undefined,
) {
  const client = useQueryClient()
  const key = [...appsKeys.stepTypes(env), 'stack', scope, templateId, version, revision]
  const query = useQuery({
    queryKey: key,
    enabled: !!revision,
    staleTime: 0,
    gcTime: 0,
    retry: false,
    refetchOnMount: 'always',
    refetchOnWindowFocus: false,
    queryFn: async ({ signal }) => (await readStepTypes(env, app, signal)).items,
  })
  const current = () => {
    const me = client.getQueryState<Me>(authKeys.me)
    const nav = client.getQueryState<Navigation>(authKeys.navigation(env))
    const envs = client.getQueryState<Environment[]>(envKeys.list)
    const target = envs?.data?.find((e) => e.id === env)
    return (
      !me?.error &&
      !nav?.error &&
      !envs?.error &&
      stackScope(env, target, me?.data?.user, nav?.data) === scope
    )
  }
  const ready = (steps: TemplateStep[], items?: StepTypeDescriptor[]) => {
    const state = client.getQueryState(key)
    return (
      !!items &&
      current() &&
      !state?.error &&
      !state?.isInvalidated &&
      state?.fetchStatus === 'idle' &&
      state.data === items &&
      !missingConditions(steps, items) &&
      steps.every(
        (step) => step.disable || items.some((d) => d.type === step.type && d.available === true),
      )
    )
  }
  return { query, current, ready }
}

import { skipToken, useQuery, useQueryClient } from '@tanstack/react-query'
import { authKeys, useNavigation, type Me, type Navigation } from '@/lib/auth'
import { envKeys, type Environment } from '@/lib/env'
import type { StackRecord } from '@/api/schema'
import { appsKeys } from '../api'

export type Context = {
  env: string
  id: string
  app: string
  stack: StackRecord
  environment: Environment
  execute: boolean
  canLink: boolean
  canReadJobs: boolean
  scope: string
  current: () => boolean
}

export function useOpsAccess(env: string, id: string, stack: StackRecord): Context | undefined {
  const nav = useNavigation(env)
  const client = useQueryClient()
  const me = useQuery<Me>({ queryKey: authKeys.me, queryFn: skipToken })
  const list = useQuery<Environment[]>({ queryKey: envKeys.list, queryFn: skipToken })
  const environment = list.data?.find((e) => e.id === env)
  const app = environment?.appId
  const user = me.data?.user
  if (
    nav.error ||
    nav.data?.environmentId !== env ||
    !nav.data.permissions.includes('deploy.stack:read') ||
    !id ||
    id !== stack.id ||
    stack.runGroupId ||
    (stack.run?.envId && stack.run.envId !== env) ||
    !environment ||
    !app ||
    list.error ||
    !user?.id ||
    me.error
  )
    return
  const execute = nav.data.permissions.includes('deploy.stackops:execute')
  const canLink = nav.data.permissions.includes('deploy.template:read')
  const canReadJobs = nav.data.permissions.includes('ops.record:read')
  const scope = JSON.stringify([
    env,
    app,
    id,
    user.id,
    user.subjectType,
    environment.class,
    environment.name,
    execute,
    canLink,
    canReadJobs,
    stack.templateId,
    stack.templateVersion,
    stack.templateRevision,
    stack.executionRunId,
  ])
  // 同时核对缓存，拦截权限、环境或堆栈已切换但弹窗尚未卸载的间隙。
  const current = () => {
    const grant = client.getQueryState<Navigation>(authKeys.navigation(env))
    const actor = client.getQueryState<Me>(authKeys.me)
    const environments = client.getQueryState<Environment[]>(envKeys.list)
    const record = client.getQueryState<StackRecord>([...appsKeys.stack(env, id), app])
    return (
      !grant?.error &&
      grant?.data === nav.data &&
      !actor?.error &&
      actor?.data === me.data &&
      !environments?.error &&
      environments?.data === list.data &&
      !record?.error &&
      record?.data === stack
    )
  }
  return { env, id, app, stack, environment, execute, canLink, canReadJobs, scope, current }
}

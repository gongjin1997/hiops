import { stepTypesKey } from '@/lib/query/steps'
import { skipToken, useQuery, type QueryClient } from '@tanstack/react-query'
import { api, enc } from '@/lib/request/client'
import { authKeys, useNavigation, type Me, type Navigation } from '@/lib/auth'
import { envApi, envKeys, type Environment } from '@/lib/env'
import type {
  OpsScriptMutationRequest,
  OpsScriptUpdateRequest,
  ScriptList,
  ScriptRecord,
  ScriptSummary,
} from '@/api/schema'
import { identity } from './binding'
import L from './messages.json'

const scriptsKey = (env: string) => [env, 'ops', 'scripts'] as const

export const scriptQueries = (env: string) => [scriptsKey(env), stepTypesKey(env)]

export type ScriptScope = { env: string; actor: string; subject?: string }

export function scriptRegistryKey({ env, actor, subject }: ScriptScope) {
  return [...scriptsKey(env), 'registry', actor, subject] as const
}

// 操作前重新读取当前权限和登记内容，避免使用切换环境或撤权前的选择。
export function currentScript(
  client: QueryClient,
  scope: ScriptScope,
  id: string,
  permission: 'ops.command:execute' | 'node.agent:read' | 'deploy.template:read',
) {
  const { env, actor, subject } = scope
  const nav = client.getQueryState<Navigation>(authKeys.navigation(env))
  const me = client.getQueryState<Me>(authKeys.me)
  const envs = client.getQueryState<Environment[]>(envKeys.list)
  const scripts = client.getQueryState<ScriptSummary[]>(scriptRegistryKey(scope))
  if (
    nav?.error ||
    nav?.data?.environmentId !== env ||
    !nav.data.permissions.includes('ops.record:read') ||
    !nav.data.permissions.includes(permission) ||
    me?.error ||
    me?.data?.user?.id !== actor ||
    me.data.user.subjectType !== subject ||
    envs?.error ||
    !envs?.data?.some((item) => item.id === env) ||
    scripts?.error
  )
    return
  return scripts?.data?.find((row) => row.envId === env && row.id === id)
}

export function useRegistry(scope: ScriptScope, enabled = true) {
  const { env } = scope
  return useQuery({
    queryKey: scriptRegistryKey(scope),
    enabled,
    // 逐键合并嵌套对象会丢掉合法参数名 __proto__。直接使用本次回读。
    structuralSharing: false,
    gcTime: 0,
    retry: false,
    queryFn: async ({ signal }) => {
      const data = await api.get<ScriptList>(envApi(env, '/ops/scripts'), {
        signal,
        expectedStatus: 200,
        get skipAuthRedirect() {
          return signal.aborted
        },
      })
      if (
        !Array.isArray(data?.items) ||
        data.items.some(
          (r) =>
            !r ||
            r.envId !== env ||
            typeof r.scriptName !== 'string' ||
            typeof r.id !== 'string' ||
            !r.id.trim(),
        ) ||
        new Set(data.items.map((r) => r.id)).size !== data.items.length
      ) {
        throw new Error(L.missing)
      }
      return data.items
    },
  })
}

function useScope(env: string) {
  const me = useQuery<Me>({ queryKey: authKeys.me, queryFn: skipToken })
  return { env, actor: me.data?.user?.id ?? '', subject: me.data?.user?.subjectType }
}

export function useRegisteredScripts(env: string, enabled = true) {
  return useRegistry(useScope(env), enabled)
}

export function useScriptContent(env: string, script?: ScriptSummary) {
  const scope = useScope(env)
  return useQuery({
    queryKey: [
      ...scriptsKey(env),
      'content',
      scope.actor,
      scope.subject,
      script?.id,
      script?.revision,
      script?.sha256,
    ],
    enabled: !!script,
    retry: false,
    gcTime: 0,
    structuralSharing: false,
    refetchOnWindowFocus: false,
    queryFn: async ({ signal }) => {
      if (
        !script ||
        script.envId !== env ||
        !script.id ||
        script.id === '.' ||
        script.id === '..' ||
        /[\\/]/.test(script.id)
      )
        throw new Error(L.invalid)
      const detail = await api.get<ScriptRecord>(envApi(env, '/ops/scripts/' + enc(script.id)), {
        signal,
        expectedStatus: 200,
        get skipAuthRedirect() {
          return signal.aborted
        },
      })
      if (
        !detail ||
        identity(detail) !== identity(script) ||
        typeof detail.content !== 'string' ||
        !detail.content.trim()
      )
        throw new Error(L.invalid)
      return detail.content
    },
  })
}

export type OpsScriptInput = Required<OpsScriptMutationRequest>

export function submitScript(
  env: string,
  initial: ScriptSummary | undefined,
  input: OpsScriptInput,
  signal: AbortSignal,
) {
  const path = envApi(env, '/ops/scripts')
  return initial
    ? api.put<ScriptRecord>(
        path + '/' + enc(initial.id),
        { ...input, revision: initial.revision } satisfies OpsScriptUpdateRequest,
        {
          signal,
          expectedStatus: 200,
          skipAuthRedirect: true,
        },
      )
    : api.post<ScriptRecord>(path, input, { signal, expectedStatus: 201, skipAuthRedirect: true })
}

export function useScriptRegistration(env: string) {
  const { data, error } = useNavigation(env)
  const { actor, subject } = useScope(env)
  if (
    !actor ||
    error ||
    data?.environmentId !== env ||
    !data.permissions.includes('ops.record:read') ||
    !data.permissions.includes('ops.script:write')
  )
    return
  return JSON.stringify([env, actor, subject])
}

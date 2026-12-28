import { useQuery, type QueryClient } from '@tanstack/react-query'
import { api, enc } from '@/lib/request/client'
import { authKeys, type Me, type Navigation } from '@/lib/auth'
import { envApi, envKeys, type Environment } from '@/lib/env'
import { opsKeys, type OpsScript, type OpsScriptInput } from '../api'
import L from './messages.json'

export type ScriptScope = { env: string; actor: string; subject?: string }

function registryKey({ env, actor, subject }: ScriptScope) {
  return [...opsKeys.scripts(env), 'registry', actor, subject] as const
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
  const scripts = client.getQueryState<OpsScript[]>(registryKey(scope))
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

export function useRegistry(scope: ScriptScope) {
  const { env } = scope
  return useQuery({
    queryKey: registryKey(scope),
    // 逐键合并嵌套对象会丢掉合法参数名 __proto__。直接使用本次回读。
    structuralSharing: false,
    gcTime: 0,
    retry: false,
    queryFn: async ({ signal }) => {
      const data = await api.get<{ items: OpsScript[] }>(envApi(env, '/ops/scripts'), {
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

export function submitScript(
  env: string,
  id: string | undefined,
  input: OpsScriptInput,
  signal: AbortSignal,
) {
  const path = envApi(env, '/ops/scripts')
  return id
    ? api.put<OpsScript>(path + '/' + enc(id), input, {
        signal,
        expectedStatus: 200,
        skipAuthRedirect: true,
      })
    : api.post<OpsScript>(path, input, { signal, expectedStatus: 201, skipAuthRedirect: true })
}

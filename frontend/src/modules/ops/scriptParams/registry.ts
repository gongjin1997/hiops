import { useQuery } from '@tanstack/react-query'
import { api, enc } from '@/lib/request/client'
import { envApi } from '@/lib/env'
import { opsKeys, type OpsScript, type OpsScriptInput } from '../api'
import L from './messages.json'

export function useRegistry(env: string, app: string, actor: string) {
  return useQuery({
    queryKey: [...opsKeys.scripts(env), 'registry', app, actor],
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
            r.appId !== app ||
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

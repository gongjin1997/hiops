import { useLayoutEffect, useRef, useState } from 'react'
import { toast } from '@/kit'
import { useQueryClient } from '@tanstack/react-query'
import { msg } from '@/i18n'
import { isApiError } from '@/lib/request/errors'
import { api } from '@/lib/request/client'
import type {
  EnvIntegrationWriteRequest,
  IntegrationTestResult,
  IntegrationView,
} from '@/api/schema'
import { clusterKey, clusterUrl } from '@/lib/env/manifestCluster'
import type { SettingsAccess } from '@/lib/env/settingsAccess'
import { belongs, type useClusterQuery } from './access'

type Action = 'save' | 'remove' | 'test'
type State = {
  pending?: Action
  failed?: boolean
  denied?: boolean
  conflict?: boolean
  uncertain?: boolean
  test?: IntegrationTestResult
}

export const denied = (e: unknown) => isApiError(e) && [401, 403, 404].includes(e.status)

function confirmed(saved: IntegrationView, actual: IntegrationView) {
  return (
    saved.source === 'environment' &&
    saved.source === actual.source &&
    saved.updatedAt === actual.updatedAt &&
    saved.enabled === actual.enabled &&
    saved.hasCredentials === actual.hasCredentials &&
    !!saved.config &&
    !!actual.config &&
    [
      'namespace',
      'imageRegistryHost',
      'rolloutTimeoutSeconds',
      'allowInsecureTls',
      'apiServer',
      'caCertPem',
    ].every((key) => saved.config?.[key] === actual.config?.[key])
  )
}

// 仅处理本次进入集群页发出的动作。中断浏览器等待不代表已撤销写入，回到原环境后重读。
export function useClusterAction(
  access: SettingsAccess,
  query: ReturnType<typeof useClusterQuery>,
) {
  const client = useQueryClient()
  const [state, setState] = useState<State>({})
  const active = useRef<AbortController | null>(null)
  const { id } = access
  const mounted = useRef(false)
  useLayoutEffect(() => {
    mounted.current = true
    return () => {
      mounted.current = false
      active.current?.abort()
    }
  }, [])

  async function run(input: EnvIntegrationWriteRequest | 'remove' | 'test') {
    const action: Action = typeof input === 'string' ? input : 'save'
    if (
      !mounted.current ||
      !access.write ||
      !access.current() ||
      active.current ||
      !query.isSuccess ||
      query.isFetching ||
      !belongs(query.data, id)
    )
      return
    const controller = new AbortController()
    const { signal } = controller
    active.current = controller
    const current = () => !signal.aborted && access.current()
    setState({ pending: action })
    try {
      const path = clusterUrl(id)
      const options = { signal, expectedStatus: 200, skipAuthRedirect: true }
      const result =
        typeof input !== 'string'
          ? await api.put<IntegrationView>(path, input, {
              ...options,
              headers: query.data.source === 'unconfigured' ? { 'If-None-Match': '*' } : undefined,
            })
          : action === 'remove'
            ? await api.delete<{ deleted: boolean; scope: string; kind: string }>(path, options)
            : await api.post<IntegrationTestResult>(path + '/test', {}, options)
      if (!current()) return
      if (!belongs(result, id)) return setState({ uncertain: true })

      // 使原平台分区的状态点在下次进入时更新。只重取本页，不唤起其它分区。
      await client.invalidateQueries({
        queryKey: clusterKey(id),
        exact: true,
        refetchType: 'none',
      })
      if (!current()) return
      const latest = await query.refetch()
      if (!current()) return
      if (!latest.isSuccess || !latest.data) return setState({ uncertain: true })
      const actual = latest.data
      if ('testedAt' in result && action === 'test' && result.testedAt === actual.lastTestedAt) {
        setState({ test: result })
      } else if (action === 'save' && 'source' in result && confirmed(result, actual)) {
        setState({})
        // 仅在同一环境的登记回执和重读结果一致时更新规划页使用的状态。
        client.setQueryData(clusterKey(id), actual)
        void toast.success(msg.admin.env.k8s.saved)
      } else if (
        action === 'remove' &&
        'deleted' in result &&
        result.deleted &&
        actual.source === 'unconfigured'
      ) {
        setState({})
        void toast.success(msg.admin.common.deleted)
      } else {
        setState({ uncertain: true })
      }
    } catch (e) {
      if (!current()) return
      if (isApiError(e) && e.status === 412) return setState({ conflict: true })
      setState(denied(e) ? { denied: true } : { failed: true })
    } finally {
      if (active.current === controller) active.current = null
    }
  }
  return {
    ...state,
    run,
    reset: () => setState({}),
    retry: () => {
      setState({})
      void query.refetch()
    },
  }
}

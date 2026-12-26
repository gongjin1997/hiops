import { useMemo } from 'react'
import { useQuery } from '@tanstack/react-query'
import type { HexGroup } from '@/domain/Hex/HexGrid'
import { msg } from '@/i18n'
import { useMe, useNavigation } from '@/lib/auth'
import { envApi } from '@/lib/env'
import { api } from '@/lib/request/client'

import L from './summary.json'

export interface HomeHost {
  id: string
  hostName: string
  address: string
  lifecycleStatus: string
  channelType: string
  goNodeId?: string
  goNodeOnline: boolean
  /** 服务端按业务拓扑查出来的名称 */
  topologyNodeName?: string
  /** 拓扑里找不到节点时，旧记录里写的名称 */
  businessGroup?: string
}

export interface HomeIncident {
  id: number
  kind: string
  sourceId: string
  name: string
  state: string
  lastSeen: string
  sourceResolvedAt?: string | null
}

// 都是没有恢复的，服务端全部返回：open 给“待我处理”，nodes 给主机健康状态
const FEEDS = {
  open: { state: 'open' },
  nodes: { state: 'unresolved', kind: 'node' },
} as const

export function useHomeIncidents(
  env: string,
  enabled: boolean,
  actor: string,
  feed: keyof typeof FEEDS = 'open',
) {
  return useQuery({
    queryKey: [env, 'home', 'incidents', actor, feed],
    gcTime: 0,
    queryFn: async ({ signal }) => {
      const result = await api.get<HomeIncident[]>(envApi(env, '/incidents'), {
        query: FEEDS[feed],
        signal,
        get skipAuthRedirect() {
          return signal.aborted
        },
      })
      if (
        !Array.isArray(result) ||
        result.some((r) => !r || (r.kind === 'node' && (!r.sourceId || !r.state)))
      )
        throw new Error(L.alertFailure)
      return result
    },
    retry: false,
    enabled,
    staleTime: 20_000,
  })
}

const H = msg.home.nodes
export const labels = { ...H.states, unknown: L.missing }
type State = 'ok' | 'warn' | 'err' | 'idle' | 'unknown'
export const abnormal = (key: string) => key === 'err' || key === 'warn'

export function evidence(incidents?: HomeIncident[]) {
  const alerts = new Set(
    incidents
      ?.filter(
        (i) =>
          i.kind === 'node' &&
          !i.sourceResolvedAt &&
          ['open', 'acknowledged', 'closed'].includes(i.state),
      )
      .map((i) => i.sourceId),
  )
  return (h: HomeHost): { state: State; why: string } => {
    if (h.lifecycleStatus === 'retired') return { state: 'unknown', why: L.retired }
    if (h.goNodeId && h.goNodeOnline === true) {
      if (alerts.has(h.goNodeId)) return { state: 'warn', why: H.whyWarn }
      if (!incidents) return { state: 'unknown', why: L.alarmUnknown }
      return { state: 'ok', why: H.whyOk }
    }
    if (h.goNodeId && h.goNodeOnline === false)
      return { state: 'err', why: alerts.has(h.goNodeId) ? L.lostAlert : H.whyErr }
    if (h.goNodeId || h.channelType === 'agent') return { state: 'unknown', why: L.agentUnknown }
    if (h.channelType === 'none') return { state: 'idle', why: H.whyIdle }
    return { state: 'unknown', why: L.channelUnknown }
  }
}

export function summarize<T extends HomeHost>(
  list: T[],
  classify: ReturnType<typeof evidence>,
  group?: (h: T) => string,
) {
  const counts = { ok: 0, warn: 0, err: 0, idle: 0, unknown: 0 }
  const groups = new Map<string, HexGroup>()
  for (const h of list) {
    const { state, why } = classify(h)
    counts[state]++
    const key = group?.(h) || h.topologyNodeName || h.businessGroup || H.ungrouped
    const entry: HexGroup = groups.get(key) ?? { key, name: key, items: [] }
    entry.items.push({ id: h.id, state, name: h.hostName, ip: h.address, why })
    groups.set(key, entry)
  }
  return {
    counts,
    groups: [...groups.values()],
    total: list.length,
    abnormal: counts.err + counts.warn,
  }
}

export function useHealth(env: string, hosts: HomeHost[] | undefined, enabled = true) {
  const me = useMe(),
    nav = useNavigation(env)
  const valid =
    !me.error &&
    !!me.data?.user?.id &&
    !nav.error &&
    !nav.isFetching &&
    nav.data?.environmentId === env
  const has = (key: string) => valid && !!nav.data?.permissions.includes(key)
  const actor = JSON.stringify([
    me.data?.user?.id,
    me.data?.user?.subjectType,
    has('observe.metric:read'),
  ])
  const observe = enabled && has('observe.metric:read')
  const incidents = useHomeIncidents(env, observe, actor, 'nodes')
  const alarmData = observe && !incidents.error ? incidents.data : undefined
  const classify = useMemo(() => evidence(alarmData), [alarmData])
  const issues = []
  if (hosts?.some((h) => h.goNodeId)) {
    if (!observe) issues.push(L.noAlarm)
    else if (incidents.error) issues.push(L.alarmFailure)
  }
  return {
    hint: issues.join(' '),
    loading: observe && incidents.isFetching,
    classify,
    refresh: () => {
      if (observe) void incidents.refetch()
    },
  }
}

import { useCallback, useLayoutEffect, useRef, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { authKeys, type Me, type Navigation } from '@/lib/auth'
import { isApiError } from '@/lib/request/errors'
import { runInspection, type InspectReport } from '../api'
import L from './inspection.json'
import H from '../inspection/messages.json'
import { internalError } from '@/kit'

export const nodeLimit = 200
export const masterLimit = 100

export function hasNodeAccess(nav: Navigation | undefined, env: string, ...extra: string[]) {
  return (
    !!env &&
    nav?.environmentId === env &&
    ['node.agent:read', ...extra].every(
      (key) => nav.permissions?.includes(key) && nav.envPermissions?.includes(key),
    )
  )
}

export function canInspect(nav: Navigation | undefined, env: string) {
  return hasNodeAccess(nav, env, 'node.inspect:execute')
}

/** 按主机逐台巡检还要求当前环境资产查看权。 */
export function canInspectHosts(nav: Navigation | undefined, env: string) {
  return hasNodeAccess(nav, env, 'node.inspect:execute', 'cmdb.asset:read')
}

// 旧版只返回当页计数，整体数量必须同时由服务端返回。
export function matchesReport(report: InspectReport, env: string) {
  if (
    report?.envId !== env ||
    !Array.isArray(report.nodeFindings) ||
    !Array.isArray(report.masterFindings) ||
    (report.inspectedAt !== undefined &&
      (typeof report.inspectedAt !== 'string' || !Number.isFinite(Date.parse(report.inspectedAt))))
  )
    return false
  const { nodeFindings: nodes, masterFindings: masters } = report
  const { nodeTotal, onlineTotal, masterTotal, nextCursor } = report
  if ([nodeTotal, onlineTotal, masterTotal, nextCursor].some((v) => v !== undefined)) {
    if (
      nodeTotal === undefined ||
      onlineTotal === undefined ||
      masterTotal === undefined ||
      ![nodeTotal, onlineTotal, masterTotal].every(Number.isSafeInteger) ||
      nodeTotal < nodes.length ||
      onlineTotal < report.onlineNodes ||
      nodeTotal - onlineTotal < nodes.length - report.onlineNodes ||
      masterTotal < masters.length ||
      (nextCursor !== undefined && (typeof nextCursor !== 'string' || !nextCursor.trim()))
    )
      return false
  }
  return (
    nodes.length === report.totalNodes &&
    nodes.length <= nodeLimit &&
    nodes.every(
      (n) =>
        typeof n?.nodeId === 'string' &&
        n.nodeId.trim() &&
        typeof n.name === 'string' &&
        typeof n.status === 'string' &&
        typeof n.address === 'string',
    ) &&
    new Set(nodes.map((n) => n.nodeId)).size === nodes.length &&
    nodes.filter((n) => n.status === 'online').length === report.onlineNodes &&
    masters.length === report.saltMasters &&
    masters.length <= masterLimit &&
    masters.every(
      (m) =>
        Number.isSafeInteger(m?.id) &&
        typeof m.endpoint === 'string' &&
        typeof m.status === 'string' &&
        typeof m.running === 'string',
    ) &&
    new Set(masters.map((m) => m.id)).size === masters.length &&
    [report.saltBindings, report.managedFiles].every(
      (count) => Number.isSafeInteger(count) && count >= 0,
    )
  )
}

type Position = { cursor: string; nodes: number; masters: number }
type Result = { report?: InspectReport; error?: string; pending?: boolean; history?: Position[] }

function validPage(report: InspectReport, history: Position[], previous?: InspectReport) {
  const position = history.at(-1)
  if (report.nodeTotal === undefined) return !position
  if (
    position &&
    (previous?.nodeTotal !== report.nodeTotal || previous.masterTotal !== report.masterTotal)
  )
    return false
  const nodes = (position?.nodes ?? 0) + report.totalNodes
  const masters = (position?.masters ?? 0) + report.saltMasters
  if (nodes > report.nodeTotal || masters > report.masterTotal!) return false
  return report.nextCursor
    ? !!(report.totalNodes || report.saltMasters) &&
        !history.some((p) => p.cursor === report.nextCursor) &&
        (nodes < report.nodeTotal || masters < report.masterTotal!)
    : nodes === report.nodeTotal && masters === report.masterTotal
}

export function useInspection(env: string, actor: string, subject?: string) {
  const client = useQueryClient()
  const active = useRef<AbortController | null>(null)
  const [result, setResult] = useState<Result>({})
  useLayoutEffect(
    () => () => {
      active.current?.abort()
    },
    [],
  )

  const allowed = useCallback(() => {
    const nav = client.getQueryState<Navigation>(authKeys.navigation(env))
    const me = client.getQueryState<Me>(authKeys.me)
    return (
      nav?.status === 'success' &&
      nav.fetchStatus === 'idle' &&
      canInspect(nav.data, env) &&
      me?.status === 'success' &&
      me.data?.user.id === actor &&
      me.data.user.subjectType === subject
    )
  }, [actor, client, env, subject])

  const hostAllowed = useCallback(() => {
    const nav = client.getQueryState<Navigation>(authKeys.navigation(env))
    const me = client.getQueryState<Me>(authKeys.me)
    return (
      nav?.status === 'success' &&
      nav.fetchStatus === 'idle' &&
      canInspectHosts(nav.data, env) &&
      me?.status === 'success' &&
      me.data?.user.id === actor &&
      me.data.user.subjectType === subject
    )
  }, [actor, client, env, subject])

  async function start(history: Position[] = []) {
    if (!allowed() || active.current) return
    const controller = new AbortController()
    active.current = controller
    const current = () => !controller.signal.aborted && allowed()
    setResult({ pending: true })
    try {
      const report = await runInspection(env, controller.signal, current, history.at(-1)?.cursor)
      if (!current()) return
      if (!matchesReport(report, env)) setResult({ error: L.invalid })
      else if (!validPage(report, history, result.report)) setResult({ error: H.scopeChanged })
      else setResult({ report, history })
    } catch (error) {
      if (!current()) return
      const denied = isApiError(error) && [401, 403, 404].includes(error.status)
      const expired = isApiError(error) && [400, 409].includes(error.status)
      setResult({
        error: denied
          ? L.denied
          : expired
            ? H.scopeChanged
            : (internalError(error)?.text ?? L.failed),
      })
    } finally {
      if (active.current === controller) active.current = null
    }
  }
  const history = result.history ?? []
  function next() {
    const page = result.report
    if (!page?.nextCursor) return
    void start([
      ...history,
      {
        cursor: page.nextCursor,
        nodes: (history.at(-1)?.nodes ?? 0) + page.totalNodes,
        masters: (history.at(-1)?.masters ?? 0) + page.saltMasters,
      },
    ])
  }
  const previous = () => {
    if (history.length) void start(history.slice(0, -1))
  }
  return {
    ...result,
    start,
    allowed,
    hostAllowed,
    next,
    previous,
    page: history.length + 1,
    clear: () => setResult({}),
  }
}

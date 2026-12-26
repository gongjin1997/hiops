// 登记概况：节点心跳的一次快照，服务端按页返回。
import { useCallback, useLayoutEffect, useRef, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { authKeys, type Me, type Navigation } from '@/lib/auth'
import { isApiError } from '@/lib/request/errors'
import { runInspection, type InspectReport } from '../api'
import { canInspect, canInspectHosts } from '../access'
import L from './registry.json'
import H from './messages.json'
import { internalError } from '@/kit'

export const nodeLimit = 200

export function matchesReport(report: InspectReport, env: string) {
  if (
    report?.envId !== env ||
    !Array.isArray(report.nodeFindings) ||
    typeof report.inspectedAt !== 'string' ||
    !Number.isFinite(Date.parse(report.inspectedAt))
  )
    return false
  const { nodeFindings: nodes, nodeTotal, onlineTotal, nextCursor } = report
  return (
    [nodeTotal, onlineTotal].every(Number.isSafeInteger) &&
    nodeTotal >= nodes.length &&
    onlineTotal >= report.onlineNodes &&
    nodeTotal - onlineTotal >= nodes.length - report.onlineNodes &&
    (nextCursor === undefined || (typeof nextCursor === 'string' && !!nextCursor.trim())) &&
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
    nodes.filter((n) => n.status === 'online').length === report.onlineNodes
  )
}

type Position = { cursor: string; nodes: number }
type Result = { report?: InspectReport; error?: string; pending?: boolean; history?: Position[] }

function validPage(report: InspectReport, history: Position[], previous?: InspectReport) {
  const position = history.at(-1)
  if (position && previous?.nodeTotal !== report.nodeTotal) return false
  const nodes = (position?.nodes ?? 0) + report.totalNodes
  return report.nextCursor
    ? !!report.totalNodes &&
        !history.some((p) => p.cursor === report.nextCursor) &&
        nodes < report.nodeTotal
    : nodes === report.nodeTotal
}

export function useRegistry(env: string, actor: string, subject?: string) {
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

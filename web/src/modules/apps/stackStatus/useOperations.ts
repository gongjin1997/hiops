import { useLayoutEffect, useRef, useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { msg } from '@/i18n'
import { authKeys } from '@/lib/auth'
import { productionConfirmMeta } from '@/lib/env'
import { isApiError } from '@/lib/request/errors'
import { appsKeys, readStackOps, runStackOpsCommand, triggerStackOpsStatusCheck } from '../api'
import type { Context } from './access'
import { older, project, receipt, type Sequence, type View } from './model'
import L from './messages.json'
import { accepted, identify, stillBound, validName, type Job } from './jobs/model'
import J from './jobs/messages.json'
import { useConfirm } from '@/kit'

const D = msg.apps.stacks.detailPage
type Action = 'command' | 'check' | 'read'
const denied = (e: unknown) => isApiError(e) && [401, 403, 404].includes(e.status)

export function useOperations(access: Context) {
  const { env, id, scope, app, current, execute, environment } = access
  const client = useQueryClient()
  const confirm = useConfirm()
  const prod = productionConfirmMeta(environment, env)
  const key = [...appsKeys.stackOps(env, id), app, scope]
  const latest = useRef<Sequence | undefined>(undefined)
  const query = useQuery({
    queryKey: key,
    retry: false,
    gcTime: 0,
    staleTime: 0,
    refetchOnMount: 'always',
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
    queryFn: async ({ signal }) => {
      const data = await readStackOps(env, id, signal)
      if (signal.aborted) throw new Error(L.denied)
      const view = project(data, access)
      if (!view) throw new Error(L.unavailable)
      if (older(view, latest.current)) throw new Error(L.changed)
      latest.current = view
      return view
    },
  })
  const [job, setJob] = useState<Job>()
  const [commandError, setCommandError] = useState('')
  const [pending, setPending] = useState<Action>()
  const [notice, setNotice] = useState('')
  const [forbidden, setForbidden] = useState(false)
  const [verify, setVerify] = useState(false)
  const intent = useRef<AbortController | undefined>(undefined)
  const mounted = useRef(false)
  useLayoutEffect(() => {
    mounted.current = true
    return () => {
      mounted.current = false
      intent.current?.abort()
    }
  }, [])
  const view = query.data
  const available = () => {
    const cached = client.getQueryState<View>(key)
    return (
      mounted.current &&
      current() &&
      !intent.current &&
      !forbidden &&
      cached?.fetchStatus === 'idle' &&
      !!view &&
      cached.data === view &&
      !cached.error
    )
  }
  const canStart = () => execute && available()
  const lookup = (name: string, jobId: string) => {
    if (!available() || !view || !access.canReadJobs) return
    const target = identify(access, view, name, jobId)
    if (!target) return
    setCommandError('')
    if (job?.name === name && job.jobId === jobId && stillBound(job, access, view)) {
      void client.refetchQueries({
        queryKey: [...appsKeys.stackOps(env, id), 'job', scope, job],
        exact: true,
        type: 'active',
      })
    } else setJob(target)
  }
  const refresh = async () => {
    if (!mounted.current || !current() || intent.current || query.isFetching) return
    const result = await query.refetch()
    if (!mounted.current || !current() || result.error) return
    setVerify(false)
    setForbidden(false)
    setNotice('')
  }
  const perform = async (action: 'command' | 'check', name?: string) => {
    if (
      !canStart() ||
      !view ||
      (action === 'check' && (verify || view.state === 'running' || !view.ready))
    )
      return
    if (name || prod.isProd) {
      const content =
        name && view.commandMode === 'modern'
          ? J.confirmTargets
              .replace('{count}', String(view.commandTargets.length))
              .replace('{hosts}', view.commandTargets.map((t) => t.host).join(J.sep))
          : undefined
      const ok = await confirm({
        title: name ? D.opsCmdConfirm(name) : L.confirm,
        content,
        okText: name ? D.opsRunCmd(name) : D.opsCheckNow,
        ...prod.confirmProps,
      })
      if (!ok || !canStart()) return
    }
    const token = new AbortController()
    intent.current = token
    const active = () =>
      mounted.current && intent.current === token && !token.signal.aborted && current()
    setPending(action)
    setNotice('')
    try {
      if (name) {
        setJob(undefined)
        setCommandError('')
        const body =
          view.commandMode === 'modern'
            ? {
                expectedBinding: view.commandBinding,
                ...(prod.confirmEnvironment ? { confirmEnvironment: prod.confirmEnvironment } : {}),
              }
            : { confirmEnvironment: prod.confirmEnvironment }
        const response = await runStackOpsCommand(env, id, name, body, token.signal)
        if (!active()) return
        const target = accepted(response, access, view, name)
        if (target) setJob(target)
        else setCommandError(J.unconfirmed)
        return
      }
      let result = ''
      try {
        const response = await triggerStackOpsStatusCheck(
          env,
          id,
          {
            expectedBinding: view.binding,
            expectedCheckSequence: view.sequence,
            confirmEnvironment: prod.confirmEnvironment,
          },
          token.signal,
        )
        if (!active()) return
        const stamp = receipt(response, access, view)
        if (stamp) latest.current = stamp
        else result = L.ambiguous
      } catch (cause) {
        if (denied(cause)) throw cause
        result =
          isApiError(cause) && cause.status === 409
            ? L.changed
            : isApiError(cause) && [400, 422].includes(cause.status)
              ? L.rejected
              : L.ambiguous
      }
      if (!active()) return
      // POST 只表明本次请求的受理情况。始终用同一堆栈的 GET 读取最新结果。
      setPending('read')
      setNotice(result || L.updating)
      const fresh = await query.refetch()
      if (!active()) return
      setVerify(!!fresh.error || result === L.ambiguous)
      setNotice(result)
    } catch (cause) {
      if (!active()) return
      if (denied(cause)) {
        setForbidden(true)
        void client.invalidateQueries({ queryKey: authKeys.navigation(env) })
      } else if (name) {
        if (isApiError(cause) && cause.status === 409) {
          setCommandError(J.changed)
          await query.refetch()
        } else {
          setCommandError(
            isApiError(cause) && [400, 422].includes(cause.status) ? J.rejected : J.unconfirmed,
          )
        }
      } else setNotice(L.ambiguous)
    } finally {
      if (intent.current === token) {
        intent.current = undefined
        if (mounted.current) setPending(undefined)
      }
    }
  }
  const problem = forbidden
    ? L.denied
    : query.error
      ? denied(query.error)
        ? L.denied
        : query.error.message === L.unavailable
          ? L.unavailable
          : query.error.message === L.changed
            ? L.changed
            : L.readError
      : undefined
  return {
    view: query.isFetching && !pending ? undefined : view,
    problem,
    pending,
    notice,
    verify,
    refresh,
    job: view && job && stillBound(job, access, view) ? job : undefined,
    commandError,
    lookup,
    check: () => view?.ready && view.hasChecks && perform('check'),
    command: (name: string) =>
      validName(name) &&
      view?.commandReady &&
      view.commands.some((c) => c.name === name && !!c.id && c.approved) &&
      perform('command', name),
  }
}

import { useLayoutEffect, useRef, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { msg } from '@/i18n'
import { isApiError } from '@/lib/request/errors'
import {
  releaseKeys,
  useWorkflowRun,
  workflowRunAction,
  type FlowAction,
  type FlowRunDetail,
} from '../api'
import type { RunAccess } from './access'
import { confirmed, currentChoice, reasonError, validRun, type Choice } from './rules'
import L from './messages.json'

type Result = { type: 'info' | 'warning' | 'error' | 'success'; text: string; uncertain?: boolean }
const unknown: Result = { type: 'warning', text: L.unknown, uncertain: true }
export const denied = (e: unknown) => isApiError(e) && [401, 403, 404].includes(e.status)

export function useRun(access: RunAccess) {
  const { env, id, key, execute, active } = access
  const client = useQueryClient()
  const [choice, choose] = useState<Choice>()
  const [result, setResult] = useState<Result>()
  const [invalid, setInvalid] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const running = useRef<AbortController | null>(null)
  const mounted = useRef(false)
  useLayoutEffect(() => {
    mounted.current = true
    return () => {
      mounted.current = false
      running.current?.abort()
    }
  }, [])
  const query = useWorkflowRun(env, id, key, busy || invalid || !!result?.uncertain)
  const current = () => mounted.current && active()
  const locked = invalid || !execute || busy || !!result?.uncertain
  function close() {
    choose(undefined)
    setError('')
  }

  async function refresh() {
    if (!current() || running.current) return
    const fresh = await query.refetch()
    if (current() && fresh.isSuccess && validRun(fresh.data, id)) {
      close()
      setResult({ type: 'info', text: L.retryRead })
    }
  }

  async function submit(input: FlowAction, decision?: Choice) {
    if (locked || running.current || !current()) return
    const latest = client.getQueryState<FlowRunDetail>([...releaseKeys.workflowRun(env, id), key])
    if (
      !latest ||
      latest.status !== 'success' ||
      latest.fetchStatus !== 'idle' ||
      !validRun(latest.data, id) ||
      ('key' in input &&
        (!decision ||
          input.key !== decision.key ||
          input.action !== decision.action ||
          reasonError(input.reason) ||
          !currentChoice(latest.data, decision)))
    ) {
      close()
      setResult({ type: 'warning', text: L.blocked, uncertain: true })
      return
    }

    const controller = new AbortController()
    running.current = controller
    const live = () => current() && !controller.signal.aborted
    setBusy(true)
    setError('')
    setResult(undefined)
    try {
      let conflict = false
      let accepted = false
      try {
        const response = await workflowRunAction(env, id, input, controller.signal)
        accepted = response?.id === id
      } catch (e) {
        if (!live()) return
        if (denied(e)) {
          close()
          setInvalid(true)
          return
        }
        if (isApiError(e) && e.status === 422) {
          if (decision) setError(L.rejectedInput)
          else setResult({ type: 'error', text: L.rejectedInput })
          return
        }
        conflict = isApiError(e) && e.status === 409
      }
      if (!live()) return
      close()
      setResult({ type: 'info', text: L.pending })
      void client.invalidateQueries({ queryKey: releaseKeys.workflows(env), refetchType: 'none' })
      const fresh = await query.refetch()
      if (!live()) return
      if (!fresh.isSuccess || !validRun(fresh.data, id)) return setResult(unknown)
      if (conflict) return setResult({ type: 'warning', text: L.changed })
      // 动作回执只含运行编号。还要核对原步骤的终态、理由和本次新增事件。
      if (!accepted || (decision && !confirmed(fresh.data, decision, input.reason)))
        return setResult(unknown)
      setResult({
        type: 'success',
        text: decision
          ? [decision.action === 'approve' ? L.approved : L.rejected, decision.key].join(' ')
          : msg.release.workflows.detailPage.actionDone,
      })
    } finally {
      if (running.current === controller) running.current = null
      if (live()) setBusy(false)
    }
  }
  return { query, invalid, result, choice, busy, locked, error, choose, close, submit, refresh }
}

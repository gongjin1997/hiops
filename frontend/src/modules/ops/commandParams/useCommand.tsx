import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { useNavigate } from '@/lib/router'

import { msg } from '@/i18n'
import { envHref, productionConfirmMeta, useCurrentEnvironment } from '@/lib/env'
import { enc } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import { verifyAccount, type Choice } from '@/domain/AccountSelect/candidates'
import { JobAccountField } from '@/domain/AccountSelect/JobAccountField'
import { submitJob, type JobIntent, type OpsScript } from '../api'
import type { Declaration } from '@/domain/Scripts/binding'
import { parameters, type Problem } from './model'
import { authorized, failure } from './request'
import type { ScriptScope } from '@/domain/Scripts/registry'
import { Hint, Input, toast, useConfirm, useUnsavedGuard } from '@/kit'

const M = msg.ops.commands
const T = msg.ops.accountChoice

export function useCommand(
  scope: ScriptScope,
  script: OpsScript | undefined,
  rules: Declaration,
  name: string,
  hosts: string[],
  timeout: number,
) {
  const { env } = scope
  const { env: environment } = useCurrentEnvironment()
  const prod = productionConfirmMeta(environment, env)
  const client = useQueryClient()
  const navigate = useNavigate()
  const confirm = useConfirm()
  const [values, setValues] = useState(new Map<string, string>())
  const [problem, setProblem] = useState<Problem>({})
  const [choice, setChoice] = useState<Choice>()
  const [invalid, setInvalid] = useState<string>()
  const [busy, setBusy] = useState(false)
  const [accepted, setAccepted] = useState('')
  const active = useRef<AbortController | null>(null)
  const intent = useRef<JobIntent | null>(null)
  const bound = script?.executeUser?.trim()
  const username = bound || choice?.id
  useEffect(() => {
    if (bound) {
      setChoice(undefined)
      setInvalid(undefined)
    }
  }, [bound])
  const params = parameters(rules.fields, values)
  const blocked = !!(busy || accepted || invalid || problem.reload || rules.error || !params)

  useLayoutEffect(
    () => () => {
      active.current?.abort()
      intent.current = null
    },
    [],
  )
  useUnsavedGuard(
    !accepted && !!(name || script || hosts.length || choice || timeout !== 300),
    () => active.current?.abort(),
  )
  useEffect(() => {
    if (accepted) navigate(envHref(env, 'ops/runs/' + enc(accepted)))
  }, [env, accepted, navigate])

  async function start() {
    if (active.current || blocked || !params || !script || !hosts.length) return
    const controller = new AbortController()
    active.current = controller
    const { signal } = controller
    const current = () => !signal.aborted && authorized(client, scope, script)
    let sent = false
    setBusy(true)
    try {
      if (!current()) return
      if (
        prod.isProd &&
        !(await confirm({
          title: M.prodConfirmTitle(script.scriptName),
          content: M.prodConfirmBody,
          okText: M.submit,
          ...prod.confirmProps,
        }))
      )
        return
      if (!current()) return
      if (!bound && choice) await verifyAccount(env, choice.id, signal)
      if (!current()) return
      sent = true
      setProblem({})
      const id = await submitJob(
        env,
        'commands',
        {
          name: name.trim() || undefined,
          hosts,
          scriptId: script.id,
          params: Object.keys(params).length ? params : undefined,
          scriptName: script.scriptName,
          scriptDigest: script.sha256,
          scriptType: script.type || 'shell',
          executeUser: username,
          timeout,
          confirmEnvironment: prod.confirmEnvironment,
        },
        intent,
        signal,
        current,
      )
      if (!current()) return
      setAccepted(id)
      void toast.success(M.submitted)
    } catch (e) {
      if (!current()) return
      if (!sent) {
        if (isApiError(e) && [403, 404, 422].includes(e.status))
          setInvalid(e.status === 403 ? T.denied : T.invalid)
        else void toast.error(T.failed)
        return
      }
      if (!bound && choice && isApiError(e) && e.fieldErrors.some((f) => f.field === 'executeUser'))
        setInvalid(T.invalid)
      const error = failure(e, Object.keys(params))
      if (error.reload) {
        setValues(new Map())
        intent.current = null
      }
      setProblem(error)
    } finally {
      if (!signal.aborted) {
        active.current = null
        setBusy(false)
      }
    }
  }

  const field = bound ? (
    <div className="flex flex-col gap-1">
      <Input aria-label={M.account} value={bound} readOnly />
      <Hint>{T.bound}</Hint>
    </div>
  ) : (
    <JobAccountField
      env={env}
      value={choice}
      busy={busy}
      invalid={invalid}
      onInvalid={setInvalid}
      onChange={(item) => {
        setChoice(item)
        setInvalid(undefined)
      }}
    />
  )
  return {
    start,
    busy,
    blocked,
    username,
    field,
    values,
    problem,
    change: (key: string, text: string) => {
      setProblem({})
      setValues((old) => new Map(old).set(key, text))
    },
  }
}

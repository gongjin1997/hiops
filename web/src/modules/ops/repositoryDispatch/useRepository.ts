import { useCallback, useLayoutEffect, useRef, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import type { DistributionFile } from '@/api/schema'
import { msg } from '@/i18n'
import { envApi } from '@/lib/env'
import { validRunId } from '@/lib/executions/links'
import { api, newIdempotencyKey } from '@/lib/request/client'
import { ApiError, isApiError } from '@/lib/request/errors'
import type { dispatchOpsFile, KernelRun } from '../api'
import { currentScope } from './repository'
import L from './messages.json'

type Target = Omit<Parameters<typeof dispatchOpsFile>[1], 'content'>
type Errors = Partial<
  Record<'source' | 'form' | 'hosts' | 'path' | 'executeUser' | 'group' | 'mode', string>
>
const fields = {
  hosts: L.hosts,
  path: L.path,
  executeUser: msg.ops.accountChoice.invalid,
  group: L.group,
  mode: L.mode,
}

export function rejection(error: unknown): Errors {
  if (
    !isApiError(error) ||
    !error.status ||
    error.status >= 500 ||
    error.code === 'UNEXPECTED_SUCCESS_STATUS'
  )
    return { form: L.unknown }
  if (error.status === 409)
    return { source: error.code === 'IDEMPOTENCY_CONFLICT' ? L.mismatch : L.changed }
  if ([401, 403, 404, 405].includes(error.status)) return { source: L.denied }
  if (error.code === 'production_confirm_required') return { form: L.confirm }
  const issues: Errors = {}
  for (const { field } of error.fieldErrors) {
    if (field === 'repositoryFileId' || field === 'repositoryFileSha256') issues.source = L.invalid
    else if (Object.hasOwn(fields, field)) {
      const key = field as keyof typeof fields
      issues[key] = fields[key]
    }
  }
  return Object.keys(issues).length ? issues : { form: L.rejected }
}

export function useRepository(env: string, scope?: string) {
  const client = useQueryClient()
  const [file, setFile] = useState<DistributionFile>()
  const [open, setOpen] = useState(false)
  const [issues, setIssues] = useState<Errors>({})
  const active = useRef<AbortController | null>(null)
  const intent = useRef<{ input: string; key: string } | null>(null)
  useLayoutEffect(() => {
    const controller = new AbortController()
    active.current = controller
    return () => {
      controller.abort()
      intent.current = null
    }
  }, [env, scope, file])
  const denied = useCallback(() => {
    if (file) setIssues({ source: L.denied })
  }, [file])
  const choose = (next?: DistributionFile) => {
    if (next && (!scope || currentScope(client, env) !== scope)) return
    setFile(next)
    setIssues({})
    setOpen(false)
  }
  const clear = (key: keyof typeof fields) =>
    setIssues((old) => ({ ...old, [key]: undefined, form: undefined }))

  async function send(target: Target): Promise<KernelRun> {
    const signal = active.current?.signal
    const current = () => signal && !signal.aborted && scope && currentScope(client, env) === scope
    if (!file || issues.source || !current()) throw new Error(L.denied)
    // 白名单组装，内联草稿、仓库文件名和存储地址都不进入请求。
    const { name, hosts, path, executeUser, group, mode, backup, confirmEnvironment } = target
    const body = {
      name,
      hosts,
      path,
      executeUser,
      group,
      mode,
      backup,
      confirmEnvironment,
      repositoryFileId: file.id,
      repositoryFileSha256: file.sha256,
    }
    const input = JSON.stringify(body)
    if (intent.current?.input !== input) intent.current = { input, key: newIdempotencyKey() }
    setIssues({})
    try {
      const run = await api.post<KernelRun>(
        envApi(env, '/ops/file-dispatch/from-repository'),
        body,
        {
          expectedStatus: 202,
          signal,
          idempotencyKey: intent.current.key,
          get skipAuthRedirect() {
            return !current()
          },
        },
      )
      if (
        !current() ||
        run?.envId !== env ||
        run.kind !== 'ops_job' ||
        typeof run.id !== 'string' ||
        !validRunId(run.id)
      )
        throw new Error(L.unknown)
      return {
        id: run.id,
        envId: env,
        kind: run.kind,
        name: name ?? '',
        status: run.status,
        actor: run.actor,
        createdAt: run.createdAt,
      }
    } catch (error) {
      if (!current()) throw new Error(L.denied)
      const safe = rejection(error)
      setIssues(safe)
      if (safe.executeUser)
        throw new ApiError(422, safe.executeUser, 'VALIDATION_FAILED', { field: 'executeUser' })
      throw new Error(safe.source || safe.form || L.rejected)
    }
  }
  return { file, choose, open, setOpen, denied, issues, clear, send }
}

import { useCallback, useRef, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import type { DistributionFile, FileDispatchRequest } from '@/api/schema'
import { envApi } from '@/lib/env'
import { transferFailure, uploadFile, type Progress } from '@/lib/transfer/upload'
import { msg } from '@/i18n'
import { ApiError, isApiError } from '@/lib/request/errors'
import { submitJob, type JobIntent } from '../api'
import { currentScope } from './repository'
import L from './messages.json'

type Target = Omit<
  FileDispatchRequest,
  'uploadId' | 'repositoryFileId' | 'repositoryFileSha256' | 'policy'
>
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

export function rejection(error: unknown, repository = true): Errors {
  if (
    !isApiError(error) ||
    !error.status ||
    error.status >= 500 ||
    error.code === 'UNEXPECTED_SUCCESS_STATUS'
  )
    return { form: L.unknown }
  if (error.code === 'UPLOAD_UNAVAILABLE') return { form: L.retry }
  if (error.status === 409)
    return error.code === 'IDEMPOTENCY_CONFLICT'
      ? { source: L.mismatch }
      : repository
        ? { source: L.changed }
        : { form: L.busy }
  if ([401, 403, 404, 405].includes(error.status)) return { source: L.denied }
  if (error.code === 'production_confirm_required') return { form: L.confirm }
  const issues: Errors = {}
  for (const { field } of error.fieldErrors) {
    if (field === 'uploadId') issues.form = L.retry
    else if (field === 'repositoryFileId' || field === 'repositoryFileSha256')
      issues.source = L.invalid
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
  const intent = useRef<JobIntent | null>(null)
  const pending = useRef<{ file: File; target: string; uploadId: string } | null>(null)
  const active = useRef<AbortController | null>(null)
  const [progress, report] = useState<Progress>()
  const pause = () => active.current?.abort()
  const denied = useCallback(() => {
    if (file) setIssues({ source: L.denied })
  }, [file])
  const choose = (next?: DistributionFile) => {
    if (next && (!scope || currentScope(client, env) !== scope)) return
    pending.current = null
    setFile(next)
    setIssues({})
    setOpen(false)
  }
  const clear = (key?: keyof typeof fields) =>
    setIssues((old) => ({ ...old, ...(key ? { [key]: undefined } : {}), form: undefined }))

  async function upload(signal: AbortSignal, target: Target, local: File, current: () => boolean) {
    const key = JSON.stringify(target)
    // Retain the sealed ID through an uncertain admission. Starting again
    // after a lost 202 would mint a new upload and a different job key.
    if (pending.current?.file === local && pending.current.target === key)
      return pending.current.uploadId
    const op = new AbortController()
    active.current = op
    const cancel = () => op.abort()
    signal.addEventListener('abort', cancel, { once: true })
    try {
      const file = await uploadFile(
        envApi(env, '/ops/file-dispatch'),
        local,
        op.signal,
        (update) => {
          if (!current()) cancel()
          else report(update)
        },
      )
      if (op.signal.aborted || !current()) throw new Error()
      pending.current = { file: local, target: key, uploadId: file.uploadId }
      return file.uploadId
    } catch (error) {
      const message =
        !current() || (isApiError(error) && [401, 403, 404].includes(error.status))
          ? L.denied
          : op.signal.aborted
            ? L.paused
            : transferFailure(error, L.transferFailed)
      if (current()) setIssues({ form: message })
      throw new Error(message)
    } finally {
      signal.removeEventListener('abort', cancel)
      active.current = null
      report(undefined)
    }
  }

  async function send(signal: AbortSignal, target: Target, local: File) {
    const current = () => !signal.aborted && !!scope && currentScope(client, env) === scope
    if (issues.source || !current()) throw new Error(L.denied)
    setIssues({})
    const source = file
      ? { repositoryFileId: file.id, repositoryFileSha256: file.sha256 }
      : { uploadId: await upload(signal, target, local, current) }
    if (!current()) throw new Error(L.denied)
    try {
      return await submitJob(
        env,
        'file-dispatch',
        { ...target, ...source },
        intent,
        signal,
        current,
      )
    } catch (error) {
      if (!current()) throw new Error(L.denied)
      const safe = rejection(error, !!file)
      if (safe.form === L.retry) pending.current = null
      setIssues(safe)
      if (safe.executeUser)
        throw new ApiError(422, safe.executeUser, 'VALIDATION_FAILED', { field: 'executeUser' })
      throw new Error(safe.source || safe.form || L.rejected)
    }
  }
  return { file, choose, open, setOpen, denied, issues, clear, send, progress, pause }
}

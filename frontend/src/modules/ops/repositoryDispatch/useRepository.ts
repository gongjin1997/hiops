import { useCallback, useRef, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import type { DistributionFile, FileDispatchRequest } from '@/api/schema'
import { msg } from '@/i18n'
import { ApiError, isApiError } from '@/lib/request/errors'
import { submitJob, type JobIntent } from '../api'
import { currentScope } from './repository'
import L from './messages.json'

type Target = Omit<
  FileDispatchRequest,
  'content' | 'repositoryFileId' | 'repositoryFileSha256' | 'policy'
>
type Errors = Partial<
  Record<
    'source' | 'form' | 'hosts' | 'path' | 'executeUser' | 'group' | 'mode' | 'content',
    string
  >
>
const fields = {
  content: L.content,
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
  if (error.status === 413) return { content: L.oversize }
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
  const intent = useRef<JobIntent | null>(null)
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

  async function send(signal: AbortSignal, target: Target, content: string) {
    const current = () => !signal.aborted && !!scope && currentScope(client, env) === scope
    if (issues.source || !current()) throw new Error(L.denied)
    const source = file
      ? { repositoryFileId: file.id, repositoryFileSha256: file.sha256 }
      : { content }
    setIssues({})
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
      setIssues(safe)
      if (safe.executeUser)
        throw new ApiError(422, safe.executeUser, 'VALIDATION_FAILED', { field: 'executeUser' })
      throw new Error(safe.source || safe.form || L.rejected)
    }
  }
  return { file, choose, open, setOpen, denied, issues, clear, send }
}

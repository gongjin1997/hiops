import { useEffect, useMemo, useState } from 'react'
import { envApi } from '@/lib/env'
import { api } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import type { DeployTemplate } from '../api'
import { readPreview, type Label, type Mode, type Preview, type PreviewRequest } from './model'
import M from './messages.json'

type Failure = { message: string; fields: string[] }
type Reply = { attempt: number; request: PreviewRequest; preview?: Preview; failure?: Failure }

function failure(err: unknown): Failure {
  if (!isApiError(err)) return { message: M.invalid, fields: [] }
  if (err.status === 409) return { message: M.changed, fields: [] }
  if ([401, 403, 404].includes(err.status)) return { message: M.denied, fields: [] }
  if (err.status === 422) return { message: M.blocked, fields: err.fieldErrors.map((f) => f.field) }
  return { message: M.failed, fields: [] }
}

export function useStackSources(
  env: string,
  app: string | undefined,
  template: DeployTemplate | undefined,
  permissions: string[],
  inputs: Record<string, string>,
) {
  const config = permissions.includes('config.item:read')
  const global = permissions.includes('delivery.param:read')
  const [mode, setMode] = useState<Mode>(global ? 'global' : 'template')
  const [labels, setLabels] = useState<Label[]>([])
  const [accepted, setAccepted] = useState(false)
  const [attempt, refresh] = useState(0)
  const [locked, setLocked] = useState<string>()
  const [reply, setReply] = useState<Reply>()
  const enabled = mode !== 'template' && !!template?.parameters.length
  const permitted = mode === 'labels' ? config : global
  const empty = mode === 'labels' && !labels.length
  // 键集不变时不因每个输入字符重新预览，手填值只留在表单中。
  const keys = JSON.stringify(Object.keys(inputs).sort())
  const request = useMemo<PreviewRequest | undefined>(() => {
    if (accepted || !template?.revision || !enabled || !permitted || empty || locked)
      return undefined
    return {
      templateId: template.id,
      templateVersion: template.version,
      templateRevision: template.revision,
      configLabelIds: mode === 'global' ? [] : labels.map((l) => l.id),
      manualKeys: JSON.parse(keys),
    }
  }, [accepted, template, enabled, permitted, empty, locked, mode, labels, keys])

  // 不让预览进入查询缓存。身份、权限、模板、来源或键集变化后旧响应不可见。
  useEffect(() => {
    setReply(undefined)
    if (!request || !template) return
    const controller = new AbortController()
    const { signal } = controller
    api
      .post<unknown>(envApi(env, '/deploy/stacks/parameter-preview'), request, {
        headers: { 'Cache-Control': 'no-store' },
        signal,
        expectedStatus: 200,
      })
      .then((raw) => {
        if (signal.aborted) return
        const preview = readPreview(raw, request, template.parameters, labels, env, app)
        setReply({ attempt, request, preview })
      })
      .catch((err) => {
        if (!signal.aborted) setReply({ attempt, request, failure: failure(err) })
      })
    return () => controller.abort()
  }, [env, app, request, template, labels, attempt])

  const latest =
    request && reply?.request === request && reply.attempt === attempt ? reply : undefined
  const preview = latest?.preview
  const problem = !permitted ? M.denied : locked || latest?.failure?.message
  const loading = !!request && !latest
  const blocked =
    (!!template && locked === M.changed) ||
    (enabled && (!preview || [...preview.items.values()].some((item) => item.issue)))
  const submission =
    request && preview && !blocked
      ? {
          templateRevision: request.templateRevision,
          configLabelIds: request.configLabelIds,
          parameterSourceRevision: preview.revision,
        }
      : undefined

  return {
    mode,
    labels,
    enabled,
    permitted,
    config,
    global,
    loading,
    empty,
    blocked,
    preview,
    submission,
    request,
    error: locked === M.changed ? locked : enabled ? problem : undefined,
    fields: latest?.failure?.fields ?? [],
    complete: () => setAccepted(true),
    changeMode: (next: Mode) => {
      setMode(next)
      setLabels([])
      if (locked !== M.changed) setLocked(undefined)
    },
    changeLabels: (next: Label[]) => {
      if (locked !== M.changed) setLocked(undefined)
      setLabels(next)
    },
    refresh: () => {
      setLocked(undefined)
      refresh((n) => n + 1)
    },
    reject: (error: unknown) => {
      if (enabled && isApiError(error) && [401, 403, 404, 409].includes(error.status))
        setLocked(failure(error).message)
    },
    denyLabels: () => {
      setLabels([])
      setLocked(M.denied)
    },
  }
}

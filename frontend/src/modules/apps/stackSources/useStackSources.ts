import type { StackParameterPreview, StackParameterPreviewRequest } from '@/api/schema'
import { useEffect, useMemo, useState } from 'react'
import { envApi } from '@/lib/env'
import { api } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import type { DeployTemplate } from '../api'
import { readPreview, type Mode, type Preview } from './model'
import M from './messages.json'

type Failure = { message: string; fields: string[] }
type Reply = {
  attempt: number
  request: StackParameterPreviewRequest
  preview?: Preview
  failure?: Failure
}

function failure(err: unknown): Failure {
  if (!isApiError(err)) return { message: M.failed, fields: [] }
  if (err.status === 409) return { message: M.changed, fields: [] }
  if ([401, 403, 404].includes(err.status)) return { message: M.denied, fields: [] }
  if (err.status === 422) return { message: M.blocked, fields: err.fieldErrors.map((f) => f.field) }
  return { message: M.failed, fields: [] }
}

export function useStackSources(
  env: string,
  template: DeployTemplate | undefined,
  permissions: string[],
  inputs: Record<string, string>,
  serviceName: string,
  templateKind?: 'group',
) {
  const config = permissions.includes('config.item:read')
  const [mode, setMode] = useState<Mode>(config ? 'config' : 'template')
  const [labels, setLabels] = useState<string[]>([])
  const [attempt, refresh] = useState(0)
  const [locked, setLocked] = useState<string>()
  const [reply, setReply] = useState<Reply>()
  const [previewService, setPreviewService] = useState(serviceName || undefined)
  const enabled = mode !== 'template' && !!template?.parameters.length
  const empty = mode === 'labels' && !labels.length
  // 键集不变时不因每个输入字符重新预览，手填值只留在表单中。
  const keys = JSON.stringify(Object.keys(inputs).sort())
  const request = useMemo<StackParameterPreviewRequest | undefined>(() => {
    if (!template || !enabled || !config || empty || locked) return undefined
    return {
      templateKind,
      templateId: template.id,
      templateVersion: template.version,
      templateRevision: template.revision,
      serviceName: serviceName || undefined,
      configLabelIds: labels,
      manualKeys: JSON.parse(keys),
    }
  }, [templateKind, template, enabled, config, serviceName, empty, locked, labels, keys])

  // 不让预览进入查询缓存。身份、权限、模板、来源或键集变化后旧响应不可见。
  useEffect(() => {
    setReply(undefined)
    if (!request) return
    if (request.serviceName !== previewService) {
      const timer = window.setTimeout(() => setPreviewService(request.serviceName), 300)
      return () => window.clearTimeout(timer)
    }
    const controller = new AbortController()
    const { signal } = controller
    api
      .post<StackParameterPreview>(envApi(env, '/deploy/stacks/parameter-preview'), request, {
        signal,
      })
      .then((raw) => {
        if (!signal.aborted)
          setReply({ attempt, request, preview: readPreview(raw, request.templateRevision) })
      })
      .catch((err) => {
        if (!signal.aborted) setReply({ attempt, request, failure: failure(err) })
      })
    return () => controller.abort()
  }, [env, request, attempt, previewService])

  const latest =
    request && reply?.request === request && reply.attempt === attempt ? reply : undefined
  const preview = latest?.preview
  const problem = !config ? M.denied : locked || latest?.failure?.message
  const loading = !!request && !latest
  const blocked =
    locked === M.changed ||
    (enabled && (!preview || [...preview.items.values()].some((item) => item.issue)))
  const submission =
    request && preview && !blocked
      ? {
          configLabelIds: request.configLabelIds,
          parameterSourceRevision: preview.revision,
        }
      : undefined

  return {
    mode,
    labels,
    enabled,
    config,
    loading,
    empty,
    blocked,
    preview,
    submission,
    error: locked === M.changed ? locked : enabled ? problem : undefined,
    fields: latest?.failure?.fields ?? [],
    changeMode: (next: Mode) => {
      setMode(next)
      setLabels([])
      if (locked !== M.changed) setLocked(undefined)
    },
    changeLabels: (next: string[]) => {
      if (locked !== M.changed) setLocked(undefined)
      setLabels(next)
    },
    refresh: () => {
      setLocked(undefined)
      refresh((n) => n + 1)
    },
    reject: (error: unknown) => {
      if (
        isApiError(error) &&
        (error.status === 409 || (enabled && [401, 403, 404].includes(error.status)))
      )
        setLocked(failure(error).message)
    },
  }
}

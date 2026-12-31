import type { QueryClient } from '@tanstack/react-query'
import { currentScript, type ScriptScope } from '@/domain/Scripts/registry'
import { isApiError } from '@/lib/request/errors'
import type { OpsScript } from '../api'
import { identity } from '@/domain/Scripts/binding'
import type { Problem } from './model'
import L from './messages.json'

export function authorized(client: QueryClient, scope: ScriptScope, script: OpsScript) {
  const current = currentScript(client, scope, script.id, 'ops.command:execute')
  return !!current && identity(current) === identity(script)
}

// 只采用本地文案和本次声明中的键，不将错误正文或请求参数交给消息、回执和缓存。
export function failure(error: unknown, names: string[]): Problem {
  if (
    !isApiError(error) ||
    !error.status ||
    error.status >= 500 ||
    error.code === 'UNEXPECTED_SUCCESS_STATUS'
  )
    return { message: L.unknown }
  if (error.status === 401 || error.status === 403)
    return { message: L.denied, denied: true, reload: true }
  if (error.status === 404 || error.status === 405) return { message: L.rejected }
  if (error.status === 409)
    return error.code === 'IDEMPOTENCY_CONFLICT'
      ? { message: L.conflict }
      : { message: L.stale, reload: true }
  if (error.code === 'production_confirm_required') return { message: L.confirm }
  const keys = new Set(error.fieldErrors.map((f) => f.field))
  const allowed = [
    'scriptId',
    'scriptDigest',
    'scriptType',
    'scriptName',
    'hosts',
    ...names.map((n) => 'params.' + n),
  ]
  const fields = allowed.filter((field) => keys.has(field))
  if (keys.has('params') || fields.some((field) => field.startsWith('params.')))
    return { message: L.group, fields }
  return { fields, message: fields.length && keys.size === fields.length ? undefined : L.rejected }
}

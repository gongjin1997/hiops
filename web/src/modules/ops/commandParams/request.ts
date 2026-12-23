import type { QueryClient } from '@tanstack/react-query'
import { authKeys, type Me, type Navigation } from '@/lib/auth'
import { envApi, envKeys, type Environment } from '@/lib/env'
import { validRunId } from '@/lib/executions/links'
import { api, newIdempotencyKey } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import { executeOpsCommand, opsKeys, type KernelRun, type OpsScript } from '../api'
import { identity, type Problem } from './model'
import L from './messages.json'

export type Scope = { env: string; app: string; actor: string; subject?: string }
export function authorized(client: QueryClient, scope: Scope, script: OpsScript) {
  const { env, app, actor, subject } = scope
  const nav = client.getQueryState<Navigation>(authKeys.navigation(env))
  const me = client.getQueryState<Me>(authKeys.me)
  const envs = client.getQueryState<Environment[]>(envKeys.list)
  const scripts = client.getQueryState<OpsScript[]>([
    ...opsKeys.scripts(env),
    'registry',
    app,
    actor,
  ])
  const current = scripts?.data?.find((s) => s.id === script.id)
  return (
    !nav?.error &&
    nav?.data?.environmentId === env &&
    nav.data.permissions.includes('ops.command:execute') &&
    nav.data.permissions.includes('ops.record:read') &&
    !me?.error &&
    me?.data?.user?.id === actor &&
    me.data.user.subjectType === subject &&
    !envs?.error &&
    envs?.data?.find((e) => e.id === env)?.appId === app &&
    !scripts?.error &&
    !!current &&
    identity(current) === identity(script)
  )
}

type Body = Parameters<typeof executeOpsCommand>[1]
export type Intent = { input: string; key: string }

export async function submit(
  env: string,
  body: Body,
  scriptId: string,
  params: Record<string, string>,
  intent: { current?: Intent | null },
  signal: AbortSignal,
) {
  const withParams = Object.keys(params).length > 0
  const send = () => {
    if (!withParams) return executeOpsCommand(env, body)
    const request = { ...body, scriptId, params }
    const input = JSON.stringify(request)
    if (intent.current?.input !== input) intent.current = { input, key: newIdempotencyKey() }
    return api.post<KernelRun>(envApi(env, '/ops/commands/with-params'), request, {
      expectedStatus: 202,
      signal,
      idempotencyKey: intent.current.key,
      get skipAuthRedirect() {
        return signal.aborted
      },
    })
  }
  const result = await send()
  if (
    typeof result?.id !== 'string' ||
    !validRunId(result.id) ||
    (withParams && (result.envId !== env || result.kind !== 'ops_job'))
  )
    throw new Error(L.unknown)
  return result.id
}

// 只采用本地文案和本次声明中的键，不将错误正文或请求参数交给消息、回执和缓存。
export function failure(error: unknown, names: string[]): Problem {
  if (
    !isApiError(error) ||
    !error.status ||
    error.status >= 500 ||
    error.code === 'UNEXPECTED_SUCCESS_STATUS'
  )
    return { message: names.length ? L.unknown : L.plainUnknown }
  if (error.status === 401 || error.status === 403)
    return names.length
      ? { message: L.denied, reload: true }
      : { message: L.denied, denied: true, reload: true }
  if (error.status === 404 || error.status === 405)
    return { message: names.length ? L.unsupported : L.rejected }
  if (error.status === 409)
    return error.code === 'IDEMPOTENCY_CONFLICT'
      ? { message: L.conflict }
      : { message: L.stale, reload: true }
  if (error.code === 'production_confirm_required') return { message: L.confirm }
  const keys = new Set(error.fieldErrors.map((f) => f.field))
  if (!names.length && error.status === 422) {
    const fields = ['scriptDigest', 'hosts'].filter((key) => keys.has(key))
    return {
      fields,
      message: fields.length && keys.size === fields.length ? undefined : L.rejected,
    }
  }
  const fields = names.filter((name) => keys.has('params.' + name))
  if (keys.has('params') || fields.length) return { message: L.group, fields }
  return { message: L.rejected }
}

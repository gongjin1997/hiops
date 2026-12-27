import type { QueryClient } from '@tanstack/react-query'
import { authKeys, type Me, type Navigation } from '@/lib/auth'
import { envKeys, type Environment } from '@/lib/env'
import { itemsOf } from '@/lib/request/client'
import { appsKeys, type RegisteredScriptOption } from '../api'
import { isApproved, text } from '../stepInputs'

export type Selection = { env: string; id: string; pinned: unknown }
export type Candidates = { items: RegisteredScriptOption[] }
type Registration = RegisteredScriptOption & {
  appId?: string
  approvedSha256?: string
  appid?: string
  envId?: string
  environmentId?: string
  projectId?: string
}
type Snapshot<T> = { data?: T; error: unknown } | undefined

function language(type: unknown): 'python' | 'shell' | undefined {
  const name = text(type).trim().toLowerCase()
  if (name === 'python' || name === 'python3') return 'python'
  if (name === 'shell' || name === 'sh') return 'shell'
}

function belongs(row: Registration, env: string, appId: string) {
  return (
    [row.appId, row.appid].every((id) => id === undefined || id === appId) &&
    [row.environmentId, row.envId, row.projectId].every((id) => id === undefined || id === env)
  )
}

function approved(row: Registration, digest: string) {
  return (
    typeof row.sha256 === 'string' &&
    typeof row.scriptName === 'string' &&
    isApproved(row) &&
    (row.digestMismatch === undefined || row.digestMismatch === false) &&
    text(row.sha256).toLowerCase() === digest &&
    (row.approvedSha256 === undefined || text(row.approvedSha256).toLowerCase() === digest)
  )
}

// 缓存中的列表只用于核对候选身份和摘要。预览正文只取本次详情。
export function target(
  { env, id, pinned }: Selection,
  nav: Snapshot<Navigation>,
  envs: Snapshot<Environment[]>,
  me: Snapshot<Me>,
  scripts: Snapshot<Candidates>,
) {
  if (nav?.error || envs?.error || me?.error || scripts?.error) return
  const user = me?.data?.user
  const permissions = nav?.data?.permissions
  if (
    !user?.id ||
    nav?.data?.environmentId !== env ||
    !Array.isArray(permissions) ||
    !permissions.includes('deploy.template:read') ||
    !permissions.includes('ops.record:read')
  )
    return
  const matches = envs?.data?.filter((e) => e.id === env)
  const appId = matches?.length === 1 ? matches[0].appId : undefined
  if (
    typeof appId !== 'string' ||
    !appId.trim() ||
    typeof id !== 'string' ||
    !id.trim() ||
    id !== id.trim() ||
    id === '.' ||
    id === '..'
  )
    return
  const candidates = itemsOf(scripts?.data).filter((sc) => sc.id === id)
  const row: Registration | undefined = candidates.length === 1 ? candidates[0] : undefined
  if (!row || !belongs(row, env, appId)) return
  const digest = text(row.sha256).toLowerCase()
  const fixed = pinned != null && pinned !== ''
  if (!approved(row, digest) || (fixed && text(pinned).toLowerCase() !== digest)) return
  const type = language(row.type)
  if (row.type && !type) return
  return {
    env,
    appId,
    id,
    digest,
    fixed,
    type,
    name: row.scriptName,
    actor: user.id,
    subject: user.subjectType,
  }
}

export type Target = NonNullable<ReturnType<typeof target>>

export function currentTarget(client: QueryClient, selection: Selection) {
  const { env } = selection
  return target(
    selection,
    client.getQueryState<Navigation>(authKeys.navigation(env)),
    client.getQueryState<Environment[]>(envKeys.list),
    client.getQueryState<Me>(authKeys.me),
    client.getQueryState<Candidates>(appsKeys.scripts(env)),
  )
}

export async function verify(data: unknown, expected: Target) {
  if (!data || typeof data !== 'object') return
  const row = data as Registration & { content?: unknown }
  const type = language(row.type)
  if (
    !type ||
    (expected.type && type !== expected.type) ||
    row.id !== expected.id ||
    row.appId !== expected.appId ||
    !belongs(row, expected.env, expected.appId) ||
    !approved(row, expected.digest) ||
    typeof row.content !== 'string' ||
    !row.content.trim()
  )
    return

  // 与服务端 ScriptContentDigest 一致，按原始 UTF-8 字节核对，保留换行和首尾空白。
  if (!globalThis.crypto?.subtle) return 'unsupported'
  const hash = await crypto.subtle.digest('SHA-256', new TextEncoder().encode(row.content))
  const actual = Array.from(new Uint8Array(hash), (byte) =>
    byte.toString(16).padStart(2, '0'),
  ).join('')
  if (actual === expected.digest) return { language: type, content: row.content }
}

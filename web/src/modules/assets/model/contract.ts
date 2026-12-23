import type { CMDBModelRequest, CMDBModelResult } from '@/api/schema'
import type { Me, Navigation } from '@/lib/auth'
import { envApi } from '@/lib/env'
import { calendarDay } from '@/lib/format/calendar'
import { api, enc } from '@/lib/request/client'
import type { AssetModel, AssetModelInput } from '../api'
import L from './messages.json'

export const fields = ['name', 'code', 'groupName', 'description'] as const
export type Field = (typeof fields)[number]
export type Operation = { kind: 'create' } | { kind: 'edit' | 'delete'; row: AssetModel }

type ModelRecord = AssetModel & {
  uniqueId?: unknown
  modelName?: unknown
  appid?: unknown
  appId?: unknown
  scope?: unknown
  envId?: unknown
  environmentId?: unknown
  projectId?: unknown
}

export function access(env: string, nav?: Navigation) {
  const read =
    !!nav &&
    (nav.environmentId === undefined || nav.environmentId === env) &&
    Array.isArray(nav.permissions) &&
    nav.permissions.includes('cmdb.asset:read')
  return { read, write: read && nav.permissions.includes('cmdb.model:write') }
}

// Match Go strings.TrimSpace without changing meaningful interior whitespace.
const trim = (value: string) => value.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, '')
const text = (value: unknown) => (typeof value === 'string' ? value : '')

export function subjectKey(me?: Me) {
  const user = me?.user
  if (typeof user?.id !== 'string' || !trim(user.id)) return
  return JSON.stringify([user.subjectType, user.id])
}

export function validId(id: unknown): id is string {
  return (
    typeof id === 'string' &&
    !!id &&
    trim(id) === id &&
    !id.includes('\0') &&
    id !== '.' &&
    id !== '..'
  )
}

export function normalize(row: ModelRecord): AssetModel | undefined {
  if (
    !row ||
    !validId(row.id) ||
    [row.code, row.name, row.groupName, row.description].some(
      (value) => value != null && typeof value !== 'string',
    )
  )
    return
  const code = text(row.code) || text(row.uniqueId)
  const name = text(row.name) || text(row.modelName) || code
  if (!code || !name) return
  return {
    ...row,
    code,
    name,
    groupName: text(row.groupName),
    description: text(row.description),
    updatedAt: text(row.updatedAt),
  }
}

export function writable(row: ModelRecord, env: string, appId?: string) {
  const local = (value: unknown, expected?: string) =>
    value == null ||
    value === '' ||
    (typeof value === 'string' && value !== 'cmdb_system' && !!expected && value === expected)
  return (
    row.scope !== 0 &&
    row.scope !== '0' &&
    local(row.appid, appId) &&
    local(row.appId, appId) &&
    [row.envId, row.environmentId, row.projectId].every((value) => local(value, env)) &&
    !!trim(row.code) &&
    !row.code.includes('\0')
  )
}

export function initial(row?: AssetModel): AssetModelInput {
  return {
    code: row?.code ?? '',
    name: row?.name ?? '',
    groupName: row?.groupName ?? '',
    description: row?.description ?? '',
  }
}

// Nullable generated fields are narrowed explicitly, never spread metadata into the request.
export function payload(value: CMDBModelRequest): AssetModelInput {
  return {
    name: trim(value.name),
    code: trim(value.code),
    groupName: trim(text(value.groupName)),
    description: trim(text(value.description)),
  }
}

export function fieldError(field: Field, raw?: string) {
  if (raw?.includes('\0')) return L.labels[field] + L.zero
  if ((field === 'name' || field === 'code') && !trim(raw ?? ''))
    return L.labels[field] + L.required
}

export function unchanged(original: AssetModel, current?: AssetModel) {
  return (
    !!current &&
    current.id === original.id &&
    current.updatedAt === original.updatedAt &&
    fields.every((field) => current[field] === original[field])
  )
}

// RFC3339 带时区，单独核日历，避免 Date.parse 将不存在的日期进位。
const timestamp =
  /^(\d{4}-\d{2}-\d{2})[Tt](?:[01]\d|2[0-3]):[0-5]\d:[0-5]\d(?:\.\d+)?(?:[Zz]|[+-](?:[01]\d|2[0-3]):[0-5]\d)$/

function validTimestamp(value: unknown) {
  const parts = typeof value === 'string' && timestamp.exec(value)
  return !!parts && !!calendarDay(parts[1])
}

export function writeModel(env: string, op: Operation, body: AssetModelInput) {
  const base = envApi(env, '/cmdb/models')
  // 由仍属于当前会话的模型弹窗处理 401，避免旧写入触发全局跳转。
  const options = { skipAuthRedirect: true, expectedStatus: op.kind === 'create' ? 201 : 200 }
  if (op.kind === 'create') return api.post<unknown>(base, body, options)
  const path = base + '/' + enc(op.row.id)
  return op.kind === 'delete'
    ? api.delete<unknown>(path, options)
    : api.put<unknown>(path, body, options)
}

export function confirmed(reply: unknown, op: Operation, body: AssetModelInput, appId: string) {
  if (!reply || typeof reply !== 'object' || !('id' in reply) || !validId(reply.id)) return false
  if (op.kind !== 'create' && reply.id !== op.row.id) return false
  if (op.kind === 'delete') return 'deleted' in reply && reply.deleted === true
  const result = reply as Partial<CMDBModelResult>
  return (
    result.uniqueId === body.code &&
    fields.every((key) => result[key] === body[key]) &&
    result.appid === appId &&
    typeof result.updatedBy === 'string' &&
    /[^\p{White_Space}\uFEFF]/u.test(result.updatedBy) &&
    validTimestamp(result.updatedAt)
  )
}

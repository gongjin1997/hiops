import { isApiError } from '@/lib/request/errors'
import type { DictItem, DictSpace } from '../api'
import L from './messages.json'

type Scoped = { projectId?: string; environmentId?: string; envId?: string }
export const belongs = (env: string, value: Scoped) =>
  !!value &&
  [value.environmentId, value.projectId, value.envId].every((id) => id === undefined || id === env)

const protectedType = (type?: string) =>
  ['pwd', 'password', 'encrypted', 'secret'].includes(type?.trim().toLowerCase() ?? '')
const opaque = (v?: string) => !!v && (v.includes('AESGCM:') || v.includes('SM4GCM:'))
const isId = (v: string) => typeof v === 'string' && !!v.trim() && !opaque(v)

// Redact before the query or mutation result is cached, including responses from a mixed-version server.
export function safeItem(row: DictItem & Scoped, env: string, ns: DictSpace): DictItem {
  if (
    !belongs(env, row) ||
    row.namespace !== ns ||
    !isId(row.id) ||
    !isId(row.code) ||
    typeof row.name !== 'string' ||
    [row.name, row.parentId, row.parentCode, row.type].some(opaque)
  )
    throw new Error(L.invalid)
  const { id, dicId, namespace, parentId, parentCode, type, code, name, orderNum } = row
  const head = { id, dicId, namespace, parentId, parentCode, type, code, name, orderNum }
  const { value, description, extValue1, extValue2, extValue3, extValue4, remark } = row
  if (
    row.encrypted ||
    protectedType(row.type) ||
    [value, description, extValue1, extValue2, extValue3, extValue4, remark].some(opaque)
  )
    return { ...head, encrypted: true }
  return { ...head, value, description, extValue1, extValue2, extValue3, extValue4, remark }
}

export const parentKey = (item: DictItem) =>
  item.namespace === 'platform' ? item.parentCode : item.parentId
export const ownKey = (item: DictItem) => (item.namespace === 'platform' ? item.code : item.id)

export function hierarchy(rows: DictItem[]) {
  const byKey = new Map<string, DictItem>()
  const groups = new Map<string, DictItem[]>()
  for (const item of rows) {
    byKey.set(ownKey(item), item)
    const key = parentKey(item)
    if (key === ownKey(item) && key !== '0') continue
    const children = groups.get(key) ?? []
    children.push(item)
    groups.set(key, children)
  }
  const roots = (groups.get('0') ?? []).sort((a, b) => a.code.localeCompare(b.code))
  const parent = (row: DictItem) => (parentKey(row) === '0' ? undefined : byKey.get(parentKey(row)))
  const children = (row: DictItem) => (ownKey(row) === '0' ? [] : (groups.get(ownKey(row)) ?? []))
  const branch = (item?: DictItem) => {
    const path = new Set<DictItem>()
    while (item && !path.has(item)) {
      path.add(item)
      item = parent(item)
    }
    return Array.from(path)
  }
  return { roots, parent, children, branch }
}

export type Imported = { row: number; id: string; code: string }
export type Receipt = Scoped & { namespace: DictSpace; imported: number; items: Imported[] }
export function receipt(result: Receipt, env: string, ns: DictSpace) {
  if (
    !belongs(env, result) ||
    result.namespace !== ns ||
    !Array.isArray(result.items) ||
    result.imported !== result.items.length ||
    !result.imported ||
    result.imported > 5000 ||
    result.items.some(
      (r) => !r || !Number.isSafeInteger(r.row) || r.row < 2 || !isId(r.id) || !isId(r.code),
    ) ||
    (['id', 'code', 'row'] as const).some(
      (k) => new Set(result.items.map((r) => r[k])).size !== result.imported,
    )
  )
    throw new Error(L.failed)
  return result.items.map(({ row, id, code }) => ({ row, id, code }))
}
export function confirmRows(expected: Imported[], items: DictItem[]) {
  const found = new Map(items.map((row) => [row.id, row]))
  if (!expected.every((r) => found.get(r.id)?.code === r.code)) throw new Error(L.readback)
}

export const denied = (err: unknown) =>
  (isApiError(err) && [401, 403, 404].includes(err.status)) ||
  (err instanceof Error && err.message === L.denied)
export function rejection(err: unknown): string[] {
  if (!isApiError(err) || err.status !== 422) return []
  const errors = err.fieldErrors.map(({ field, message }) => {
    const match = /^rows\[([1-9]\d{0,6})\]\.([a-zA-Z0-9]+)$/.exec(field)
    const label =
      match && Object.hasOwn(L.fields, match[2])
        ? L.fields[match[2] as keyof typeof L.fields]
        : undefined
    const reason = message && !opaque(message) && message.length <= 160 ? message : L.unknown
    if (label && match) return [L.row, match[1], L.line, label, reason].join(' ')
    return field === 'file' ? L.file + ' ' + reason : L.unknown
  })
  return errors.length ? errors : [L.unknown]
}

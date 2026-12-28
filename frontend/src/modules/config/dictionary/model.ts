import type { DictionaryImportItem, DictionaryImportResult } from '@/api/schema'
import { isApiError } from '@/lib/request/errors'
import type { DictItem, DictSpace } from '../api'
import L from './messages.json'

const protectedType = (type?: string) =>
  ['pwd', 'password', 'encrypted', 'secret'].includes(type?.trim().toLowerCase() ?? '')
const opaque = (v?: string) => !!v && (v.includes('AESGCM:') || v.includes('SM4GCM:'))
const isId = (v: string) => typeof v === 'string' && !!v.trim() && !opaque(v)

// 只缓存当前空间可显示的字段。
export function safeItem(row: DictItem, ns: DictSpace): DictItem {
  if (
    !row ||
    row.namespace !== ns ||
    !isId(row.id) ||
    !isId(row.code) ||
    row.code === '0' ||
    !isId(row.parentCode) ||
    typeof row.name !== 'string' ||
    [row.name, row.type].some(opaque)
  )
    throw new Error(L.invalid)
  const { id, namespace, parentCode, type, code, name, orderNum } = row
  const head = { id, namespace, parentCode, type, code, name, orderNum }
  const { value, description, extValue1, extValue2, extValue3, extValue4, remark } = row
  if (
    row.encrypted ||
    protectedType(row.type) ||
    [value, description, extValue1, extValue2, extValue3, extValue4, remark].some(opaque)
  )
    return { ...head, encrypted: true }
  return { ...head, value, description, extValue1, extValue2, extValue3, extValue4, remark }
}

export function hierarchy(rows: DictItem[]) {
  const byKey = new Map<string, DictItem>()
  const groups = new Map<string, DictItem[]>()
  for (const item of rows) {
    byKey.set(item.code, item)
    const key = item.parentCode
    if (key === item.code) continue
    const children = groups.get(key) ?? []
    children.push(item)
    groups.set(key, children)
  }
  const roots = (groups.get('0') ?? []).sort((a, b) => a.code.localeCompare(b.code))
  const parent = (row: DictItem) => byKey.get(row.parentCode)
  const children = (row: DictItem) => groups.get(row.code) ?? []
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

export type Imported = DictionaryImportItem
export function receipt(result: DictionaryImportResult, env: string, ns: DictSpace) {
  if (
    result?.environmentId !== env ||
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

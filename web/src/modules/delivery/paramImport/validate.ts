import type { GlobalParamInput, ServiceParamInput } from '@/api/schema'
import { bodyLimit, FileProblem, isRecord, position, records, type FileFormat } from './file'
import L from './messages.json'

export type ParamKind = 'global' | 'service'
type Param = Required<GlobalParamInput> & Partial<Pick<ServiceParamInput, 'mapping'>>
export type Existing = Pick<Param, 'key' | 'mapping' | 'sensitive' | 'appid'>
export interface Batch {
  items: Param[]
  locations: string[]
}

const globalKey = /^[A-Za-z0-9._-]{1,64}$/
const serviceKey = /^[\u4e00-\u9fa5A-Za-z0-9._-]{1,64}$/
const validText = (v: unknown, limit: number): v is string =>
  typeof v === 'string' && !/[\u0000\uD800-\uDFFF]/u.test(v) && [...v].length <= limit
const trimmed = (v: unknown) => (typeof v === 'string' ? v.trim() : '')

// Service upserts match mapping + key across scopes. Global upserts match appid + key.
const identity = (r: Existing) => JSON.stringify([r.mapping ?? r.appid, r.key])

export function conflicts(batch: Batch, existing: Existing[]) {
  const known = new Map(existing.map((item) => [identity(item), item]))
  const issues: string[] = []
  batch.items.forEach((item, i) => {
    const old = known.get(identity(item))
    if (!old) return
    if (old.sensitive && !item.sensitive)
      issues.push(batch.locations[i] + ' · sensitive · ' + L.downgrade)
    if (old.appid !== item.appid) issues.push(batch.locations[i] + ' · appid · ' + L.move)
  })
  return issues
}

export function parseParameters(
  text: string,
  format: FileFormat,
  env: string,
  kind: ParamKind,
): {
  issues: string[]
  batch?: Batch
} {
  const service = kind === 'service'
  const allowed = [
    'key',
    'value',
    'appid',
    'sensitive',
    'description',
    service ? 'mapping' : 'encrypt',
  ]
  const issues: string[] = []
  const seen = new Map<string, string>()
  const batch: Batch = { items: [], locations: [] }
  let index = 0
  try {
    for (const { number, record } of records(text, format, allowed)) {
      const where = position(format, number)
      const error = (reason: string, field?: string) =>
        issues.push([where, field, reason].filter(Boolean).join(' · '))
      // Even the shortest normalized item needs more than 60 bytes. Bound malformed, very dense files, too.
      if (++index * 60 > bodyLimit) throw new FileProblem(L.bodySize)
      if (!isRecord(record)) {
        error(format === 'csv' ? L.width : L.record)
        continue
      }
      if (Object.keys(record).some((k) => !allowed.includes(k))) error(L.unknown)
      const scope = trimmed(record.appid)
      const appid = /^all$/i.test(scope) ? 'ALL' : scope || env
      if (
        (record.appid !== undefined && typeof record.appid !== 'string') ||
        (appid !== env && appid !== 'ALL') ||
        !validText(appid, 64)
      )
        error(L.scope, 'appid')

      const key = trimmed(record.key)
      const mapping = trimmed(record.mapping)
      if (!(service ? serviceKey : globalKey).test(key))
        error(service ? L.identifier : L.key, 'key')
      if (service && !serviceKey.test(mapping)) error(L.identifier, 'mapping')
      const description = trimmed(record.description)
      if (
        (record.description !== undefined && typeof record.description !== 'string') ||
        !validText(description, 255)
      )
        error(L.description, 'description')
      const flag = record.sensitive === undefined ? record.encrypt : record.sensitive
      if (
        (record.sensitive !== undefined && record.encrypt !== undefined) ||
        (flag !== undefined && typeof flag !== 'boolean')
      )
        error(L.flag, 'sensitive')
      const value = record.value
      // Preserve the value verbatim. The import API owns the reserved storage prefix,
      // including malformed and pre-envelope values. A version tag alone proves nothing.
      if (!validText(value, 8192)) error(L.value, 'value')

      const item: Param = {
        appid,
        key,
        description,
        sensitive: flag === true,
        value: typeof value === 'string' ? value : '',
        ...(service ? { mapping } : {}),
      }
      const id = identity(item)
      const prior = seen.get(id)
      if (prior) error(L.duplicate.replace('{position}', prior), 'key')
      else seen.set(id, where)
      batch.items.push(item)
      batch.locations.push(where)
    }
    if (!index) issues.push(L.empty)
    if (
      !issues.length &&
      new TextEncoder().encode(JSON.stringify({ items: batch.items })).length > bodyLimit
    ) {
      issues.push(L.bodySize)
    }
  } catch (err) {
    issues.push(err instanceof FileProblem ? err.message : L.unreadable)
  }
  return issues.length ? { issues } : { issues, batch }
}

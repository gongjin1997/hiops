import type { DeliveryFileEntry, DeliveryFilesView } from '../api'
import L from './messages.json'

export type Position = { prefix: string; page: number }
export type Directory = Position &
  DeliveryFilesView & { entries: DeliveryFileEntry[]; hasMore: boolean }
export const parentOf = (key: string) => key.slice(0, key.lastIndexOf('/') + 1)
export const fingerprint = (entry: DeliveryFileEntry) =>
  !entry.folder && typeof entry.sha256 === 'string' && /^[0-9a-f]{64}$/.test(entry.sha256)
    ? entry.sha256
    : undefined

export function validKey(key: string) {
  return (
    !!key &&
    !/[\\\p{Cc}\p{Cs}]/u.test(key) &&
    key.split('/').every((part) => part && part !== '.' && part !== '..') &&
    new TextEncoder().encode('/delivery/' + key).length <= 4096
  )
}

type View = DeliveryFilesView & { envId?: string; environmentId?: string }
export function directory(data: View, id: string, prefix: string, page: number): Directory {
  if (
    !data ||
    (data.envId !== undefined && data.envId !== id) ||
    (data.environmentId !== undefined && data.environmentId !== id)
  )
    throw new Error(L.failed)
  if (data.mode === 'external' || data.mode === 'unavailable')
    return {
      mode: data.mode,
      source: typeof data.source === 'string' ? data.source : '',
      canWrite: false,
      entries: [],
      prefix,
      page,
      hasMore: false,
    }
  if (
    data.mode !== 'native' ||
    data.prefix !== prefix ||
    data.page !== page ||
    data.source !== 'delivery' ||
    !Array.isArray(data.entries) ||
    data.entries.length > 100 ||
    typeof data.hasMore !== 'boolean' ||
    (data.hasMore && (!data.entries.length || page >= 1000000)) ||
    (data.maxBytes !== undefined && (!Number.isSafeInteger(data.maxBytes) || data.maxBytes <= 0))
  )
    throw new Error(L.failed)
  const seen = new Set<string>()
  const entries = data.entries.map((item) => {
    if (
      !item ||
      typeof item.key !== 'string' ||
      typeof item.folder !== 'boolean' ||
      seen.has(item.key) ||
      item.folder !== item.key.endsWith('/') ||
      !Number.isSafeInteger(item.size) ||
      item.size < 0
    )
      throw new Error(L.failed)
    const path = item.folder ? item.key.slice(0, -1) : item.key
    if (!validKey(path) || parentOf(path) !== prefix) throw new Error(L.failed)
    seen.add(item.key)
    return {
      key: item.key,
      folder: item.folder,
      size: item.size,
      sha256: fingerprint(item),
      modified: typeof item.modified === 'string' ? item.modified : undefined,
    }
  })
  return {
    mode: data.mode,
    source: data.source,
    canWrite: data.canWrite === true,
    entries,
    prefix,
    page,
    hasMore: data.hasMore,
    maxBytes: data.maxBytes,
  }
}

export function ancestors(prefix: string) {
  const segments = prefix.split('/').filter(Boolean)
  return segments.map((name, i) => ({ name, prefix: segments.slice(0, i + 1).join('/') + '/' }))
}

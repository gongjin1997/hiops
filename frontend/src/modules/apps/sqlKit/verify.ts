import type { VersionFileCandidate } from '@/api/schema'
import type { KitSelection } from '../sections/StepCandidates'
import M from '../stepMessages.json'
import L from './messages.json'

const validSize = (n: unknown): n is number =>
  typeof n === 'number' && Number.isSafeInteger(n) && n >= 0 && n <= 4 * 1024 * 1024

export function blocked(item: VersionFileCandidate) {
  const path = item.relPath
  if (item.disabled) return item.disabledReason || L.unavailable
  if (
    typeof path !== 'string' ||
    !path ||
    path !== item.id ||
    path.trim() !== path ||
    Array.from(path).length > 512 ||
    new TextEncoder().encode(path).length > 1023 ||
    /[\\:?#\p{Cc}]|%(?:00|25|2e|2f|5c)/iu.test(path) ||
    path.split('/').some((p) => !p || p === '.' || p === '..')
  )
    return L.path
  if (!path.toLowerCase().endsWith('.sql')) return L.notSql
  if (typeof item.sha256 !== 'string' || !/^[a-f0-9]{64}$/i.test(item.sha256)) return M.noHash
  if (item.sizeBytes != null && !validSize(item.sizeBytes)) return L.tooLarge
}

export function receipt(data: unknown, choice: KitSelection): KitSelection | undefined {
  if (!data || typeof data !== 'object' || Array.isArray(data) || Object.keys(data).length !== 4)
    return
  const { versionId, relPath, sha256, sizeBytes } = data as Record<string, unknown>
  const { item, version } = choice
  if (
    !version ||
    blocked(item) ||
    versionId !== version ||
    relPath !== item.relPath ||
    sha256 !== item.sha256 ||
    !validSize(sizeBytes) ||
    (item.sizeBytes != null && item.sizeBytes !== sizeBytes)
  )
    return
  return { version, item: { ...item, sizeBytes } }
}

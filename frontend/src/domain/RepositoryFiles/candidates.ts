import { validPlatform } from './platform'
import type { DistributionFile, SoftwareFileCandidates } from '@/api/schema'

export const filePageSize = 20

// 模板和直接分发都只接受可分发文件的元数据，不能将正文或存储位置放入候选缓存。
export function validFile(item: DistributionFile) {
  if (!item) return false
  const { id, name, software, version, sizeBytes, sha256, platform, ...extra } = item
  return (
    !Object.keys(extra).length &&
    validPlatform(platform) &&
    typeof id === 'string' &&
    /^[A-Za-z0-9._-]{1,128}$/.test(id) &&
    id !== '.' &&
    id !== '..' &&
    typeof name === 'string' &&
    !!name.trim() &&
    name !== '.' &&
    name !== '..' &&
    !/[\\/:?#\p{Cc}]/u.test(name) &&
    typeof software === 'string' &&
    typeof version === 'string' &&
    typeof sha256 === 'string' &&
    /^[a-f0-9]{64}$/.test(sha256) &&
    Number.isInteger(sizeBytes) &&
    sizeBytes >= 1
  )
}

export function filePage(page: SoftwareFileCandidates, cursor: string) {
  if (
    !Array.isArray(page?.items) ||
    page.items.length > filePageSize ||
    !page.items.every(validFile) ||
    new Set(page.items.map((item) => item.id)).size !== page.items.length ||
    Object.keys(page).some((k) => k !== 'items' && k !== 'nextCursor') ||
    (page.nextCursor !== undefined &&
      (!page.items.length ||
        typeof page.nextCursor !== 'string' ||
        !page.nextCursor.trim() ||
        page.nextCursor === cursor))
  )
    return
  return page
}

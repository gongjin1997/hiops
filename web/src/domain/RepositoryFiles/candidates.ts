import type { DistributionFile, OpsRepositoryFilePage, SoftwareFileCandidates } from '@/api/schema'

export type RepositoryChoice = Pick<DistributionFile, 'id' | 'sha256'>
export const filePageSize = 20

export function validChoice(item: RepositoryChoice | undefined): item is RepositoryChoice {
  return (
    typeof item?.id === 'string' &&
    /^[A-Za-z0-9._-]{1,128}$/.test(item.id) &&
    item.id !== '.' &&
    item.id !== '..' &&
    typeof item.sha256 === 'string' &&
    /^[a-f0-9]{64}$/.test(item.sha256)
  )
}

export function validFile(item: DistributionFile) {
  return (
    validChoice(item) &&
    typeof item.name === 'string' &&
    !!item.name.trim() &&
    item.name !== '.' &&
    item.name !== '..' &&
    !/[\\/:?#\p{Cc}]/u.test(item.name) &&
    typeof item.software === 'string' &&
    typeof item.version === 'string' &&
    Number.isSafeInteger(item.sizeBytes) &&
    item.sizeBytes >= 1 &&
    item.sizeBytes <= 32 * 1024 * 1024
  )
}

// 模板仅取展示字段。直接分发还要求候选响应严格匹配，两个入口都不缓存正文和存储位置。
export function filePage(
  page: OpsRepositoryFilePage | SoftwareFileCandidates,
  cursor: string,
  source: 'template' | 'dispatch',
) {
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
  const items = []
  for (const { id, name, software, version, sha256, sizeBytes, ...extra } of page.items) {
    if (source === 'dispatch' && Object.keys(extra).length) return
    items.push({ id, name, software, version, sha256, sizeBytes })
  }
  return { items, nextCursor: page.nextCursor }
}

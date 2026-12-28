import { useQuery } from '@tanstack/react-query'
import type { MasterDataItem, MasterDataPage } from '@/api/schema'
import { msg } from '@/i18n'
import { envApi } from '@/lib/env'
import { api } from '@/lib/request/client'

interface TreePage<T> {
  items: T[]
  total: number
  nextCursor?: string
}

// 上下级可能在不同页。总数变了、漏行、重复编号或游标不前进时，不能拿残缺的树编辑。
export async function loadTreePages<T extends { id: string }>(
  changed: string,
  read: (cursor?: string) => Promise<TreePage<T>>,
): Promise<{ items: T[] }> {
  const all = new Map<string, T>()
  const cursors = new Set<string>()
  let cursor: string | undefined
  let expected: number | undefined
  do {
    const page = await read(cursor)
    expected ??= page?.total
    if (!Number.isSafeInteger(expected) || page.total !== expected || !Array.isArray(page.items))
      throw new Error(changed)
    for (const row of page.items) {
      if (typeof row?.id !== 'string' || !row.id || all.has(row.id)) throw new Error(changed)
      all.set(row.id, row)
    }
    cursor = page.nextCursor
    if (
      cursor !== undefined &&
      (typeof cursor !== 'string' ||
        !cursor.trim() ||
        !page.items.length ||
        all.size >= expected ||
        cursors.has(cursor))
    )
      throw new Error(changed)
    if (cursor) cursors.add(cursor)
  } while (cursor)
  if (all.size !== expected) throw new Error(changed)
  return { items: [...all.values()] }
}

export const assetKey = (env: string) => [env, 'assets'] as const
export const masterLevels = ['enterprise', 'region', 'security_domain'] as const

export async function readAllMasterData(env: string, signal?: AbortSignal) {
  const changed = msg.config.masterData.incomplete
  const { items } = await loadTreePages<MasterDataItem>(changed, (cursor) =>
    api.get<MasterDataPage>(envApi(env, '/master-data'), { signal, query: { cursor } }),
  )
  const nodes = new Map(items.map((n) => [n.id, n]))
  const count = new Map<string, number>()
  for (const n of items) {
    const level = masterLevels.indexOf(n.sourceType)
    if (
      level < 0 ||
      typeof n.sourceName !== 'string' ||
      !n.sourceName.trim() ||
      [n.parentId, n.code, n.description].some((v) => typeof v !== 'string')
    )
      throw new Error(changed)
    if (n.parentId) {
      if (!level || nodes.get(n.parentId)?.sourceType !== masterLevels[level - 1])
        throw new Error(changed)
      count.set(n.parentId, (count.get(n.parentId) ?? 0) + 1)
    }
  }
  if (
    items.some(
      (n) =>
        n.childCount !== (count.get(n.id) ?? 0) ||
        !Number.isSafeInteger(n.referenceCount) ||
        n.referenceCount < 0,
    )
  )
    throw new Error(changed)
  return items
}

// 配置中心和资源分组共用完整结果。改名时一起刷新主机详情和列表。
export const useMasterData = (env: string, enabled = true) =>
  useQuery({
    queryKey: [...assetKey(env), 'master-data'],
    queryFn: ({ signal }) => readAllMasterData(env, signal),
    enabled: !!env && enabled,
    retry: false,
  })

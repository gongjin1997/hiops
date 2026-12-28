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

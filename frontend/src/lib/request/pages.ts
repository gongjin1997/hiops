/** 只在所有页均有效时交付完整列表。切换环境、取消和重复游标都不能留下半份候选。 */
export async function readAllPages<T extends { id: string }>(
  read: (query: { limit: number; cursor?: string }) => Promise<{ items: T[]; nextCursor?: string }>,
  current: () => boolean,
  valid: (row: T) => boolean,
  invalid: string,
) {
  const rows = new Map<string, T>()
  const seen = new Set<string>()
  let cursor: string | undefined
  do {
    if (!current()) throw new Error(invalid)
    const page = await read({ limit: 200, cursor })
    if (!current() || !Array.isArray(page?.items) || page.items.length > 200)
      throw new Error(invalid)
    for (const row of page.items) {
      if (typeof row?.id !== 'string' || !row.id.trim() || rows.has(row.id) || !valid(row))
        throw new Error(invalid)
      rows.set(row.id, row)
    }
    cursor = page.nextCursor
    if (cursor !== undefined) {
      if (typeof cursor !== 'string' || !cursor.trim() || !page.items.length || seen.has(cursor))
        throw new Error(invalid)
      seen.add(cursor)
    }
  } while (cursor)
  return Array.from(rows.values())
}

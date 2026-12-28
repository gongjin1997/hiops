import type { DeliveryFileEntry, DeliveryFilePage } from '@/api/schema'
import { readDeliveryFiles } from '../api'
import { parentOf, type Position } from './model'
import L from './messages.json'

export type Located = { view: DeliveryFilePage; entry?: DeliveryFileEntry }

// 同名文件可能在不同目录。先查原页，后页删除或前面增删导致行移动时，再从目录第一页核原键。
export async function locate(
  env: string,
  original: Position,
  key: string,
  signal: AbortSignal,
  current: () => boolean,
): Promise<Located> {
  const prefix = parentOf(key)
  const prefer = prefix === original.prefix ? original.page : 1
  async function read(page: number) {
    if (signal.aborted || !current()) throw new Error(L.changed)
    const view = await readDeliveryFiles(env, prefix, page, signal)
    if (signal.aborted || !current() || !view.canWrite) throw new Error(L.changed)
    const entry = view.entries.find((r) => r.key === key && !r.folder)
    return { view, entry }
  }
  const first = await read(prefer)
  if (first.entry || (prefer === 1 && !first.view.hasMore)) return first
  let last = first
  const seen = new Set<string>()
  for (let page = 1; ; ++page) {
    const item = page === prefer ? first : await read(page)
    if (item.entry) return item
    if (page <= prefer && (item.view.entries.length || page === 1)) last = item
    if (!item.view.hasMore) return last
    const head = item.view.entries[0].key
    if (seen.has(head)) throw new Error(L.failed)
    seen.add(head)
  }
}

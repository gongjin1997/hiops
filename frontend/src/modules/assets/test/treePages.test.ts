import { describe, expect, it, vi } from 'vitest'
import { loadTreePages } from '@/lib/query/tree'
import M from '../treeMessages.json'

describe('loadTreePages', () => {
  const items = Array.from({ length: 200 }, (_, i) => ({ id: String(i) }))
  it('collects all pages before building links', async () => {
    const read = vi.fn(async (cursor?: string) =>
      cursor ? { items: [{ id: 'last' }], total: 201 } : { items, total: 201, nextCursor: 'page2' },
    )
    expect((await loadTreePages(M.changed, read)).items).toEqual([...items, { id: 'last' }])
    expect(read.mock.calls).toEqual([[undefined], ['page2']])
  })
  it('keeps exactly 200 when the server reports the last page', async () => {
    expect(await loadTreePages(M.changed, async () => ({ items, total: 200 }))).toEqual({ items })
  })
  it('rejects missing rows, duplicate ids and a looping cursor', async () => {
    await expect(loadTreePages(M.changed, async () => ({ items, total: 201 }))).rejects.toThrow(
      M.changed,
    )
    await expect(
      loadTreePages(M.changed, async () => ({ items: [items[0], items[0]], total: 2 })),
    ).rejects.toThrow(M.changed)
    await expect(
      loadTreePages(M.changed, async (cursor) => ({
        items: [{ id: cursor || 'first' }],
        total: 3,
        nextCursor: 'repeat',
      })),
    ).rejects.toThrow(M.changed)
  })
  it('propagates failed reads instead of keeping a partial list', async () => {
    await expect(
      loadTreePages(M.changed, async (cursor) => {
        if (cursor) throw new Error('cancelled')
        return { items, total: 201, nextCursor: 'second' }
      }),
    ).rejects.toThrow('cancelled')
  })
})

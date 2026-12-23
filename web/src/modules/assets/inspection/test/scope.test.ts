import { expect, it, vi } from 'vitest'
import { runBatches } from '../batches'
import { changePageSelection, channels, filterHosts, selectTargets, type Target } from '../scope'

function hosts(count: number): Target[] {
  return Array.from({ length: count }, (_, i) => ({
    id: 'asset-' + i,
    name: '同名主机',
    address: '192.0.2.' + (i + 1),
    master:
      i % 2 === 0
        ? { key: String(i / 2 + 1), name: '主控 ' + (i / 2 + 1), minion: 'unit-' + i }
        : undefined,
  }))
}

it.each([32, 33, 100, 101, 200, 201])('有权范围 %i 台按原顺序串行，末批不遗漏', async (count) => {
  const targets = hosts(count)
  const sizes: number[] = []
  const result: Target[] = []
  let active = 0
  await runBatches(
    targets,
    () => true,
    async (batch) => {
      expect(++active).toBe(1)
      sizes.push(batch.length)
      await Promise.resolve()
      active--
      return batch
    },
    (_, rows) => {
      result.push(...rows)
    },
  )
  expect(sizes).toHaveLength(Math.ceil(count / 32))
  expect(sizes.every((n) => n > 0 && n <= 32)).toBe(true)
  expect(sizes.at(-1)).toBe(count % 32 || 32)
  expect(result).toEqual(targets)
})

it('同名资产按本人选中的编号，跨页过滤不改目标，第 101 个主控可达', () => {
  const rows = hosts(201)
  expect(channels(rows)).toHaveLength(102)
  expect(selectTargets(rows, 'all', '', new Set())).toHaveLength(201)
  expect(selectTargets(rows, 'channel', 'agent', new Set())).toHaveLength(100)
  expect(selectTargets(rows, 'channel', 'salt:101', new Set())).toEqual([rows[200]])
  const first = changePageSelection(new Set(), rows.slice(0, 20), ['asset-1', 'asset-200'])
  const next = changePageSelection(first, filterHosts(rows, ' UNIT-200 '), ['asset-200'])
  expect([...first]).toEqual(['asset-1'])
  expect(selectTargets(rows, 'selected', '', next)).toEqual([rows[1], rows[200]])
  expect([...changePageSelection(next, [rows[1]], [])]).toEqual(['asset-200'])
  expect(selectTargets(rows, 'selected', '', new Set())).toEqual([])
})

it('第一批未回时撤权，迟回不更新且放弃后续', async () => {
  let finish!: () => void
  const pending = new Promise<void>((resolve) => {
    finish = resolve
  })
  let current = true
  const read = vi.fn(() => pending),
    receive = vi.fn()
  const running = runBatches(hosts(65), () => current, read, receive)
  expect(read).toHaveBeenCalledTimes(1)
  current = false
  finish()
  await running
  expect(read).toHaveBeenCalledTimes(1)
  expect(receive).not.toHaveBeenCalled()
})

it('第二批拒绝不越过继续或重试，保留已交付的第一批', async () => {
  const read = vi.fn().mockResolvedValueOnce(1).mockRejectedValueOnce(new Error('denied'))
  const receive = vi.fn()
  await expect(runBatches(hosts(65), () => true, read, receive)).rejects.toThrow('denied')
  expect(read).toHaveBeenCalledTimes(2)
  expect(receive).toHaveBeenCalledTimes(1)
})

it('每批发起前重新判断，上一批完成后离开就不发下一批', async () => {
  let live = true
  const read = vi.fn(async (targets: Target[]) => targets)
  await runBatches(
    hosts(33),
    () => live,
    read,
    () => {
      live = false
    },
  )
  expect(read).toHaveBeenCalledTimes(1)
})

import { expect, it } from 'vitest'
import type { ReleaseListItem } from '../../api'
import type { Access } from '../../catalog/access'
import { earliestSeq, latestSeq, merge, parseEventBatch, progress } from '../events'
import { readPage } from '../read'

const item = {
  id: 'a',
  projectId: 'e',
  application: 'test',
  nodeCount: 1,
  status: 'failed',
} as ReleaseListItem
const data = { items: [item], next: 'opaque%+==' }
const list = {
  filters: { application: 'test', status: 'failed' },
  q: '',
  before: 'prev',
}
const s = { env: 'e' } as Access
const event = (seq: string) => ({
  seq,
  message: '',
  kind: 'deploy',
  status: 'running',
  progress: 1,
  createdAt: '',
})

it('uses opaque next unchanged', () => expect(readPage(s, data, list)).toEqual(data))
it.each([
  { projectId: 'other' },
  { application: 'other' },
  { status: 'queued' },
  { id: '' },
  { nodeCount: -1 },
  { nodeCount: 1.5 },
])('ignoring a requested constraint fails closed %o', (change) => {
  expect(() => readPage(s, { items: [{ ...item, ...change }], next: '' }, list)).toThrow()
})
it('accepts zero nodes and an empty cursor only in a valid page', () => {
  const end = { items: [{ ...item, nodeCount: 0 }], next: '' }
  expect(readPage(s, end, list)).toEqual(end)
  expect(() => readPage(s, { ...data, next: undefined as unknown as string }, list)).toThrow()
})
it('rejects cycling pages and duplicate ids', () => {
  expect(() => readPage(s, { ...data, next: 'prev' }, list)).toThrow()
  expect(() => readPage(s, { items: [item, item], next: '' }, list)).toThrow()
})
it('merges history and reconnect without losing 64-bit precision', () => {
  const seq = ['2', '11', '9007199254740992', '9007199254740993']
  expect(merge(seq.slice(1).map(event), seq.slice(0, 3).map(event)).map((r) => r.seq)).toEqual(seq)
  expect(
    merge([event('2')], [event('11'), event('9007199254740992')], [event('9007199254740993')]).map(
      (r) => r.seq,
    ),
  ).toEqual(seq)
  expect(latestSeq(seq.map(event))).toBe('9007199254740993')
  expect(latestSeq([])).toBe('0')
  expect(earliestSeq(seq.map(event))).toBe('2')
  expect(earliestSeq([])).toBe('0')
})
it('validates bounded non-stream event batches and rejects cycling or out-of-order cursors', () => {
  const validBatch = { items: [event('1'), event('2')], next: '2', latest: '10', hasMore: true }
  expect(parseEventBatch(validBatch, '0', 'e', 'a')).toEqual({
    items: validBatch.items,
    next: '2',
    hasMore: true,
  })
  expect(
    parseEventBatch({ items: [], next: '2', latest: '2', hasMore: false }, '2', 'e', 'a'),
  ).toEqual({ items: [], next: '2', hasMore: false })
  expect(() =>
    parseEventBatch({ items: [], next: '2', latest: '10', hasMore: true }, '2', 'e', 'a'),
  ).toThrow()
  expect(() =>
    parseEventBatch({ items: [event('2')], next: '2', latest: '10', hasMore: true }, '2', 'e', 'a'),
  ).toThrow()
  expect(() =>
    parseEventBatch(
      { items: [event('3'), event('2')], next: '2', latest: '10', hasMore: true },
      '0',
      'e',
      'a',
    ),
  ).toThrow()
  expect(() =>
    parseEventBatch({ items: [event('3')], next: '4', latest: '10', hasMore: true }, '0', 'e', 'a'),
  ).toThrow()
})
it.each([
  { seq: '0' },
  { seq: '001' },
  { seq: '3' },
  { seq: 2 },
  { projectId: 'other' },
  { releaseId: 'other' },
])('rejects malformed event %o', (change) => {
  expect(() => progress({ ...event('2'), ...change }, '2', 'e', 'a')).toThrow()
})
it('accepts a matching event', () =>
  expect(progress(event('2'), '2', 'e', 'a')).toEqual(event('2')))

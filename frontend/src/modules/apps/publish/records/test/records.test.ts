import { expect, it } from 'vitest'
import type { DeploymentRecord } from '@/api/schema'
import type { Access } from '../../catalog/access'
import { eventBounds, merge, parseEventBatch, progress } from '../events'
import { readPage } from '../../../records'

const item = {
  id: 'a',
  envId: 'e',
  kind: 'release',
  application: 'test',
  nodeCount: 1,
  status: 'failed',
} as DeploymentRecord
const data = { items: [item], nextCursor: 'opaque%+==' }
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
  { envId: 'other' },
  { kind: 'wrong' as DeploymentRecord['kind'] },
  { application: 'other' },
  { status: 'queued' },
  { id: '' },
  { nodeCount: -1 },
  { nodeCount: 1.5 },
])('ignoring a requested constraint fails closed %o', (change) => {
  expect(() => readPage(s, { items: [{ ...item, ...change }] }, list)).toThrow()
})
it('允许没有下一页的记录，拒绝空游标', () => {
  const end = { items: [{ ...item, nodeCount: 0 }] }
  expect(readPage(s, end, list)).toEqual(end)
  expect(() => readPage(s, { ...data, nextCursor: '' }, list)).toThrow()
})
it('同编号发布和模板可以同时出现，申请记录时仍按来源检查', () => {
  const rows = { items: [item, { ...item, kind: 'template' as const, application: undefined }] }
  expect(readPage(s, rows, { ...list, filters: {} })).toEqual(rows)
  expect(() => readPage(s, rows, list)).toThrow()
})
it('rejects cycling pages and duplicate ids', () => {
  expect(() => readPage(s, { ...data, nextCursor: 'prev' }, list)).toThrow()
  expect(() => readPage(s, { items: [item, item] }, list)).toThrow()
})
it('merges history and reconnect without losing 64-bit precision', () => {
  const seq = ['2', '11', '9007199254740992', '9007199254740993']
  expect(merge(seq.slice(1).map(event), seq.slice(0, 3).map(event)).map((r) => r.seq)).toEqual(seq)
  expect(
    merge([event('2')], [event('11'), event('9007199254740992')], [event('9007199254740993')]).map(
      (r) => r.seq,
    ),
  ).toEqual(seq)
  expect(eventBounds([...seq].reverse().map(event))).toEqual({
    first: '2',
    last: '9007199254740993',
    truncated: false,
  })
  expect(eventBounds([])).toEqual({ first: '0', last: '0', truncated: false })
  expect(eventBounds(Array.from({ length: 500 }, (_, i) => event(String(i + 1))))).toEqual({
    first: '1',
    last: '500',
    truncated: true,
  })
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
  { envId: 'other' },
  { environmentId: 'other' },
  { projectId: 'other' },
  { kind: null },
  { releaseId: 'other' },
])('rejects malformed event %o', (change) => {
  expect(() => progress({ ...event('2'), ...change }, '2', 'e', 'a')).toThrow()
})
it('accepts a matching event', () =>
  expect(progress(event('2'), '2', 'e', 'a')).toEqual(event('2')))

it('rejects inconsistent release batch boundaries and unrepresentable cursors', () => {
  const page = { items: [event('2')], next: '2', latest: '3', hasMore: true }
  for (const patch of [
    { latest: undefined },
    { latest: '1' },
    { latest: '2' },
    { hasMore: false },
    { latest: 3 },
    { latest: '9223372036854775808' },
  ]) {
    expect(() => parseEventBatch({ ...page, ...patch }, '0', 'e', 'a')).toThrow()
  }
  const tooMany = Array.from({ length: 101 }, (_, i) => event(String(i + 1)))
  expect(() =>
    parseEventBatch({ items: tooMany, next: '101', latest: '101', hasMore: false }, '0', 'e', 'a'),
  ).toThrow()
  expect(() => progress(event('9223372036854775808'), '9223372036854775808', 'e', 'a')).toThrow()
  expect(progress(event('9223372036854775807'), '9223372036854775807', 'e', 'a').seq).toBe(
    '9223372036854775807',
  )
})

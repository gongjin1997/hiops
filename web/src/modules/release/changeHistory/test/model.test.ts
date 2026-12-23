import { expect, it } from 'vitest'
import type {
  ChangeDetail,
  ChangePlan,
  ReleaseEvent,
  ReleaseNodeTask,
  ReleaseRecord,
} from '../../api'
import {
  BatchVerifyError,
  batchProgress,
  decisions,
  matches,
  plannedBatches,
  readArchive,
  readPlans,
  results,
  title,
  values,
} from '../model'

const plan = {
  id: 'p-a',
  state: 'accepted',
  nextBatch: 2,
  spec: {
    application: 'orders',
    environment: 'production',
    name: 'same',
    batches: [['a'], ['b', 'c'], ['d']],
    artifactId: 'pkg',
    configVersionId: 'cfg',
  },
} as ChangePlan
const options = { application: 'orders', environment: 'production', state: 'accepted' }
const decisionsByRevision = ['submit', 'approve', 'start', 'check', 'start', 'check', 'accept'].map(
  (action, i) => ({ action, revision: i + 1, actor: 'viewer', reason: 'r' + i, at: 'same-time' }),
)
const link = { index: 1, releaseId: 'r', state: 'failed' }
const data: ChangeDetail = { plan, batches: [link], history: decisionsByRevision }
const batch = plannedBatches(data, 'env')[1]
const task = (id: string) =>
  ({ id: 't-' + id, nodeId: id, nodeName: 'same', resultUncertain: id === 'b' }) as ReleaseNodeTask
const event = (id: string) =>
  ({ taskId: 't-' + id, nodeId: id, kind: 'task.failed' }) as ReleaseEvent
const record = {
  ...plan.spec,
  id: 'r',
  projectId: 'env',
  nodes: [task('c'), task('b')],
  events: [event('b'), event('c'), { ...event('c'), taskId: 't-b' }, { ...event('b'), taskId: '' }],
} as unknown as ReleaseRecord

it('matches the three exact fields plus the existing search', () => {
  expect(matches(plan, options, 'SAME')).toBe(true)
  expect(matches(plan, options, 'p-a')).toBe(true)
  expect(matches(plan, options, 'other')).toBe(false)
  expect(values([plan, plan], 'application')).toEqual([{ value: 'orders', label: 'orders' }])
})
it('formats valid batch progress and omits missing or out-of-range counts', () => {
  expect(batchProgress(plan)).toBe('2 / 3')
  expect(batchProgress({ ...plan, nextBatch: 0 })).toBe('0 / 3')
  expect(batchProgress({ ...plan, nextBatch: 3 })).toBe('3 / 3')
  expect(batchProgress({ ...plan, nextBatch: 4 })).toBeUndefined()
  expect(batchProgress({ ...plan, nextBatch: -1 })).toBeUndefined()
  expect(batchProgress({ ...plan, nextBatch: undefined as unknown as number })).toBeUndefined()
  expect(batchProgress({ ...plan, spec: { ...plan.spec, batches: [] } })).toBeUndefined()
  expect(
    batchProgress({ ...plan, spec: { ...plan.spec, batches: undefined as unknown as string[][] } }),
  ).toBeUndefined()
})
it.each([
  { application: 'order' },
  { application: 'ORDERS' },
  { environment: 'prod' },
  { state: 'submitted' },
])('does not approximate %o', (changed) => {
  expect(matches(plan, { ...options, ...changed }, '')).toBe(false)
})
it('does not rely on creation timestamp or display name', () => {
  const another = { ...plan, id: 'p-b' }
  expect(readPlans([plan, another], 'env')).toEqual([plan, another])
  expect(() => readPlans([plan, plan], 'env')).toThrow()
  expect(() => readPlans({ items: [plan], projectId: 'peer' }, 'env')).toThrow()
})
it('retains decision revision order, including gaps', () => {
  const first = readArchive({ ...data, history: [...data.history].reverse() }, 'env', plan.id)
  expect(first.history).toEqual(data.history)
  expect(decisions(first.history, 'approval')).toEqual([data.history[1]])
  expect(decisions(first.history, 'acceptance')).toEqual([data.history[6]])
  expect(decisions([], 'acceptance')).toEqual([])
  expect(decisions([data.history[5]], 'acceptance')).toEqual([])
  expect(title('future')).toBe('future')
})
it('keeps reject evidence and no synthetic approval', () => {
  const row = { ...data.history[1], action: 'reject' }
  expect(decisions([row], 'approval')).toEqual([row])
  expect(decisions([row], 'acceptance')).toEqual([])
})
it('blocks a mismatched change id, environment, or revision collision', () => {
  expect(() => readArchive(data, 'env', 'other')).toThrow()
  expect(() => readArchive({ ...data, projectId: 'other' }, 'env', plan.id)).toThrow()
  expect(() =>
    readArchive({ ...data, history: [data.history[0], data.history[0]] }, 'env', plan.id),
  ).toThrow()
})
it('retains the second batch at index one when other links are absent', () => {
  expect(plannedBatches(data, 'env').map((r) => r.link?.releaseId)).toEqual([
    undefined,
    'r',
    undefined,
  ])
  expect(plannedBatches({ ...data, batches: [] }, 'env').every((r) => !r.link)).toBe(true)
  expect(
    plannedBatches(
      { ...data, batches: [], plan: { ...plan, spec: { ...plan.spec, batches: [] } } },
      'env',
    ),
  ).toEqual([])
})
it('preserves non-contiguous historical batch indices when spec.batches is missing, empty, or too short without fabricating gaps', () => {
  const emptySpec = plannedBatches(
    { ...data, plan: { ...plan, spec: { ...plan.spec, batches: [] } } },
    'env',
  )
  expect(emptySpec).toEqual([
    { index: 1, ids: [], link: undefined, ambiguous: true, issue: 'unplanned' },
  ])

  const missingSpec = plannedBatches(
    {
      ...data,
      plan: { ...plan, spec: { ...plan.spec, batches: undefined as unknown as string[][] } },
      batches: [{ index: 1, releaseId: 'own', state: 'succeeded' }],
    },
    'env',
  )
  expect(missingSpec).toEqual([
    { index: 1, ids: [], link: undefined, ambiguous: true, issue: 'unplanned' },
  ])

  const shortSpec = plannedBatches(
    {
      ...data,
      plan: { ...plan, spec: { ...plan.spec, batches: [['a']] } },
      batches: [
        { index: 0, releaseId: 'r0', state: 'succeeded' },
        { index: 2, releaseId: 'r2', state: 'failed' },
      ],
    },
    'env',
  )
  expect(shortSpec.map((b) => b.index)).toEqual([0, 2])
  expect(shortSpec[0]).toEqual({
    index: 0,
    ids: ['a'],
    link: { index: 0, releaseId: 'r0', state: 'succeeded' },
    ambiguous: false,
  })
  expect(shortSpec[1]).toEqual({
    index: 2,
    ids: [],
    link: undefined,
    ambiguous: true,
    issue: 'unplanned',
  })
})
it('isolates mixed-environment batch links and flags wrong-scope or cross-env duplicates without linking', () => {
  const mixed = plannedBatches(
    {
      ...data,
      plan: { ...plan, spec: { ...plan.spec, batches: [['a'], ['b']] } },
      batches: [
        {
          index: 0,
          releaseId: 'r-foreign',
          state: 'failed',
          projectId: 'other',
        } as unknown as typeof link,
        {
          index: 1,
          releaseId: 'r-local',
          state: 'succeeded',
          projectId: 'env',
        } as unknown as typeof link,
      ],
    },
    'env',
  )
  expect(mixed[0]).toEqual({
    index: 0,
    ids: ['a'],
    link: undefined,
    ambiguous: true,
    issue: 'scope',
  })
  expect(mixed[1]).toEqual({
    index: 1,
    ids: ['b'],
    link: { index: 1, releaseId: 'r-local', state: 'succeeded', projectId: 'env' },
    ambiguous: false,
  })

  // 无计划时忽略异属环境的孤立批号，保留本环境孤立批号并标为无计划
  const mixedOrphan = plannedBatches(
    {
      ...data,
      plan: { ...plan, spec: { ...plan.spec, batches: [] } },
      batches: [
        {
          index: 0,
          releaseId: 'r-foreign',
          state: 'failed',
          projectId: 'other',
        } as unknown as typeof link,
        {
          index: 1,
          releaseId: 'r-local',
          state: 'succeeded',
          projectId: 'env',
        } as unknown as typeof link,
      ],
    },
    'env',
  )
  expect(mixedOrphan).toEqual([
    { index: 1, ids: [], link: undefined, ambiguous: true, issue: 'unplanned' },
  ])

  // 同 releaseId 跨环境冲突时，本环境批也标记重复且不链接
  const crossDup = plannedBatches(
    {
      ...data,
      plan: { ...plan, spec: { ...plan.spec, batches: [['a'], ['b']] } },
      batches: [
        {
          index: 0,
          releaseId: 'r-same',
          state: 'failed',
          projectId: 'other',
        } as unknown as typeof link,
        {
          index: 1,
          releaseId: 'r-same',
          state: 'succeeded',
          projectId: 'env',
        } as unknown as typeof link,
      ],
    },
    'env',
  )
  expect(crossDup[0].issue).toBe('scope')
  expect(crossDup[0].link).toBeUndefined()
  expect(crossDup[1].issue).toBe('duplicate')
  expect(crossDup[1].link).toBeUndefined()
})
it.each([
  { name: 'same index duplicated', links: [link, link], issue: 'duplicate' },
  { name: 'same release across batches', links: [link, { ...link, index: 2 }], issue: 'duplicate' },
  { name: 'invalid releaseId', links: [{ ...link, releaseId: '..' }], issue: 'unknown' },
])('does not follow ambiguous links ($name)', ({ links, issue }) => {
  const out = plannedBatches({ ...data, batches: links }, 'env')[1]
  expect(out.link).toBeUndefined()
  expect(out.ambiguous).toBe(true)
  expect(out.issue).toBe(issue)
})
it('maps original task and node ids irrespective of order', () => {
  const rows = results('env', plan, batch, record)
  expect(rows.map((r) => r.id)).toEqual(['b', 'c'])
  expect(rows[0].events).toEqual([event('b')])
  expect(rows[1].events).toEqual([event('c')])
  expect(rows[0].task?.resultUncertain).toBe(true)
  const partial = results('env', plan, batch, { ...record, nodes: [task('c')] })
  expect(partial[0]).toEqual({ id: 'b', task: undefined, events: [] })
})
it.each([
  { change: { id: 'other' }, issue: 'unknown' },
  { change: { projectId: 'other' }, issue: 'scope' },
  { change: { environment: 'other' }, issue: 'scope' },
  { change: { application: 'other' }, issue: 'scope' },
  { change: { configVersionId: 'other' }, issue: 'scope' },
  { change: { artifactId: 'other' }, issue: 'scope' },
  { change: { nodes: [task('other')] }, issue: 'scope' },
  { change: { nodes: [task('c'), task('c')] }, issue: 'duplicate' },
  { change: { nodes: [task('b'), { ...task('c'), id: 't-b' }] }, issue: 'duplicate' },
  { change: { nodes: [{ ...task('b'), releaseId: 'another' }] }, issue: 'scope' },
])('rejects crossed or abnormal release %#', ({ change, issue }) => {
  let caught: unknown
  try {
    results('env', plan, batch, { ...record, ...change })
  } catch (err) {
    caught = err
  }
  expect(caught).toBeInstanceOf(BatchVerifyError)
  expect((caught as BatchVerifyError).issue).toBe(issue)
})

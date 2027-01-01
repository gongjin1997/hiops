import { afterEach, expect, it, vi } from 'vitest'
import { api } from '@/lib/request/client'
import type { ReleaseNodeTask } from '../../api'
import { nodes } from '../../catalog/data'
import type { Access } from '../../catalog/access'
import {
  classify,
  canShowUpgrade,
  previousOf,
  readInstallation,
  stableNodes,
  toggleSelection,
  type Option,
} from '../installation'
import {
  eventsFor,
  progressGrid,
  progressState,
  taskProgress,
  taskStatus,
  validTasks,
  versionGrid,
} from '../tasks'

const application = 'orders'
const make = (id: string, artifactId: string, previous?: string): Option => ({
  name: 'same',
  address: id,
  id,
  installation: {
    state: 'known',
    application,
    artifactId,
    artifactName: 'same',
    artifactVersion: '2.0',
    releaseId: 'release',
    taskId: 'task-' + id,
    operation: 'deploy',
    ...(previous ? { previousArtifactId: previous, previousArtifactVersion: '1' } : {}),
  },
})
const now = make('n1', 'target', 'prior')
const prior = make('n2', 'prior')
const rollback = make('n3', 'prior', 'target')
const other = make('n4', 'different')
const all = [now, prior, rollback, other]
afterEach(() => vi.restoreAllMocks())

it('DEF-FE-04：单台已升级节点不外推全局上一版本，已确认非目标版本稳定归类且可筛出', () => {
  expect(all.map((row) => classify(row, 'target'))).toEqual(['v1', 'v3', 'v3', 'v3'])
  expect(all.filter((row) => canShowUpgrade(classify(row, 'target'))).map((r) => r.id)).toEqual([
    'n2',
    'n3',
    'n4',
  ])
  expect(classify(prior, 'target')).toBe('v3')
})
it('上一版本按节点分开标：每台只读自己的安装记录，没有记录的不写', () => {
  // n1 自己的记录写着从 prior 升上来；n2 没有上一版本记录，不能借 n1 的记录
  expect(previousOf(now)).toBe('1')
  expect(previousOf(prior)).toBeUndefined()
  expect(previousOf({ ...now, installation: { state: 'unknown', application } })).toBeUndefined()
  expect(previousOf({ ...now, installation: undefined })).toBeUndefined()
})
it.each(['unknown', 'unregistered', 'unavailable'] as const)(
  'does not infer an upgrade from %s',
  (state) => {
    const installation = readInstallation({ state, application }, application)
    expect(canShowUpgrade(classify({ ...now, installation }, 'target'))).toBe(false)
  },
)
it.each([undefined, 'unknown', 'unregistered'] as const)(
  'legacy or unverified data stays distinct %#',
  (state) => {
    const installation = state ? { state, application } : undefined
    expect(classify({ ...other, installation }, 'target')).toBe(
      state === 'unregistered' ? 'idle' : 'unknown',
    )
  },
)
it.each([
  { application: 'other' },
  { artifactId: '' },
  { releaseId: '' },
  { taskId: '' },
  { previousArtifactVersion: undefined },
])('rejects incomplete or crossed installation %#', (change) => {
  expect(() => readInstallation({ ...now.installation!, ...change }, application)).toThrow()
})
it('DEF-FE-04：未选节点升级或增删不误拒已选节点，已选节点自身变化仍严格拦截', () => {
  expect(stableNodes(['n1'], all, [...all].reverse(), 'target')).toBe(true)
  // 未选节点 n1 刚升级到目标版本，或新增其他已升级节点 n5，不得误判已选节点 n2 失效
  const beforeUpgrade = [make('n1', 'prior'), prior, rollback, other]
  expect(stableNodes(['n2'], beforeUpgrade, all, 'target')).toBe(true)
  expect(stableNodes(['n2'], all, [...all, make('n5', 'target', 'different')], 'target')).toBe(true)
  // 已选节点自身现装制品、地址或消失发生变化，必须拦截
  expect(stableNodes(['n1'], all, [make('n1', 'prior')], 'target')).toBe(false)
  expect(
    stableNodes(['n2'], all, [now, make('n2', 'target', 'prior'), rollback, other], 'target'),
  ).toBe(false)
  expect(stableNodes(['n1'], all, [{ ...now, address: 'changed' }], 'target')).toBe(false)
  expect(stableNodes(['n1'], all, [{ ...now, maintenance: true }], 'target')).toBe(false)
  expect(stableNodes(['n1'], all, [{ ...now, name: 'renamed' }], 'target')).toBe(false)
  expect(stableNodes(['n1'], all, [prior], 'target')).toBe(false)
})
it('only requests the selected application, excluding unavailable and disabled', async () => {
  const read = vi.spyOn(api, 'get').mockResolvedValue({
    items: [
      { ...now, projectId: 'env' },
      { ...prior, projectId: 'env', disabledAt: 'now' },
      { ...other, projectId: 'env', installation: { application, state: 'unavailable' } },
    ],
  })
  const session = { env: 'env', current: () => true, create: true } as Access
  const result = await nodes(session, new AbortController().signal, application)
  expect(read).toHaveBeenCalledWith(
    '/environments/env/nodes',
    expect.objectContaining({ query: { application } }),
  )
  expect(result.map((x) => x.id)).toEqual(['n1'])
})
it('bulk selection is atomic at 1000 and 1001', () => {
  const eligible = Array.from({ length: 1000 }, (_, i) => 'n' + i)
  const first = toggleSelection(new Set<string>(), eligible, true)!
  expect(first.size).toBe(1000)
  expect(toggleSelection(first, ['n1', 'n1000'], true)).toBeUndefined()
  expect(first.size).toBe(1000)
  expect(toggleSelection(first, eligible, false)?.size).toBe(0)
})
it.each([19, 20, 21, 100, 101])('view boundary %i', (count) => {
  expect(progressGrid(count)).toBe(count > 20)
  expect(versionGrid(count)).toBe(count >= 20)
})
it.each([
  ['queued', 'wait'],
  ['running', 'run'],
  ['succeeded', 'ok'],
  ['failed', 'err'],
  ['unconfirmed', 'warn'],
  ['cancelled', 'skip'],
  ['other', 'unknown'],
])('keeps backend state %s', (value, expected) => {
  expect(progressState(value)).toBe(expected)
})
it.each(['succeeded', 'failed', 'running'])('待确认回执不按原始 %s 计为成功或失败', (status) => {
  const node = { status, resultUncertain: true } as ReleaseNodeTask
  expect(taskStatus(node)).toBe('unconfirmed')
  expect(progressState(taskStatus(node))).toBe('warn')
  expect(taskStatus({ ...node, resultUncertain: false })).toBe(status)
})

it('同一任务只计一次，优先打开明确失败的任务，失败的全部列出', () => {
  const rows = Array.from(
    { length: 100 },
    (_, i) =>
      ({
        id: 't-' + i,
        status: 'failed',
        resultUncertain: i < 2,
      }) as ReleaseNodeTask,
  )
  const stats = taskProgress(rows)
  expect([...stats.totals]).toEqual([
    ['unconfirmed', 2],
    ['failed', 98],
  ])
  expect(stats.initialNode).toBe('t-2')
  expect(stats.failures).toHaveLength(98)
  expect(stats.failures[0].id).toBe('t-2')
  expect(taskProgress(rows.slice(0, 2)).initialNode).toBe('t-0')
  expect(taskProgress([]).initialNode).toBeUndefined()
})

it('requires the same task and node, not names or array offsets', () => {
  const task = { id: 't', nodeId: 'n', nodeName: 'same' } as ReleaseNodeTask
  const otherTask = { ...task, id: 't2', nodeId: 'n2' }
  expect(validTasks([task, otherTask], 'r', 'env')).toBe(true)
  expect(validTasks([task, { ...otherTask, nodeId: 'n' }], 'r', 'env')).toBe(false)
  expect(validTasks([task, { ...otherTask, id: 't' }], 'r', 'env')).toBe(false)
  const event = {
    seq: '42',
    taskId: 't',
    nodeId: 'n',
    kind: 'deploy',
    status: 'failed',
    progress: 1,
    message: '',
    createdAt: '',
  }
  expect(
    eventsFor(
      [
        { ...event, taskId: 't2' },
        { ...event, nodeId: 'n2' },
        event,
        { ...event, taskId: undefined },
      ],
      task,
    ),
  ).toEqual([event])
})

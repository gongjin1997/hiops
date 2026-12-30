import { expect, it } from 'vitest'
import type { CheckDefinition, Incident } from '../api'
import type { TelemetryReport } from '@/api/schema'
import { checkRequest, initialCheck } from '../checks/definition'
import { episodeDuration, incidentHref } from '../incidentSource'
import { incidentName } from '@/lib/overview/incidentName'
import { hourly, jobBar, jobRate, jobTrend } from '../series'

const event: Incident = {
  id: 3,
  kind: 'service_check',
  name: '示例 A',
  sourceId: 'check/2+3',
  state: 'closed',
  firstSeen: '2026-12-20T16:00:00Z',
  lastSeen: '2026-12-20T16:01:05Z',
  sourceResolvedAt: '2026-12-20T16:02:05Z',
  revision: 4,
}
const route = 'GET /api/v1/environments/{project}/checks'

it('处置时长截至故障实际恢复，检查名称和编号分别编码', () => {
  expect(episodeDuration(event)).toBe('2 分 5 秒')
  expect(incidentHref('lab', event, () => true)).toBe(
    '/console/env/lab/monitor/checks?check=check%2F2%2B3',
  )
  expect(incidentName({ ...event, name: '服务检查连续失败：订单中心' })).toBe('订单中心')
  expect(incidentName({ ...event, kind: 'job', name: '服务检查连续失败：订单中心' })).toBe(
    '服务检查连续失败：订单中心',
  )
  expect(incidentName({ ...event, kind: 'api', sourceId: route })).toBe('查询 · 服务检查')
  expect(incidentName({ ...event, kind: 'api', sourceId: 'POST /api/v1/hidden/unknown' })).toBe(
    '提交 · 平台接口 · hidden/unknown',
  )
})

it.each([
  ['job', 'ops.record:read', 'ops/runs/task-1?source=ops_job'],
  ['workflow', 'flow.workflow:read', 'apps/workflows/runs/task-1'],
  ['release', 'deploy.record:read', 'apps/records/releases/task-1'],
  ['uncertain', 'deploy.record:read', 'apps/records/releases/release-8'],
  ['node', 'node.agent:read', 'assets/nodes/agents/task-1'],
  ['api', 'observe.metric:read', 'monitor/metrics?route=' + encodeURIComponent(route)],
])('%s 仅向有权读关联对象的当前环境提供链接', (kind, grant, target) => {
  const item = {
    ...event,
    kind,
    sourceId: kind === 'api' ? route : 'task-1',
    releaseId: 'release-8',
  }
  expect(incidentHref('lab', item, (p) => p === grant)).toBe('/console/env/lab/' + target)
  expect(incidentHref('lab', item, () => false)).toBeUndefined()
})

it('不确定的任务缺少发布原号时不推断详情地址', () => {
  for (const releaseId of [null, '', '..', 'not/a/release']) {
    expect(
      incidentHref('lab', { ...event, sourceId: 'task', kind: 'uncertain', releaseId }, () => true),
    ).toBeUndefined()
  }
})

it('节点目标按顺序去重，允许清空，切回平台时移除本次选择', () => {
  const values = {
    ...initialCheck(),
    name: 'check',
    executor: 'node' as const,
    targetHosts: [' a ', 'b', 'a'],
  }
  const body = checkRequest(values).body!
  expect(body.config.targetHosts).toEqual(['a', 'b'])
  const original: CheckDefinition = { ...body, id: 'one', envId: 'main', consecutiveFailures: 0 }
  expect(initialCheck(original).targetHosts).toEqual(['a', 'b'])
  expect(
    checkRequest({ ...values, targetHosts: [] }, original).body?.config.targetHosts,
  ).toBeUndefined()
  expect(
    checkRequest({ ...values, executor: 'platform' }, original).body?.config.targetHosts,
  ).toBeUndefined()
  expect(checkRequest({ ...values, targetHosts: [' '] }).body).toBeUndefined()
})

it('逐日仅算作业，空日无比率，全失败为零，缺项和矛盾计数不猜测', () => {
  const first = { day: '2026-12-20', total: 10, done: 6, failed: 3 }
  expect(jobTrend([first])).toBeUndefined()
  expect(jobTrend([{ ...first, jobTotal: 2, jobDone: 2, jobFailed: 1 }])).toBeUndefined()
  expect(jobTrend([{ ...first, jobTotal: 7, jobDone: 7, jobFailed: 0 }])).toBeUndefined()
  expect(jobTrend([{ ...first, jobTotal: 4, jobDone: 0, jobFailed: 4 }])).toBeUndefined()
  expect(jobTrend([{ ...first, jobTotal: 2, jobDone: 0, jobFailed: 0 }])).toBeUndefined()
  const trend = jobTrend([
    { ...first, jobTotal: 3, jobDone: 1, jobFailed: 2 },
    { ...first, day: '2026-12-21', jobTotal: 1, jobDone: 0, jobFailed: 1 },
    { ...first, day: '2026-12-22', jobTotal: 0, jobDone: 0, jobFailed: 0 },
  ])
  expect(trend?.total).toBe(4)
  expect(trend!.days.map(jobRate)).toEqual([33.33, 0, null])
  expect(trend!.days.map(jobBar)).toEqual([
    33.33,
    { value: 0, label: { show: true, position: 'top', formatter: '{c}%' } },
    null,
  ])
})

it('小时按现场时区，区分两类错误和耗时，零在线不同于无样本', () => {
  const hour = '2026-12-20T16:00:00Z'
  const report: TelemetryReport = {
    hours: 6,
    routes: [],
    timeline: [
      {
        hour,
        calls: 11,
        clientErrors: 2,
        serverErrors: 3,
        averageMs: 4,
        maxMs: 50,
      },
    ],
    nodeTimeline: [
      { hour, onlineRate: 0, samples: 2 },
      { hour, onlineRate: 0, samples: 0 },
    ],
  }
  const fall = ['05', '06'].map((h) => ({ ...report.timeline[0], hour: `2026-11-01T${h}:00:00Z` }))
  expect(hourly({ ...report, timeline: fall }, 'traffic', 'America/New_York').x).toEqual([
    '2026-11-01 01:00:00 UTC-04:00',
    '2026-11-01 01:00:00 UTC-05:00',
  ])
  const traffic = hourly(report, 'traffic', 'Asia/Shanghai')
  expect(traffic.x).toEqual(['2026-12-21 00:00:00'])
  expect(traffic.series.map((s) => s.data)).toEqual([[11], [2], [3]])
  // 错误比调用少几个量级，画在下面单独的刻度里
  expect(traffic.series.map((s) => 'lower' in s && !!s.lower)).toEqual([false, true, true])
  expect(hourly(report, 'latency', 'UTC').series.map((s) => s.data)).toEqual([[4], [50]])
  expect(hourly(report, 'online', 'UTC').series.map((s) => s.data)).toEqual([[0], [100]])
  expect(hourly(undefined, 'online', 'UTC').x).toEqual([])
})

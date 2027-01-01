// 交付管理纯辅助函数单元测试。
import { describe, expect, it } from 'vitest'
import { ApiError, applyFormFieldErrors } from '@/lib/request/errors'
import {
  findDownstreamServices,
  projectSteps,
  formatSpecQuantity,
  specParts,
  planItemRemark,
  groupByTier,
  tierLabel,
  verifyPassRate,
  checkSummary,
  planRows,
  tierSteps,
} from '../util'
import type { PlanItem, StepNode } from '@/api/schema'
import { projectStageProgress } from '@/lib/overview/projectStage'

const SAMPLE_TREE: StepNode[] = [
  {
    key: 'site_plan_params',
    label: '部署规划',
    description: '',
    status: 'done',
    gateSatisfied: true,
  },
  {
    key: 'precheck',
    label: '计划与预检',
    description: '',
    status: 'done',
    gateSatisfied: true,
  },
  {
    key: 'execute',
    label: '部署与调测',
    description: '',
    status: 'active',
    gateSatisfied: false,
    children: [
      {
        key: 'deploy_run',
        label: '分层服务部署',
        description: '',
        status: 'done',
        gateSatisfied: true,
      },
      {
        key: 'verify',
        label: '服务调测',
        description: '',
        status: 'active',
        gateSatisfied: false,
      },
    ],
  },
  {
    key: 'accept',
    label: '验收',
    description: '',
    status: 'blocked',
    gateSatisfied: false,
    gateReason: '等待前序完成',
  },
]

describe('delivery/util', () => {
  it('flattens step tree with progress meta and computes leaf neighbors', () => {
    const tree = projectSteps(SAMPLE_TREE, (k) => `/step/${k}`)
    expect(tree.items.map((x) => [x.key, x.level, x.meta])).toEqual([
      ['site_plan_params', 1, undefined],
      ['precheck', 1, undefined],
      ['execute', 1, '1 / 2'],
      ['deploy_run', 2, undefined],
      ['verify', 2, undefined],
      ['accept', 1, undefined],
    ])
    expect(tree.leaves).toEqual(['site_plan_params', 'precheck', 'deploy_run', 'verify', 'accept'])
    expect(tree.destinations.get('verify')?.status).toBe('active')
    expect(tree.destinations.get('execute')?.key).toBe('verify')
    expect(tree.items.find((item) => item.key === 'execute')?.to).toBe('/step/verify')
    expect(tree.neighbors('absent')).toEqual({})
    expect(tree.neighbors('verify')).toEqual({
      prev: 'deploy_run',
      next: 'accept',
    })
    expect(tree.neighbors('site_plan_params')).toEqual({
      prev: undefined,
      next: 'precheck',
    })
  })

  it('各层排在所属步骤下面，不参与上一步和下一步；步骤不能进时各层也不能进', () => {
    const tree = projectSteps(
      SAMPLE_TREE,
      (k, tier) => `/step/${k}${tier ? `?tier=${tier}` : ''}`,
      (key) =>
        key === 'verify' || key === 'accept'
          ? [
              { tier: 'M1', state: 'done', meta: '2 / 2' },
              {
                tier: 'M2',
                state: 'failed',
                meta: '1 / 3',
                alert: { tone: 'error', text: '失败 2' },
              },
            ]
          : [],
    )
    expect(tree.items.slice(4).map((x) => [x.key, x.level, x.state, x.to])).toEqual([
      ['verify', 2, 'running', '/step/verify'],
      ['verify/M1', 3, 'done', '/step/verify?tier=M1'],
      ['verify/M2', 3, 'failed', '/step/verify?tier=M2'],
      ['accept', 1, 'todo', '/step/accept'],
      ['accept/M1', 2, 'todo', '/step/accept?tier=M1'],
      ['accept/M2', 2, 'todo', '/step/accept?tier=M2'],
    ])
    expect(tree.items.at(-1)?.reason).toBe('等待前序完成')
    expect(tree.leaves).not.toContain('verify/M1')
  })

  it('步骤未匹配到阶段时不猜进度', () => {
    for (const stageNumber of [0, 5]) {
      expect(
        projectStageProgress({ stageCount: 4, stageNumber, stageLabel: '', status: 'failed' }),
      ).toBeUndefined()
    }
  })

  it('分层与版本清单一致，省略的层级归入 M3，每层保留原计划顺序', () => {
    const items = [
      { name: 'first' },
      { name: 'db', tier: 'M1' },
      { name: 'core', tier: 'M2' },
      { name: 'second', tier: 'M3' },
    ]
    expect(
      groupByTier(items).map(([tier, rows]) => [tierLabel(tier), rows.map((r) => r.name)]),
    ).toEqual([
      ['M1 基础', ['db']],
      ['M2 核心', ['core']],
      ['M3 外围', ['first', 'second']],
    ])
  })

  const rowsOf = (items: Partial<PlanItem>[]) =>
    planRows({
      id: 'p',
      envId: 'e',
      planItems: items.map(
        (it, i) =>
          ({
            id: `i${i}`,
            projectId: 'p',
            envId: 'e',
            serviceName: `s${i}`,
            targetKey: `n${i}`,
            action: 'install',
            tier: 'M1',
            executionStatus: 'succeeded',
            checkStatus: 'passed',
            ...it,
          }) as PlanItem,
      ),
    })

  it('调测汇总和后端同一套算法：跳过、豁免、未配置各算各的，没见过的状态算待调测', () => {
    expect(
      checkSummary(
        rowsOf([
          {},
          { action: 'remove' },
          { action: 'skip' },
          { action: 'remove', checkStatus: 'skipped' },
          { waived: true, executionStatus: 'skipped', checkStatus: 'skipped' },
          { waived: true, checkStatus: 'waived' },
          { checkStatus: 'waived' },
          { waived: true, checkStatus: 'failed' },
          { checkStatus: 'unconfigured' },
          { checkStatus: 'running' },
          { checkStatus: 'new' },
        ]),
      ),
    ).toEqual({
      checksPassed: 1,
      checksFailed: 1,
      checksPending: 4,
      checksUnconfigured: 1,
      checksSkipped: 3,
      checksWaived: 1,
    })
  })

  it('各层只数要做的项；失败、待处理单独写出来；只有一层或都不用做时不列', () => {
    const tiers = (items: Partial<PlanItem>[], checking = false) =>
      tierSteps(rowsOf(items), checking).map((t) => [t.tier, t.state, t.meta, t.alert?.text])
    expect(
      tiers([
        {},
        { action: 'skip' },
        { tier: 'M2', executionStatus: 'failed' },
        { tier: 'M2', executionStatus: 'failed', waived: true },
        { tier: 'M3', executionStatus: 'unconfirmed' },
        { tier: 'M4', action: 'check', executionStatus: 'skipped' },
      ]),
    ).toEqual([
      ['M1', 'done', '1 / 1', undefined],
      ['M2', 'failed', '1 / 2', '失败 1'],
      ['M3', 'running', '0 / 1', '待处理 1'],
      ['M4', 'available', '无需部署', undefined],
    ])
    expect(
      tiers(
        [
          { checkStatus: 'waived', waived: true },
          { tier: 'M2', checkStatus: 'running' },
          { tier: 'M3', checkStatus: 'unconfigured' },
        ],
        true,
      ),
    ).toEqual([
      ['M1', 'done', '1 / 1', undefined],
      ['M2', 'running', '0 / 1', undefined],
      ['M3', 'available', '无需调测', undefined],
    ])
    expect(tiers([{}, {}])).toEqual([])
    expect(tiers([{ action: 'skip' }, { tier: 'M2', action: 'skip' }])).toEqual([])
  })

  it('parses and formats structured CPU/memory quantities', () => {
    expect(specParts('500m', 'm')).toEqual({ amount: '500', unit: 'm' })
    expect(specParts('2', 'core')).toEqual({ amount: '2', unit: 'core' })
    expect(specParts('4Gi', 'Gi')).toEqual({ amount: '4', unit: 'Gi' })
    expect(formatSpecQuantity(500, 'm')).toBe('500m')
    expect(formatSpecQuantity(2, 'core')).toBe('2')
    expect(formatSpecQuantity(0, 'Gi')).toBe('')
  })

  it('displays backend item remarks and derives verify pass rate from backend summary', () => {
    expect(planItemRemark({ lastError: '缺少参数 DB_PASSWORD', reason: '版本声明无需部署' })).toBe(
      '缺少参数 DB_PASSWORD',
    )
    expect(planItemRemark({ reason: '版本声明无需部署' })).toBe('版本声明无需部署')
    expect(planItemRemark({ waiveReason: '已人工核对' })).toBe('已人工核对')
    expect(planItemRemark({})).toBe('')

    expect(verifyPassRate(undefined)).toBeNull()
    expect(
      verifyPassRate({ checksPassed: 0, checksFailed: 0, checksPending: 0, checksUnconfigured: 3 }),
    ).toBeNull()
    expect(
      verifyPassRate({ checksPassed: 2, checksFailed: 1, checksPending: 1, checksUnconfigured: 5 }),
    ).toBe('50%')
    expect(
      verifyPassRate({ checksPassed: 3, checksFailed: 0, checksPending: 0, checksUnconfigured: 2 }),
    ).toBe('100%')
  })

  it('maps backend 422 details.fields paths (including indexed paths) into form fields', () => {
    const err = new ApiError(422, '校验失败', 'VALIDATION_FAILED', {
      fields: [
        { field: 'name', message: '工程名称不能为空' },
        { field: 'steps[2].timeout', message: '超时时间必须在 1 到 86400 秒之间' },
      ],
    })
    let captured: Array<{ name: (string | number)[]; errors: string[] }> = []
    const res = applyFormFieldErrors((fields) => {
      captured = fields
    }, err)
    expect(res.applied).toBe(2)
    expect(captured).toEqual([
      { name: ['name'], errors: ['工程名称不能为空'] },
      { name: ['steps', 2, 'timeout'], errors: ['超时时间必须在 1 到 86400 秒之间'] },
    ])
  })

  it('倒序依赖、多目标和旧环按计划顺序展示一次，跳过的服务自身不计入', () => {
    let reads = 0
    const chain = Array.from({ length: 240 }, (_, i) => ({
      serviceName: String(240 - i),
      get dependsOn() {
        reads++
        return [String(239 - i)]
      },
    }))
    const all = [
      { serviceName: '0', dependsOn: ['240'] },
      ...chain,
      ...chain,
      { serviceName: 'isolated' },
    ]
    expect(findDownstreamServices(all, '0')).toEqual(chain.map((i) => i.serviceName))
    expect(reads).toBe(480)
  })

  it('finds direct and transitive downstream services when skipping a service (B21)', () => {
    const items = [
      { serviceName: 'svc-a', dependsOn: [] },
      { serviceName: 'svc-b', dependsOn: ['svc-a'] },
      { serviceName: 'svc-b', dependsOn: ['svc-a'] },
      { serviceName: 'svc-c', dependsOn: ['svc-b'] },
      { serviceName: 'svc-d', dependsOn: [] },
    ]
    expect(findDownstreamServices(items, 'svc-a')).toEqual(['svc-b', 'svc-c'])
    expect(findDownstreamServices(items, 'svc-b')).toEqual(['svc-c'])
    expect(findDownstreamServices(items, 'svc-d')).toEqual([])
  })
})

// 交付管理纯辅助函数单元测试。
import { describe, expect, it } from 'vitest'
import { ApiError, applyFormFieldErrors } from '@/lib/request/errors'
import {
  findDownstreamServices,
  projectSteps,
  formatSpecQuantity,
  specParts,
  planItemRemark,
  tierOrder,
  verifyPassRate,
} from '../util'
import type { StepNode } from '@/api/schema'
import { projectStageProgress } from '@/lib/overview/projectStage'

const SAMPLE_TREE: StepNode[] = [
  {
    key: 'scene_confirm',
    label: '场景确认',
    stage: 's1',
    description: '',
    dataSource: '',
    actionHint: '',
    status: 'done',
    gateSatisfied: true,
  },
  {
    key: 'prepare',
    label: '准备',
    stage: 's2',
    description: '',
    dataSource: '',
    actionHint: '',
    status: 'active',
    gateSatisfied: false,
    children: [
      {
        key: 'version_scripts',
        label: '脚本',
        stage: 's2',
        description: '',
        dataSource: '',
        actionHint: '',
        status: 'done',
        gateSatisfied: true,
      },
      {
        key: 'precheck',
        label: '预检',
        stage: 's2',
        description: '',
        dataSource: '',
        actionHint: '',
        status: 'active',
        gateSatisfied: false,
      },
    ],
  },
  {
    key: 'accept',
    label: '验收',
    stage: 's3',
    description: '',
    dataSource: '',
    actionHint: '',
    status: 'blocked',
    gateSatisfied: false,
    gateReason: '等待前序完成',
  },
]

describe('delivery/util', () => {
  it('flattens step tree with progress meta and computes leaf neighbors', () => {
    const tree = projectSteps(SAMPLE_TREE, (k) => `/step/${k}`)
    expect(tree.items.map((x) => [x.key, x.level, x.meta])).toEqual([
      ['scene_confirm', 1, undefined],
      ['prepare', 1, '1 / 2'],
      ['version_scripts', 2, undefined],
      ['precheck', 2, undefined],
      ['accept', 1, undefined],
    ])
    expect(tree.leaves).toEqual(['scene_confirm', 'version_scripts', 'precheck', 'accept'])
    expect(tree.byKey.get('precheck')?.status).toBe('active')
    expect(tree.neighbors('prepare')).toEqual({})
    expect(tree.neighbors('absent')).toEqual({})
    expect(tree.neighbors('precheck')).toEqual({
      prev: 'version_scripts',
      next: 'accept',
    })
    expect(tree.neighbors('scene_confirm')).toEqual({
      prev: undefined,
      next: 'version_scripts',
    })
  })

  it('computes stage progress and sorts tiers M1 < M2 < M3', () => {
    expect(
      projectStageProgress({ stageCount: 3, status: 'verify_failed', currentStep: 'verify' }),
    ).toEqual({
      total: 3,
      done: 1,
      failed: true,
      allOk: false,
    })
    expect(
      projectStageProgress({ stageCount: 4, status: 'stopped', currentStep: 'deploy_run' }),
    ).toEqual({
      total: 4,
      done: 2,
      failed: false,
      allOk: false,
    })
    expect(
      projectStageProgress({ stageCount: 4, status: 'verify_failed', currentStep: 'verify' }),
    ).toEqual({
      total: 4,
      done: 2,
      failed: true,
      allOk: false,
    })
    expect(
      projectStageProgress({ stageCount: 4, status: 'accepted', currentStep: 'accept' }),
    ).toEqual({
      total: 4,
      done: 4,
      failed: false,
      allOk: true,
    })
    expect(
      projectStageProgress({ stageCount: 3, status: 'running', currentStep: 'precheck' }),
    ).toEqual({
      total: 3,
      done: 1,
      failed: false,
      allOk: false,
    })
    expect(['M3', 'M1', 'M2'].sort((a, b) => tierOrder(a) - tierOrder(b))).toEqual([
      'M1',
      'M2',
      'M3',
    ])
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

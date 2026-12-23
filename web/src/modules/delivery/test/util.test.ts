// 交付管理纯辅助函数单元测试。
import { describe, expect, it } from 'vitest'
import { ApiError, applyFormFieldErrors } from '@/lib/request/errors'
import {
  extractRulePlaceholders,
  findDownstreamServices,
  findInvalidRuleVariableField,
  flattenStepTree,
  formatSpecQuantity,
  isPrecheckWaivable,
  leafStepKeys,
  neighborSteps,
  parseArtifactRuleVariables,
  parseSpecQuantity,
  parseVariableNames,
  planItemRemark,
  projectStageProgress,
  serializeArtifactRuleVariables,
  tierOrder,
  unresolvedRuleVariables,
  verifyPassRate,
  type RawStepNode,
} from '../util'

const SAMPLE_TREE: RawStepNode[] = [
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
    const flat = flattenStepTree(SAMPLE_TREE, (k) => `/step/${k}`)
    expect(flat.map((x) => [x.key, x.level, x.meta])).toEqual([
      ['scene_confirm', 1, undefined],
      ['prepare', 1, '1 / 2'],
      ['version_scripts', 2, undefined],
      ['precheck', 2, undefined],
      ['accept', 1, undefined],
    ])
    expect(leafStepKeys(SAMPLE_TREE)).toEqual([
      'scene_confirm',
      'version_scripts',
      'precheck',
      'accept',
    ])
    expect(neighborSteps(SAMPLE_TREE, 'precheck')).toEqual({
      prev: 'version_scripts',
      next: 'accept',
    })
    expect(neighborSteps(SAMPLE_TREE, 'scene_confirm')).toEqual({
      prev: undefined,
      next: 'version_scripts',
    })
  })

  it('computes stage progress and sorts tiers M1 < M2 < M3', () => {
    expect(projectStageProgress(3, 'verify_failed', 'verify')).toEqual({
      total: 3,
      done: 1,
      failed: true,
      allOk: false,
    })
    expect(projectStageProgress(4, 'stopped', 'deploy_run')).toEqual({
      total: 4,
      done: 2,
      failed: false,
      allOk: false,
    })
    expect(projectStageProgress(4, 'verify_failed', 'verify')).toEqual({
      total: 4,
      done: 2,
      failed: true,
      allOk: false,
    })
    expect(projectStageProgress(4, 'accepted', 'accept')).toEqual({
      total: 4,
      done: 4,
      failed: false,
      allOk: true,
    })
    expect(projectStageProgress(3, 'running', 'precheck', SAMPLE_TREE)).toEqual({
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
    expect(parseSpecQuantity('500m', 'm')).toEqual({ amount: 500, unit: 'm' })
    expect(parseSpecQuantity('2', 'core')).toEqual({ amount: 2, unit: 'core' })
    expect(parseSpecQuantity('4Gi', 'Gi')).toEqual({ amount: 4, unit: 'Gi' })
    expect(formatSpecQuantity(500, 'm')).toBe('500m')
    expect(formatSpecQuantity(2, 'core')).toBe('2')
    expect(formatSpecQuantity(0, 'Gi')).toBe('')
  })

  it('extracts rule placeholders and detects unresolved variables', () => {
    expect(
      extractRulePlaceholders('/releases/${product}/{{ version }}/{service_name}/pkg.tar.gz'),
    ).toEqual(['product', 'version', 'service_name'])
    expect(
      unresolvedRuleVariables('/a/${product}/${version}', 'reg/${env}/img', ['product', 'version']),
    ).toEqual(['env'])
    expect(
      unresolvedRuleVariables(
        '{deploy_version}/images/{service_name}/',
        '{repo}/{orga}/{image_name}:{image_version}',
        ['deploy_version', 'service_name', 'repo', 'orga'],
      ),
    ).toEqual(['image_name', 'image_version'])
    expect(
      parseVariableNames([
        { varname: 'deploy_version', mapfield: 'version' },
        'version',
        { name: 'product' },
        { key: 'env' },
        'version',
      ]),
    ).toEqual(['deploy_version', 'version', 'product', 'env'])
  })

  it('parses, serializes, and locates invalid structured artifact rule variables without dropping existing fields', () => {
    const raw = [
      { varname: 'deploy_version', mapfield: 'version', scope: 'version', vendorMeta: { keep: 1 } },
      { varname: 'image_name', mapfield: 'pathname', splitrule: '/ :,1', scope: 'package' },
    ]
    const drafts = parseArtifactRuleVariables(raw)
    expect(drafts).toEqual([
      {
        varname: 'deploy_version',
        mapfield: 'version',
        splitrule: '',
        scope: 'version',
        extra: { vendorMeta: { keep: 1 } },
      },
      { varname: 'image_name', mapfield: 'pathname', splitrule: '/ :,1', scope: 'package' },
    ])
    expect(serializeArtifactRuleVariables(drafts)).toEqual([
      { vendorMeta: { keep: 1 }, varname: 'deploy_version', mapfield: 'version', scope: 'version' },
      { varname: 'image_name', mapfield: 'pathname', splitrule: '/ :,1', scope: 'package' },
    ])
    expect(serializeArtifactRuleVariables([])).toEqual([])
    expect(parseArtifactRuleVariables(null)).toEqual([])

    expect(findInvalidRuleVariableField(drafts)).toBeNull()
    expect(findInvalidRuleVariableField([])).toBeNull()
    expect(
      findInvalidRuleVariableField([
        { varname: 'deploy_version', mapfield: 'version', splitrule: '' },
        { varname: 'bad var!', mapfield: 'path', splitrule: '' },
      ]),
    ).toEqual(['variables', 1, 'varname'])
    expect(
      findInvalidRuleVariableField([
        { varname: 'deploy_version', mapfield: 'version', splitrule: '' },
        { varname: 'service_name', mapfield: 'bad/field', splitrule: '' },
      ]),
    ).toEqual(['variables', 1, 'mapfield'])
    expect(
      findInvalidRuleVariableField([
        { varname: 'deploy_version', mapfield: 'version', splitrule: '中'.repeat(129) },
      ]),
    ).toEqual(['variables', 0, 'splitrule'])
  })

  it('enforces non-waivable precheck rules, displays backend item remarks verbatim, and derives verify pass rate from backend summary', () => {
    expect(isPrecheckWaivable({ category: 'deploy_mode' })).toBe(false)
    expect(isPrecheckWaivable({ category: 'node_online' })).toBe(true)
    expect(isPrecheckWaivable({ category: 'params_valid' })).toBe(false)
    expect(isPrecheckWaivable({ category: 'planning_hosts' })).toBe(false)
    expect(isPrecheckWaivable({ category: 'k8s_cluster' })).toBe(false)
    expect(isPrecheckWaivable({ category: 'port_check', details: { waivable: false } })).toBe(false)
    expect(isPrecheckWaivable({ category: 'port_check', details: { waivable: true } })).toBe(true)
    expect(isPrecheckWaivable({ category: 'connectivity_db' })).toBe(true)
    expect(isPrecheckWaivable({ category: 'certificate_expiry' })).toBe(true)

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

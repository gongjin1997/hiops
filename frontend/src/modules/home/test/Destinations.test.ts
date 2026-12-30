import { projectReadOnly } from '@/lib/overview/projectStage'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { QueryClient } from '@tanstack/react-query'
import { authKeys } from '@/lib/auth'
import { mergeAttention, taskHref } from '../attention'
import { locate, matching, sameCheck, validCheckpoint } from '../destinations'
import type { AttentionItem, OverviewAttention } from '@/api/schema'

afterEach(() => {
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

const env = 'a',
  at = '2026-12-16T00:00:00Z'
const task: AttentionItem = {
  type: 'workflow_checkpoint',
  at,
  serviceName: '',
  stepKey: 'gate',
  runId: 'one',
  title: '检查',
  key: 'workflow_checkpoint:one:gate',
  sourceLabel: '编排运行',
  statusLabel: '待通过',
}
const old: AttentionItem = {
  ...task,
  type: 'precheck_expired',
  precheckId: 'past',
  product: 'lab',
  versionId: 'v',
  title: '上次已过期',
  key: 'precheck_expired:past',
  sourceLabel: '交付工程',
}
const failed = {
  envId: env,
  id: 'fail',
  versionId: 'v2',
  product: 'lab',
  createdAt: at,
  failedCount: 1,
}
const extra = { ...task, key: 'workflow_checkpoint:one:other', stepKey: 'other' }
const page: OverviewAttention = {
  envId: env,
  items: [task, old, extra],
  total: 3,
  nextCursor: '',
  countsByType: {
    manifest_revision: 0,
    manual_removal: 0,
    workflow_checkpoint: 2,
    precheck_expired: 1,
  },
}
const sources = { tasks: [page], prechecks: [failed], incidents: [], executions: [] }
const step = { key: 'gate', kind: 'checkpoint', state: 'waiting' }
const run = { id: 'one', state: 'running', spec: { steps: [step] } }
const check = { id: 'past', versionId: 'v', product: 'lab', expired: true }
const latest = {
  envId: env,
  id: 'past',
  versionId: 'v',
  product: 'lab',
  gateSatisfied: true,
  createdAt: at,
  failedCount: 0,
}
const project = {
  id: 'p',
  envId: env,
  product: 'lab',
  targetVersion: '1.2.3',
  targetVersionId: 'v',
  scenario: 'deploy',
  name: '工程',
  status: 'planned',
  readOnly: false,
}

describe('预检与人工检查点定位', () => {
  it('空服务名按运行号和步骤键定位，同名两步分开，跨页按键去重', () => {
    const result = mergeAttention(env, () => true, {
      ...sources,
      tasks: [{ ...page, nextCursor: 'opaque' }, page],
    })
    expect(result).toMatchObject({ total: 4, expired: 1, checkpoints: 2, prechecks: 1 })
    expect(result.rows).toHaveLength(4)
    expect(taskHref(env, task)).toBe('/console/env/a/apps/workflows/runs/one?step=gate')
    expect(taskHref(env, extra)).toContain('?step=other')
    expect(result.rows.find((row) => row.key === 'precheck:fail')?.source).toContain('v2')
  })
  it('分页前计数独立于本页；失去相关权限时不显条数', () => {
    const first = { ...page, items: [task], nextCursor: '+page=' }
    expect(mergeAttention(env, () => true, { ...sources, tasks: [first] })).toMatchObject({
      total: 4,
      checkpoints: 2,
    })
    const read = mergeAttention(env, (k) => !k.endsWith(':execute'), sources)
    expect(read).toMatchObject({ total: 1, checkpoints: 0, expired: 0 })
    expect(mergeAttention(env, (k) => k !== 'observe.metric:read', sources).total).toBe(0)
    expect(mergeAttention(env, (k) => k !== 'flow.workflow:read', sources).checkpoints).toBe(0)
    expect(mergeAttention(env, (k) => k !== 'delivery.project:read', sources).expired).toBe(0)
  })
  it('过期通过与原失败不重复计数，只有记录号无版本时不跳错工程', () => {
    const result = mergeAttention(env, () => true, {
      ...sources,
      prechecks: [
        { ...failed, id: 'past', versionId: 'v' },
        { ...failed, versionId: '' },
      ],
    })
    expect(result.total).toBe(4)
    expect(result.rows.find((row) => row.key === 'precheck:fail')?.check).toBeUndefined()
  })
  it.each(['..', '.', ''])('拒绝无效运行段 %s', (runId) => {
    expect(
      taskHref(env, { ...task, runId, key: 'workflow_checkpoint:' + runId + ':gate' }),
    ).toBeUndefined()
  })
  it('必须准确匹配步骤声明及当前状态', () => {
    expect(validCheckpoint(task, { run, steps: [step] })).toBe(true)
    expect(validCheckpoint(task, { run: { ...run, id: 'other' }, steps: [step] })).toBe(false)
    expect(validCheckpoint(task, { run: { ...run, state: 'stopped' }, steps: [step] })).toBe(false)
    expect(validCheckpoint(task, { run: { ...run, spec: { steps: [] } }, steps: [step] })).toBe(
      false,
    )
    expect(validCheckpoint(task, { run, steps: [step, step] })).toBe(false)
    expect(validCheckpoint(task, { run, steps: [{ ...step, state: 'succeeded' }] })).toBe(false)
    expect(validCheckpoint(task, { run, steps: [{ ...step, kind: 'deployment' }] })).toBe(false)
  })
  it.each([
    { id: 'fresh' },
    { product: 'other' },
    { versionId: 'v3' },
    { envId: 'second' },
    { gateSatisfied: false },
  ])('重读与原记录不符拒绝跳转 %#', (changed) => {
    expect(sameCheck(env, check, latest)).toBe(true)
    expect(sameCheck(env, check, { ...latest, ...changed })).toBe(false)
  })
  it('匹配工程遵守环境、产品、版本和场景限制，封存仅作说明', () => {
    expect(matching(project, env, check)).toBe(true)
    for (const patch of [
      { envId: 'b' },
      { product: 'y' },
      { targetVersionId: 'z' },
      { scenario: 'rollback' },
      { scenario: 'dialingTest' },
    ]) {
      expect(matching({ ...project, ...patch }, env, check)).toBe(false)
    }
    const rollback = { ...project, scenario: 'rollback', targetVersionId: '' }
    const bound = { ...check, projectId: project.id }
    expect(matching(rollback, env, bound)).toBe(true)
    expect(matching({ ...rollback, targetVersionId: 'v' }, env, bound)).toBe(true)
    expect(matching({ ...rollback, id: 'other' }, env, bound)).toBe(false)
    expect(matching({ ...rollback, targetVersionId: 'new' }, env, bound)).toBe(false)
    expect(projectReadOnly({ ...project, readOnly: true })).toBe(true)
    expect(projectReadOnly({ ...project, status: 'accepted' })).toBe(true)
  })

  it('总览待我处理副标题过滤 32 位 hex/UUID 内部编号但保留真实跳转所需标识（DEF-FE-B2-09）', () => {
    const hexVersion = '0123456789abcdef0123456789abcdef'
    const hexPrecheck = 'fedcba9876543210fedcba9876543210'
    const hexRun = '11112222-3333-4444-5555-666677778888'
    const result = mergeAttention(env, () => true, {
      tasks: [
        {
          envId: env,
          items: [
            {
              ...old,
              precheckId: hexPrecheck,
              versionId: hexVersion,
              key: 'precheck_expired:' + hexPrecheck,
            },
            { ...task, runId: hexRun, key: 'workflow_checkpoint:' + hexRun + ':gate' },
          ],
          total: 2,
          nextCursor: '',
          countsByType: {
            manifest_revision: 0,
            manual_removal: 0,
            workflow_checkpoint: 1,
            precheck_expired: 1,
          },
        },
      ],
      prechecks: [{ ...failed, id: hexPrecheck, versionId: hexVersion }],
      incidents: [],
      executions: [],
    })
    const expRow = result.rows.find((row) => row.key === 'precheck_expired:' + hexPrecheck)
    expect(expRow?.source).toBe('交付工程')
    expect(expRow?.source).not.toContain(hexVersion)
    expect(expRow?.source).not.toContain(hexPrecheck)
    expect(expRow?.check).toMatchObject({ id: hexPrecheck, versionId: hexVersion })

    const cpRow = result.rows.find((row) => row.key === 'workflow_checkpoint:' + hexRun + ':gate')
    expect(cpRow?.source).toBe('编排运行 · gate')
    expect(cpRow?.source).not.toContain(hexRun)
    expect(cpRow?.to).toContain(hexRun)
  })

  it('D-05 分服务预检被其他服务新预检覆盖整版最新值时，仍按 projectId 校验直跳或只列实际匹配工程', async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const navData = {
      environmentId: env,
      permissions: ['observe.metric:read', 'delivery.project:read', 'delivery.project:execute'],
      envPermissions: ['observe.metric:read', 'delivery.project:read', 'delivery.project:execute'],
    }
    const meData = { user: { id: 'u1', subjectType: 'user' } }
    client.setQueryData(authKeys.me, meData)
    client.setQueryData(authKeys.navigation(env), navData)

    const expiredA: AttentionItem = {
      type: 'precheck_expired',
      key: 'precheck_expired:expired-a',
      precheckId: 'expired-a',
      product: 'shared-product',
      versionId: 'shared-version',
      projectId: 'p604-a',
      title: '「shared-product」版本「1.0.0」的预检已过期',
      sourceLabel: '部署前预检',
      statusLabel: '已过期',
      serviceName: '',
      at,
    }
    const projectA = {
      id: 'p604-a',
      envId: env,
      product: 'shared-product',
      targetVersionId: 'shared-version',
      scenario: 'deploy',
      name: '项目甲',
      status: 'planned',
    }
    let origin: string | undefined
    let superseded = false
    let ambiguous = false
    const reads: string[] = []
    const filters: (string | null)[] = []
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: string) => {
        const u = new URL(input, 'http://localhost')
        if (u.pathname === '/api/v1/me') return Response.json(meData)
        if (u.pathname === '/api/v1/me/navigation') return Response.json(navData)
        if (u.pathname.endsWith('/overview/attention')) {
          return Response.json({
            envId: env,
            total: 1,
            countsByType: {
              manifest_revision: 0,
              manual_removal: 0,
              workflow_checkpoint: 0,
              precheck_expired: 1,
            },
            items: [{ ...expiredA, projectId: ambiguous ? '' : 'p604-a' }],
            nextCursor: '',
          })
        }
        if (u.pathname.endsWith('/delivery/projects')) {
          const id = u.searchParams.get('precheckId')
          filters.push(id)
          const items = [projectA]
          if (ambiguous) items.push({ ...projectA, id: 'p604-a2', name: '项目甲二' })
          if (!id) items.push({ ...projectA, id: 'p604-b', name: '项目乙' })
          return Response.json({ items })
        }
        if (u.pathname.endsWith('/site/prechecks/latest')) {
          const pid = u.searchParams.get('projectId') ?? ''
          reads.push(pid)
          const scoped = pid.startsWith('p604-a') && !superseded
          return Response.json({
            id: scoped ? 'expired-a' : 'fresh-b',
            envId: env,
            product: projectA.product,
            versionId: 'shared-version',
            projectId: origin,
            gateSatisfied: true,
            createdAt: at,
            failedCount: 0,
            services: [scoped ? 'service-a' : 'service-b'],
          })
        }
        throw new Error('unexpected ' + input)
      }),
    )

    const row = {
      key: expiredA.key,
      title: expiredA.title,
      label: '预检已过期',
      at,
      tone: 'warning' as const,
      task: expiredA,
      check: {
        id: 'expired-a',
        product: 'shared-product',
        versionId: 'shared-version',
        projectId: 'p604-a',
        expired: true,
      },
    }

    // 1. 唯一匹配工程 p604-a 时直接通过 ?projectId=p604-a 核验并直跳
    const direct = await locate(client, env, 'u1', row, new AbortController().signal)
    expect(direct).toEqual({
      to: '/console/env/a/delivery/projects/p604-a/precheck?versionId=shared-version&precheckId=expired-a',
    })

    // 2. 多工程共享 service-a 时打开记录抽屉，仅列 p604-a 与 p604-a2（排除已被 fresh-b 覆盖的 p604-b）
    ambiguous = true
    const preview = await locate(
      client,
      env,
      'u1',
      {
        ...row,
        task: { ...expiredA, projectId: '' },
        check: { ...row.check, projectId: '' },
      },
      new AbortController().signal,
    )
    expect(
      preview && 'preview' in preview ? preview.preview.projects.map((p) => p.id) : [],
    ).toEqual(['p604-a', 'p604-a2'])

    // 3. 强行选择 p604-b 被拒绝（其最新预检为 fresh-b）
    const rejected = await locate(client, env, 'u1', row, new AbortController().signal, 'p604-b')
    expect(rejected).toBeUndefined()
    expect(filters).toEqual(['expired-a', 'expired-a', 'expired-a'])
    expect(reads).toEqual(['p604-a', 'p604-a'])

    // 选定另一项要重新核对这项的最新记录，打开预览后产生了更新就不跳转。
    superseded = true
    expect(
      await locate(client, env, 'u1', row, new AbortController().signal, 'p604-a2'),
    ).toBeUndefined()
    expect(reads.at(-1)).toBe('p604-a2')

    // 自动回滚没有统一的目标版本，必须核对原始工程和这条预检的版本。
    projectA.scenario = 'rollback'
    projectA.targetVersionId = ''
    ambiguous = superseded = false
    origin = 'other'
    expect(await locate(client, env, 'u1', row, new AbortController().signal)).toBeUndefined()
    origin = projectA.id
    expect(await locate(client, env, 'u1', row, new AbortController().signal)).toEqual(direct)
  })
})

import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter, Route, Routes, useLocation } from '@/lib/router'

import { TestShell } from '@/testing/shell'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { AttentionItem, OverviewAttention } from '@/api/schema'
import { authKeys, usePermissions } from '@/lib/auth'
import { api } from '@/lib/request/client'
import { useExecutionOverview } from '@/lib/executions/overview'
import { ApiError } from '@/lib/request/errors'
import { AttentionCard, AttentionTile, useAttention } from '../AttentionCard'
import { readTasks, type HomeExecution } from '../api'
import { mergeAttention, taskHref } from '../attention'
import { envKeys } from '@/lib/env'
import { msg } from '@/i18n'
import { PrecheckRecord } from '../PrecheckRecord'

const env = 'lab'
const read = ['observe.metric:read', 'ops.record:read', 'config.file:read', 'delivery.project:read']
const allowed = [...read, 'config.file:write', 'delivery.project:execute']
const has = (p: string) => allowed.includes(p)
const at = (suffix: string) => `2026-12-13T09:00:00.${suffix}Z`
const manifest = (id: string, time = '700001'): AttentionItem => ({
  key: 'manifest_revision:' + id,
  type: 'manifest_revision',
  title: '提议 ' + id,
  product: 'erp',
  serviceName: '网关 + 名称',
  revisionId: id,
  revision: 24,
  sourceLabel: '容器清单',
  statusLabel: '待确认修订',
  at: at(time),
})
const removal = (id: string, time = '700002'): AttentionItem => ({
  key: 'manual_removal:' + id,
  type: 'manual_removal',
  title: '下线 ' + id,
  serviceName: 'web',
  projectId: '工程&1',
  planItemId: id,
  targetKey: 'node-' + id,
  projectName: '工程',
  step: 'deploy_run',
  sourceLabel: '交付工程',
  statusLabel: '待人工确认下线',
  at: at(time),
})
function page(
  items: AttentionItem[],
  manifests = 1,
  removals = 1,
  nextCursor = '',
): OverviewAttention {
  return {
    envId: env,
    items,
    total: manifests + removals,
    countsByType: {
      manifest_revision: manifests,
      manual_removal: removals,
      workflow_checkpoint: 0,
      precheck_expired: 0,
    },
    nextCursor,
  }
}
function run(id: string): HomeExecution {
  return {
    detailPath: '/api/v1/environments/lab/executions/' + id,
    id,
    type: 'ops_job',
    typeLabel: '作业',
    name: '执行' + id,
    object: '实例',
    status: 'unconfirmed',
    startedAt: at('9'),
  }
}
const pre = {
  id: 'a',
  envId: env,
  product: '产品',
  versionId: 'v',
  failedCount: 1,
  createdAt: at('6'),
}
const inc = { id: 1, kind: 'node', sourceId: 'n', name: '告警', state: 'open', lastSeen: at('4') }
const sources = {
  tasks: [page([manifest('a'), removal('a')])],
  prechecks: [pre],
  incidents: [inc],
  executions: [{ items: [run('a')], total: 1 }],
}

describe('同环境待办合并', () => {
  it('待核对的堆栈回到部署详情，无部署查看权限时只显示名称', () => {
    const item = {
      ...run('r'),
      type: 'deploy_stack',
      stackId: 's',
      detailPath: '/api/v1/environments/lab/deploy/stacks/s',
    }
    const data = { ...sources, executions: [{ items: [item], total: 1 }] }
    const rows = (f: typeof has) => mergeAttention(env, f, data).rows
    expect(rows((p) => p === 'deploy.record:read' || has(p))[0].to).toBe(
      '/console/env/lab/apps/records/stacks/s',
    )
    expect(rows(has)[0].to).toBeUndefined()
  })
  it('先按对象去重，再按微秒和稳定键排序，保留同号跨类、同服务多修订和同工程多主机', () => {
    const tasks = [
      page([manifest('a'), manifest('b'), removal('a'), removal('b'), removal('b')], 2, 2),
    ]
    const m = mergeAttention(env, has, {
      tasks,
      executions: [{ items: [run('a'), run('a')], total: 2 }],
      prechecks: [pre, pre, { ...pre, id: 'other', envId: 'elsewhere' }],
      incidents: [inc, inc, { ...inc, id: 2, state: 'closed' }],
    })
    expect(m.total).toBe(7)
    expect(m.rows.map((r) => r.title)).toEqual([
      '执行a',
      '下线 b',
      '下线 a',
      '提议 b',
      '提议 a',
      '产品（1 项未通过）',
      '告警',
    ])
    expect(m.rows.slice(0, 5).map((r) => r.label)).toEqual([
      '待核对执行',
      '待人工确认下线',
      '待人工确认下线',
      '待确认修订',
      '待确认修订',
    ])
  })
  it('翻页只截断已知顺序，计数使用授权总数而非条数', () => {
    const tasks = [page([manifest('r')], 18, 4, 'opaque')]
    const m = mergeAttention(env, has, {
      ...sources,
      tasks,
      executions: [{ items: [run('a')], total: 13 }],
    })
    expect(m).toMatchObject({ total: 37, manifests: 18, removals: 4, other: 15 })
    expect(m.rows[0]?.title).toBe('执行a')
  })
  it('按读和操作两项权限过滤新增类型，保留三类原关注项', () => {
    const ro = mergeAttention(env, (p) => read.includes(p), sources)
    expect(ro).toMatchObject({ total: 3, removals: 0, manifests: 0 })
    const only = mergeAttention(env, (p) => has(p) && p !== 'config.file:read', sources)
    expect(only.total).toBe(4)
    expect(only.rows.some((r) => r.task?.type === 'manifest_revision')).toBe(false)
    expect(mergeAttention(env, () => false, sources).rows).toEqual([])
  })
  it('忽略其他环境整页，按字符串 ID 编码，不采信外部链接或非执行步骤', () => {
    const copy = { ...page([removal('a')], 0, 1), envId: 'other' }
    expect(mergeAttention(env, has, { ...sources, tasks: [copy] }).total).toBe(3)
    const task = { ...manifest('rv=+&?'), url: 'https://external.invalid' }
    expect(taskHref('a b', task)).toBe(
      '/console/env/a%20b/config/manifests/erp/%E7%BD%91%E5%85%B3%20%2B%20%E5%90%8D%E7%A7%B0?rev=rv%3D%2B%26%3F',
    )
    expect(taskHref(env, removal('id=1+2'))).toBe(
      '/console/env/lab/delivery/projects/%E5%B7%A5%E7%A8%8B%261/deploy_run?item=id%3D1%2B2',
    )
    expect(taskHref(env, { ...removal('r'), step: 'verify' })).toBeUndefined()
    expect(taskHref(env, { ...manifest('r'), serviceName: '..' })).toBeUndefined()
    expect(taskHref(env, { ...manifest('r'), product: '..' })).toBeUndefined()
  })
})

function Tasks() {
  const perms = usePermissions(env)
  const overview = useExecutionOverview(env, perms.has('observe.metric:read'), 'reader')
  const model = useAttention(env, 'reader', perms, overview)
  return (
    <>
      <AttentionTile model={model} />
      <AttentionCard key={model.scope} model={model} />
    </>
  )
}

function Location() {
  const location = useLocation()
  return <output>{location.pathname + location.search}</output>
}

function mount(
  feed: (cursor?: string) => Promise<OverviewAttention>,
  options: { perms?: string[]; pending?: boolean; downgrade?: boolean } = {},
) {
  const permissions = options.perms ?? allowed
  const client = new QueryClient({
    defaultOptions: { queries: { staleTime: Infinity, retry: false } },
  })
  client.setQueryData(authKeys.bootstrap, { site: { timezone: 'Asia/Shanghai' } })
  client.setQueryData(authKeys.navigation(env), { environmentId: env, permissions })
  const get = vi.spyOn(api, 'get').mockImplementation(async (url, opts) => {
    if (url.endsWith('/overview/attention')) return feed(String(opts?.query?.cursor ?? ''))
    if (url.endsWith('/overview'))
      return {
        days: [],
        business: {
          envId: env,
          failedPrechecks: [],
          openIncidentsCount: 88,
          manualInterventionCount: 99,
        },
      }
    if (url.endsWith('/incidents')) return [inc]
    if (url.endsWith('/executions')) return { items: [], total: 0 }
    if (url.endsWith('/navigation'))
      return { environmentId: env, permissions: options.downgrade ? read : permissions }
    if (url.endsWith('/revisions'))
      return {
        items: [
          {
            id: 'abc',
            product: 'erp',
            serviceName: manifest('abc').serviceName,
            envId: env,
            status: options.pending ? 'pending' : 'ignored',
          },
        ],
      }
    throw new Error('Unexpected GET')
  })
  const post = vi.spyOn(api, 'post')
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={['/console/env/lab/home']}>
          <Routes>
            <Route path="/console/env/lab/home" element={<Tasks />} />
            <Route path="*" element={<Location />} />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>
    </TestShell>,
  )
  return { get, post }
}

beforeEach(() => {
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
})

describe('关注项卡片和查看全部', () => {
  it('多页使用原游标，卡片与统计同为全量，抽屉去重', async () => {
    const items = ['a', 'b', 'c', 'd', 'e', 'f'].map((id) => manifest(id))
    const feed = vi.fn(async (cursor?: string) =>
      cursor ? page(items.slice(4), 6, 0) : page(items.slice(0, 5), 6, 0, '+opaque=='),
    )
    mount(feed)
    await screen.findByText('共 7 项')
    expect(screen.getByText('7')).toBeTruthy()
    expect(screen.getAllByText('去处理')).toHaveLength(5)
    fireEvent.click(screen.getByText('查看全部'))
    const dialog = within(await screen.findByRole('dialog'))
    await dialog.findByText('提议 f')
    expect(dialog.getAllByText('去处理')).toHaveLength(7)
    expect(feed.mock.calls.map(([cursor]) => cursor)).toEqual(['', '+opaque=='])
  })
  it('翻页后发现数量已变，丢弃旧游标与旧事项再从头读取', async () => {
    const feed = vi
      .fn()
      .mockResolvedValueOnce(page([manifest('before')], 2, 0, 'old-cursor'))
      .mockResolvedValueOnce(page([], 0, 0))
      .mockResolvedValue(page([], 0, 0))
    mount(feed)
    await screen.findByText('提议 before')
    fireEvent.click(screen.getByText('查看全部'))
    const dialog = within(await screen.findByRole('dialog'))
    await dialog.findByText('待我处理 · 共 1 项')
    expect(feed.mock.calls.map(([cursor]) => cursor)).toEqual(['', 'old-cursor', ''])
    expect(dialog.queryByText('提议 before')).toBeNull()
    expect(screen.getByText('共 1 项')).toBeTruthy()
  })
  it('只读显示需要关注，原告警可查看，不显示新增处理按钮', async () => {
    mount(async () => sources.tasks[0]!, { perms: read })
    await screen.findByText('共 1 项')
    expect(screen.getAllByText('需要关注')).toHaveLength(2)
    expect(screen.getByText('查看')).toBeTruthy()
    expect(screen.queryByText('去处理')).toBeNull()
  })
  it('同路径旧提议已处理时保留首页并从头刷新', async () => {
    const feed = vi
      .fn()
      .mockResolvedValueOnce(page([manifest('abc')], 1, 0))
      .mockResolvedValue(page([], 0, 0))
    const { post } = mount(feed)
    await screen.findByText('提议 abc')
    fireEvent.click(screen.getAllByText('去处理')[0]!)
    await screen.findByText('共 1 项')
    expect(screen.queryByText('提议 abc')).toBeNull()
    expect(post).not.toHaveBeenCalled()
  })
  it('跳转前重读权限，降级不再取修订', async () => {
    const { get } = mount(async () => page([manifest('abc')], 1, 0), { downgrade: true })
    await screen.findByText('提议 abc')
    fireEvent.click(screen.getAllByText('去处理')[0]!)
    await screen.findByText('共 1 项')
    expect(get.mock.calls.some(([path]) => path.endsWith('/revisions'))).toBe(false)
    expect(screen.queryByText('去处理')).toBeNull()
  })
  it('同名修订以字符串标识定位且全程不写入', async () => {
    const { post } = mount(async () => page([manifest('abc')], 1, 0), { pending: true })
    await screen.findByText('提议 abc')
    fireEvent.click(screen.getAllByText('去处理')[0]!)
    await waitFor(() => expect(screen.getByRole('status').textContent).toContain('rev=abc'))
    expect(post).not.toHaveBeenCalled()
  })
  it('缺少待办分类、列表与总数矛盾或游标缺失时不能展示成空态', async () => {
    const empty = page([], 0, 0)
    const get = vi.spyOn(api, 'get')
    for (const partial of [
      { countsByType: { manifest_revision: 0, manual_removal: 0 } },
      { items: [manifest('stale')] },
      { nextCursor: null },
    ]) {
      get.mockResolvedValueOnce({ ...empty, ...partial })
      await expect(readTasks(env, '', 5, new AbortController().signal)).rejects.toThrow()
    }
  })
  it('失败不冒充空态，重试后取回正确计数', async () => {
    const feed = vi
      .fn()
      .mockRejectedValueOnce(new ApiError(500, 'failed'))
      .mockResolvedValue(page([], 0, 0))
    mount(feed)
    await screen.findByText('重试')
    expect(screen.queryByText('当前没有需要处理的事项')).toBeNull()
    fireEvent.click(screen.getByText('重试'))
    await screen.findByText('共 1 项')
  })
  it('刷新后的结果不会被较早发出的慢请求覆盖', async () => {
    let finish!: (response: OverviewAttention) => void
    const pending = new Promise<OverviewAttention>((resolve) => {
      finish = resolve
    })
    const feed = vi
      .fn()
      .mockReturnValueOnce(pending)
      .mockResolvedValue(page([], 0, 0))
    mount(feed)
    fireEvent.click(screen.getByRole('button', { name: '刷新' }))
    await screen.findByText('共 1 项')
    await act(async () => {
      finish(page([manifest('stale')], 1, 0))
      await pending
    })
    expect(screen.queryByText('提议 stale')).toBeNull()
  })
})

it('预检只显示当前环境名称和目标版本，同名工程按可复制编号选择', () => {
  const client = new QueryClient()
  const envId = 'f'.repeat(32)
  const environments = [
    { id: 'other', name: '其他环境' },
    { id: envId, name: '联调现场' },
  ]
  client.setQueryData(envKeys.list, environments)
  const choose = vi.fn()
  const projects = ['a', 'b'].map((key, n) => ({
    id: key.repeat(32),
    envId,
    product: '订单',
    name: '同名交付',
    targetVersionId: 'v-order',
    targetVersion: '1.2.3',
    scenario: 'deploy',
    status: n ? 'accepted' : 'planned',
    readOnly: !!n,
  }))
  const record = {
    projects,
    check: { id: 'c'.repeat(32), product: '订单', versionId: 'v-order', expired: true },
    createdAt: at('1'),
    failedCount: 0,
  }
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <PrecheckRecord env={envId} record={record} close={vi.fn()} choose={choose} busy={false} />
      </QueryClientProvider>
    </TestShell>,
  )
  const dialog = screen.getByRole('dialog')
  const view = within(dialog)
  expect(view.getByText('联调现场')).toBeTruthy()
  expect(view.getByText('1.2.3')).toBeTruthy()
  expect(dialog.textContent).not.toMatch(/其他环境|v-order|[a-f]{32}/)
  expect(view.getAllByRole('button', { name: msg.common.copy })).toHaveLength(3)
  fireEvent.click(view.getByRole('button', { name: '已封存' }))
  fireEvent.click(view.getByRole('button', { name: '查看预检' }))
  expect(choose.mock.calls).toEqual([['a'.repeat(32)]])
})

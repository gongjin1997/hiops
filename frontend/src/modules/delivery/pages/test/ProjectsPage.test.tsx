import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Route, Routes } from '@/lib/router'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { TestShell } from '@/testing/shell'
import { deliveryKeys, type DeliveryProject } from '../../api'
import { ProjectsPage } from '../ProjectsPage'

const when = '2026-04-01T00:00:00.765432Z'
const ready: DeliveryProject = {
  id: 'p1',
  envId: 'lab',
  name: '候选工程',
  scenario: 'deploy',
  scenarioLabel: '版本部署',
  product: 'demo',
  targetVersionId: 'release',
  targetVersion: '1.0',
  currentStep: 'scene_confirm',
  status: 'draft',
  stageCount: 4,
  stageNumber: 1,
  stageLabel: '场景确认',
  planFrozen: false,
  readOnly: false,
  createdBy: 'demo',
  createdAt: when,
  updatedAt: when,
  allowedActions: ['abandon'],
}
const requests: { path: string; body: unknown }[] = []

function mount(
  initial: DeliveryProject[],
  execute = true,
  conflict = false,
  search = '',
  page?: (query: URLSearchParams) => unknown,
  extra: string[] = [],
) {
  let items = initial
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.me, { user: { id: 'tester', subjectType: 'user' } })
  client.setQueryData(authKeys.navigation('lab'), {
    environmentId: 'lab',
    permissions: [
      'delivery.project:read',
      ...extra,
      ...(execute ? ['delivery.project:execute'] : []),
    ],
  })
  client.setQueryData(envKeys.list, [])
  vi.stubGlobal('fetch', async (path: string, init: RequestInit) => {
    if (path.includes('/delivery/scenarios')) requests.push({ path, body: null })
    if (path.includes('/delivery/projects?'))
      return Response.json(
        page
          ? page(new URL(path, 'http://hiops.local').searchParams)
          : { items, total: items.length },
      )
    if (init.method === 'POST') {
      requests.push({ path, body: JSON.parse(String(init.body)) })
      if (conflict) {
        items = [{ ...ready, status: 'running', allowedActions: [] }]
        return Response.json(
          { error: { code: 'CONFLICT', message: '工程已更新' } },
          { status: 409 },
        )
      }
      items = [{ ...ready, status: 'abandoned', readOnly: true, allowedActions: [] }]
      return Response.json(items[0])
    }
    return Response.json({ error: { code: 'NOT_FOUND', message: '无结果' } }, { status: 404 })
  })
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={['/console/env/lab/delivery/projects' + search]}>
          <Routes>
            <Route path="/console/env/:env/delivery/projects" element={<ProjectsPage />} />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>
    </TestShell>,
  )
  return async (next: DeliveryProject[]) => {
    items = next
    await act(async () => {
      await client.invalidateQueries({ queryKey: deliveryKeys.projects('lab') })
    })
  }
}

beforeEach(() => {
  requests.length = 0
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

it('空环境能准备设施或直接建工程，搜索无匹配只显示清除筛选', async () => {
  mount([], false, false, '?q=missing', undefined, [
    'delivery.project:write',
    'deploy.template:read',
    'deploy.stack:execute',
  ])
  await screen.findByText('未找到匹配的工程')
  expect(screen.queryByRole('link', { name: '准备基础环境' })).toBeNull()
  fireEvent.click(screen.getByRole('button', { name: '清除筛选' }))
  const prepare = await screen.findByRole('link', { name: '准备基础环境' })
  expect(prepare.getAttribute('href')).toBe('/console/env/lab/apps/templates/software')
  expect(screen.getByRole('link', { name: '新建工程' }).getAttribute('href')).toBe(
    '/console/env/lab/delivery/projects/new',
  )
})

it('只能读工程时不提供创建和环境准备操作', async () => {
  mount([], false, false, '', undefined, ['deploy.template:read'])
  await screen.findByText('还没有交付工程')
  for (const name of ['新建工程', '准备基础环境'])
    expect(screen.queryByRole('link', { name })).toBeNull()
})

it('工程列表直接展示当前阶段，不再请求场景目录', async () => {
  mount([
    {
      ...ready,
      status: 'verify_failed',
      currentStep: 'verify',
      stageNumber: 3,
      stageLabel: '部署与调测',
    },
  ])
  await screen.findByText('候选工程')
  expect(screen.getByRole('img', { name: '第 3 阶段，共 4 阶段：部署与调测' })).toBeTruthy()
  expect(requests).toEqual([])
})

it('按地址还原工程筛选、排序与页码，翻页只读当页并保留排序和总数', async () => {
  const queries: URLSearchParams[] = []
  mount(
    [],
    true,
    false,
    '?scenario=deploy&status=in_progress&q=demo&page=3&pageSize=10&sort=name',
    (params) => {
      queries.push(params)
      const start = (Number(params.get('page')) - 1) * 10
      return {
        total: 21,
        items: Array.from({ length: start === 20 ? 1 : 10 }, (_, i) => ({
          ...ready,
          id: 'p' + (start + i),
          name: '工程第' + (start + i + 1) + '项',
          status: 'verifying',
        })),
      }
    },
  )
  await screen.findByText('工程第21项')
  expect(queries).toHaveLength(1)
  fireEvent.click(screen.getByRole('button', { name: '上一页' }))
  await screen.findByText('工程第11项')
  expect(screen.queryByText('工程第21项')).toBeNull()
  fireEvent.click(screen.getByRole('button', { name: '下一页' }))
  await screen.findByText('工程第21项')
  expect(queries.map((q) => q.get('page'))).toEqual(['3', '2', '3'])
  for (const q of queries) {
    expect(Object.fromEntries(q)).toMatchObject({
      q: 'demo',
      sort: 'name',
      scenario: 'deploy',
      status: 'in_progress',
      pageSize: '10',
    })
    expect(q.has('cursor') || q.has('limit')).toBe(false)
  }
})

const abandonButton = () => screen.queryAllByRole('button', { name: '放弃工程' })
const open = async () => {
  fireEvent.click(await screen.findByRole('button', { name: '放弃工程' }))
  return within(await screen.findByRole('dialog'))
}

it('列表只显示服务端允许且有执行权限的放弃操作', async () => {
  mount([
    ready,
    { ...ready, id: 'p2', name: '仍在执行', status: 'running', allowedActions: [] },
    { ...ready, id: 'p3', name: '未核对的记录', status: 'stopped', allowedActions: undefined },
    { ...ready, id: 'p4', name: '已归档', status: 'accepted', readOnly: true },
  ])
  await screen.findByText('未核对的记录')
  expect(abandonButton()).toHaveLength(1)
  expect(abandonButton()[0].closest('tr')?.textContent).toContain('候选工程')
})

it('无执行权限时不显示放弃入口', async () => {
  mount([ready], false)
  await screen.findByText(ready.name)
  expect(abandonButton()).toHaveLength(0)
})

it('放弃必须填写理由，传回用户核对的微秒时间并刷新列表', async () => {
  mount([ready])
  const modal = await open()
  const submit = modal.getByRole('button', { name: '放弃工程' })
  fireEvent.click(submit)
  await modal.findByText('请填写理由')
  expect(requests).toHaveLength(0)
  fireEvent.change(modal.getByRole('textbox'), { target: { value: '  计划已调整  ' } })
  fireEvent.click(submit)
  await screen.findByText('已放弃')
  expect(requests).toEqual([
    {
      path: '/api/v1/environments/lab/delivery/projects/p1/actions/abandon',
      body: { reason: '计划已调整', expectedProjectUpdatedAt: when },
    },
  ])
  await waitFor(() => expect(abandonButton()).toHaveLength(0))
})

it('确认期间列表刷新，工程已变更时撤销本次确认', async () => {
  const refresh = mount([ready])
  await open()
  await refresh([{ ...ready, updatedAt: '2026-04-01T00:00:00.765433Z' }])
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(requests).toHaveLength(0)
  expect(abandonButton()).toHaveLength(1)
})

it('服务端拒绝过期的放弃意图后，刷新动作并关闭旧确认', async () => {
  mount([ready], true, true)
  const modal = await open()
  fireEvent.change(modal.getByRole('textbox'), { target: { value: '计划已调整' } })
  fireEvent.click(modal.getByRole('button', { name: '放弃工程' }))
  await waitFor(() => expect(requests).toHaveLength(1))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(abandonButton()).toHaveLength(0)
})

// 仅在 fetch 边界使用测试夹具。weekly 的成功回执描述预期接口，基线拒绝它的 400 另测。
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { Component } from '../../routes'
import type { ScheduleInput, ScheduleOccurrence, ScheduleRecord } from '../api'
import { ConfirmProvider } from '@/kit'

const base = '/api/v1/environments/lab/schedules'
const all = ['flow.workflow:read', 'flow.workflow:execute', 'flow.schedule:write']
const template = {
  id: 'inspect',
  name: '节点检查',
  revision: 5,
  spec: { name: '节点检查', steps: [{ key: 'gate', kind: 'checkpoint', after: [] }] },
}
const once = {
  id: 'once',
  projectId: 'lab',
  ownerId: 'operator',
  name: '月末核对',
  templateId: template.id,
  templateName: template.name,
  revision: 2,
  kind: 'once',
  timezone: 'Asia/Tokyo',
  localStart: '2028-01-31T06:49',
  missedPolicy: 'skip',
  bindings: {},
  state: 'completed',
  nextRunAt: null,
  createdAt: '2026-01-01T12:00:00Z',
  updatedAt: '2026-01-02T00:00:00Z',
} satisfies ScheduleRecord
const daily = {
  ...once,
  id: 'daily',
  name: '每日核对',
  kind: 'daily',
  state: 'paused',
  missedPolicy: 'latest',
  nextRunAt: '2028-01-30T21:49:00Z',
} satisfies ScheduleRecord
const weekly = {
  ...once,
  id: 'weekly',
  name: '周一核对',
  kind: 'weekly',
  timezone: 'Pacific/Kiritimati',
  localStart: '2028-01-31T00:15',
  state: 'active',
  nextRunAt: '2028-02-06T10:15:00Z',
} satisfies ScheduleRecord
type Write = { url: string; body: ScheduleInput; key: string | undefined }
type RunWrite = { url: string; body: { reason?: string }; key: string | undefined }
const writes: Write[] = []
const runWrites: RunWrite[] = []
const cancels: string[] = []

function pendingResponse() {
  let resolve!: (response: Response) => void
  const promise = new Promise<Response>((done) => {
    resolve = done
  })
  return { promise, resolve }
}

function mount({
  permissions = all,
  site = 'Pacific/Kiritimati',
  post,
  cancel,
  run,
  replay,
  occurrencesBySchedule,
  page,
  detail,
  templates = [template],
  readRevision,
}: {
  permissions?: string[]
  site?: string | Promise<Response>
  post?: (body: ScheduleInput) => Response | Promise<Response>
  /** 返回回执时用它代替默认的取消成功 */
  cancel?: (id: string) => Response | undefined
  run?: (
    id: string,
    body: { reason?: string },
    key: string | undefined,
  ) => Response | Promise<Response>
  replay?: (id: string, occId: string, body: { reason?: string }) => Response | Promise<Response>
  occurrencesBySchedule?: Record<string, ScheduleOccurrence[]>
  page?: (params: URLSearchParams) => Response | Promise<Response>
  detail?: (schedule: ScheduleRecord, params: URLSearchParams) => Response | Promise<Response>
  templates?: (typeof template)[]
  readRevision?: (row: typeof template) => Response | Promise<Response>
} = {}) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.navigation('lab'), { environmentId: 'lab', permissions })
  client.setQueryData(authKeys.me, { user: { id: 'operator' } })
  client.setQueryData(envKeys.list, [{ id: 'lab', level: 'operate' }])
  const rows: ScheduleRecord[] = [once, daily, weekly]
  vi.stubGlobal(
    'fetch',
    vi.fn(async (url: string, init: RequestInit) => {
      if (url === '/api/v1/bootstrap')
        return typeof site === 'string' ? Response.json({ site: { timezone: site } }) : site
      const request = new URL(url, 'http://localhost')
      if (request.pathname.endsWith('/workflows/template-options')) {
        const q = request.searchParams.get('q') ?? ''
        return Response.json({
          items: templates
            .filter((row) => row.name.includes(q) || String(row.revision) === q)
            .map((row) => ({
              id: row.id + ':' + row.revision,
              template: row.id,
              name: row.name,
              revision: row.revision,
              stepCount: row.spec.steps.length,
              waitsForAcceptance: row.spec.steps.some((s) => s.kind === 'wait_acceptance'),
            })),
        })
      }
      if (request.pathname.includes('/workflows/templates/')) {
        const exact = templates.find((row) =>
          request.pathname.endsWith('/templates/' + row.id + '/revisions/' + row.revision),
        )
        if (!exact) return new Response('', { status: 404 })
        return readRevision ? readRevision(exact) : Response.json(exact)
      }
      const cancelled =
        init.method === 'POST' &&
        url.match(/^\/api\/v1\/environments\/lab\/schedules\/([^/]+)\/cancel$/)
      if (cancelled) {
        cancels.push(cancelled[1])
        const refused = cancel?.(cancelled[1])
        if (refused) return refused
        const [row] = rows.splice(
          rows.findIndex((r) => r.id === cancelled[1]),
          1,
        )
        return Response.json({ ...row, state: 'cancelled', nextRunAt: null })
      }
      const replayed =
        init.method === 'POST' &&
        url.match(/^\/api\/v1\/environments\/lab\/schedules\/([^/]+)\/runs\/([^/]+)\/replay$/)
      if (replayed && replay) {
        const body = init.body ? JSON.parse(String(init.body)) : {}
        runWrites.push({
          url,
          body,
          key: (init.headers as Record<string, string>)?.['Idempotency-Key'],
        })
        return replay(replayed[1], replayed[2], body)
      }
      const ran =
        init.method === 'POST' &&
        url.match(/^\/api\/v1\/environments\/lab\/schedules\/([^/]+)\/runs$/)
      if (ran && run) {
        const body = init.body ? JSON.parse(String(init.body)) : {}
        const key = (init.headers as Record<string, string>)?.['Idempotency-Key']
        runWrites.push({ url, body, key })
        return run(ran[1], body, key)
      }
      if (init.method === 'PUT') {
        const body = JSON.parse(String(init.body))
        writes.push({ url, body, key: undefined })
        return Response.json({ ...weekly, ...body, id: 'edited', state: 'active' })
      }
      if (init.method === 'POST') {
        const body = JSON.parse(String(init.body))
        writes.push({ url, body, key: (init.headers as Record<string, string>)['Idempotency-Key'] })
        if (post) return post(body)
        const record = { ...weekly, ...body, id: 'new' }
        rows.unshift(record)
        return Response.json(record, { status: 201 })
      }
      const read = new URL(url, 'http://localhost')
      if (read.pathname === base) {
        if (page) return page(read.searchParams)
        const q = read.searchParams.get('q') ?? ''
        const items = rows.filter((r) => r.name.includes(q) || r.templateName.includes(q))
        return Response.json({ items, total: items.length })
      }
      const schedule = rows.find((r) => read.pathname === base + '/' + r.id)
      if (schedule && detail) return detail(schedule, read.searchParams)
      if (schedule)
        return Response.json({ schedule, occurrences: occurrencesBySchedule?.[schedule.id] ?? [] })
      throw new Error(url)
    }),
  )
  const router = createMemoryRouter(
    [{ path: '/console/env/:env/apps/*', element: <Component /> }],
    { initialEntries: ['/console/env/lab/apps/workflows/schedules'] },
  )
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <ConfirmProvider>
          <RouterProvider router={router} />
        </ConfirmProvider>
      </QueryClientProvider>
    </TestShell>,
  )
  return client
}

beforeEach(() => {
  writes.length = 0
  runWrites.length = 0
  cancels.length = 0
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
  vi.setSystemTime(new Date('2027-01-03T10:05:00Z'))
})
afterEach(() => {
  cleanup()
  vi.useRealTimers()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

async function openForm() {
  fireEvent.click(await screen.findByRole('button', { name: '新建定时任务' }))
  return within(await screen.findByRole('dialog'))
}

it('非默认现场的日期和时间能切换规则并回显，星期与首次日期同步', async () => {
  mount()
  const dialog = await openForm()
  const picker = dialog.getByLabelText(/首次执行/) as HTMLInputElement
  await waitFor(() => expect(picker.value).toBe('2027-01-04 00:35'))
  fireEvent.click(dialog.getByText('每周执行'))
  expect(await dialog.findByText(/每周一 00:35/)).toBeTruthy()
  await select(dialog, '执行日', '周日')
  await waitFor(() => expect(picker.value).toBe('2027-01-10 00:35'))
  fireEvent.click(dialog.getByText('执行一次'))
  await waitFor(() => expect(dialog.queryByRole('combobox', { name: '执行日' })).toBeNull())
  fireEvent.click(dialog.getByText('每日执行'))
  fireEvent.click(dialog.getByText('每周执行'))
  expect(await dialog.findByText(/每周日 00:35/)).toBeTruthy()
  expect(dialog.getByText('周日')).toBeTruthy()
  expect(picker.value).toBe('2027-01-10 00:35')
  expect(writes).toHaveLength(0)
})

type Dialog = Awaited<ReturnType<typeof openForm>>
async function select(dialog: Dialog, field: string, label: string) {
  fireEvent.mouseDown(await dialog.findByRole('combobox', { name: new RegExp(field) }))
  const choices = await screen.findAllByText(label)
  fireEvent.click(choices[choices.length - 1])
}

async function fillWeekly() {
  const dialog = await openForm()
  fireEvent.change(dialog.getByLabelText(/任务名称/), { target: { value: '新建周检' } })
  await select(dialog, '编排模板', '节点检查 · 修订 5')
  await dialog.findByText('共 1 步（人工确认）')
  fireEvent.click(dialog.getByText('每周执行'))
  await dialog.findByText(/每周一 00:35/)
  return dialog
}

function save(dialog: Dialog) {
  fireEvent.click(dialog.getByRole('button', { name: /^(创建|保存)$/ }))
}

it('现场设置异步到达时更新尚未手动选择的时区与日期，保留其它输入', async () => {
  const late = pendingResponse()
  mount({ site: late.promise })
  const dialog = await openForm()
  fireEvent.change(dialog.getByLabelText(/任务名称/), { target: { value: '夜间任务' } })
  fireEvent.click(dialog.getByText('每周执行'))
  await dialog.findByText(/正在读取现场时区/)
  late.resolve(Response.json({ site: { timezone: 'Pacific/Kiritimati' } }))
  await dialog.findByText(/每周一 00:35/)
  expect(dialog.getByDisplayValue('夜间任务')).toBeTruthy()
  expect(await dialog.findByDisplayValue('2027-01-04 00:35')).toBeTruthy()
})

it('手选时区和星期优先，现场设置晚到不覆盖', async () => {
  const late = pendingResponse()
  const client = mount({ site: late.promise })
  const dialog = await openForm()
  await select(dialog, '时区', '东京时间（Asia/Tokyo）')
  fireEvent.click(dialog.getByText('每周执行'))
  await select(dialog, '执行日', '周三')
  late.resolve(Response.json({ site: { timezone: 'Pacific/Kiritimati' } }))
  await waitFor(() => expect(client.getQueryData(authKeys.bootstrap)).toBeDefined())
  expect(dialog.getByDisplayValue('2027-01-06 19:35')).toBeTruthy()
  expect(dialog.getByText(/按东京时间.*每周三 19:35/)).toBeTruthy()
})

it('预期 weekly 夹具按原协议创建，固定修订、策略和下次执行来自回执与刷新', async () => {
  mount()
  const dialog = await fillWeekly()
  await select(dialog, '错过窗口策略', '补跑最近一次')
  save(dialog)
  const row = (await screen.findByText('新建周检')).closest('tr')!
  expect(writes).toHaveLength(1)
  expect(writes[0].url).toBe(base)
  expect(writes[0].key).toBeTruthy()
  expect(writes[0].body).toEqual({
    name: '新建周检',
    templateId: 'inspect',
    revision: 5,
    kind: 'weekly',
    timezone: 'Pacific/Kiritimati',
    localStart: '2027-01-04T00:35',
    missedPolicy: 'latest',
    bindings: {},
  })
  expect(within(row).getByText('2028-02-07 00:15:00')).toBeTruthy()
  expect(screen.queryByRole('dialog')).toBeNull()
})

it.each([
  [400, '计划规则应为执行一次或每日执行', '执行一次', 'once'],
  [409, '同名定时任务已存在', '每日执行', 'daily'],
  [403, '需要实施权限', '每周执行', 'weekly'],
] as const)(
  '夹具返回 %i「%s」时不报成功，保留原表单，修改后重新提交 %s',
  async (status, message, option, kind) => {
    mount({
      post: (body) =>
        writes.length === 1
          ? Response.json({ error: { message } }, { status })
          : Response.json({ ...weekly, ...body }, { status: 201 }),
    })
    const dialog = await fillWeekly()
    save(dialog)
    await dialog.findByText(message)
    expect(screen.queryByText('定时任务已创建')).toBeNull()
    expect(dialog.getByDisplayValue('新建周检')).toBeTruthy()
    expect(dialog.getByDisplayValue('2027-01-04 00:35')).toBeTruthy()
    expect(dialog.getByText(/每周一 00:35/)).toBeTruthy()
    fireEvent.click(dialog.getByText(option))
    fireEvent.change(dialog.getByLabelText(/任务名称/), { target: { value: '修改后核对' } })
    save(dialog)
    await screen.findByText('定时任务已创建')
    expect(writes).toHaveLength(2)
    expect(writes[1].body).toEqual({ ...writes[0].body, name: '修改后核对', kind })
    expect(writes[1].key).not.toBe(writes[0].key)
  },
)

it('拦截连续提交，缺少创建回执时不提示成功，相同请求重试复用幂等键并接受 200', async () => {
  const first = pendingResponse()
  mount({
    post: (body) => (writes.length === 1 ? first.promise : Response.json({ ...weekly, ...body })),
  })
  const dialog = await fillWeekly()
  await act(async () => {
    save(dialog)
    save(dialog)
  })
  await waitFor(() => expect(writes).toHaveLength(1))
  expect((dialog.getByLabelText(/任务名称/) as HTMLInputElement).disabled).toBe(true)
  first.resolve(new Response(null, { status: 204 }))
  await dialog.findByText(/未收到有效的创建回执/)
  expect(screen.queryByText('定时任务已创建')).toBeNull()
  save(dialog)
  await screen.findByText('定时任务已创建')
  expect(writes).toHaveLength(2)
  expect(writes[1]).toEqual(writes[0])
})

it('只读成员在任务配置与触发记录间切换，不串修订、时间和状态', async () => {
  mount({ permissions: ['flow.workflow:read'] })
  await screen.findByText(once.name)
  expect(screen.queryByRole('button', { name: /新建|编辑|暂停|恢复|立即执行|更多/ })).toBeNull()
  for (const [row, text, start, state] of [
    [once, '一次 2028-01-31 06:49', '2028-01-31 06:49', '已完成'],
    [daily, '每日 06:49', '2028-01-31 06:49', '已暂停'],
    [weekly, '每周一 00:15', '2028-01-31 00:15', '启用中'],
  ] as const) {
    const tr = within(screen.getByText(row.name).closest('tr')!)
    expect(tr.getByText(text)).toBeTruthy()
    if (!row.nextRunAt) expect(tr.getByText('—')).toBeTruthy()
    fireEvent.click(tr.getByText('触发记录'))
    const dialog = within(await screen.findByRole('dialog'))
    await dialog.findByText('还没有触发记录')
    fireEvent.click(dialog.getByRole('tab', { name: '任务配置' }))
    expect(dialog.getByText('节点检查 · 修订 2')).toBeTruthy()
    expect(dialog.getByText(state)).toBeTruthy()
    expect(dialog.getByText(start)).toBeTruthy()
    expect(
      dialog.getByText(row.missedPolicy === 'skip' ? '跳过错过窗口' : '补跑最近一次'),
    ).toBeTruthy()
    fireEvent.click(dialog.getByRole('button', { name: '关闭窗口' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  }
  expect(writes).toHaveLength(0)
})

it('无模板时指明创建入口，缺必填项给出反馈，未提交', async () => {
  mount({ templates: [] })
  const dialog = await openForm()
  fireEvent.mouseDown(dialog.getByRole('combobox', { name: /编排模板/ }))
  expect((await screen.findByText('前往编排流程')).getAttribute('href')).toBe(
    '/console/env/lab/apps/workflows',
  )
  save(dialog)
  await dialog.findByText('请输入任务名称')
  expect(writes).toHaveLength(0)
})

it('已保存任务不产生更新请求，普通实施成员不能管理其他人的任务', async () => {
  const client = mount()
  await screen.findByText(weekly.name)
  const tr = within(screen.getByText(weekly.name).closest('tr')!)
  expect(tr.getByRole('button', { name: '更多' })).toBeTruthy()
  act(() => {
    client.setQueryData(authKeys.me, { user: { id: 'other' } })
  })
  await waitFor(() =>
    expect(
      within(screen.getByText(weekly.name).closest('tr')!).queryByRole('button', { name: '更多' }),
    ).toBeNull(),
  )
  expect(screen.queryByText('立即执行')).toBeNull()
  expect(screen.queryByText('编辑')).toBeNull()
  expect(screen.getByRole('button', { name: '新建定时任务' })).toBeTruthy()
  expect(writes).toHaveLength(0)
})

it('服务端字段校验贴在原输入下，放弃草稿后重开不串规则、输入或失败状态', async () => {
  mount({
    post: () =>
      Response.json(
        {
          error: {
            message: '请检查执行时间',
            details: { fields: [{ field: 'localStart', message: '当地时间不存在' }] },
          },
        },
        { status: 422 },
      ),
  })
  const form = await fillWeekly()
  save(form)
  await form.findByText('当地时间不存在')
  expect(form.getByDisplayValue('2027-01-04 00:35')).toBeTruthy()
  expect(screen.queryByText('定时任务已创建')).toBeNull()
  fireEvent.click(form.getByText('取消'))
  fireEvent.click(await screen.findByText('离开'))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  const reopened = await openForm()
  await reopened.findByDisplayValue('2027-01-04 00:35')
  expect(reopened.queryByDisplayValue('新建周检')).toBeNull()
  expect(reopened.queryByText('当地时间不存在')).toBeNull()
  expect(reopened.queryByText('周一')).toBeNull()
  expect(writes).toHaveLength(1)
})

it('未给出现场时区时沿用平台默认，过期的草稿给出校验提示', async () => {
  mount({ site: '' })
  const dialog = await openForm()
  await dialog.findByText('北京时间（Asia/Shanghai）')
  await dialog.findByDisplayValue('2027-01-03 18:35')
  vi.setSystemTime(new Date('2027-01-03T10:36:00Z'))
  save(dialog)
  await dialog.findByText('首次执行时间须晚于所选时区的当前时间。')
  expect(writes).toHaveLength(0)
})

it('所有人取消任务要先确认，保留不发请求；失败原因留在确认框，成功后任务离开列表', async () => {
  let refuse = true
  mount({
    cancel: () =>
      refuse
        ? Response.json({ error: { message: '操作冲突，请刷新后重试' } }, { status: 409 })
        : undefined,
  })
  const row = () => within(screen.getByText(weekly.name).closest('tr')!)
  const ask = async () => {
    fireEvent.click(row().getByRole('button', { name: /更多/ }))
    fireEvent.click(await screen.findByRole('menuitem', { name: '取消任务' }))
    return within(
      (await screen.findByText('取消定时任务“周一核对”？')).closest<HTMLElement>(
        '[role="dialog"]',
      )!,
    )
  }
  await screen.findByText(weekly.name)
  let dialog = await ask()
  expect(dialog.getByText(/已触发的运行、触发记录和通知设置都保留/)).toBeTruthy()
  fireEvent.click(dialog.getByRole('button', { name: '保留任务' }))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(cancels).toEqual([])

  dialog = await ask()
  fireEvent.click(dialog.getByRole('button', { name: '取消任务' }))
  expect(await dialog.findByText('操作冲突，请刷新后重试')).toBeTruthy()
  expect(cancels).toEqual(['weekly'])
  expect(screen.queryByText('定时任务已取消')).toBeNull()
  refuse = false
  fireEvent.click(dialog.getByRole('button', { name: '取消任务' }))
  expect(await screen.findByText('定时任务已取消')).toBeTruthy()
  await waitFor(() => expect(screen.queryByText(weekly.name)).toBeNull())
  expect(cancels).toEqual(['weekly', 'weekly'])
  expect(screen.getByText(daily.name)).toBeTruthy()
  expect(writes).toHaveLength(0)
})

it('任务所有人只有读取和执行权限时不显示取消操作', async () => {
  mount({ permissions: ['flow.workflow:read', 'flow.workflow:execute'] })
  const row = within((await screen.findByText(once.name)).closest('tr')!)
  expect(row.queryByRole('button', { name: /更多/ })).toBeNull()
  expect(row.queryByText('取消任务')).toBeNull()
  expect(cancels).toEqual([])
})

it('修改定时任务带出原设置，保存发出修改请求（R-08）', async () => {
  mount({ templates: [{ ...template, revision: 2 }] })
  await screen.findByText(weekly.name)
  fireEvent.click(
    within(screen.getByText(weekly.name).closest('tr')!).getByRole('button', { name: /更多/ }),
  )
  fireEvent.click(await screen.findByRole('menuitem', { name: '修改' }))
  const dialog = within(await screen.findByRole('dialog'))
  expect(await dialog.findByText('修改定时任务“周一核对”')).toBeTruthy()
  await dialog.findByText('共 1 步（人工确认）')
  const name = dialog.getByLabelText(/任务名称/) as HTMLInputElement
  expect(name.value).toBe(weekly.name)
  expect(dialog.queryByText(/保存后仍保持暂停/)).toBeNull()
  fireEvent.change(name, { target: { value: '周一复核' } })
  save(dialog)
  await waitFor(() => expect(writes).toHaveLength(1))
  expect(writes[0].url).toBe(base + '/weekly')
  expect(writes[0].body).toMatchObject({
    name: '周一复核',
    templateId: 'inspect',
    revision: 2,
    kind: 'weekly',
    localStart: weekly.localStart,
  })
  expect(await screen.findByText('定时任务已修改')).toBeTruthy()
})

it('修改暂停中的定时任务时说明保存后仍保持暂停，切换时区保留原首次当地时间', async () => {
  mount({ templates: [{ ...template, revision: 2 }] })
  await screen.findByText(daily.name)
  fireEvent.click(
    within(screen.getByText(daily.name).closest('tr')!).getByRole('button', { name: /更多/ }),
  )
  fireEvent.click(await screen.findByRole('menuitem', { name: '修改' }))
  const dialog = within(await screen.findByRole('dialog'))
  expect(await dialog.findByText(/保存后仍保持暂停/)).toBeTruthy()
  const picker = dialog.getByLabelText(/首次执行/) as HTMLInputElement
  expect(picker.value).toBe('2028-01-31 06:49')
  await select(dialog, '时区', '北京时间（Asia/Shanghai）')
  expect(picker.value).toBe('2028-01-31 06:49')
})

it('受阻触发记录重放成功后优先展示本次已受理说明，并将原受阻原因标注为历史（32 位运行编号截断）', async () => {
  const fullRunId = '59d080831141f90e84cc032408674f6a'
  const occs: ScheduleOccurrence[] = [
    {
      id: 'occ-blocked',
      scheduleId: 'weekly',
      requestedBy: 'operator',
      trigger: 'scheduled',
      scheduledAt: '2028-02-06T10:15:00Z',
      state: 'blocked',
      reason: '目标节点已停用',
      blockedReason: '目标节点已停用',
      createdAt: '2028-02-06T10:15:00Z',
      updatedAt: '2028-02-06T10:15:00Z',
    },
    {
      id: 'occ-skipped',
      scheduleId: 'weekly',
      requestedBy: 'operator',
      trigger: 'scheduled',
      scheduledAt: '2028-01-30T10:15:00Z',
      state: 'skipped',
      reason: '上一次运行尚未结束，跳过本次',
      createdAt: '2028-01-30T10:15:00Z',
      updatedAt: '2028-01-30T10:15:00Z',
    },
  ]
  mount({
    occurrencesBySchedule: { weekly: occs },
    replay: (_id, occId) => {
      occs[0] = {
        ...occs[0],
        id: occId,
        state: 'started',
        workflowRunId: fullRunId,
        reason: '已重新核验并受理编排',
        blockedReason: '目标节点已停用',
      }
      return Response.json(occs[0])
    },
  })
  await screen.findByText(weekly.name)
  fireEvent.click(
    within(screen.getByText(weekly.name).closest('tr')!).getByRole('button', { name: '触发记录' }),
  )
  const drawer = within(await screen.findByRole('dialog'))
  expect(await drawer.findByText('目标节点已停用')).toBeTruthy()
  expect(drawer.getByText('上一次运行尚未结束，跳过本次')).toBeTruthy()
  const replayButtons = drawer.getAllByRole('button', { name: '重放' })
  expect((replayButtons[1] as HTMLButtonElement).disabled).toBe(true)
  fireEvent.click(replayButtons[0])

  const dialogs = await screen.findAllByRole('dialog')
  const modal = within(dialogs[dialogs.length - 1])
  fireEvent.click(modal.getByRole('button', { name: '重放' }))

  expect(await screen.findByText('已重放此次触发')).toBeTruthy()
  expect(await drawer.findByText('已重新核验并受理编排（原受阻原因：目标节点已停用）')).toBeTruthy()
  const runLink = drawer.getByRole('link', { name: '59d08083…4f6a' })
  expect(runLink.getAttribute('href')).toBe(`/console/env/lab/apps/workflows/runs/${fullRunId}`)
})

it('立即执行无回执重试复用同次幂等键，已受理后新意图换新键，受阻回执立即刷新触发历史', async () => {
  const occs: ScheduleOccurrence[] = []
  let attemptCount = 0
  mount({
    occurrencesBySchedule: { weekly: occs },
    run: (scheduleId) => {
      attemptCount += 1
      if (attemptCount === 1) return new Response(null, { status: 204 })
      if (attemptCount === 2) {
        return Response.json({
          id: 'occ-m1',
          scheduleId,
          scheduledAt: null,
          requestedBy: 'operator',
          trigger: 'manual',
          state: 'started',
          workflowRunId: '',
          reason: '缺少运行编号的坏回执',
          createdAt: '2028-02-06T10:15:00Z',
          updatedAt: '2028-02-06T10:15:00Z',
        })
      }
      if (attemptCount === 3) {
        const started: ScheduleOccurrence = {
          id: 'occ-m1',
          scheduleId,
          scheduledAt: null,
          requestedBy: 'operator',
          trigger: 'manual',
          state: 'started',
          workflowRunId: 'run-manual-01',
          reason: '已受理编排运行',
          createdAt: '2028-02-06T10:15:00Z',
          updatedAt: '2028-02-06T10:15:00Z',
        }
        occs.unshift(started)
        return Response.json(started, { status: 200 })
      }
      const blocked: ScheduleOccurrence = {
        id: 'occ-m2',
        scheduleId,
        scheduledAt: null,
        requestedBy: 'operator',
        trigger: 'manual',
        state: 'blocked',
        reason: '节点维护中',
        blockedReason: '节点维护中',
        createdAt: '2028-02-06T10:16:00Z',
        updatedAt: '2028-02-06T10:16:00Z',
      }
      occs.unshift(blocked)
      return Response.json(blocked, { status: 201 })
    },
  })
  await screen.findByText(weekly.name)
  const row = () => within(screen.getByText(weekly.name).closest('tr')!)
  fireEvent.click(row().getByRole('button', { name: /更多/ }))
  fireEvent.click(await screen.findByRole('menuitem', { name: '立即执行' }))
  let modal = within(await screen.findByRole('dialog'))
  fireEvent.change(modal.getByRole('textbox'), { target: { value: '手工补跑' } })

  // 1. 204 无回执 -> 不提示成功，重试复用同一幂等键
  fireEvent.click(modal.getByRole('button', { name: '立即执行' }))
  await waitFor(() => expect(runWrites).toHaveLength(1))
  expect(await modal.findByText(/本次执行未获受理/)).toBeTruthy()

  // 2. 缺 workflowRunId 的不完整回执 -> 仍不提示成功，继续复用同一幂等键
  fireEvent.click(modal.getByRole('button', { name: '立即执行' }))
  await waitFor(() => expect(runWrites).toHaveLength(2))
  expect(runWrites[1].key).toBe(runWrites[0].key)
  expect(screen.queryByText('已手动触发一次运行')).toBeNull()

  // 3. 第三次拿到完整回执 -> 复用同一幂等键成功关闭弹窗
  fireEvent.click(modal.getByRole('button', { name: '立即执行' }))
  expect(await screen.findByText('已手动触发一次运行')).toBeTruthy()
  expect(runWrites[2].key).toBe(runWrites[0].key)
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())

  // 4. 新开弹窗同原因 -> 新意图使用新幂等键；返回 blocked 时刷新历史可见该受阻记录
  fireEvent.click(row().getByRole('button', { name: /更多/ }))
  fireEvent.click(await screen.findByRole('menuitem', { name: '立即执行' }))
  modal = within(await screen.findByRole('dialog'))
  fireEvent.change(modal.getByRole('textbox'), { target: { value: '手工补跑' } })
  fireEvent.click(modal.getByRole('button', { name: '立即执行' }))
  await waitFor(() => expect(runWrites).toHaveLength(4))
  expect(runWrites[3].key).toBeTruthy()
  expect(runWrites[3].key).not.toBe(runWrites[0].key)
  expect(await modal.findByText('节点维护中')).toBeTruthy()

  fireEvent.click(modal.getByRole('button', { name: '取消' }))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  fireEvent.click(row().getByRole('button', { name: '触发记录' }))
  const drawer = within(await screen.findByRole('dialog'))
  expect(await drawer.findByText('节点维护中')).toBeTruthy()
  expect(drawer.getByText('run-manual-01')).toBeTruthy()
})

it('下次执行按现场时区显示，键盘聚焦悬停同时展示计划时区与异区本机时间（页面设计「定时任务」 / D30）', async () => {
  // 现场 Pacific/Kiritimati (+14)、计划 Asia/Tokyo (+9)、本机 America/Los_Angeles (-8) 三区跨日：
  // 2028-01-30T21:49:00Z -> 现场 2028-01-31 11:49:00，计划 2028-01-31 06:49:00，本机 2028-01-30 13:49:00。
  const RealDTF = Intl.DateTimeFormat
  vi.spyOn(Intl, 'DateTimeFormat').mockImplementation(function (
    ...args: ConstructorParameters<typeof Intl.DateTimeFormat>
  ) {
    const inst = new RealDTF(...args)
    if (!args.length) {
      const origResolved = inst.resolvedOptions.bind(inst)
      inst.resolvedOptions = () => ({ ...origResolved(), timeZone: 'America/Los_Angeles' })
    }
    return inst
  } as unknown as typeof Intl.DateTimeFormat)
  mount({ site: 'Pacific/Kiritimati' })
  const row = (await screen.findByText(daily.name)).closest('tr')!
  const timeEl = within(row).getByText('2028-01-31 11:49:00')
  expect(timeEl.tagName).toBe('TIME')
  expect(timeEl.getAttribute('tabindex')).toBe('0')
  fireEvent.focus(timeEl)
  const tooltip = await screen.findByRole('tooltip')
  expect(tooltip.textContent).toContain('现场时区 · Pacific/Kiritimati')
  expect(tooltip.textContent).toContain('计划时区 · Asia/Tokyo')
  expect(tooltip.textContent).toContain('当地时间 2028-01-31 06:49:00')
  expect(tooltip.textContent).toContain('本机时间 2028-01-30 13:49:00（America/Los_Angeles）')
  expect(tooltip.textContent).toContain('UTC 2028-01-30 21:49:00')
})

it('现场时区晚到前点星期产生的时区提示在异步到达后清除，每周切星期同时清除过期时间校验错', async () => {
  const late = pendingResponse()
  mount({ site: late.promise })
  const dialog = await openForm()
  fireEvent.click(dialog.getByText('每周执行'))
  await select(dialog, '执行日', '周三')
  expect(await dialog.findByText('选择时区', { selector: '[data-field-error] *' })).toBeTruthy()

  late.resolve(Response.json({ site: { timezone: 'Pacific/Kiritimati' } }))
  await dialog.findByDisplayValue('2027-01-04 00:35')
  await waitFor(() => expect(dialog.queryByText('选择时区')).toBeNull())

  // 推进时钟使当前默认时间过期，触发校验错误后点周日联动顺延并清除错误
  vi.setSystemTime(new Date('2027-01-03T10:36:00Z'))
  fireEvent.change(dialog.getByLabelText(/任务名称/), { target: { value: '过期后切星期' } })
  await select(dialog, '编排模板', '节点检查 · 修订 5')
  await dialog.findByText('共 1 步（人工确认）')
  save(dialog)
  expect(await dialog.findByText('首次执行时间须晚于所选时区的当前时间。')).toBeTruthy()
  await select(dialog, '执行日', '周日')
  await waitFor(() => expect(dialog.getByDisplayValue('2027-01-10 00:35')).toBeTruthy())
  await waitFor(() =>
    expect(dialog.queryByText('首次执行时间须晚于所选时区的当前时间。')).toBeNull(),
  )
})

it('定时任务翻到第 2 页，按真实运行结果显示，触发记录独立翻页', async () => {
  const pages: string[] = []
  const cursors: string[] = []
  const latest = {
    id: 'launch',
    createdAt: once.createdAt,
    state: 'started',
    workflowRunId: 'workflow-failed',
    runState: 'failed',
  }
  const entry = { ...weekly, latest }
  mount({
    permissions: ['flow.workflow:read'],
    page: (params) => {
      expect(params.get('pageSize')).toBe('20')
      const p = params.get('page')!
      pages.push(p)
      return Response.json({
        items:
          p === '2'
            ? [entry]
            : Array.from({ length: 20 }, (_, i) => ({
                ...once,
                id: 'row-' + i,
                name: '计划-' + i,
              })),
        total: 21,
      })
    },
    detail: (schedule, params) => {
      const token = params.get('before') ?? ''
      cursors.push(token)
      const attempt = {
        scheduleId: schedule.id,
        trigger: 'manual',
        requestedBy: 'operator',
        reason: '手工启动',
        ...(token
          ? {
              id: 'earlier',
              state: 'blocked',
              blockedReason: '执行条件不符',
              createdAt: once.createdAt,
            }
          : latest),
      }
      return Response.json({ schedule, occurrences: [attempt], nextCursor: token ? '' : 'older' })
    },
  })
  await screen.findByText('计划-1')
  expect(screen.getAllByText('尚未触发')).toHaveLength(20)
  fireEvent.click(screen.getByRole('button', { name: '下一页' }))
  const name = await screen.findByRole('button', { name: weekly.name })
  const line = within(name.closest('tr')!)
  expect(line.getByText('失败')).toBeTruthy()
  expect(line.queryByText('已启动')).toBeNull()
  expect(cursors).toEqual([])
  fireEvent.click(name)
  const history = within(await screen.findByRole('dialog'))
  await history.findByText('节点检查 · 修订 2')
  expect(history.getByRole('tab', { name: '任务配置' }).getAttribute('aria-selected')).toBe('true')
  fireEvent.click(history.getByRole('tab', { name: '触发记录' }))
  await history.findByText('失败')
  expect(history.getByText(/触发时间/)).toBeTruthy()
  expect(history.getByText('手动触发').closest('tr')!.querySelector('time')?.dateTime).toBe(
    once.createdAt,
  )
  fireEvent.click(history.getByRole('button', { name: '下一页' }))
  await history.findByText('已阻断')
  expect(history.queryByText('失败')).toBeNull()
  fireEvent.click(history.getByRole('button', { name: '上一页' }))
  await history.findByText('失败')
  expect(pages).toEqual(['1', '2'])
  expect(cursors).toEqual(['', 'older', ''])
})

it('任务读取权限撤回时卸载触发抽屉，忽略尚未返回的记录', async () => {
  const reply = pendingResponse()
  const load = vi.fn(() => reply.promise)
  const client = mount({ detail: load })
  fireEvent.click(await screen.findByRole('button', { name: weekly.name }))
  await waitFor(() => expect(load).toHaveBeenCalledTimes(1))
  await act(async () => {
    client.setQueryData(authKeys.navigation('lab'), { environmentId: 'lab', permissions: [] })
  })
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(screen.queryByText(weekly.name)).toBeNull()
  await act(async () => {
    reply.resolve(
      Response.json({
        schedule: weekly,
        occurrences: [
          {
            scheduleId: weekly.id,
            id: 'old',
            trigger: 'manual',
            reason: '旧页面触发说明',
            state: 'blocked',
          },
        ],
      }),
    )
  })
  expect(screen.queryByText('旧页面触发说明')).toBeNull()
  expect(screen.queryByText(weekly.name)).toBeNull()
  expect(writes).toHaveLength(0)
})

it('切换账号立即关闭已完成任务的取消菜单，新账号不能操作他人的任务', async () => {
  const reply = pendingResponse()
  let called = 0
  const client = mount({
    page: () => (++called === 1 ? Response.json({ items: [once], total: 1 }) : reply.promise),
  })
  const first = within((await screen.findByText(once.name)).closest('tr')!)
  fireEvent.click(first.getByRole('button', { name: /更多/ }))
  expect(await screen.findByRole('menuitem', { name: '取消任务' })).toBeTruthy()
  await act(async () => {
    client.setQueryData(authKeys.me, { user: { id: 'reader' } })
  })
  await waitFor(() => expect(called).toBe(2))
  expect(screen.queryByText(once.name)).toBeNull()
  expect(screen.queryByText('取消任务')).toBeNull()
  await act(async () => {
    reply.resolve(Response.json({ items: [daily], total: 1 }))
  })
  const next = within((await screen.findByText(daily.name)).closest('tr')!)
  expect(screen.queryByText(once.name)).toBeNull()
  expect(next.queryByRole('button', { name: /更多/ })).toBeNull()
  expect(screen.queryByText('取消任务')).toBeNull()
  expect(cancels).toEqual([])
})

it('定时任务翻页时旧行禁用，返回末页后显示正确的任务', async () => {
  const second = pendingResponse()
  mount({
    permissions: ['flow.workflow:read'],
    page: (params) =>
      params.get('page') === '2' ? second.promise : Response.json({ items: [weekly], total: 21 }),
  })
  const task = await screen.findByRole('button', { name: weekly.name })
  fireEvent.click(screen.getByRole('button', { name: '下一页' }))
  await waitFor(() => expect((task as HTMLButtonElement).disabled).toBe(true))
  const records = within(task.closest('tr')!).getByRole('button', {
    name: '触发记录',
  }) as HTMLButtonElement
  expect(records.disabled).toBe(true)
  fireEvent.click(task)
  fireEvent.click(records)
  expect(screen.queryByRole('dialog')).toBeNull()
  await act(async () => second.resolve(Response.json({ items: [daily], total: 21 })))
  expect(await screen.findByRole('button', { name: daily.name })).toBeTruthy()
  expect(screen.queryByText(weekly.name)).toBeNull()
})

it('触发记录翻页时不重放、不进旧运行，出错后只重试当前页', async () => {
  const second = pendingResponse()
  const cursors: string[] = []
  mount({
    detail: (schedule, params) => {
      const cursor = params.get('before') ?? ''
      cursors.push(cursor)
      if (cursor)
        return cursors.length === 2 ? second.promise : Response.json({ schedule, occurrences: [] })
      const attempt = {
        scheduleId: schedule.id,
        trigger: 'manual',
        requestedBy: 'operator',
        createdAt: once.createdAt,
      }
      return Response.json({
        schedule,
        nextCursor: 'older',
        occurrences: [
          { ...attempt, id: 'hold', state: 'blocked', reason: '需要检查配置' },
          {
            ...attempt,
            id: 'start',
            state: 'started',
            workflowRunId: 'active-run',
            reason: '已受理编排运行',
          },
        ],
      })
    },
  })
  const line = within((await screen.findByText(weekly.name)).closest('tr')!)
  fireEvent.click(line.getByRole('button', { name: '触发记录' }))
  const history = within(await screen.findByRole('dialog'))
  await history.findByRole('link', { name: 'active-run' })
  fireEvent.click(history.getByRole('button', { name: '下一页' }))
  await waitFor(() => expect(history.queryByRole('link', { name: 'active-run' })).toBeNull())
  expect(history.getByText('active-run')).toBeTruthy()
  expect((history.getByRole('button', { name: '重放' }) as HTMLButtonElement).disabled).toBe(true)
  await act(async () =>
    second.resolve(Response.json({ error: { message: '未读取到触发记录' } }, { status: 503 })),
  )
  const retry = await history.findByRole('button', { name: '重试' })
  expect(history.queryByText('active-run')).toBeNull()
  fireEvent.click(retry)
  await history.findByText('还没有触发记录')
  expect(cursors).toEqual(['', 'older', 'older'])
  expect(runWrites).toHaveLength(0)
})

it('任务改版后可逐版查看原记录，旧计划不可重放，切换时从各自第一页开始', async () => {
  const calls: string[] = []
  mount({
    detail: (schedule, params) => {
      const id = schedule.id
      const token = params.get('before') ?? ''
      calls.push(id + ':' + token)
      const old = id !== weekly.id
      return Response.json({
        schedule: old ? { ...schedule, state: 'cancelled', nextRunAt: null } : schedule,
        previousScheduleId: id === weekly.id ? daily.id : id === daily.id ? once.id : undefined,
        occurrences: [
          {
            id: 'hold-' + id,
            scheduleId: id,
            trigger: 'manual',
            requestedBy: 'operator',
            state: 'blocked',
            reason: token ? '第二页记录' : schedule.name + '的记录',
            createdAt: schedule.createdAt,
            updatedAt: schedule.updatedAt,
          },
        ],
        nextCursor: old || token ? undefined : 'cursor-current',
      })
    },
  })
  const row = within((await screen.findByText(weekly.name)).closest('tr')!)
  fireEvent.click(row.getByRole('button', { name: '触发记录' }))
  const history = within(await screen.findByRole('dialog'))
  const go = async (name: string) => fireEvent.click(await history.findByRole('button', { name }))
  await go('下一页')
  await history.findByText('第二页记录')
  await go('上一版计划')
  await history.findByText(daily.name + '的记录')
  expect(history.queryByText('第二页记录')).toBeNull()
  expect(history.queryByRole('columnheader', { name: /计划时间/ })).toBeNull()
  expect(history.queryByRole('columnheader', { name: '编排运行' })).toBeNull()
  expect(history.queryByRole('button', { name: '重放' })).toBeNull()
  fireEvent.click(history.getByRole('tab', { name: '任务配置' }))
  expect(history.getByText('已取消')).toBeTruthy()
  expect(history.getByText('每日 06:49')).toBeTruthy()
  fireEvent.click(history.getByRole('tab', { name: '触发记录' }))
  await go('上一版计划')
  await history.findByText(once.name + '的记录')
  expect(history.queryByRole('button', { name: '上一版计划' })).toBeNull()
  expect(history.queryByRole('button', { name: '重放' })).toBeNull()
  await go('下一版计划')
  await history.findByText(daily.name + '的记录')
  await go('返回当前计划')
  await history.findByText(weekly.name + '的记录')
  expect((history.getByRole('button', { name: '重放' }) as HTMLButtonElement).disabled).toBe(false)
  expect(calls).toEqual([
    'weekly:',
    'weekly:cursor-current',
    'daily:',
    'once:',
    'daily:',
    'weekly:',
  ])
  expect(runWrites).toHaveLength(0)
})

it('历史计划读取失败或延迟返回也能回到当前计划，只读用户看不到重放', async () => {
  const late = pendingResponse()
  let attempts = 0
  mount({
    permissions: ['flow.workflow:read'],
    detail: (schedule) => {
      if (schedule.id === daily.id) {
        attempts++
        return attempts === 1
          ? Response.json({ error: { message: '读取失败' } }, { status: 503 })
          : late.promise
      }
      return Response.json({ schedule, occurrences: [], previousScheduleId: daily.id })
    },
  })
  fireEvent.click(await screen.findByRole('button', { name: weekly.name }))
  const panel = within(await screen.findByRole('dialog'))
  fireEvent.click(await panel.findByRole('button', { name: '上一版计划' }))
  fireEvent.click(await panel.findByRole('button', { name: '重试' }))
  await waitFor(() => expect(attempts).toBe(2))
  fireEvent.click(panel.getByRole('button', { name: '返回当前计划' }))
  await panel.findByText('每周一 00:15')
  await act(async () =>
    late.resolve(Response.json({ schedule: { ...daily, state: 'cancelled' }, occurrences: [] })),
  )
  expect(panel.queryByText('每日 06:49')).toBeNull()
  expect(panel.queryByText('历史计划')).toBeNull()
  expect(panel.queryByRole('button', { name: '重放' })).toBeNull()
})

it('选择修订时只取所选版本，先选的详情迟到也不能覆盖新选择', async () => {
  const late = pendingResponse()
  const newer = { ...template, revision: 6 }
  const read = vi.fn((row: typeof template) =>
    row.revision === 6 ? late.promise : Response.json(row),
  )
  mount({ templates: [newer, template], readRevision: read })
  const dialog = await openForm()
  fireEvent.change(dialog.getByLabelText(/任务名称/), { target: { value: '固定较早的修订' } })
  expect(vi.mocked(fetch).mock.calls.some(([url]) => String(url).includes('/workflows'))).toBe(
    false,
  )
  await select(dialog, '编排模板', '节点检查 · 修订 6')
  await dialog.findByText('正在读取所选修订…')
  expect((dialog.getByRole('button', { name: '创建' }) as HTMLButtonElement).disabled).toBe(true)
  // 读取提示可先于查询发出。确认第一次请求确实在途，才切换修订。
  await waitFor(() => expect(read.mock.calls.map(([t]) => t.revision)).toEqual([6]))
  await select(dialog, '编排模板', '节点检查 · 修订 5')
  await dialog.findByText('共 1 步（人工确认）')
  await act(async () => late.resolve(Response.json(newer)))
  save(dialog)
  await screen.findByText('定时任务已创建')
  expect(writes.map((w) => w.body.revision)).toEqual([5])
  expect(read.mock.calls.map(([t]) => t.revision)).toEqual([6, 5])
  expect(
    vi.mocked(fetch).mock.calls.some(([url]) => String(url).split('?')[0].endsWith('/workflows')),
  ).toBe(false)
})

it('详情回错版本时保留草稿，必须重读同一修订才能提交', async () => {
  const read = vi
    .fn()
    .mockImplementationOnce(() => Response.json({ ...template, revision: 6 }))
    .mockImplementation(() => Response.json(template))
  mount({ readRevision: read })
  const dialog = await openForm()
  fireEvent.change(dialog.getByLabelText(/任务名称/), { target: { value: '修订检查' } })
  await select(dialog, '编排模板', '节点检查 · 修订 5')
  await dialog.findByText('无法核对所选模板修订，请重新读取')
  save(dialog)
  expect(writes).toHaveLength(0)
  fireEvent.click(dialog.getByRole('button', { name: '重试' }))
  await dialog.findByText('共 1 步（人工确认）')
  save(dialog)
  await screen.findByText('定时任务已创建')
  expect(writes[0].body).toMatchObject({ name: '修订检查', revision: 5 })
  expect(read).toHaveBeenCalledTimes(2)
})

it('含等待工程验收的修订在候选里说明限制并禁止选择', async () => {
  const read = vi.fn()
  mount({
    templates: [
      {
        ...template,
        spec: { ...template.spec, steps: [{ key: 'plan', kind: 'wait_acceptance', after: [] }] },
      },
    ],
    readRevision: read,
  })
  const dialog = await openForm()
  fireEvent.mouseDown(dialog.getByRole('combobox', { name: /编排模板/ }))
  const row = await screen.findByText('节点检查 · 修订 5')
  await screen.findByText(/需在启动时选择交付工程，无法定时执行/)
  fireEvent.click(row)
  expect(read).not.toHaveBeenCalled()
  expect(writes).toHaveLength(0)
})

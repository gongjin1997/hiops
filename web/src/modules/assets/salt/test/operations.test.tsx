import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { fieldEl } from '@/testing/field'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider, useParams } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { ConfirmProvider } from '@/kit'
import L from '../../inspection/messages.json'
import {
  NodesInspectionSection,
  NodesSaltSection,
  type SaltSection,
} from '../../sections/NodesSaltInspectSection'
import * as util from '../../util'
import M from '../messages.json'

const rights = ['node.agent:read', 'cmdb.asset:read', 'node.salt:write', 'node.inspect:execute']
const id = 'b'.repeat(32)
const base = '/console/env/lab/assets/nodes/salt/'
const master = {
  id: 10,
  address: '192.0.2.100',
  revision: 3,
  endpoint: 'https://master.invalid',
  username: 'tester',
  running: 'ok',
}
const host = {
  assetId: 'h1',
  masterId: 10,
  masterIp: master.address,
  minionId: 'one',
  bindingVersion: 'v1',
  hostName: 'web-one',
  hostIp: '192.0.2.1',
}
const second = {
  ...host,
  assetId: 'h2',
  hostName: 'web-two',
  hostIp: '192.0.2.2',
  minionId: 'two',
  bindingVersion: 'v2',
}
const file = {
  assetId: 'h1',
  source: 'salt://file/app.txt',
  destination: '/opt/hiops/files/app.txt',
  bindingVersion: 'v1',
  masterRevision: 3,
  ruleVersion: 'r1',
  sha256: 'a'.repeat(64),
}
const other = { ...file, assetId: 'h2', ruleVersion: 'r2', bindingVersion: 'v2' }
const hosts = [host, second].map((h, i) => ({
  ...h,
  binding: String(i + 1).repeat(64),
  channel: 'salt',
}))
const job = {
  jobId: id,
  envId: 'lab',
  source: file.source,
  destination: file.destination,
  backup: true,
  createdAt: '2026-12-21T10:00:00Z',
  status: 'pending',
  items: [{ ...file, ...host, state: 'ready', backupStatus: 'pending' }],
}
const done = {
  ...job,
  status: 'succeeded',
  items: [
    {
      ...job.items[0],
      state: 'succeeded',
      backupStatus: 'succeeded',
      backupPath: file.destination + '.20261220093000',
      backupSha256: 'e'.repeat(64),
    },
  ],
}
const denied = (status: number) =>
  Response.json({ error: { code: 'FORBIDDEN', message: 'do-not-display' } }, { status })
const accepted = () => Response.json(job, { status: 202 })
const inspect = (rows: object[]) =>
  Response.json({ envId: 'lab', inspectedAt: job.createdAt, items: rows, total: rows.length })
const receipt = 'managed-files/jobs/' + id
const post = 'managed-files/dispatch'
type Call = { path: string; method: string; key?: string | null; body?: Record<string, unknown> }
type Handler = (call: Call) => Response | Promise<Response> | undefined
function Route() {
  const { section, env } = useParams()
  if (section === 'inspection') return <NodesInspectionSection env={env!} />
  return <NodesSaltSection env={env!} section={section as SaltSection} />
}

function mount(path: string, reply: Handler = () => undefined, prod = false, grant = rights) {
  const calls: Call[] = []
  const qc = new QueryClient({
    defaultOptions: { queries: { staleTime: Infinity, retry: false }, mutations: { retry: false } },
  })
  qc.setQueryData(authKeys.me, { user: { id: 'reader', subjectType: 'user' } })
  qc.setQueryData(envKeys.list, [
    { id: 'lab', name: '一号区', class: prod ? 'production' : 'staging' },
  ])
  const nav = (perms: string[]) =>
    qc.setQueryData(authKeys.navigation('lab'), {
      environmentId: 'lab',
      permissions: rights,
      envPermissions: perms,
    })
  nav(grant)
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: string, init: RequestInit) => {
      const path = new URL(input, 'https://ui.invalid').pathname.split('/salt/')[1]
      const call = {
        path,
        method: init.method || 'GET',
        body: init.body && JSON.parse(String(init.body)),
        key: new Headers(init.headers).get('Idempotency-Key'),
      }
      calls.push(call)
      const answer = reply(call)
      if (answer) return answer
      if (path === 'masters') return Response.json({ items: [master] })
      if (path === 'bindings') return Response.json({ items: [host, second] })
      if (path === 'managed-files') return Response.json({ items: [file, other] })
      if (path === 'inspect' && call.body.mode === 'candidates') return inspect(hosts)
      if (path === receipt) return Response.json(done)
      if (path === post) return accepted()
      return denied(404)
    }),
  )
  const router = createMemoryRouter(
    [{ path: '/console/env/:env/assets/nodes/salt/:section', element: <Route /> }],
    { initialEntries: [base + path] },
  )
  render(
    <TestShell>
      <QueryClientProvider client={qc}>
        <ConfirmProvider>
          <RouterProvider router={router} />
        </ConfirmProvider>
      </QueryClientProvider>
    </TestShell>,
  )
  return { qc, router, calls, nav, sent: () => calls.filter((c) => c.path === post) }
}

const button = (name: string) => screen.findByRole('button', { name })
const click = async (name: string) => fireEvent.click(await button(name))
const choose = async () => {
  const row = (await screen.findByText(host.hostName)).closest('tr')!
  fireEvent.click(within(row).getByRole('button', { name: M.dispatch }))
  fireEvent.click(await screen.findByRole('checkbox', { name: /选择分发目标 h1/ }))
}
const review = async () => {
  const drawer = screen.getByRole('dialog')
  fireEvent.click(within(drawer).getByRole('button', { name: M.dispatch }))
  return button(M.send)
}
beforeEach(() => {
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

it('两台各用本机版本，生产必须按环境名确认，连续点击仅一次，重开原作业不重发', async () => {
  const multi = {
    ...job,
    items: [job.items[0], { ...second, ...other, state: 'accepted', backupStatus: 'pending' }],
  }
  const { sent, router } = mount(
    'files',
    (c) =>
      c.path === post
        ? Response.json(multi, { status: 202 })
        : c.path === receipt
          ? Response.json({
              ...multi,
              status: 'unknown',
              items: [
                { ...multi.items[1], state: 'unknown', backupStatus: 'unknown' },
                done.items[0],
              ],
            })
          : undefined,
    true,
  )
  await choose()
  fireEvent.click(screen.getByRole('checkbox', { name: /选择分发目标 h2/ }))
  const submit = await review()
  expect(submit.hasAttribute('disabled')).toBe(true)
  fireEvent.change(document.getElementById('type-to-confirm')!, { target: { value: '一号区' } })
  fireEvent.click(submit)
  fireEvent.click(submit)
  await screen.findByText(M.unverified)
  expect(router.state.location.search).toBe('?jobId=' + id)
  expect(sent()).toHaveLength(1)
  expect(sent()[0].key).toBeTruthy()
  expect(sent()[0].body).toEqual({
    backup: true,
    confirmEnvironment: '一号区',
    targets: [
      { assetId: 'h1', bindingVersion: 'v1', masterRevision: 3, ruleVersion: 'r1' },
      { assetId: 'h2', bindingVersion: 'v2', masterRevision: 3, ruleVersion: 'r2' },
    ],
  })
  await act(() => router.navigate(base + 'files'))
  await click(M.lookup)
  fireEvent.change(fieldEl('jobId')!, { target: { value: id } })
  await click(M.lookupGo)
  await screen.findByText(M.unverified)
  expect(sent()).toHaveLength(1)
})

it('受理响应丢失时选择锁定，用原请求重试，按号核对和导出，复查失权撤下旧结果', async () => {
  let tries = 0,
    checks = 0
  const exportCsv = vi.spyOn(util, 'downloadCsv').mockImplementation(() => {})
  const { sent, calls } = mount('files', (c) => {
    if (c.path === post && !tries++) throw new Error('offline')
    if (c.path === 'inspect' && c.body?.mode === 'check')
      return checks++
        ? denied(403)
        : inspect([{ ...hosts[0], status: 'ok', fileStatus: 'unchecked' }])
  })
  await choose()
  fireEvent.click(await review())
  await screen.findByText(M.uncertain)
  expect(screen.getByRole('checkbox', { name: M.backup }).hasAttribute('disabled')).toBe(true)
  await click(M.retry)
  await screen.findByText(done.items[0].backupSha256)
  expect(sent()).toHaveLength(2)
  expect(sent()[0]).toEqual(sent()[1])
  expect(sent()[0].body).not.toHaveProperty('confirmEnvironment')
  fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: M.check }))
  await screen.findByText('未核对')
  expect(calls.find((c) => c.body?.mode === 'check')?.body).toEqual({
    mode: 'check',
    targets: [{ assetId: 'h1', binding: hosts[0].binding }],
    file: { ruleVersion: 'r1' },
  })
  await click(M.export)
  expect(exportCsv.mock.calls[0][2][0]).toEqual(expect.arrayContaining([id, 'h1', 'r1', '未核对']))
  await click(M.recheck)
  await waitFor(() => expect(checks).toBe(2))
  await waitFor(() => expect(screen.queryByText(M.export)).toBeNull())
  expect(screen.queryByText('do-not-display')).toBeNull()
})

it.each([401, 403, 409, 422])('拒绝 %i 不产生进度或内部信息', async (status) => {
  const { sent, calls } = mount('files', (c) => (c.path === post ? denied(status) : undefined))
  await choose()
  fireEvent.click(await review())
  await screen.findByText(
    status === 409 ? M.conflict : status === 422 ? M.rejected : M.noPermission,
  )
  expect(sent()).toHaveLength(1)
  expect(calls.some((c) => c.path === receipt)).toBe(false)
  expect(screen.queryByText('do-not-display')).toBeNull()
})

it('确认期间规则换版不提交，保留原资产标识', async () => {
  let changed = false
  const { sent } = mount('files', (c) =>
    changed && c.path === 'managed-files'
      ? Response.json({ items: [{ ...file, ruleVersion: 'new' }, other] })
      : undefined,
  )
  await choose()
  const button = await review()
  changed = true
  fireEvent.click(button)
  await screen.findByText(M.changed)
  expect(sent()).toHaveLength(0)
})

it('撤权后不处理迟到的受理结果，恢复后不自动提交', async () => {
  let resolve!: (v: Response) => void
  const delay = new Promise<Response>((r) => {
    resolve = r
  })
  const { nav, router, calls, sent } = mount('files', (c) => (c.path === post ? delay : undefined))
  await choose()
  fireEvent.click(await review())
  await waitFor(() => expect(sent()).toHaveLength(1))
  act(() => {
    nav(['node.agent:read'])
  })
  await act(async () => {
    resolve(accepted())
    await delay
  })
  await waitFor(() => expect(screen.queryByText(M.lookup)).toBeNull())
  expect(router.state.location.search).not.toContain(id)
  expect(calls.some((c) => c.path === receipt)).toBe(false)
  act(() => {
    nav(rights)
  })
  // 地址里还留着分发参数，恢复权限后抽屉重新打开，页面按钮在它后面
  await screen.findByRole('button', { name: M.lookup, hidden: true })
  expect(sent()).toHaveLength(1)
})

it('迟回不覆盖新编号，拒绝异号和格式非法的查询', async () => {
  const next = 'c'.repeat(32)
  let release!: (response: Response) => void
  const late = new Promise<Response>((r) => {
    release = r
  })
  const { router, calls } = mount('files?jobId=' + id, (c) =>
    c.path === receipt ? late : c.path.endsWith(next) ? Response.json(done) : undefined,
  )
  await waitFor(() => expect(calls.some((c) => c.path === receipt)).toBe(true))
  await act(() => router.navigate(base + 'files?jobId=' + next))
  await screen.findByText(M.wrongJob)
  await act(async () => {
    release(Response.json(done))
    await late
  })
  expect(screen.queryByText(done.items[0].backupSha256)).toBeNull()
  await act(() => router.navigate(base + 'files?jobId=bad'))
  await screen.findByText(M.invalidId)
  expect(calls.some((c) => c.path.endsWith('/bad'))).toBe(false)
})

it('主控按当前修订扫描，失败的连接不会报成功', async () => {
  const { calls } = mount('masters', (c) =>
    c.path === 'masters/10/scan'
      ? Response.json({
          id: 10,
          revision: 3,
          status: 'fail',
          running: 'fail',
        })
      : undefined,
  )
  await click(M.scan)
  fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: M.scan }))
  await screen.findByText(M.scanFail)
  expect(screen.queryByText(M.scanOk)).toBeNull()
  expect(calls.find((c) => c.path.endsWith('/scan'))).toMatchObject({
    method: 'POST',
    body: { revision: 3 },
  })
})

it('主控编辑原身份不回填凭据，原修订提交，409 保留输入', async () => {
  const { calls } = mount('masters', (c) => (c.path === 'masters/10' ? denied(409) : undefined))
  await click(M.edit)
  const drawer = screen.getByRole('dialog')
  expect((fieldEl('password') as HTMLInputElement).value).toBe('')
  fireEvent.click(within(drawer).getByRole('button', { name: '保存' }))
  await screen.findByText(M.expiredMaster)
  expect(calls.find((c) => c.method === 'PUT')?.body).toEqual({
    revision: 3,
    endpoint: master.endpoint,
    username: master.username,
    address: master.address,
  })
  expect(screen.getByDisplayValue(master.username)).toBeTruthy()
  expect(screen.queryByText('do-not-display')).toBeNull()
})

it('检查应答只提交所选 Minion 的候选 binding，不附加文件或分发请求', async () => {
  const { calls, sent } = mount(
    'bindings',
    (c) =>
      c.body?.mode === 'check'
        ? inspect([{ ...hosts[1], status: 'ok', fileStatus: 'unchecked' }])
        : undefined,
    false,
    rights.filter((r) => r !== 'node.salt:write'),
  )
  await screen.findByText(second.hostName)
  await click(M.reply)
  const drawer = screen.getByRole('dialog')
  fireEvent.mouseDown(within(drawer).getByRole('combobox'))
  fireEvent.click((await screen.findAllByText(/web-two.*192\.0\.2\.2.*two/)).at(-1)!)
  fireEvent.click(within(drawer).getByRole('button', { name: M.checkNow }))
  await screen.findByText('正常')
  expect(calls.find((c) => c.body?.mode === 'check')?.body).toEqual({
    mode: 'check',
    targets: [{ assetId: 'h2', binding: hosts[1].binding }],
  })
  expect(sent()).toHaveLength(0)
})

it('撤权时，即使总权限未变，旧确认也不能提交', async () => {
  const { nav, sent } = mount('files')
  await choose()
  const submit = await review()
  act(() => {
    nav(rights.filter((r) => r !== 'node.salt:write'))
  })
  await waitFor(() => expect(screen.queryByText(M.lookup)).toBeNull())
  fireEvent.click(submit)
  await act(async () => {})
  expect(sent()).toHaveLength(0)
})

it('关闭备份需明确确认，未成功作业显示失败且可复查', async () => {
  const failed = {
    ...job,
    backup: false,
    status: 'failed',
    items: [{ ...job.items[0], backupStatus: 'skipped', state: 'failed' }],
  }
  const { sent } = mount('files', (c) =>
    c.path === post
      ? Response.json(failed, { status: 202 })
      : c.path === receipt
        ? Response.json(failed)
        : undefined,
  )
  await choose()
  fireEvent.click(screen.getByRole('checkbox', { name: M.backup }))
  expect(screen.getByText(M.overwrite)).toBeTruthy()
  fireEvent.click(await review())
  await screen.findByText(M.backups.skipped)
  expect(sent()[0].body?.backup).toBe(false)
  expect(screen.getAllByText(M.summary.failed)).toHaveLength(2)
  expect(screen.queryByText(M.summary.succeeded)).toBeNull()
})

it('非管理成员按号访问不查作业、不显示分发，独立巡检仍能检查该规则', async () => {
  const { calls } = mount(
    'files?jobId=' + id,
    (c) =>
      c.body?.mode === 'check'
        ? inspect([{ ...hosts[0], status: 'ok', fileStatus: 'mismatch' }])
        : undefined,
    false,
    rights.filter((r) => r !== 'node.salt:write'),
  )
  const row = (await screen.findByText(host.hostName)).closest('tr')!
  expect(screen.queryByText(M.lookup)).toBeNull()
  expect(screen.queryByText(M.dispatch)).toBeNull()
  fireEvent.click(within(row).getByRole('button', { name: M.check }))
  await click(M.checkNow)
  await screen.findByText('不一致')
  expect(calls.some((c) => c.path === receipt || c.path === post)).toBe(false)
})

it('巡检不一致按原环境、主机和规则进入分发选择，跳转本身不提交', async () => {
  const { router, sent } = mount('inspection', (c) => {
    if (c.path === 'inspect')
      return inspect([
        c.body?.mode === 'check' ? { ...hosts[0], status: 'ok', fileStatus: 'mismatch' } : hosts[0],
      ])
    if (c.path === 'managed-files') return Response.json({ items: [file] })
  })
  await click(L.start)
  const form = within(await screen.findByRole('dialog'))
  fireEvent.click(await form.findByRole('checkbox', { name: L.digest }))
  fireEvent.click(form.getByText(L.rule))
  fireEvent.mouseDown(await form.findByRole('combobox', { name: L.rule }))
  fireEvent.click((await screen.findAllByText(file.destination)).at(-1)!)
  fireEvent.click(form.getByRole('button', { name: L.submit }))
  const link = await screen.findByRole('link', { name: M.dispatch })
  expect(link.getAttribute('href')).toBe(base + 'files?assetId=h1&ruleVersion=r1')
  fireEvent.click(link)
  await screen.findByRole('checkbox', { name: /选择分发目标 h1/ })
  expect(router.state.location.pathname).toBe(base + 'files')
  expect(sent()).toHaveLength(0)
})

it('服务端改归属或候选阻断时不能送检旧 Minion，也没有导出', async () => {
  const { calls } = mount('files', (c) =>
    c.body?.mode === 'candidates' ? inspect([{ ...hosts[0], minionId: 'different' }]) : undefined,
  )
  const row = (await screen.findByText(host.hostName)).closest('tr')!
  fireEvent.click(within(row).getByRole('button', { name: M.check }))
  await click(M.checkNow)
  await screen.findByText(M.changed)
  expect(calls.some((c) => c.body?.mode === 'check')).toBe(false)
  expect(screen.queryByText(M.export)).toBeNull()
})

it('编辑主控变更身份必须重新输入凭据，错号扫描不报成功', async () => {
  const { calls } = mount('masters', (c) =>
    c.path.endsWith('/scan')
      ? Response.json({ id: 11, revision: 3, status: 'ok', running: 'ok' })
      : undefined,
  )
  await click(M.edit)
  fireEvent.change(fieldEl('username')!, { target: { value: 'new-user' } })
  fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: '保存' }))
  await waitFor(() => expect(fieldEl('password')?.getAttribute('aria-invalid')).toBe('true'))
  expect(calls.some((c) => c.method === 'PUT')).toBe(false)
  fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: '取消' }))
  await click(M.scan)
  fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: M.scan }))
  await screen.findByText(M.invalid)
  expect(screen.queryByText(M.scanOk)).toBeNull()
})

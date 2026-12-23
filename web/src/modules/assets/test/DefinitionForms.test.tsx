import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import { TestShell } from '@/testing/shell'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { msg } from '@/i18n'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { ApiError } from '@/lib/request/errors'
import { definitionIssues, hostList } from '../definitionForm'
import { Component } from '../routes'
import L from '../definitionMessages.json'

const P = msg.assets.processes
const G = msg.assets.groups
const H = msg.assets.hostPicker
const read = 'cmdb.asset:read'
const processWrite = 'cmdb.asset:write'
const groupWrite = 'cmdb.model:write'
const permissions = [read, processWrite, groupWrite]
const req = 'req_3f9c2a1e4d6b708192a3b4c5'
const hidden = 'private-marker'
const route = (env: string, page: string) => '/console/env/' + env + '/assets/' + page
const endpoint = (env: string, page: string) =>
  '/api/v1/environments/' + env + '/cmdb/' + (page === 'groups' ? 'dynamic-groups' : 'processes')
const hosts = ['south', 'north'].map((hostName, i) => ({
  hostName,
  id: 'h' + i,
  lifecycleStatus: 'active',
  address: '192.0.2.' + (i + 1),
  regionCode: i ? 'B' : 'A',
  businessGroup: i ? 'orange' : 'blue',
  topologyNode: i ? 'r2' : 'r1',
}))
const process = {
  id: 'same',
  name: 'demo',
  processName: 'worker',
  port: 8080,
  workDir: '/tmp/demo',
  hostNames: ['north', 'south'],
}
const group = {
  id: 'same',
  name: 'pool',
  matchField: 'hostName',
  matchPattern: 'no',
  description: 'memo',
  matchedHosts: ['north'],
}
const cases = [
  { page: 'processes', edit: false },
  { page: 'processes', edit: true },
  { page: 'groups', edit: false },
  { page: 'groups', edit: true },
] as const
type Page = (typeof cases)[number]['page']
type Write = { url: string; method: string; data: Record<string, unknown> }
const failure = (
  status: number,
  details: unknown = {},
  code = status === 422 ? 'VALIDATION_FAILED' : 'ERROR',
) => Response.json({ error: { code, message: hidden, details }, requestId: hidden }, { status })
const rejected = (fields: string[]) =>
  failure(422, { fields: fields.map((field) => ({ field, message: hidden })) })
const success = ({ method, data }: Write) =>
  Response.json(
    { ...data, id: method === 'POST' ? 'added' : 'same' },
    { status: method === 'POST' ? 201 : 200 },
  )

function mount(
  page: Page,
  options: {
    grants?: string[]
    row?: object
    navEnv?: string
    save?: (write: Write, n: number) => Response | Promise<Response>
  } = {},
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(
    envKeys.list,
    ['lab', 'other'].map((id) => ({ id, name: id, class: 'development' })),
  )
  for (const env of ['lab', 'other'])
    client.setQueryData(authKeys.navigation(env), {
      environmentId: options.navEnv ?? env,
      permissions: options.grants ?? permissions,
    })
  const writes: Write[] = []
  const reads: string[] = []
  vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
    if (init.method !== 'GET') {
      const write = { url, method: init.method!, data: JSON.parse(String(init.body)) }
      writes.push(write)
      return options.save?.(write, writes.length) ?? success(write)
    }
    reads.push(url)
    if (url.endsWith('/hosts')) return Response.json({ items: hosts })
    if ([endpoint('lab', page), endpoint('other', page)].includes(url)) {
      return Response.json({ items: [options.row ?? (page === 'groups' ? group : process)] })
    }
    throw new Error(url)
  })
  const router = createMemoryRouter(
    [{ path: '/console/env/:env/assets/*', element: <Component /> }],
    { initialEntries: [route('lab', page)] },
  )
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </TestShell>,
  )
  return {
    writes,
    reads,
    client,
    go: () =>
      act(async () => {
        await router.navigate(route('other', page))
      }),
  }
}

const button = (name: string) => screen.getByRole<HTMLButtonElement>('button', { name })
const click = (name: string) => fireEvent.click(button(name))
const input = (name: string) => screen.getByRole<HTMLInputElement>('textbox', { name })
const change = (field: HTMLElement, value: string) => fireEvent.change(field, { target: { value } })
const port = () => screen.getByRole<HTMLInputElement>('spinbutton')
const field = () => screen.getByRole<HTMLInputElement>('combobox', { name: G.field })
const save = () => click(msg.common.save)
const clean = () => expect(document.body.innerHTML).not.toContain(hidden)
async function open(page: Page, edit: boolean) {
  const labels = msg.assets[page]
  fireEvent.click(await screen.findByRole('button', { name: edit ? labels.edit : labels.add }))
  await screen.findByRole('dialog')
  return input(labels.name)
}
async function setup(page: Page, edit: boolean) {
  const name = await open(page, edit)
  change(name, '  draft  ')
  if (page === 'processes') {
    change(input(P.process), ' run ')
    change(input(P.dir), ' /logs ')
    change(port(), '4321')
    if (!edit) {
      click(H.choose)
      for (const host of ['north', 'south'])
        fireEvent.click(await screen.findByRole('checkbox', { name: '选择 ' + host }))
      click('确定')
      await screen.findByRole('button', { name: H.change })
    }
  } else {
    change(input(G.op + ' · ' + G.pattern), ' NO ')
    change(input(G.description), ' note ')
  }
  return name
}

let user: ReturnType<typeof userEvent.setup>
beforeEach(() => {
  user = userEvent.setup()
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

it.each(cases)(
  '$page 编辑=$edit 按原字段路径显示多个错误，保稿后键盘重提并刷新',
  async ({ page, edit }) => {
    const proc = page === 'processes'
    const labels = msg.assets[page]
    // Same field paths as the catalog's four 422 responses, deliberately out of display order.
    const { writes, reads } = mount(page, {
      save: (w, n) =>
        n === 1
          ? rejected(proc ? ['hostNames[1]', 'port', 'name'] : ['matchField', 'name'])
          : success(w),
    })
    const name = await setup(page, edit)
    save()
    await screen.findByText(proc ? L.requiredProcess : L.requiredGroup)
    await waitFor(() => expect(document.activeElement).toBe(name))
    expect(name.value).toBe('  draft  ')
    expect(writes).toHaveLength(1)
    expect(writes[0]).toEqual({
      method: edit ? 'PUT' : 'POST',
      url: endpoint('lab', page) + (edit ? '/same' : ''),
      data: proc
        ? {
            name: 'draft',
            processName: 'run',
            port: 4321,
            workDir: '/logs',
            hostNames: ['north', 'south'],
          }
        : { name: 'draft', matchField: 'hostName', matchPattern: 'NO', description: 'note' },
    })
    if (proc) {
      expect(screen.getByText(/第 2 项/)).toBeTruthy()
      expect(input(P.dir).value).toBe(' /logs ')
      expect(port().value).toBe('4321')
    } else expect(input(G.description).value).toBe(' note ')
    clean()
    change(name, 'updated')
    await waitFor(() =>
      expect(screen.queryByText(proc ? L.requiredProcess : L.requiredGroup)).toBeNull(),
    )
    expect(screen.getByText(proc ? L.port : L.matchField)).toBeTruthy()
    if (proc) {
      change(port(), '65535')
      click(H.removeOne('south'))
    } else {
      fireEvent.mouseDown(field())
      fireEvent.click(await screen.findByText(L.labels.address))
    }
    name.focus()
    await user.keyboard('{Enter}')
    await screen.findByText(labels.saved)
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(writes).toHaveLength(2)
    expect(writes[1].url).toBe(writes[0].url)
    expect(writes[1].data).toEqual({
      ...writes[0].data,
      name: 'updated',
      ...(proc ? { port: 65535, hostNames: ['north'] } : { matchField: 'address' }),
    })
    expect(reads.filter((p) => p === endpoint('lab', page))).toHaveLength(2)
  },
)

it.each(cases)(
  '$page 编辑=$edit 内部错误只提供短号和完整编号复制，保稿后可重新保存',
  async ({ page, edit }) => {
    const writeText = vi.fn().mockResolvedValue(undefined)
    vi.spyOn(navigator, 'clipboard', 'get').mockReturnValue({ writeText } as unknown as Clipboard)
    const { writes } = mount(page, {
      save: (w, n) =>
        n === 1
          ? failure(
              500,
              { requestId: req, fields: [{ field: 'name', message: hidden }] },
              'INTERNAL_ERROR',
            )
          : success(w),
    })
    const name = await open(page, edit)
    change(name, 'working')
    save()
    await screen.findByText(msg.common.errors.requestFailed('3f9c2a1e'))
    expect(name.value).toBe('working')
    expect(document.body.textContent).not.toContain(req)
    clean()
    // 表单出错后会把焦点移到错误提示上；先等它移完，否则按键可能落到提示上而不是复制按钮。
    const copy = button(msg.common.errors.copyRequestId)
    await waitFor(() => expect(document.activeElement).toBe(copy.closest("[tabindex='-1']")))
    copy.focus()
    await user.keyboard('{Enter}')
    expect(writeText).toHaveBeenCalledWith(req)
    expect(writes).toHaveLength(1)
    save()
    await screen.findByText(msg.assets[page].saved)
    expect(writes).toEqual([writes[0], writes[0]])
  },
)

it.each([
  [400, {}, L.failed],
  [403, {}, L.denied],
  [404, {}, L.missing],
  [409, {}, L.conflict],
  [422, { fields: [{ field: 'id', message: hidden }] }, L.other],
  [422, { fields: 'bad' }, L.other],
  [500, {}, msg.common.errors.internal],
  [500, { requestId: 'hiops_pat_private-marker' }, msg.common.errors.invalidRequestId],
  [500, { requestId: 'unsafe/id' }, msg.common.errors.invalidRequestId],
  [503, {}, L.failed],
] as const)('%i 不回显拒绝内容或不可信字段 %#', async (status, details, expected) => {
  const { writes } = mount('groups', { save: () => failure(status, details) })
  const name = await open('groups', true)
  change(name, 'kept')
  save()
  await screen.findByText(expected)
  expect(screen.queryByText(msg.common.errors.copyRequestId)).toBeNull()
  expect(screen.queryByText(G.saved)).toBeNull()
  expect(name.value).toBe('kept')
  expect(writes).toHaveLength(1)
  clean()
})

it('字段只取本域白名单，未匹配错误落在顶部，主机按原序定位并去重', () => {
  const paths = [
    'hostNames[1]',
    'hostNames[1]',
    'hostNames[0]',
    'hostNames[99]',
    'hostNames[-1]',
    'hostNames[01]',
    'hostNames.foo',
    'constructor',
    '__proto__',
    'workDir',
    'matchPattern',
    'processName',
  ]
  const error = new ApiError(422, hidden, 'VALIDATION_FAILED', {
    fields: paths.map((field) => ({ field, message: hidden })),
  })
  const { fields, first, notice } = definitionIssues('processes', error, 2)
  expect(first).toBe('processName')
  expect(notice).toBe(L.other)
  expect(fields.get('hostNames')).toEqual(['第 2 项 · ' + L.host, '第 1 项 · ' + L.host])
  expect(fields.size).toBe(3)
  expect([...fields.values()].join()).not.toContain(hidden)
  expect(definitionIssues('groups', error, 2).first).toBe('matchPattern')
  expect(definitionIssues('groups', error, 2).fields.size).toBe(1)
})

it('独立主机错误聚焦更改按钮，移除一项后按保留顺序提交', async () => {
  const { writes } = mount('processes', {
    save: (w, n) =>
      n === 1
        ? failure(422, { fields: [{ field: 'hostNames[0]', message: L.hostRequired }] })
        : success(w),
  })
  await open('processes', true)
  save()
  await screen.findByText('第 1 项 · ' + L.hostRequired)
  await waitFor(() => expect(document.activeElement).toBe(button(H.change)))
  click(H.removeOne('north'))
  await waitFor(() => expect(screen.queryByText(/第 1 项/)).toBeNull())
  save()
  await screen.findByText(P.saved)
  expect(writes[1].data.hostNames).toEqual(['south'])
})

it('分组字段单独失败会聚焦下拉框，切换匹配后保留说明与筛选', async () => {
  mount('groups', { save: () => rejected(['matchField', 'description', 'id']) })
  await open('groups', true)
  save()
  await screen.findByText(L.matchField)
  expect(screen.getByText(L.other)).toBeTruthy()
  await waitFor(() => expect(document.activeElement).toBe(field()))
  fireEvent.mouseDown(field())
  fireEvent.click(await screen.findByText(L.labels.businessGroup))
  await waitFor(() => expect(screen.queryByText(L.matchField)).toBeNull())
  expect(screen.getByText(L.invalid)).toBeTruthy()
  expect(input(G.description).value).toBe('memo')
  expect(input(G.op + ' · ' + G.pattern).value).toBe('no')
  clean()
})

it.each(cases)(
  '$page 编辑=$edit 提交中禁止双发、修改和 Esc，切环境后迟回不覆盖同号新草稿',
  async ({ page, edit }) => {
    let finish!: (r: Response) => void
    const { writes, go } = mount(page, {
      save: () =>
        new Promise<Response>((resolve) => {
          finish = resolve
        }),
    })
    const first = await open(page, edit)
    change(first, 'original')
    const ok = button(msg.common.save)
    fireEvent.click(ok)
    fireEvent.click(ok)
    await waitFor(() => expect(writes).toHaveLength(1))
    expect(first.disabled).toBe(true)
    expect(button(msg.common.cancel).disabled).toBe(true)
    await user.keyboard('{Escape}')
    expect(screen.getByRole('dialog')).toBeTruthy()
    await go()
    expect(screen.queryByRole('dialog')).toBeNull()
    const second = await open(page, edit)
    change(second, 'new-draft')
    await act(async () => finish(edit ? success(writes[0]) : rejected(['name'])))
    expect(second.value).toBe('new-draft')
    expect(screen.queryByText(msg.assets[page].saved)).toBeNull()
    expect(screen.queryByText(page === 'groups' ? L.requiredGroup : L.requiredProcess)).toBeNull()
    expect(writes).toHaveLength(1)
    expect(writes[0].url).toContain('/lab/')
  },
)

it.each(['groups', 'processes'] as const)('%s 撤权立即关闭，旧成功回执不提示', async (page) => {
  let finish!: (r: Response) => void
  const { client, writes } = mount(page, {
    save: () =>
      new Promise<Response>((resolve) => {
        finish = resolve
      }),
  })
  await open(page, true)
  save()
  await waitFor(() => expect(writes).toHaveLength(1))
  await act(async () => {
    client.setQueryData(authKeys.navigation('lab'), { environmentId: 'lab', permissions: [read] })
    finish(success(writes[0]))
  })
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(screen.queryByText(msg.assets[page].add)).toBeNull()
  expect(screen.queryByText(msg.assets[page].saved)).toBeNull()
})

it.each([
  { page: 'processes', grants: [read] },
  { page: 'processes', grants: [read, groupWrite] },
  { page: 'groups', grants: [read] },
  { page: 'groups', grants: [read, processWrite] },
  { page: 'processes', grants: permissions, navEnv: 'other' },
  { page: 'groups', grants: permissions, navEnv: 'other' },
] as const)('$page 不满足本环境和写权限的访问只读 %#', async (opts) => {
  const { writes } = mount(opts.page, { ...opts, grants: [...opts.grants] })
  await screen.findByText(opts.page === 'groups' ? group.name : process.name)
  expect(screen.queryByText(msg.assets[opts.page].add)).toBeNull()
  expect(screen.queryByText(P.edit)).toBeNull()
  expect(screen.queryByText(P.remove)).toBeNull()
  expect(writes).toEqual([])
})

it.each(['groups', 'processes'] as const)(
  '%s 仅具对应写权限即可维护，空白名称首错后继续编辑',
  async (page) => {
    const { writes } = mount(page, {
      grants: [read, page === 'groups' ? groupWrite : processWrite],
    })
    const name = await open(page, false)
    change(name, '   ')
    save()
    await screen.findByText(page === 'groups' ? L.requiredGroup : L.requiredProcess)
    await waitFor(() => expect(document.activeElement).toBe(name))
    change(name, 'my draft')
    await user.keyboard('{Escape}')
    await screen.findByText(msg.common.leaveTitle)
    click(msg.common.continueEditing)
    expect(name.value).toBe('my draft')
    expect(writes).toEqual([])
  },
)

it.each([undefined, null, 'two', 8, { length: 7 }, {}, false, [], [null, 1, {}]])(
  '非数组、空回执或不可用项不作为主机名 %#',
  (value) => {
    expect(hostList(value)).toEqual([])
  },
)
it('读取主机列表保留顺序及重复项，不将对象转成名称', () => {
  expect(hostList(['east', 'west', 'east', 0, null])).toEqual(['east', 'west', 'east'])
})

it.each([null, [], { length: 5 }, 'north'])(
  '进程列表和编辑兼容未知 hostNames %#',
  async (hostNames) => {
    const { writes } = mount('processes', { row: { ...process, hostNames } })
    await screen.findByText(P.hostsCount(0))
    await open('processes', true)
    expect(button(H.choose)).toBeTruthy()
    save()
    await screen.findByText(P.saved)
    expect(writes[0].data.hostNames).toEqual([])
  },
)

it.each([null, [], { length: 5 }, 'north'])(
  '分组命中列表和只读抽屉防御异常 matchedHosts %#',
  async (matchedHosts) => {
    const { writes } = mount('groups', { row: { ...group, matchedHosts }, grants: [read] })
    await screen.findByText(G.matched(0))
    click(G.viewHosts)
    await screen.findByText(G.previewEmpty)
    expect(writes).toHaveLength(0)
  },
)

it.each([
  ['host_name', 'NO'],
  ['host_innerip', '.2.2'],
  ['region_code', 'b'],
  ['business_group', 'ORAN'],
  ['topology_node', 'R2'],
])('旧字段 %s 的匹配预览与提交保持一致', async (matchField, matchPattern) => {
  const { writes } = mount('groups', { row: { ...group, matchField, matchPattern } })
  await open('groups', true)
  const drawer = within(screen.getByRole('dialog'))
  await drawer.findByText('north')
  expect(drawer.queryByText('south')).toBeNull()
  expect(drawer.queryByText(matchField)).toBeNull()
  save()
  await screen.findByText(G.saved)
  expect(writes[0].data).toMatchObject({ matchField, matchPattern })
})

it('多行回车保留换行，不触发保存，字段切换按新字段实时预览', async () => {
  const { writes } = mount('groups')
  await open('groups', true)
  input(G.description).focus()
  await user.keyboard('{End}{Enter}next')
  expect(input(G.description).value).toBe('memo\nnext')
  expect(writes).toEqual([])
  change(input(G.op + ' · ' + G.pattern), 'blue')
  await screen.findByText(G.previewEmpty)
  fireEvent.mouseDown(field())
  fireEvent.click(await screen.findByText(L.labels.businessGroup))
  await within(screen.getByRole('dialog')).findByText('south')
  expect(writes).toEqual([])
})

it.each(['-1', '1.5', '65536'])('无效端口 %s 原样保稿并聚焦，不修剪为合法值', async (value) => {
  const { writes } = mount('processes')
  await open('processes', true)
  change(port(), value)
  save()
  await screen.findByText(L.integerPort)
  await waitFor(() => expect(document.activeElement).toBe(port()))
  expect(port().value).toBe(value)
  expect(writes).toHaveLength(0)
})

it.each(['processes', 'groups'] as const)('%s 回执编号错位时保留旧稿，不报成功', async (page) => {
  const { writes } = mount(page, { save: () => Response.json({ id: 'other' }) })
  const name = await open(page, true)
  change(name, 'draft')
  save()
  await screen.findByText(L.failed)
  expect(name.value).toBe('draft')
  expect(screen.queryByText(msg.assets[page].saved)).toBeNull()
  expect(writes).toHaveLength(1)
})

import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { msg } from '@/i18n'
import { type OpsScriptInput } from '../../api'
import { ScriptsPage } from '../../pages/ScriptsPage'
import D from '@/domain/Scripts/messages.json'
import L from '../messages.json'
vi.mock('@/domain/Code/Code', () => ({
  CodeEditor: ({
    value,
    onChange,
    ariaLabel,
  }: {
    value: string
    onChange: (v: string) => void
    ariaLabel: string
  }) => (
    <textarea aria-label={ariaLabel} value={value} onChange={(e) => onChange(e.target.value)} />
  ),
}))
const S = msg.ops.scripts
const rights = ['ops.record:read', 'ops.script:write']
const path = '/api/v1/environments/main/ops/scripts'
const draft = {
  scriptName: 'sample',
  scriptDesc: ' note ',
  content: '# fixture\r\n',
  type: 'python',
  grade: 'danger',
  paramRules: { role: '[ab]' },
  executeUser: 'bound',
}
const row = {
  id: 'id + 1',
  revision: 7,
  envId: 'main',
  sha256: 'a'.repeat(64),
  status: 'approved',
  ...draft,
}
const click = async (name: string) => fireEvent.click(await screen.findByRole('button', { name }))
const field = (name: string) => screen.getByLabelText<HTMLInputElement>(name)
const fill = (name: string, v: string) => fireEvent.change(field(name), { target: { value: v } })
const save = () =>
  fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: /^(创建|保存)$/ }))
function mount(patch: object = {}, permissions = rights, reject?: () => Promise<Response>) {
  const client = new QueryClient({
    defaultOptions: { queries: { staleTime: Infinity, retry: false } },
  })
  client.setQueryData(authKeys.me, { user: { id: 'u' } })
  client.setQueryData(envKeys.list, [{ id: 'main' }, { id: 'lab' }])
  const nav = (grants: string[]) =>
    client.setQueryData(authKeys.navigation('main'), { environmentId: 'main', permissions: grants })
  nav(permissions)
  client.setQueryData(authKeys.navigation('lab'), { environmentId: 'lab', permissions: rights })
  const writes: { path: string; method: string; body: OpsScriptInput }[] = []
  const calls: string[] = []
  let current = { ...row, ...patch }
  vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
    const p = new URL(url, 'http://fixture.invalid').pathname
    calls.push(p)
    if (init.method === 'GET') {
      if (p.endsWith('/accounts')) return Response.json({ items: [] })
      const lab = path.replace('/main/', '/lab/')
      const entry = p.startsWith(lab) ? { ...row, envId: 'lab', scriptName: 'lab' } : current
      if (p === path || p === lab)
        return Response.json({ items: [{ ...entry, content: undefined }] })
      if (p === (p.startsWith(lab) ? lab : path) + '/id%20%2B%201') return Response.json(entry)
    }
    if (init.method === 'POST' && p === path + '/id%20%2B%201/actions/revoke') {
      writes.push({ method: init.method, path: p, body: JSON.parse(String(init.body)) })
      return Response.json({ ...current, status: 'revoked' })
    }
    if (
      (init.method === 'POST' && p === path) ||
      (init.method === 'PUT' && p === path + '/id%20%2B%201')
    ) {
      const body = JSON.parse(String(init.body))
      writes.push({ path: p, method: init.method, body })
      if (reject) return reject()
      current = { ...current, ...body }
      return Response.json(current, { status: init.method === 'PUT' ? 200 : 201 })
    }
    throw Error('unexpected request')
  })
  const router = createMemoryRouter(
    [{ path: '/console/env/:env/ops/scripts', element: <ScriptsPage /> }],
    { initialEntries: ['/console/env/main/ops/scripts'] },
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
    calls,
    nav,
    router,
    refresh: async () => {
      current = { ...current, scriptDesc: 'changed elsewhere' }
      await act(async () => {
        await client.invalidateQueries({ queryKey: ['main', 'ops', 'scripts', 'registry'] })
      })
    },
  }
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
const closed = () => waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
const edit = async () => {
  await click(S.edit)
  await screen.findByLabelText(S.name)
}
it('脚本筛选只列出已登记和已停用', async () => {
  mount()
  await screen.findByText(row.scriptName)
  fireEvent.mouseDown(screen.getByRole('combobox', { name: S.status }))
  const revoked = await screen.findByRole('option', { name: '已停用' })
  expect(screen.getByRole('option', { name: '已登记' })).toBeTruthy()
  expect(screen.queryByRole('option', { name: /草稿|待登记|待核对|已驳回/ })).toBeNull()
  fireEvent.click(revoked)
  expect(screen.getByText(row.scriptName)).toBeTruthy()
  await click(msg.common.query)
  await waitFor(() => expect(screen.queryByText(row.scriptName)).toBeNull())
})

it('新建使用 ordinary 和显式空输出，保留表达式', async () => {
  const { writes } = mount()
  await click(S.add)
  await screen.findByLabelText(S.name)
  fill(S.name, 'demo')
  fill(S.content, '# sample')
  await click(L.add)
  fill(L.name + ' 1', '_port')
  fill(L.rule + ' 1', ' (?i)word ')
  save()
  await closed()
  expect(writes).toEqual([
    {
      method: 'POST',
      path,
      body: {
        scriptName: 'demo',
        scriptDesc: '',
        type: 'shell',
        content: '# sample',
        grade: 'ordinary',
        executeUser: '',
        paramRules: { _port: ' (?i)word ' },
      },
    },
  ])
})
it.each(['ordinary', 'danger', 'update'])(
  '只改说明保留 %s 和旧输出规则、内容和账号',
  async (grade) => {
    const { writes } = mount({ grade })
    await edit()
    fill(S.description, 'changed')
    save()
    await closed()
    expect(writes).toEqual([
      {
        method: 'PUT',
        path: path + '/id%20%2B%201',
        body: { ...draft, revision: 7, grade, scriptDesc: 'changed' },
      },
    ])
  },
)
it('新增特殊名称经刷新仍可见，删除全部再打开为空', async () => {
  const { writes } = mount()
  await edit()
  await click(L.add)
  fill(L.name + ' 2', '__proto__')
  fill(L.rule + ' 2', 'v')
  save()
  await closed()
  await edit()
  expect(field(L.name + ' 2').value).toBe('__proto__')
  expect(field(L.rule + ' 2').value).toBe('v')
  await click(L.remove + ' 1')
  await click(L.remove + ' 1')
  save()
  await closed()
  expect(writes[1].body.paramRules).toEqual({})
  await edit()
  expect(screen.queryByLabelText(L.name + ' 1')).toBeNull()
})
it('空规则、重复和过长均不写，取消后保留原稿', async () => {
  const { writes } = mount()
  await edit()
  await click(L.add)
  fill(L.name + ' 2', ' role ')
  save()
  await screen.findByText(D.empty)
  expect(screen.getAllByText(D.duplicate)).toHaveLength(2)
  fill(L.name + ' 2', 'new')
  fill(L.rule + ' 2', '界'.repeat(86))
  save()
  await screen.findByText(D.limit)
  await click(msg.common.cancel)
  await click(msg.common.continueEditing)
  await waitFor(() => expect(screen.queryByText(msg.common.leaveTitle)).toBeNull())
  expect(field(L.name + ' 2').value).toBe('new')
  await click(msg.common.cancel)
  await click(msg.common.leave)
  await closed()
  await edit()
  expect(field(L.name + ' 1').value).toBe('role')
  expect(writes).toHaveLength(0)
})
it.each([{ grade: 'normal' }, { paramRules: null }])(
  '旧稿信息不完整时不能覆盖 %#',
  async (patch) => {
    const { writes } = mount(patch)
    await click(S.edit)
    await screen.findByText(D.missing)
    expect(screen.queryByRole('button', { name: msg.common.save })).toBeNull()
    expect(writes).toHaveLength(0)
  },
)
it('服务端 422 保留原稿且不重试', async () => {
  const { writes } = mount({}, rights, async () =>
    Response.json({ error: { message: '校验未通过' } }, { status: 422 }),
  )
  await edit()
  fill(L.rule + ' 1', '[')
  save()
  await screen.findByText('校验未通过')
  expect(field(L.rule + ' 1').value).toBe('[')
  expect(writes).toHaveLength(1)
})
it('无读权不读取列表', async () => {
  const { calls } = mount({}, ['ops.script:write'])
  await screen.findByText(L.denied)
  expect(calls).toEqual([])
})
it('撤权立即关闭，恢复后不显示原草稿', async () => {
  const { nav, writes } = mount()
  await edit()
  fill(L.rule + ' 1', 'local')
  await act(async () => {
    nav(['ops.record:read'])
  })
  await closed()
  expect(screen.queryByText(S.add)).toBeNull()
  await act(async () => {
    nav(rights)
  })
  await edit()
  expect(field(L.rule + ' 1').value).toBe('[ab]')
  expect(writes).toHaveLength(0)
})
it('换环境后旧成功不关闭新编辑区', async () => {
  let release!: (res: Response) => void
  const prior = new Promise<Response>((resolve) => {
    release = resolve
  })
  const { router, writes } = mount({}, rights, () => prior)
  await edit()
  save()
  await waitFor(() => expect(writes).toHaveLength(1))
  await act(async () => {
    await router.navigate('/console/env/lab/ops/scripts')
  })
  await screen.findByText('lab')
  await edit()
  fill(L.rule + ' 1', 'lab-rule')
  await act(async () => release(Response.json(row)))
  expect(field(L.rule + ' 1').value).toBe('lab-rule')
  expect(writes).toHaveLength(1)
})

it('返回其他环境的脚本时显示读取失败，不能打开编辑', async () => {
  const { writes } = mount({ envId: 'other' })
  await screen.findByText(D.missing)
  expect(screen.queryByText(S.edit)).toBeNull()
  expect(screen.queryByText(draft.scriptName)).toBeNull()
  expect(writes).toHaveLength(0)
})

it('脚本正文改变后继续编辑，原始换行与回填的账号不单独触发确认', async () => {
  const { writes } = mount()
  await edit()
  await click(msg.common.cancel)
  await closed()
  await edit()
  fill(S.content, '# unsaved')
  await click(msg.common.cancel)
  await click(msg.common.continueEditing)
  await waitFor(() => expect(screen.queryByText(msg.common.leaveTitle)).toBeNull())
  expect(field(S.content).value).toBe('# unsaved')
  expect(writes).toHaveLength(0)
})

it('脚本列表不下载正文，编辑只请求选中的登记', async () => {
  const { calls } = mount()
  await screen.findByText(row.scriptName)
  const detail = path + '/id%20%2B%201'
  expect(calls).not.toContain(detail)
  await edit()
  expect(calls.filter((c) => c === detail)).toHaveLength(1)
  expect(field(S.content).value).toContain('# fixture')
})

it('编辑时正文为空不能覆盖登记', async () => {
  const { writes } = mount({ content: '' })
  await click(S.edit)
  await screen.findByText(D.loadError)
  expect(screen.queryByRole('button', { name: msg.common.save })).toBeNull()
  expect(writes).toEqual([])
})

it('登记刷新时保留草稿但禁止覆盖其他人的修改', async () => {
  const { refresh, writes } = mount()
  await edit()
  fill(S.content, '# unsaved')
  await refresh()
  await screen.findByText(L.changed)
  expect(field(S.content).value).toBe('# unsaved')
  expect(screen.getByRole<HTMLButtonElement>('button', { name: msg.common.save }).disabled).toBe(
    true,
  )
  save()
  expect(writes).toEqual([])
})

it('保存时收到登记冲突，草稿仍可核对且不能重复覆盖', async () => {
  const { writes } = mount({}, rights, async () =>
    Response.json({ message: 'update' }, { status: 409 }),
  )
  await edit()
  fill(S.content, '# unsaved')
  save()
  await screen.findByText(L.changed)
  expect(field(S.content).value).toBe('# unsaved')
  save()
  expect(writes).toHaveLength(1)
})

it('停用时提交列表中的登记修订号', async () => {
  const { writes } = mount()
  await screen.findByText(row.scriptName)
  await click(msg.common.more)
  fireEvent.click(await screen.findByText(S.revoke))
  const dialog = await screen.findByRole('dialog')
  fireEvent.click(within(dialog).getByRole('button', { name: S.revoke }))
  await waitFor(() =>
    expect(writes).toEqual([
      { method: 'POST', path: path + '/id%20%2B%201/actions/revoke', body: { revision: 7 } },
    ]),
  )
})

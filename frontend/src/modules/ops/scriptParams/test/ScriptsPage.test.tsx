import { stagedFile } from '@/testing/upload'
import { readSlice } from '@/lib/transfer/digest'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { msg } from '@/i18n'
import { type OpsScriptInput } from '@/domain/Scripts/registry'
import { ScriptsPage } from '../../pages/ScriptsPage'
import D from '@/domain/Scripts/messages.json'
vi.mock('@/domain/Code/Code', () => import('@/testing/code'))
const S = msg.ops.scripts
const rights = ['ops.record:read', 'ops.script:write']
const path = '/api/v1/environments/main/ops/scripts'
const draft = {
  scriptName: 'sample',
  scriptDesc: ' note ',
  type: 'python',
  grade: 'danger',
  paramRules: { role: '[ab]' },
  executeUser: 'bound',
}
const row = {
  id: 'id + 1',
  revision: 7,
  envId: 'main',
  content: '# fixture\r\n',
  sha256: '71e126452f4a1445753ed8962fc8714f55c1d7911b00b4ca08a62024b7d4509b',
  sizeBytes: 11,
  status: 'approved',
  ...draft,
}
const click = async (name: string) => fireEvent.click(await screen.findByRole('button', { name }))
const field = (name: string) => screen.getByLabelText<HTMLInputElement>(name)
const fill = (name: string, v: string) => fireEvent.change(field(name), { target: { value: v } })
const save = () =>
  fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: /^(创建|保存)$/ }))
function mount(
  patch: object = {},
  permissions = rights,
  reject?: () => Promise<Response> | undefined,
) {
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
  const staged = stagedFile()
  vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
    const p = new URL(url, 'http://fixture.invalid').pathname
    calls.push(p)
    const response = staged.respond(p, init)
    if (response) return response
    if (init.method === 'GET') {
      if (p.endsWith('/accounts')) return Response.json({ items: [] })
      const lab = path.replace('/main/', '/lab/')
      const entry = p.startsWith(lab) ? { ...row, envId: 'lab', scriptName: 'lab' } : current
      if (p === path || p === lab)
        return Response.json({ items: [{ ...entry, content: undefined }] })
      const detail = (p.startsWith(lab) ? lab : path) + '/id%20%2B%201'
      if (p === detail) return Response.json({ ...entry, content: undefined })
      if (p === detail + '/content') {
        if (new URL(url, 'http://test').searchParams.get('revision') !== String(entry.revision))
          return new Response(null, { status: 409 })
        return new Response(entry.content)
      }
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
      const rejected = reject?.()
      if (rejected) return rejected
      current = {
        ...current,
        ...body,
        ...(body.uploadId ? staged.receipt() : undefined),
        revision: current.revision + 1,
      }
      return Response.json(
        { ...current, content: undefined },
        { status: init.method === 'PUT' ? 200 : 201 },
      )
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
    staged,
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
  await click(D.add)
  fill(D.name + ' 1', '_port')
  fill(D.rule + ' 1', ' (?i)word ')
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
        uploadId: 'upload-1',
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
  await click(D.add)
  fill(D.name + ' 2', '__proto__')
  fill(D.rule + ' 2', 'v')
  save()
  await closed()
  await edit()
  expect(field(D.name + ' 2').value).toBe('__proto__')
  expect(field(D.rule + ' 2').value).toBe('v')
  await click(D.remove + ' 1')
  await click(D.remove + ' 1')
  save()
  await closed()
  expect(writes[1].body.paramRules).toEqual({})
  await edit()
  expect(screen.queryByLabelText(D.name + ' 1')).toBeNull()
})
it('空规则、重复和过长均不写，取消后保留原稿', async () => {
  const { writes } = mount()
  await edit()
  await click(D.add)
  fill(D.name + ' 2', ' role ')
  save()
  await screen.findByText(D.empty)
  expect(screen.getAllByText(D.duplicate)).toHaveLength(2)
  fill(D.name + ' 2', 'new')
  fill(D.rule + ' 2', '界'.repeat(86))
  save()
  await screen.findByText(D.limit)
  await click(msg.common.cancel)
  await click(msg.common.continueEditing)
  await waitFor(() => expect(screen.queryByText(msg.common.leaveTitle)).toBeNull())
  expect(field(D.name + ' 2').value).toBe('new')
  await click(msg.common.cancel)
  await click(msg.common.leave)
  await closed()
  await edit()
  expect(field(D.name + ' 1').value).toBe('role')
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
  fill(D.rule + ' 1', '[')
  save()
  await screen.findByText('校验未通过')
  expect(field(D.rule + ' 1').value).toBe('[')
  expect(writes).toHaveLength(1)
})
it('无读权不读取列表', async () => {
  const { calls } = mount({}, ['ops.script:write'])
  await screen.findByText(D.denied)
  expect(calls).toEqual([])
})
it('撤权立即关闭，恢复后不显示原草稿', async () => {
  const { nav, writes } = mount()
  await edit()
  fill(D.rule + ' 1', 'local')
  await act(async () => {
    nav(['ops.record:read'])
  })
  await closed()
  expect(screen.queryByText(S.add)).toBeNull()
  await act(async () => {
    nav(rights)
  })
  await edit()
  expect(field(D.rule + ' 1').value).toBe('[ab]')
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
  fill(D.rule + ' 1', 'lab-rule')
  await act(async () => release(Response.json(row)))
  expect(field(D.rule + ' 1').value).toBe('lab-rule')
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
  await screen.findByText(D.changed)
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
  await screen.findByText(D.changed)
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

it('文件登记按原字节传输，声明中没有正文', async () => {
  const bytes = '\ufeff#!/bin/sh\r\necho 中文\r\n'
  const file = new File([bytes], '原始.sh', { type: 'text/plain' })
  const { writes, staged } = mount()
  await click(S.add)
  fill(S.name, 'file')
  fireEvent.change(await screen.findByLabelText(D.choose), { target: { files: [file] } })
  expect(screen.queryByLabelText(S.content)).toBeNull()
  save()
  await closed()
  expect(writes).toHaveLength(1)
  expect(writes[0].body).toMatchObject({ uploadId: 'upload-1', scriptName: 'file' })
  expect(writes[0].body).not.toHaveProperty('content')
  expect(Array.from(new Uint8Array(await readSlice(staged.parts[0])))).toEqual(
    Array.from(new TextEncoder().encode(bytes)),
  )
})
it('大脚本修改说明不加载或上传正文，仍可完整下载或按需编辑', async () => {
  const { writes, calls } = mount({ sizeBytes: 10737418241 })
  await click(S.edit)
  await screen.findByText(D.keep)
  expect((await screen.findByRole('link', { name: D.download })).getAttribute('href')).toBe(
    path + '/id%20%2B%201/content?revision=7',
  )
  expect(screen.getByRole('button', { name: D.load })).toBeTruthy()
  fill(S.description, 'big')
  save()
  await closed()
  expect(writes).toHaveLength(1)
  expect(writes[0].body).not.toHaveProperty('uploadId')
  expect(calls.some((p) => p.includes('/uploads') || p.endsWith('/content'))).toBe(false)
})
it('下载到等长但内容改变的文件时拒绝编辑', async () => {
  const { writes } = mount({ content: '# changed\r\n' })
  await click(S.edit)
  await screen.findByText(D.loadError)
  expect(screen.queryByLabelText(S.content)).toBeNull()
  expect(writes).toHaveLength(0)
})

it('上传完成后登记被拒绝时保留所选文件，可修正名称再保存', async () => {
  let count = 0
  const { writes } = mount({}, rights, () =>
    count++ === 0
      ? Promise.resolve(
          Response.json(
            { error: { message: '名称重复', code: 'VALIDATION_FAILED' } },
            { status: 422 },
          ),
        )
      : undefined,
  )
  await click(S.add)
  fill(S.name, 'duplicate')
  fireEvent.change(await screen.findByLabelText(D.choose), {
    target: { files: [new File(['echo sample'], 'sample.sh')] },
  })
  save()
  await screen.findByText('名称重复')
  expect(screen.getByText('sample.sh')).toBeTruthy()
  fill(S.name, 'standalone')
  save()
  await closed()
  expect(writes.map((w) => w.body.scriptName)).toEqual(['duplicate', 'standalone'])
  expect(writes.every((w) => !('content' in w.body))).toBe(true)
})

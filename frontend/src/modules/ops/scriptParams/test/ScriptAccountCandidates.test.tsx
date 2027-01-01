import { stagedFile } from '@/testing/upload'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { msg } from '@/i18n'
import type { OpsScriptInput } from '@/domain/Scripts/registry'
import { ScriptsPage } from '../../pages/ScriptsPage'

vi.mock('@/domain/Code/Code', () => import('@/testing/code'))

const S = msg.ops.scripts
const T = msg.ops.accountChoice
const rights = ['ops.record:read', 'ops.script:write']
const baseScript = {
  id: 'script-1',
  revision: 1,
  envId: 'main',
  scriptName: '检查服务',
  scriptDesc: '说明',
  type: 'shell',
  content: '#!/usr/bin/env bash\necho ok\n',
  sha256: '0d7a2a90fd5f06a2eaf2b41ab8ee127b13dafa466f48f7f92ad624edce3942be',
  sizeBytes: 28,
  grade: 'ordinary',
  status: 'approved',
  paramRules: {} as Record<string, string>,
  executeUser: 'bound_user',
}

type CandidateHandler = (url: URL, env: string, signal: AbortSignal) => Response | Promise<Response>

function mount(candidates: CandidateHandler, initialScript = baseScript) {
  const client = new QueryClient({
    defaultOptions: { queries: { staleTime: Infinity, retry: false } },
  })
  client.setQueryData(authKeys.me, { user: { id: 'u-1' } })
  client.setQueryData(envKeys.list, [
    { id: 'main', name: '甲区' },
    { id: 'lab', name: '乙区' },
  ])
  client.setQueryData(authKeys.navigation('main'), { environmentId: 'main', permissions: rights })
  client.setQueryData(authKeys.navigation('lab'), { environmentId: 'lab', permissions: rights })

  const candidateCalls: {
    env: string
    q: string | null
    cursor: string | null
    limit: string | null
  }[] = []
  const legacyAccountCalls: string[] = []
  const writes: { method: string; path: string; body: OpsScriptInput }[] = []
  let currentMain = { ...initialScript }

  const staged = stagedFile()
  vi.stubGlobal('fetch', async (input: string, init: RequestInit) => {
    const u = new URL(input, 'http://fixture.invalid')
    const method = init.method ?? 'GET'
    if (method === 'GET' && u.pathname.endsWith('/ops/accounts')) {
      legacyAccountCalls.push(u.pathname)
      throw new Error('ScriptEditor must not call unpaginated /ops/accounts')
    }
    const candMatch = /^\/api\/v1\/environments\/([^/]+)\/ops\/accounts\/candidates$/.exec(
      u.pathname,
    )
    if (method === 'GET' && candMatch) {
      const env = candMatch[1]
      candidateCalls.push({
        env,
        q: u.searchParams.get('q'),
        cursor: u.searchParams.get('cursor'),
        limit: u.searchParams.get('limit'),
      })
      return candidates(u, env, init.signal!)
    }
    const response = staged.respond(u.pathname, init)
    if (response) return response
    if (method === 'GET') {
      const lab = u.pathname.startsWith('/api/v1/environments/lab/')
      const script = lab
        ? {
            ...baseScript,
            id: 'script-lab',
            envId: 'lab',
            scriptName: '乙区脚本',
            executeUser: 'lab_user',
          }
        : currentMain
      if (u.pathname.endsWith('/ops/scripts'))
        return Response.json({ items: [{ ...script, content: undefined }] })
      if (u.pathname.endsWith('/ops/scripts/' + script.id))
        return Response.json({ ...script, content: undefined })
      if (u.pathname.endsWith('/ops/scripts/' + script.id + '/content'))
        return new Response(script.content)
    }
    if ((method === 'POST' || method === 'PUT') && u.pathname.includes('/ops/scripts')) {
      const body = JSON.parse(String(init.body)) as OpsScriptInput
      writes.push({ method, path: u.pathname, body })
      currentMain = {
        ...currentMain,
        ...body,
        ...staged.receipt(),
        revision: currentMain.revision + 1,
      }
      return Response.json(currentMain, { status: method === 'POST' ? 201 : 200 })
    }
    throw new Error(`unexpected request: ${method} ${u.pathname}${u.search}`)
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
  return { candidateCalls, legacyAccountCalls, writes, router }
}

const accountCombo = () =>
  within(screen.getByRole('dialog')).getByRole('combobox', { name: S.execUser })
const openAccounts = () => fireEvent.mouseDown(accountCombo())
const saveDrawer = () =>
  fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: /^(创建|保存)$/ }))
const closed = () => waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())

beforeEach(() => {
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

it('新建脚本使用候选游标翻页覆盖超 200 条且对同用户名去重，提交用户名而非管理主键，不拉无参管理列表', async () => {
  const dup = { id: 'ops_shared', name: '同名运维账号', disabled: false }
  const beyond200 = { id: 'ops_205', name: '运维账号205', disabled: false }
  const { candidateCalls, legacyAccountCalls, writes } = mount((u) => {
    if (u.searchParams.get('cursor') === 'cur-page-2') {
      return Response.json({ items: [{ ...dup, name: '同名运维账号别名' }, beyond200] })
    }
    return Response.json({ items: [dup, dup], nextCursor: 'cur-page-2' })
  })

  fireEvent.click(await screen.findByRole('button', { name: S.add }))
  await screen.findByLabelText(S.name)
  // 未打开下拉前不发候选请求，且绝不请求 /ops/accounts
  expect(candidateCalls).toHaveLength(0)
  expect(legacyAccountCalls).toHaveLength(0)

  fireEvent.change(screen.getByLabelText(S.name), { target: { value: '新脚本' } })
  openAccounts()
  await screen.findByText('同名运维账号 (ops_shared)')
  // 同用户名在候选里只保留一项（按 role="option" 统计不重复）
  expect(screen.getAllByRole('option', { name: /ops_shared/ })).toHaveLength(1)

  fireEvent.click(await screen.findByText('加载更多'))
  await screen.findByText('运维账号205 (ops_205)')
  expect(screen.getAllByRole('option', { name: /ops_shared/ })).toHaveLength(1)
  expect(candidateCalls).toEqual([
    { env: 'main', q: null, cursor: null, limit: '20' },
    { env: 'main', q: null, cursor: 'cur-page-2', limit: '20' },
  ])

  fireEvent.click(screen.getByText('运维账号205 (ops_205)'))
  saveDrawer()
  await closed()
  expect(writes).toHaveLength(1)
  expect(writes[0].body.executeUser).toBe('ops_205')
  expect(legacyAccountCalls).toHaveLength(0)
})

it('编辑脚本回显原用户名、支持按搜索换选超 200 条账号，也支持清除并保存空用户名', async () => {
  const { candidateCalls, writes } = mount((u) => {
    if (u.searchParams.get('q') === 'ops_220') {
      return Response.json({ items: [{ id: 'ops_220', name: '运维220', disabled: false }] })
    }
    return Response.json({
      items: [{ id: 'ops_01', name: '运维1', disabled: false }],
      nextCursor: 'cur-1',
    })
  })

  fireEvent.click(await screen.findByRole('button', { name: S.edit }))
  await screen.findByLabelText(S.name)
  const dialog = await screen.findByRole('dialog')
  // 编辑初始值直接回显，不额外拉候选
  expect(within(dialog).getByText('bound_user')).toBeTruthy()
  expect(candidateCalls).toHaveLength(0)

  // 搜索并选择第 220 个候选保存
  openAccounts()
  await screen.findByText('运维1 (ops_01)')
  fireEvent.change(accountCombo(), { target: { value: 'ops_220' } })
  fireEvent.click(await screen.findByTitle('运维220 (ops_220)'))
  saveDrawer()
  await closed()
  expect(writes[0].body.executeUser).toBe('ops_220')

  // 再次编辑并清除默认执行账号，保存为空字符串
  fireEvent.click(await screen.findByRole('button', { name: S.edit }))
  await screen.findByLabelText(S.name)
  const dialog2 = await screen.findByRole('dialog')
  expect(within(dialog2).getByText('ops_220')).toBeTruthy()
  const clearBtn = dialog2.querySelector("[data-select] button[aria-label='清除']") as HTMLElement
  expect(clearBtn).toBeTruthy()
  fireEvent.mouseDown(clearBtn)
  fireEvent.click(clearBtn)
  saveDrawer()
  await closed()
  expect(writes[1].body.executeUser).toBe('')
})

it('翻页旧游标 400 清空首屏陈旧候选不混用，重新加载后从头无游标拉取', async () => {
  let resetDone = false
  const { candidateCalls } = mount((u) => {
    const cursor = u.searchParams.get('cursor')
    if (cursor === 'stale-cursor') {
      resetDone = true
      return Response.json(
        { error: { code: 'BAD_REQUEST', message: '翻页游标无效', details: { field: 'cursor' } } },
        { status: 400 },
      )
    }
    if (resetDone) {
      return Response.json({ items: [{ id: 'fresh_user', name: '刷新后账号', disabled: false }] })
    }
    return Response.json({
      items: [{ id: 'stale_user', name: '旧页账号', disabled: false }],
      nextCursor: 'stale-cursor',
    })
  })

  fireEvent.click(await screen.findByRole('button', { name: S.add }))
  await screen.findByLabelText(S.name)
  openAccounts()
  await screen.findByText('旧页账号 (stale_user)')

  fireEvent.click(await screen.findByText('加载更多'))
  await screen.findByText(msg.common.select.expired)
  // 旧游标 400 后，第一页的旧选项不得残留展示
  expect(screen.queryByText('旧页账号 (stale_user)')).toBeNull()

  fireEvent.click(screen.getByText(msg.common.select.restart))
  await screen.findByText('刷新后账号 (fresh_user)')
  expect(screen.queryByText('旧页账号 (stale_user)')).toBeNull()
  expect(candidateCalls).toEqual([
    { env: 'main', q: null, cursor: null, limit: '20' },
    { env: 'main', q: null, cursor: 'stale-cursor', limit: '20' },
    { env: 'main', q: null, cursor: null, limit: '20' },
  ])
})

it('翻页 403 失权清空陈旧候选且阻断提交；切换环境不混用上一环境候选', async () => {
  const { candidateCalls, writes, router } = mount((u, env) => {
    if (env === 'lab') {
      return Response.json({ items: [{ id: 'lab_only', name: '乙区专属', disabled: false }] })
    }
    if (u.searchParams.get('cursor') === 'cur-auth') {
      return Response.json(
        { error: { code: 'FORBIDDEN', message: 'no permission' } },
        { status: 403 },
      )
    }
    return Response.json({
      items: [{ id: 'main_only', name: '甲区专属', disabled: false }],
      nextCursor: 'cur-auth',
    })
  })

  fireEvent.click(await screen.findByRole('button', { name: S.edit }))
  await screen.findByLabelText(S.name)
  openAccounts()
  await screen.findByText('甲区专属 (main_only)')

  fireEvent.click(await screen.findByText('加载更多'))
  await waitFor(() => expect(screen.getAllByText(T.denied).length).toBeGreaterThanOrEqual(1))
  expect(screen.queryByText('甲区专属 (main_only)')).toBeNull()
  // 失权状态阻断保存
  saveDrawer()
  expect(writes).toHaveLength(0)

  // 切换到 lab 环境，打开新建抽屉只拉 lab 候选，不混用 main 候选
  await act(async () => {
    await router.navigate('/console/env/lab/ops/scripts')
  })
  await screen.findByText('乙区脚本')
  fireEvent.click(await screen.findByRole('button', { name: S.add }))
  await screen.findByLabelText(S.name)
  openAccounts()
  await screen.findByText('乙区专属 (lab_only)')
  expect(screen.queryByText('甲区专属 (main_only)')).toBeNull()
  expect(candidateCalls.at(-1)).toEqual({ env: 'lab', q: null, cursor: null, limit: '20' })
})

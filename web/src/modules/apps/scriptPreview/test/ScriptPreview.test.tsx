import { createHash, webcrypto } from 'node:crypto'
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { MemoryRouter, useLocation } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { msg } from '@/i18n'
import { authKeys, loginUrl } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { appsKeys } from '../../api'
import { StepFields } from '../../sections/StepFields'
import M from '../../stepMessages.json'
import L from '../messages.json'

vi.mock('@/domain/Code/CodeEditorImpl', () => ({
  default: ({
    ariaLabel,
    value,
    readOnly,
  }: {
    ariaLabel: string
    value: string
    readOnly: boolean
  }) => (
    <pre aria-label={ariaLabel} data-locked={readOnly}>
      {value}
    </pre>
  ),
}))

const read = 'deploy.template:read',
  record = 'ops.record:read'
const permissions = [read, record]
const route = '/console/env/main/apps/templates/t/edit?tab=steps'
const nav = (rights = permissions) => ({ environmentId: 'main', permissions: rights })
const detail = (type: string, id: string, content: string) => {
  const sha256 = createHash('sha256').update(content).digest('hex')
  return {
    id,
    appId: 'app',
    status: 'approved',
    scriptName: '示例' + id,
    type,
    content,
    executeUser: 'fixed',
    sha256,
    approvedSha256: sha256,
  }
}
const a = detail('shell', 's +#', '# 旧稿  \r\n# 甲\r\n')
const b = detail('python', 'b', '# 新稿\n    # 乙')
const fixed = {
  scriptId: a.id,
  scriptDigest: a.sha256,
  hosts: ['alpha'],
  executeUser: 'legacy',
  params: { test: 'ok' },
}
const unpinned = { scriptId: b.id, execUser: 'fixed' }
const choices = [a, b].map((row) => ({ ...row, content: '# 列表内容' }))
const fields = ['scriptId', 'scriptContent'].map((key) => ({
  key,
  type: 'string',
  choice: 'source',
  required: false,
}))
const error = (status: number) =>
  Response.json({ error: { message: 'private-marker' } }, { status })
const path = (id: string) => '/api/v1/environments/main/ops/scripts/' + encodeURIComponent(id)
const open = () => fireEvent.click(screen.getByRole('button', { name: msg.common.view }))
const close = () => fireEvent.click(screen.getByRole('button', { name: msg.common.close }))
const body = () => screen.queryByLabelText(M.scriptContent)
function Address() {
  const location = useLocation()
  return <output>{location.pathname + location.search}</output>
}

function mount(
  reply: () => Response | Promise<Response>,
  initial: object = fixed,
  rights = permissions,
  items: object[] = choices,
  address = route,
) {
  const client = new QueryClient({
    defaultOptions: { queries: { staleTime: Infinity, retry: false } },
  })
  client.setQueryData(authKeys.me, { user: { id: 'u', subjectType: 'user' } })
  client.setQueryData(authKeys.navigation('main'), nav(rights))
  client.setQueryData(envKeys.list, [{ id: 'main', appId: 'app' }])
  client.setQueryData(appsKeys.scripts('main'), { items })
  const calls: string[] = []
  const signals: AbortSignal[] = []
  vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
    calls.push(init.method + ' ' + url)
    signals.push(init.signal!)
    return reply()
  })
  const update = vi.fn()
  const editor = (config: Record<string, unknown>) => (
    <MemoryRouter initialEntries={[address]}>
      <TestShell>
        <QueryClientProvider client={client}>
          <Address />
          <StepFields
            env="main"
            step={{ type: 'script', key: 's', name: '示例', config }}
            fields={fields}
            params={[]}
            readOnly={!rights.includes('deploy.template:write')}
            config={config}
            update={update}
            issues={[]}
          />
        </QueryClientProvider>
      </TestShell>
    </MemoryRouter>
  )
  const { rerender } = render(editor({ ...initial }))
  return {
    calls,
    signals,
    client,
    update,
    select: (value: Record<string, unknown>) => rerender(editor(value)),
  }
}

beforeEach(() => {
  vi.stubGlobal('crypto', webcrypto)
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

it.each([
  [a, fixed, permissions, 'Shell', L.fixed],
  [b, unpinned, [...permissions, 'deploy.template:write'], 'Python', L.current],
] as const)(
  '只按显式查看读取本环境详情，关闭不改稿 %#',
  async (row, config, rights, language, label) => {
    const { calls, update } = mount(() => Response.json(row), config, [...rights])
    expect(calls).toEqual([])
    open()
    const code = await screen.findByLabelText(M.scriptContent)
    expect(code.getAttribute('data-locked')).toBe('true')
    expect(code.textContent).toBe(row.content)
    expect(screen.getByText(language)).toBeTruthy()
    expect(screen.getByText(new RegExp(label))).toBeTruthy()
    expect(document.body.textContent).not.toContain('列表内容')
    close()
    expect(body()).toBeNull()
    expect(calls).toEqual(['GET ' + path(row.id)])
    expect(update).not.toHaveBeenCalled()
  },
)

it.each([
  [[read], fixed, choices, route],
  [[record], fixed, choices, route],
  [permissions, fixed, choices, '/console/env/other/apps/templates/t/edit'],
  [permissions, fixed, choices, '/console/env/main/apps/components/c/edit'],
  [permissions, { ...fixed, scriptDigest: b.sha256 }, choices, route],
  [permissions, fixed, [a, a], route],
  ...[
    { appId: 'other' },
    { status: 'revoked' },
    { digestMismatch: true },
    { approvedSha256: b.sha256 },
  ].map((patch) => [permissions, fixed, [{ ...a, ...patch }], route] as const),
] as const)(
  '缺权、错环境、非普通模板或候选身份失效均不取详情 %#',
  (rights, config, items, address) => {
    const { calls, update } = mount(
      () => Response.json(a),
      config,
      [...rights],
      [...items],
      address,
    )
    expect(screen.queryByRole('button', { name: msg.common.view })).toBeNull()
    expect(calls).toEqual([])
    expect(update).not.toHaveBeenCalled()
  },
)

it.each([
  { id: b.id },
  { appId: 'other' },
  { appid: 'other' },
  { environmentId: 'lab' },
  { envId: 'lab' },
  { projectId: 'lab' },
  { appId: undefined },
  { status: 'revoked' },
  { digestMismatch: true },
  { approvedSha256: b.sha256 },
  { sha256: b.sha256 },
  { type: 'python' },
  { content: a.content.trim() },
  { content: '' },
])('详情归属、登记、语言、摘要或原始字节不符不显示正文 %#', async (patch) => {
  const { calls, update } = mount(() => Response.json({ ...a, ...patch }))
  open()
  await screen.findByText(L.changed)
  expect(body()).toBeNull()
  expect(calls).toEqual(['GET ' + path(a.id)])
  expect(update).not.toHaveBeenCalled()
})

it.each([
  [403, L.denied],
  [404, L.missing],
  [500, L.failed],
  [202, L.failed],
] as const)('再次打开返回 %i 时不显示上一次正文或原始错误', async (status, label) => {
  let first = true
  const { calls, update } = mount(() => {
    if (!first) return error(status)
    first = false
    return Response.json(a)
  })
  open()
  await screen.findByLabelText(M.scriptContent)
  close()
  open()
  expect(body()).toBeNull()
  await screen.findByText(label)
  expect(document.body.textContent).not.toContain('private-marker')
  expect(calls).toEqual(Array(2).fill('GET ' + path(a.id)))
  expect(update).not.toHaveBeenCalled()
})

it('换选后迟到的旧正文不覆盖新预览', async () => {
  let release!: (data: Response) => void
  const pending = new Promise<Response>((resolve) => {
    release = resolve
  })
  const { calls, select, signals, update } = mount(() =>
    calls.length === 1 ? pending : Response.json(b),
  )
  open()
  select(unpinned)
  expect(signals[0].aborted).toBe(true)
  open()
  await screen.findByText(b.content, { normalizer: (v) => v })
  await act(async () => release(Response.json(a)))
  expect(body()?.textContent).toBe(b.content)
  expect(calls).toEqual([a, b].map((row) => 'GET ' + path(row.id)))
  expect(update).not.toHaveBeenCalled()
})

it.each(['撤权', '切应用', '切主体', '候选变更', '关闭'])(
  '%s 时取消请求并丢弃迟回 401',
  async (change) => {
    let release!: (data: Response) => void
    const pending = new Promise<Response>((resolve) => {
      release = resolve
    })
    const { client, signals, calls, update } = mount(() => pending)
    open()
    act(() => {
      if (change === '撤权') client.setQueryData(authKeys.navigation('main'), nav([read]))
      if (change === '切应用') client.setQueryData(envKeys.list, [{ id: 'main', appId: 'other' }])
      if (change === '切主体') client.setQueryData(authKeys.me, { user: { id: 'another' } })
      if (change === '候选变更') client.setQueryData(appsKeys.scripts('main'), { items: [b] })
      if (change === '关闭') close()
    })
    await waitFor(() => expect(signals[0].aborted).toBe(true))
    await act(async () => release(error(401)))
    expect(screen.getByText(route)).toBeTruthy()
    expect(body()).toBeNull()
    expect(calls).toEqual(['GET ' + path(a.id)])
    expect(update).not.toHaveBeenCalled()
  },
)

it('已打开后撤权立刻收起正文，恢复权限不自动重读', async () => {
  const { client, calls } = mount(() => Response.json(a))
  open()
  await screen.findByLabelText(M.scriptContent)
  act(() => {
    client.setQueryData(authKeys.navigation('main'), nav([read]))
  })
  await waitFor(() => expect(body()).toBeNull())
  act(() => {
    client.setQueryData(authKeys.navigation('main'), nav())
  })
  await screen.findByRole('button', { name: msg.common.view })
  expect(body()).toBeNull()
  expect(calls).toHaveLength(1)
})

it('当前会话 401 沿用原返回地址', async () => {
  mount(() => error(401))
  open()
  await screen.findByText(loginUrl(route))
})

it('撤权时迟回 200 不显示，恢复后也不沿用先前详情', async () => {
  let release!: (data: Response) => void
  const pending = new Promise<Response>((resolve) => {
    release = resolve
  })
  const { calls, client, update } = mount(() => pending)
  open()
  await act(async () => {
    client.setQueryData(authKeys.navigation('main'), nav([read]))
    release(Response.json(a))
  })
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  act(() => {
    client.setQueryData(authKeys.navigation('main'), nav())
  })
  await screen.findByRole('button', { name: msg.common.view })
  expect(body()).toBeNull()
  expect(calls).toEqual(['GET ' + path(a.id)])
  expect(update).not.toHaveBeenCalled()
})

it('旧请求关闭再开同一项，旧拒绝不得覆盖新正文', async () => {
  let release!: (data: Response) => void
  const pending = new Promise<Response>((resolve) => {
    release = resolve
  })
  const { calls } = mount(() => (calls.length === 1 ? pending : Response.json(a)))
  open()
  close()
  open()
  await screen.findByLabelText(M.scriptContent)
  await act(async () => release(error(403)))
  expect(body()?.textContent).toBe(a.content)
  expect(calls).toEqual(Array(2).fill('GET ' + path(a.id)))
})

it('无法复算正文时给出原因，不显示未经校验的内容', async () => {
  const { update } = mount(() => Response.json(a))
  vi.stubGlobal('crypto', {})
  open()
  await screen.findByText(L.unsupported)
  expect(body()).toBeNull()
  expect(update).not.toHaveBeenCalled()
})

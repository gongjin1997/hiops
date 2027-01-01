import { uploadResponse } from '@/testing/upload'
import { webcrypto } from 'node:crypto'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { PHONE_QUERY } from '@/lib/compat/useMedia'
import { findOption } from '@/testing/select'
import { fieldEl } from '@/testing/field'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { msg } from '@/i18n'
import { TestShell } from '@/testing/shell'
import { MemoryRouter, Route, Routes } from '@/lib/router'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import uploadText from '@/domain/RepositoryFiles/packageUpload.json'
import { DeploymentsPage } from '../../pages/DeploymentsPage'
import { ConfirmProvider } from '@/kit'

const posts: RequestInit[] = []
let maintenance = false
let details: Record<string, object> = {}
let archived = false
let postResponse: () => Response = () =>
  Response.json({ error: { message: '发布未完成' } }, { status: 409 })
let releasesPages: Record<string, { items: object[]; nextCursor?: string }> = {}

function mount(
  permissions = ['release.release:execute', 'release.release:rollback', 'env.settings:read'],
  envClass: 'production' | 'staging' = 'production',
  prepare?: (client: QueryClient) => void,
  suffix = '',
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.me, { user: { id: 'tester' } })
  client.setQueryData(authKeys.navigation('lab'), {
    environmentId: 'lab',
    permissions: [
      ...permissions,
      'deploy.record:read',
      'ops.record:read',
      'config.file:read',
      'node.agent:read',
    ],
  })
  client.setQueryData(envKeys.list, [{ id: 'lab', name: '南区验证', class: envClass }])
  prepare?.(client)
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <ConfirmProvider>
          <MemoryRouter initialEntries={['/console/env/lab/apps/records' + suffix]}>
            <Routes>
              <Route path="/console/env/:env/apps/records" element={<DeploymentsPage />} />
              <Route
                path="/console/env/:env/apps/records/releases/:id"
                element={<div data-testid="release-detail">detail</div>}
              />
            </Routes>
          </MemoryRouter>
        </ConfirmProvider>
      </QueryClientProvider>
    </TestShell>,
  )
  return client
}

beforeEach(() => {
  posts.length = 0
  archived = false
  maintenance = false
  details = {}
  postResponse = () => Response.json({ error: { message: '发布未完成' } }, { status: 409 })
  releasesPages = {}
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
  vi.stubGlobal(
    'fetch',
    vi.fn(async (path: string, init: RequestInit) => {
      const part = uploadResponse(path, init)
      if (part) return part
      if (init.method === 'POST') {
        posts.push(init)
        return postResponse()
      }
      const url = new URL(path, 'http://localhost')
      const key = url.pathname.split('/').pop()!
      if (key in details) return Response.json(details[key])
      if (key === 'records') {
        const before = url.searchParams.get('before') ?? ''
        return Response.json(releasesPages[before] ?? { items: [] })
      }
      const lists: Record<string, object[]> = {
        applications: [
          {
            id: 'order-app',
            name: '订单应用',
            disabled: archived,
            disabledReason: archived ? '应用已归档' : '',
          },
        ],
        artifacts: [
          {
            id: 'pkg',
            name: '订单制品',
            version: '1.0',
            filename: 'sample',
            size: 12,
            sha256: 'a'.repeat(64),
          },
        ],
        nodes: [
          {
            id: 'node',
            projectId: 'lab',
            name: '样例节点',
            maintenance,
            address: '192.0.2.9',
          },
        ],
        files: [{ id: 'file', name: '订单配置', version: 2, versionId: 'revision' }],
      }
      return Response.json({ items: lists[key] ?? [] })
    }),
  )
})

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

async function choose(name: string, option: string) {
  await waitFor(() => expect(fieldEl(name)!.hasAttribute('disabled')).toBe(false))
  fireEvent.mouseDown(fieldEl(name)!)
  const choice = await screen.findByText(option)
  await act(async () => {
    fireEvent.click(choice)
  })
}

it.each([true, false])('等待缓存权限复核再取部署记录，保留权限 %s', async (allowed) => {
  let resume!: () => void
  const updated = new Promise<void>((resolve) => {
    resume = resolve
  })
  mount(undefined, 'staging', (client) => {
    const queryKey = authKeys.navigation('lab')
    const initial = client.getQueryData(queryKey)
    void client.fetchQuery({
      queryKey,
      staleTime: 0,
      queryFn: async () => {
        await updated
        return allowed ? initial : { environmentId: 'lab', permissions: [] }
      },
    })
  })
  expect(screen.queryByText('快速发布')).toBeNull()
  expect(fetch).not.toHaveBeenCalled()
  await act(async () => {
    resume()
  })
  if (allowed) {
    expect(await screen.findByRole('button', { name: '快速发布' })).toBeTruthy()
    await waitFor(() => expect(fetch).toHaveBeenCalledOnce())
    expect(vi.mocked(fetch).mock.calls[0]?.[0]).toContain('/deploy/records')
  } else {
    await screen.findByText(msg.shell.states.forbiddenBlockTitle)
    expect(screen.queryByText('快速发布')).toBeNull()
    expect(fetch).not.toHaveBeenCalled()
  }
})

it('同一用户后台核对权限保留发布草稿，撤权后清除', async () => {
  const client = mount()
  fireEvent.click(screen.getByRole('button', { name: '快速发布' }))
  fireEvent.change(fieldEl('name')!, { target: { value: '正在填写' } })
  const queryKey = authKeys.navigation('lab')
  const initial = client.getQueryData(queryKey)
  let finish!: () => void
  const pending = new Promise<void>((resolve) => {
    finish = resolve
  })
  const refresh = client.fetchQuery({
    queryKey,
    staleTime: 0,
    queryFn: async () => {
      await pending
      return initial
    },
  })
  await act(async () => {
    finish()
    await refresh
  })
  expect(screen.getByDisplayValue('正在填写')).toBeTruthy()
  act(() => {
    client.setQueryData(queryKey, { environmentId: 'lab', permissions: [] })
  })
  await screen.findByText(msg.shell.states.forbiddenBlockTitle)
  expect(screen.queryByDisplayValue('正在填写')).toBeNull()
})

it('发布名称按字节校验，超限先提示并保持草稿，修正后才确认生产环境', async () => {
  mount()
  fireEvent.click(screen.getByText('快速发布'))
  const name = fieldEl('name')!
  fireEvent.change(name, { target: { value: '汉'.repeat(54) } })
  await choose('application', '订单应用')
  await choose('artifactId', '订单制品 · 1.0 · sample')
  await choose('nodeIds', '样例节点 (192.0.2.9)')
  fireEvent.click(screen.getByText('发起发布'))
  expect(await screen.findByText(/发布名称不超过 160 字节/)).toBeTruthy()
  expect(screen.queryByLabelText(/输入环境名称/)).toBeNull()
  expect(posts).toHaveLength(0)
  fireEvent.change(name, { target: { value: '汉'.repeat(53) + 'A' } })
  fireEvent.click(screen.getByText('发起发布'))
  expect(await screen.findByLabelText(/输入环境名称/)).toBeTruthy()
  expect(posts).toHaveLength(0)
})

it('没有配置修订时仍可选择制品和节点，沿用已发布配置', async () => {
  const original = fetch
  vi.stubGlobal('fetch', async (path: string, init: RequestInit) => {
    const u = new URL(path, 'http://test')
    if (u.pathname.endsWith('/config-center/files')) return Response.json({ items: [] })
    return original(path, init)
  })
  mount()
  fireEvent.click(screen.getByText('快速发布'))
  await choose('application', '订单应用')
  await choose('artifactId', '订单制品 · 1.0 · sample')
  await choose('nodeIds', '样例节点 (192.0.2.9)')
  expect(screen.queryByText(/没有可用选项/)).toBeNull()
})

it('生产确认后重新核验应用，提交原标识、配置修订与幂等键', async () => {
  mount()
  fireEvent.click(screen.getByText('快速发布'))
  fireEvent.change(fieldEl('name')!, { target: { value: '样例发布' } })
  await choose('application', '订单应用')
  await choose('artifactId', '订单制品 · 1.0 · sample')
  await choose('configId', '订单配置 · 未指定应用')
  await choose('configVersionId', 'v2')
  await choose('nodeIds', '样例节点 (192.0.2.9)')
  fireEvent.click(screen.getByText('发起发布'))
  const input = await screen.findByLabelText(/输入环境名称/)
  const modal = within(input.closest('[role="dialog"]')! as HTMLElement)
  const submit = modal.getByRole('button', { name: '发起发布' })
  expect(submit.hasAttribute('disabled')).toBe(true)
  fireEvent.change(input, { target: { value: '南区验证' } })
  archived = true
  fireEvent.click(submit)
  await modal.findByText('应用已归档')
  expect(posts).toHaveLength(0)
  archived = false
  // 确认按钮进入加载时，名称输入框也可能连续收到回车。
  fireEvent.keyDown(input, { key: 'Enter', keyCode: 13 })
  fireEvent.keyUp(input, { key: 'Enter', keyCode: 13 })
  fireEvent.keyDown(input, { key: 'Enter', keyCode: 13 })
  await modal.findByText('发布未完成')
  await waitFor(() => expect(posts).toHaveLength(1))
  expect(new Headers(posts[0].headers).get('Idempotency-Key')).toBeTruthy()
  expect(JSON.parse(String(posts[0].body))).toEqual({
    application: 'order-app',
    name: '样例发布',
    confirmEnvironment: '南区验证',
    artifactId: 'pkg',
    nodeIds: ['node'],
    configVersionId: 'revision',
  })
})

it('维护节点可选，非生产环境也先提示并等待确认，确认后仍可发起', async () => {
  maintenance = true
  mount(undefined, 'staging')
  fireEvent.click(screen.getByText('快速发布'))
  await choose('application', '订单应用')
  await choose('artifactId', '订单制品 · 1.0 · sample')
  await choose('nodeIds', '维护中 · 样例节点 (192.0.2.9)')
  expect(await screen.findByText(/样例节点正在维护/)).toBeTruthy()
  fireEvent.click(screen.getByText('发起发布'))
  const title = await screen.findByText('向维护中的主机发布？')
  const modal = within(title.closest('[role="dialog"]')! as HTMLElement)
  expect(modal.getByText(/样例节点正在维护/)).toBeTruthy()
  expect(posts).toHaveLength(0)
  fireEvent.click(modal.getByRole('button', { name: '发起发布' }))
  await waitFor(() => expect(posts).toHaveLength(1))
  const submitted = JSON.parse(String(posts[0].body))
  expect(submitted.nodeIds).toEqual(['node'])
  expect(submitted).not.toHaveProperty('environment')
})

it.each([
  ['failed', '重试', 'staging'],
  ['succeeded', '回滚', 'production'],
] as const)(
  '列表 %s 操作先重读详情，提示刚进入维护的可选主机并排除已退役主机',
  async (status, label, envClass) => {
    const item = {
      id: 'rel-1',
      name: '样例发布',
      projectId: 'lab',
      canRetry: status === 'failed',
      canRollback: status === 'succeeded',
      application: 'order-app',
      operation: 'deploy',
      status,
      artifactName: '订单制品',
      artifactVersion: '1.0',
      createdAt: '2026-12-20T08:00:00Z',
      nodeCount: 2,
    }
    releasesPages[''] = {
      items: [
        {
          ...item,
          envId: 'lab',
          kind: 'release',
          sourceName: item.artifactName,
          sourceVersion: item.artifactVersion,
        },
      ],
    }
    details['rel-1'] = {
      ...item,
      nodes: [
        {
          id: 't1',
          nodeId: 'n1',
          nodeName: 'host-1',
          status,
          maintenance: true,
          ...(status === 'succeeded'
            ? { rollbackReleaseId: 'base-1', rollbackVersion: '0.8' }
            : {}),
        },
        { id: 't2', nodeId: 'n2', nodeName: 'host-2', status, releaseBlockedReason: '已退役' },
      ],
    }
    mount(undefined, envClass)
    fireEvent.click(await screen.findByRole('button', { name: label }))
    const dialog = within(await screen.findByRole('dialog'))
    expect(dialog.getByText(/host-1正在维护/)).toBeTruthy()
    expect(dialog.getByText(/host-2（已退役）/)).toBeTruthy()
    expect(dialog.getByLabelText('host-2').hasAttribute('disabled')).toBe(true)
    const submit = dialog.getByRole('button', { name: label })
    expect(posts).toHaveLength(0)
    if (envClass === 'production') {
      expect(submit.hasAttribute('disabled')).toBe(true)
      fireEvent.change(dialog.getByLabelText(/输入环境名称/), { target: { value: '南区验证' } })
    }
    fireEvent.click(submit)
    await waitFor(() => expect(posts).toHaveLength(1))
    expect(JSON.parse(String(posts[0].body))).toEqual({
      nodeIds: ['n1'],
      ...(envClass === 'production' ? { confirmEnvironment: '南区验证' } : {}),
    })
  },
)

it('版本相同而上一发布不同时先选发布，重新选择时不保留另一组节点和维护提醒', async () => {
  const item = {
    id: 'rel-1',
    envId: 'lab',
    name: '服务升级',
    projectId: 'lab',
    kind: 'release',
    application: 'order-app',
    status: 'succeeded',
    operation: 'deploy',
    canRollback: true,
    canRetry: false,
    nodeCount: 3,
    sourceName: 'sample',
    sourceVersion: '2.0',
    createdAt: '2026-12-20T08:00:00Z',
  }
  releasesPages[''] = { items: [item] }
  details[item.id] = {
    ...item,
    nodes: ['1', '2', '3'].map((n) => ({
      id: 't' + n,
      nodeId: 'n' + n,
      nodeName: 'host-' + n,
      status: 'succeeded',
      maintenance: n === '3',
      rollbackVersion: '1.0',
      rollbackReleaseId: n === '2' ? 'config-b' : 'config-a',
    })),
  }
  mount(undefined, 'staging')
  fireEvent.click(await screen.findByRole('button', { name: '回滚' }))
  const dialog = within(await screen.findByRole('dialog'))
  const submit = dialog.getByRole('button', { name: '回滚' })
  const select = async (name: string) => {
    fireEvent.mouseDown(dialog.getByRole('combobox', { name: '上一发布' }))
    fireEvent.click(await findOption(name))
  }
  expect(dialog.getByText(/节点的上一发布不同/)).toBeTruthy()
  fireEvent.click(submit)
  await dialog.findByText(msg.release.releases.pickNodesRequired)
  expect(posts).toHaveLength(0)
  await select('1.0 · host-1 等 2 台 · config-a')
  expect(dialog.getByLabelText('全选（2 / 2）')).toBeTruthy()
  expect(dialog.getByText(/host-3正在维护/)).toBeTruthy()
  expect(dialog.queryByLabelText('host-2')).toBeNull()
  fireEvent.click(dialog.getByLabelText('host-1'))
  await select('1.0 · host-2 · config-b')
  expect(dialog.getByLabelText('全选（1 / 1）')).toBeTruthy()
  expect(dialog.getByLabelText('host-2')).toBeTruthy()
  expect(dialog.queryByText(/正在维护/)).toBeNull()
  fireEvent.click(submit)
  await waitFor(() => expect(posts).toHaveLength(1))
  expect(JSON.parse(String(posts[0].body))).toEqual({ nodeIds: ['n2'] })
})

it('缺发布执行权限时不显示新建入口', () => {
  mount(['env.settings:read'])
  expect(screen.queryByText('快速发布')).toBeNull()
})

it('R-10：名称和配置版本留空可直接提交并由服务端自动命名与沿用上次配置', async () => {
  postResponse = () =>
    Response.json(
      {
        id: 'rel-auto',
        projectId: 'lab',
        name: 'order-app 1.0',
        application: 'order-app',
        artifactId: 'pkg',
        artifactName: '订单制品',
        artifactVersion: '1.0',
        configVersionId: 'inherited-rev',
        status: 'queued',
        operation: 'deploy',
        nodeCount: 1,
        nodes: [],
        events: [],
        createdAt: '2026-12-20T08:00:00Z',
        updatedAt: '2026-12-20T08:00:00Z',
      },
      { status: 201 },
    )
  mount(undefined, 'staging')
  fireEvent.click(screen.getByText('快速发布'))
  await choose('application', '订单应用')
  await choose('artifactId', '订单制品 · 1.0 · sample')
  await choose('nodeIds', '样例节点 (192.0.2.9)')
  fireEvent.click(screen.getByText('发起发布'))
  expect(await screen.findByTestId('release-detail')).toBeTruthy()
  expect(posts).toHaveLength(1)
  expect(JSON.parse(String(posts[0].body))).toEqual({
    application: 'order-app',
    artifactId: 'pkg',
    nodeIds: ['node'],
  })
})

it('R-10：首次发布未选配置返回 422 时将错误绑定并聚焦到可选的配置文件字段', async () => {
  postResponse = () =>
    Response.json(
      {
        error: {
          code: 'VALIDATION_FAILED',
          message: '这个应用在该环境还没有成功的发布，首次发布请选择配置版本',
          details: {
            fields: [
              {
                field: 'configVersionId',
                message: '这个应用在该环境还没有成功的发布，首次发布请选择配置版本',
              },
            ],
          },
        },
      },
      { status: 422 },
    )
  mount(undefined, 'staging')
  fireEvent.click(screen.getByText('快速发布'))
  await choose('application', '订单应用')
  await choose('artifactId', '订单制品 · 1.0 · sample')
  await choose('nodeIds', '样例节点 (192.0.2.9)')
  fireEvent.click(screen.getByText('发起发布'))
  const errors = await screen.findAllByText(
    '这个应用在该环境还没有成功的发布，首次发布请选择配置版本',
  )
  expect(errors.length).toBeGreaterThanOrEqual(1)
  // configVersionId 控件尚未启用，错误映射到已启用的 configId 以便键盘直接聚焦选择
  const configInput = fieldEl('configId')!
  expect(configInput.hasAttribute('disabled')).toBe(false)
  expect(configInput.getAttribute('aria-invalid')).toBe('true')
})

it('搜索与更多筛选输入后保持组件不重挂、焦点与筛选气泡保留，同时重置游标栈', async () => {
  const row = (id: string, name: string) => ({
    id,
    envId: 'lab',
    kind: 'release',
    name,
    application: 'order-app',
    sourceName: '订单制品',
    sourceVersion: '1.0',
    configVersionId: 'revision',
    operation: 'deploy',
    nodeCount: 1,
    status: 'succeeded',
    createdAt: '2026-12-20T08:00:00Z',
  })
  releasesPages = {
    '': { items: [row('r1', '第一页发布')], nextCursor: 'cur-2' },
    'cur-2': { items: [row('r2', '第二页发布')] },
  }
  mount(undefined, 'staging')
  expect(await screen.findByText('第一页发布')).toBeTruthy()

  // 先翻到第二页，再修改搜索条件：搜索框元素实例不重挂且不丢焦点，且游标回到第一页
  fireEvent.click(screen.getByRole('button', { name: '下一页' }))
  expect(await screen.findByText('第二页发布')).toBeTruthy()

  const search = screen.getByPlaceholderText('搜索名称、服务、应用或来源') as HTMLInputElement
  search.focus()
  fireEvent.change(search, { target: { value: '第一页' } })
  fireEvent.keyDown(search, { key: 'Enter' })
  expect(await screen.findByText('第一页发布')).toBeTruthy()
  expect(screen.getByPlaceholderText('搜索名称、服务、应用或来源')).toBe(search)
  expect(document.activeElement).toBe(search)
  expect(screen.getByRole('button', { name: '上一页' }).hasAttribute('disabled')).toBe(true)
})

it('切换手机布局时快速发布和嵌套的上传草稿都保留', async () => {
  const phone = Object.assign(new EventTarget(), { matches: false })
  const original = window.matchMedia.bind(window)
  vi.stubGlobal('matchMedia', (query: string) => (query === PHONE_QUERY ? phone : original(query)))
  mount(['release.release:execute', 'env.settings:read', 'ops.software:write'])
  fireEvent.click(screen.getByText('快速发布'))
  fireEvent.change(fieldEl('name')!, { target: { value: '临时发布' } })
  const upload = await screen.findByRole('button', { name: '上传制品' })
  await waitFor(() => expect(upload.hasAttribute('disabled')).toBe(false))
  fireEvent.click(upload)
  fireEvent.change(await screen.findByLabelText('软件名称'), { target: { value: '待发布软件' } })
  for (const matches of [true, false]) {
    act(() => {
      phone.matches = matches
      phone.dispatchEvent(new Event('change'))
    })
    expect(screen.getByDisplayValue('临时发布')).toBeTruthy()
    expect(screen.getByDisplayValue('待发布软件')).toBeTruthy()
  }
  expect(posts).toHaveLength(0)
})

it('快速发布修改后取消保留草稿，明确离开后重开清空且没有发起发布', async () => {
  mount()
  fireEvent.click(screen.getByText('快速发布'))
  fireEvent.change(fieldEl('name')!, { target: { value: '保留发布草稿' } })
  fireEvent.click(screen.getByRole('button', { name: '取消' }))
  fireEvent.click(await screen.findByRole('button', { name: '继续编辑' }))
  await waitFor(() => expect(screen.queryByText('离开此页？')).toBeNull())
  expect(screen.getByDisplayValue('保留发布草稿')).toBeTruthy()
  fireEvent.click(screen.getByRole('button', { name: '取消' }))
  fireEvent.click(await screen.findByRole('button', { name: '离开' }))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  fireEvent.click(screen.getAllByText('快速发布')[0])
  expect(screen.queryByDisplayValue('保留发布草稿')).toBeNull()
  fireEvent.click(screen.getByRole('button', { name: '取消' }))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(posts).toHaveLength(0)
})

it.each(['回读失败', '本地摘要不符', '回执环境错误'])(
  '快速发布上传制品时阻止误选和重复写入 · %s',
  async (mode) => {
    vi.stubGlobal('crypto', webcrypto)
    mount(['release.release:execute', 'env.settings:read', 'ops.software:write'])
    fireEvent.click(screen.getByText('快速发布'))
    const add = await screen.findByRole('button', { name: '上传制品' })
    await waitFor(() => expect(add.hasAttribute('disabled')).toBe(false))
    fireEvent.click(add)
    const panel = within(screen.getAllByRole('dialog').at(-1)!)
    fireEvent.change(panel.getByLabelText('软件名称'), { target: { value: '增量包' } })
    fireEvent.change(panel.getByLabelText('版本号'), { target: { value: '2.0' } })
    const file = new File(['abc'], 'new.bin')
    Object.defineProperty(file, 'arrayBuffer', {
      value: async () => new TextEncoder().encode('abc').buffer,
    })
    const saved = {
      id: 'file-2',
      filename: file.name,
      name: '增量包',
      version: '2.0',
      size: 3,
      sha256:
        mode === '本地摘要不符'
          ? 'b'.repeat(64)
          : 'ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad',
      projectId: mode === '回执环境错误' ? 'other' : 'lab',
    }
    postResponse = () => Response.json(saved, { status: 201 })
    fireEvent.drop(panel.getByRole('button', { name: '拖入文件，或点击选择' }), {
      dataTransfer: { types: ['Files'], files: [file] },
    })
    await panel.findByText(uploadText.ready)
    // 先留一份无效的仓库回读，保证成功回执不能独自决定发布制品。
    details.artifacts = { items: [{ ...saved, sha256: 'c'.repeat(64) }] }
    fireEvent.click(panel.getByRole('button', { name: '上传' }))
    await panel.findByText(
      mode === '回读失败'
        ? uploadText.mismatch
        : mode === '本地摘要不符'
          ? uploadText.invalidDigest
          : uploadText.uncertain,
    )
    expect(posts).toHaveLength(1)
    expect(JSON.parse(String(posts[0].body))).toMatchObject({
      filename: file.name,
      uploadId: 'upload-1',
    })
    expect(panel.getByRole('button', { name: '重试 new.bin' })).toBeTruthy()
    expect(screen.queryByRole('button', { name: '发起发布' })).toBeNull()
    if (mode !== '回读失败') return
    details.artifacts = { items: [saved] }
    fireEvent.click(panel.getByRole('button', { name: '重试 new.bin' }))
    await screen.findByRole('button', { name: '发起发布' })
    expect(await screen.findByText('增量包 · 2.0 · new.bin')).toBeTruthy()
    expect(posts).toHaveLength(1)
  },
)

it('快速发布直达表单不提交任何部署，读取权限不完整时不打开表单', async () => {
  mount(undefined, 'staging', undefined, '?publish=1')
  expect(await screen.findByRole('dialog')).toBeTruthy()
  expect(posts).toEqual([])
  cleanup()
  mount(['release.release:execute'], 'staging', undefined, '?publish=1')
  await waitFor(() => expect(fetch).toHaveBeenCalled())
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(posts).toEqual([])
})

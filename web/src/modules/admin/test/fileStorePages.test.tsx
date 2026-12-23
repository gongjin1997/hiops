import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryRouter, RouterProvider } from '@/lib/router'

import { TestShell } from '@/testing/shell'
import { msg } from '@/i18n'
import { authKeys } from '@/lib/auth'
import { Component } from '../routes'
import L from '../fileStores/messages.json'
import type { Binding, Store } from '../fileStores/api'
import { ConfirmProvider } from '@/kit'

const C = msg.admin.common
const ST = msg.admin.env.storage
const platform = '/console/admin/integrations/storage'
const target = (env = 'lab') => '/console/admin/environments/' + env + '/storage'
const base = '/api/v1/system/integrations/object-stores'
const binding = (env = 'lab') =>
  '/api/v1/environments/' + env + '/integrations/storage-bindings/file_collect'
const hidden = 'synthetic-secret-09'
const config = {
  endpoint: 'https://store.invalid',
  bucket: 'archive-private',
  region: 'ea-1',
  signatureVersion: 'v4' as const,
}
const first: Store = {
  id: 'one',
  envId: 'lab',
  name: 'Archive',
  revision: 3,
  config,
  hasCredentials: true,
}
const second: Store = { ...first, id: 'two', name: 'Second', revision: 6 }
const empty: Binding = {
  function: 'file_collect',
  storeId: '',
  revision: 0,
  stores: [first, second],
}
const bound: Binding = { ...empty, storeId: 'one', revision: 4 }
const writePlatform = ['system.integration:read', 'system.integration:write']
const writeEnv = ['env.settings:read', 'env.settings:write']
const reject = (status: number, field?: string) =>
  Response.json(
    {
      error: {
        message: hidden,
        details: { field, config, credentials: { secretKey: hidden } },
      },
    },
    { status },
  )

interface Write {
  method: string
  path: string
  body: Record<string, unknown>
  key: string | null
  signal?: AbortSignal | null
}

function mount({
  path = target(),
  permissions = writeEnv,
  initial = empty,
  respond,
  read,
  wrongEnv = false,
}: {
  path?: string
  permissions?: string[]
  initial?: Binding
  wrongEnv?: boolean
  respond?: (index: number, write: Write) => Response | Promise<Response>
  read?: (path: string, count: number) => Response | Promise<Response> | undefined
} = {}) {
  const writes: Write[] = []
  const reads: string[] = []
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  const nav = (env: string, grants: string[]) => ({
    environmentId: wrongEnv ? 'other' : env,
    permissions: grants,
    platformPermissions: grants.filter((p) => p.startsWith('system.')),
    envPermissions: grants.filter((p) => p.startsWith('env.')),
  })
  const environments = [
    { id: 'lab', name: 'Lab', class: 'development' },
    { id: 'blue', name: 'Blue', class: 'staging' },
  ]
  let current = initial
  vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
    const full = new URL(url, 'https://console.invalid')
    const path = full.pathname
    if (init.method === 'GET') {
      reads.push(path)
      const injected = read?.(path, reads.filter((r) => r === path).length)
      if (injected) return injected
      if (path === '/api/v1/me') return Response.json({ user: { id: 'user' } })
      if (path === '/api/v1/me/navigation')
        return Response.json(nav(full.searchParams.get('environment') ?? '', permissions))
      if (path === '/api/v1/environments') return Response.json(environments)
      if (path === '/api/v1/openapi.json') return Response.json({ paths: {} })
      if (path === '/api/v1/system/integrations/status') return Response.json({ integrations: {} })
      if (path === '/api/v1/system/integrations') return Response.json({ items: [] })
      if (path === '/api/v1/system/environments/lab') return Response.json(environments[0])
      if (path.endsWith('/integrations/k8s_cluster'))
        return Response.json({ scope: 'lab', kind: 'k8s_cluster' })
      if (path.endsWith('/integrations/object_store'))
        return Response.json({ config, kind: 'object_store', source: 'environment' })
      if (path === base)
        return Response.json({ items: [{ ...first, credentials: { secretKey: hidden } }, second] })
      if (path === binding())
        return Response.json({ ...current, config, credentials: { secretKey: hidden } })
      if (path === binding('blue')) return Response.json({ ...empty, stores: [] })
      return reject(404)
    }
    const request = {
      method: init.method!,
      path,
      body: JSON.parse(String(init.body)),
      key: new Headers(init.headers).get('Idempotency-Key'),
      signal: init.signal,
    }
    writes.push(request)
    if (respond) return respond(writes.length, request)
    if (path === binding() && init.method === 'PUT') {
      current = { ...current, revision: current.revision + 1, storeId: request.body.storeId }
      return Response.json(current)
    }
    return reject(403)
  })
  const router = createMemoryRouter([{ path: '/console/admin/*', element: <Component /> }], {
    initialEntries: [path],
  })
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <ConfirmProvider>
          <RouterProvider router={router} />
        </ConfirmProvider>
      </QueryClientProvider>
    </TestShell>,
  )
  return {
    writes,
    reads,
    client,
    go: (url: string) =>
      act(async () => {
        await router.navigate(url)
      }),
    revoke: () =>
      act(() => {
        client.setQueryData(authKeys.navigation('lab'), nav('lab', ['env.settings:read']))
      }),
  }
}

const button = (name: string) => screen.getByRole<HTMLButtonElement>('button', { name })
const click = (name: string) => fireEvent.click(button(name))
const dialog = () => within(screen.getByRole('dialog'))
const field = (name: string) => dialog().getByLabelText<HTMLInputElement>(name)
const change = (name: string, value: string) => fireEvent.change(field(name), { target: { value } })
const row = (name = first.name) => within(screen.getByText(name).closest('tr')!)
const action = (name: string) => fireEvent.click(row().getByRole('button', { name }))
const save = () => fireEvent.click(dialog().getByRole('button', { name: C.save }))
const select = async (value: string) => {
  fireEvent.mouseDown(screen.getByRole('combobox', { name: L.choose }))
  fireEvent.click((await screen.findAllByText(value)).at(-1)!)
}
const clean = (client: QueryClient) => {
  const ui =
    document.body.innerHTML +
    JSON.stringify(
      client
        .getQueryCache()
        .getAll()
        .map((q) => q.state.data),
    )
  for (const text of [config.endpoint, config.bucket, hidden]) expect(ui).not.toContain(text)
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

describe('文件收集选用', () => {
  it('仅有本环境权限可选用，首次不暗选，切换使用双修订，取消和确认解绑分开', async () => {
    const { writes, reads, client } = mount()
    await screen.findByText(L.none)
    expect(button(L.saveBinding).disabled).toBe(true)
    expect(screen.getByText(L.gate + L.history)).toBeTruthy()
    expect(reads.some((p) => p.includes('/system/') || p.endsWith('object_store'))).toBe(false)
    clean(client)
    await select('Archive · 修订 3')
    expect(writes).toHaveLength(0)
    click(L.saveBinding)
    await screen.findByText(first.name, {}, { timeout: 3500 })
    await select('Second · 修订 6')
    click(L.saveBinding)
    await screen.findByText(second.name)
    click(L.unbind)
    await screen.findByText(L.unbindHint)
    click(C.cancel)
    expect(writes).toHaveLength(2)
    click(L.unbind)
    click(L.confirmUnbind)
    await screen.findByText(L.none)
    expect(writes.map((r) => r.body)).toEqual([
      { revision: 0, storeId: 'one', storeRevision: 3 },
      { revision: 1, storeId: 'two', storeRevision: 6 },
      { revision: 2, storeId: '', storeRevision: 0 },
    ])
    expect(writes.every((r) => r.path === binding() && r.method === 'PUT' && !!r.key)).toBe(true)
    expect(new Set(writes.map((r) => r.key)).size).toBe(3)
    expect(screen.queryByText(L.unbind)).toBeNull()
    clean(client)
  })

  it('有平台环境写权但环境只读，不可选用或解绑，原有连接单独打开', async () => {
    const { reads, writes } = mount({
      initial: bound,
      permissions: ['system.environment:read', 'system.environment:write', 'env.settings:read'],
    })
    await screen.findByText(L.noWrite)
    expect(screen.getByText(first.name)).toBeTruthy()
    expect(screen.queryByText(L.saveBinding)).toBeNull()
    expect(screen.queryByText(L.unbind)).toBeNull()
    expect(reads.some((p) => p.endsWith('object_store'))).toBe(false)
    fireEvent.click(screen.getByText(L.legacy))
    await screen.findByDisplayValue(config.endpoint)
    expect(writes).toEqual([])
  })

  it.each([{ permissions: writePlatform }, { wrongEnv: true }])(
    '目标环境读权缺失或错位时不读候选 %#',
    async (options) => {
      const { reads, writes } = mount(options)
      await screen.findByText(L.denied)
      expect(reads).not.toContain(binding())
      expect(writes).toHaveLength(0)
    },
  )

  it.each([403, 404, 422])('读取 %i 不展示空绑定或服务端信息', async (status) => {
    const { client, writes } = mount({
      read: (path) => (path === binding() ? reject(status) : undefined),
    })
    await screen.findByText(
      status === 403 ? L.denied : status === 404 ? L.missing : L.bindingInvalid,
    )
    expect(screen.queryByText(L.none)).toBeNull()
    expect(writes).toHaveLength(0)
    clean(client)
  })

  it.each([403, 404, 409, 422])(
    '保存 %i 不自动重提，按状态清除候选或回读最新修订',
    async (status) => {
      const { writes, client, reads } = mount({
        respond: () => reject(status, 'storeId'),
        read: (path, count) =>
          path === binding() && count > 1 ? Response.json({ ...bound, revision: 12 }) : undefined,
      })
      await screen.findByText(L.none)
      await select('Second · 修订 6')
      click(L.saveBinding)
      await screen.findByText(
        { 403: L.denied, 404: L.missing, 409: L.bindingConflict, 422: L.bindingInvalid }[status]!,
      )
      if (status === 403) expect(screen.queryByRole('combobox')).toBeNull()
      else {
        await screen.findByText('选用修订 12')
        expect(button(L.saveBinding).disabled).toBe(true)
        expect(reads.filter((p) => p === binding())).toHaveLength(2)
      }
      expect(writes.length).toBe(1)
      clean(client)
    },
  )

  it('切环境中止保存，迟到结果不串环境，重复点击只提交一次', async () => {
    let done!: (r: Response) => void
    const pending = new Promise<Response>((r) => {
      done = r
    })
    const { go, client, writes } = mount({ respond: () => pending })
    await screen.findByText(L.none)
    await select('Archive · 修订 3')
    const commit = button(L.saveBinding)
    fireEvent.click(commit)
    fireEvent.click(commit)
    await go(target('blue'))
    await screen.findByText(L.noOptions)
    expect(writes[0].signal?.aborted).toBe(true)
    await act(async () => {
      done(Response.json({ ...bound, revision: 1 }))
      await pending
    })
    expect(screen.queryByText(first.name)).toBeNull()
    expect(screen.queryByText(L.bindingSaved)).toBeNull()
    expect(writes).toHaveLength(1)
    clean(client)
  })

  it('解绑确认中撤权会关闭旧确认并清理可写表单', async () => {
    const { revoke, writes } = mount({ initial: bound })
    await screen.findByText(first.name, {}, { timeout: 3500 })
    click(L.unbind)
    await screen.findByText(L.unbindHint)
    revoke()
    await screen.findByText(L.noWrite)
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(screen.queryByRole('combobox')).toBeNull()
    expect(writes).toHaveLength(0)
  })

  it('键盘选择、确认和 Esc 取消解绑', async () => {
    const user = userEvent.setup()
    const { writes } = mount()
    const picker = await screen.findByRole('combobox', { name: L.choose })
    picker.focus()
    await user.keyboard('{Enter}')
    await screen.findByRole('option', { name: /Archive/ })
    fireEvent.keyDown(picker, { key: 'ArrowDown', which: 40, keyCode: 40 })
    fireEvent.keyDown(picker, { key: 'Enter', which: 13, keyCode: 13 })
    await waitFor(() => expect(button(L.saveBinding).disabled).toBe(false))
    expect(writes).toHaveLength(0)
    button(L.saveBinding).focus()
    await user.keyboard('{Enter}')
    await screen.findByText(L.unbind)
    button(L.unbind).focus()
    await user.keyboard('{Enter}')
    await screen.findByText(L.unbindHint)
    await user.keyboard('{Escape}')
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(writes).toHaveLength(1)
  })
})

const registry = { path: platform, permissions: writePlatform }
async function edit() {
  await screen.findByText(first.name, {}, { timeout: 3500 })
  action(C.edit)
  await screen.findByRole('dialog')
}
async function envChoice(label: string) {
  fireEvent.mouseDown(dialog().getByRole('combobox', { name: L.env }))
  fireEvent.click((await screen.findAllByText(label)).at(-1)!)
}
async function menuDelete() {
  action(C.more)
  fireEvent.click(await screen.findByText(C.delete))
  await screen.findByText(L.confirmRemove)
}

describe('按环境登记多个存储', () => {
  it('新登记明确选择环境，切换环境清除凭据，保存和显式测试分离，保留原来两种配置', async () => {
    const { writes, reads, client } = mount({
      ...registry,
      respond: () =>
        Response.json(
          {
            ...first,
            id: 'new',
            name: 'added',
            envId: 'blue',
            revision: 1,
          },
          { status: 201 },
        ),
    })
    await screen.findByText(first.name, {}, { timeout: 3500 })
    expect(screen.getByText(msg.admin.integrations.storage.defaultTitle)).toBeTruthy()
    expect(screen.getByText(msg.admin.integrations.storage.softwareTitle)).toBeTruthy()
    click(L.add)
    await screen.findByRole('dialog')
    await envChoice('Lab · lab')
    change(L.name, ' added ')
    change(ST.endpoint, config.endpoint)
    change(ST.bucket, config.bucket)
    change(ST.region, config.region)
    change(ST.accessKey, 'a')
    change(ST.secretKey, hidden)
    expect(field(ST.accessKey).type).toBe('password')
    expect(field(ST.secretKey).type).toBe('password')
    await envChoice('Blue · blue')
    expect(field(ST.secretKey).value).toBe('')
    expect(field(ST.accessKey).value).toBe('')
    expect(field(ST.endpoint).value).toBe('')
    expect(field(ST.bucket).value).toBe('')
    change(L.name, ' added ')
    change(ST.endpoint, config.endpoint)
    change(ST.bucket, config.bucket)
    change(ST.region, config.region)
    save()
    await waitFor(() => expect(dialog().getAllByText(L.credentialError).length).toBeGreaterThan(0))
    expect(writes).toEqual([])
    change(ST.accessKey, 'b')
    change(ST.secretKey, hidden)
    save()
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(writes).toHaveLength(1)
    expect(writes[0]).toMatchObject({
      path: base,
      method: 'POST',
      body: {
        envId: 'blue',
        name: 'added',
        config,
        credentials: { accessKey: 'b', secretKey: hidden },
      },
    })
    expect(writes[0].body).not.toHaveProperty('revision')
    expect(writes[0].key).toBeTruthy()
    expect(reads.filter((p) => p === base)).toHaveLength(2)
    expect(client.getMutationCache().getAll()).toHaveLength(0)
    expect(document.body.innerHTML).not.toContain(hidden)
  })

  it('编辑仅更改名称携原修订并省略凭据，环境锁定，双击不重复提交', async () => {
    let finish!: (response: Response) => void
    const pending = new Promise<Response>((r) => {
      finish = r
    })
    const { writes } = mount({ ...registry, respond: () => pending })
    await edit()
    expect(dialog().getByRole<HTMLInputElement>('combobox').disabled).toBe(true)
    expect(field(ST.secretKey).value).toBe('')
    change(L.name, 'renamed')
    save()
    save()
    await waitFor(() => expect(writes).toHaveLength(1))
    expect(writes[0].method).toBe('PUT')
    expect(writes[0].path).toBe(base + '/one')
    expect(writes[0].body).toEqual({ envId: 'lab', name: 'renamed', config, revision: 3 })
    finish(Response.json({ ...first, name: 'renamed', revision: 4 }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(writes).toHaveLength(1)
  })

  it('端点更换不可沿用旧钥，422 清空两项凭据并保留可修正字段', async () => {
    const { writes } = mount({ ...registry, respond: () => reject(422, 'config') })
    await edit()
    change(ST.accessKey, 'old-access')
    change(ST.secretKey, hidden)
    change(ST.endpoint, 'https://new.invalid')
    expect(field(ST.secretKey).value).toBe('')
    save()
    await waitFor(() => expect(dialog().getAllByText(L.credentialError).length).toBeGreaterThan(0))
    expect(writes).toHaveLength(0)
    change(ST.accessKey, 'ak')
    change(ST.secretKey, hidden)
    save()
    await screen.findByText(L.configError)
    expect(writes[0].body.credentials).toEqual({ accessKey: 'ak', secretKey: hidden })
    expect(field(ST.secretKey).value).toBe('')
    expect(field(ST.accessKey).value).toBe('')
    expect(field(ST.endpoint).value).toBe('https://new.invalid')
    expect(document.body.innerHTML).not.toContain(hidden)
  })

  it('编辑发生 409 自动回读，旧草稿不覆盖新修订', async () => {
    const { writes } = mount({
      ...registry,
      respond: () => reject(409),
      read: (path, count) =>
        path === base && count > 1
          ? Response.json({ items: [{ ...first, revision: 9 }] })
          : undefined,
    })
    await edit()
    change(L.name, 'stale')
    save()
    await screen.findByText(L.stale)
    expect(dialog().queryByText(C.save)).toBeNull()
    expect(screen.getByText('修订 9')).toBeTruthy()
    expect(writes).toHaveLength(1)
    expect(writes[0].body.revision).toBe(3)
  })

  it('引用未释放时服务端拒绝改删，不推断已删除，不用旧配置绕行', async () => {
    const { writes, reads } = mount({ ...registry, respond: () => reject(409) })
    await edit()
    save()
    await waitFor(() => expect(dialog().getByText(L.conflict)).toBeTruthy())
    click(C.cancel)
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    await menuDelete()
    click(C.cancel)
    expect(writes).toHaveLength(1)
    await menuDelete()
    click(L.confirmRemove)
    await waitFor(() => expect(reads.filter((p) => p === base).length).toBe(3))
    expect(writes.map((w) => w.method)).toEqual(['PUT', 'DELETE'])
    expect(writes.every((w) => w.path === base + '/one' && w.body.revision === 3 && w.key)).toBe(
      true,
    )
    expect(screen.getByText(first.name)).toBeTruthy()
    expect(screen.queryByText(C.deleted)).toBeNull()
    expect(screen.getByText(L.protected)).toBeTruthy()
  })

  it('确认删除后按返回编号回读，未影响另一存储', async () => {
    const { writes } = mount({
      ...registry,
      respond: () => Response.json({ id: first.id }),
      read: (path, count) =>
        path === base && count > 1 ? Response.json({ items: [second] }) : undefined,
    })
    await screen.findByText(first.name, {}, { timeout: 3500 })
    await menuDelete()
    click(L.confirmRemove)
    await screen.findByText(C.deleted)
    expect(writes[0]).toMatchObject({
      method: 'DELETE',
      path: base + '/one',
      body: { revision: 3 },
    })
    expect(screen.queryByText(first.name)).toBeNull()
    expect(screen.getByText(second.name)).toBeTruthy()
  })

  it('测试必须显式触发，200 中的 false 是失败，结果按目标和修订隔离', async () => {
    const { writes } = mount({
      ...registry,
      respond: (index) => Response.json({ passed: index === 2, revision: 3 }),
    })
    await screen.findByText(first.name, {}, { timeout: 3500 })
    expect(writes.length).toBe(0)
    action(C.test)
    await screen.findByText(L.failed)
    expect(row(second.name).getByText(L.untested)).toBeTruthy()
    action(C.test)
    await screen.findByText(L.passed)
    expect(writes.map((r) => [r.path, r.body, r.key])).toEqual(
      Array(2).fill([base + '/one/test', { revision: 3 }, null]),
    )
  })

  it('逐项保留同次页面中不同存储的回执，刷新后不伪造历史结果', async () => {
    mount({
      ...registry,
      respond: (index) =>
        Response.json(index === 1 ? { revision: 3, passed: true } : { revision: 6, passed: false }),
    })
    await screen.findByText(first.name, {}, { timeout: 3500 })
    action(C.test)
    await screen.findByText(L.passed)
    fireEvent.click(row(second.name).getByRole('button', { name: C.test }))
    await screen.findByText(L.failed)
    expect(row().getByText(L.passed)).toBeTruthy()
    click(C.refresh)
    await waitFor(() => expect(screen.getAllByText(L.untested)).toHaveLength(2))
  })

  it('网络错误没有伪造回执，保留草稿，原样重试复用幂等键', async () => {
    const { writes } = mount({
      ...registry,
      respond: (index) => {
        if (index === 1) throw new TypeError(hidden)
        return Response.json({ ...first, revision: 4 })
      },
    })
    await edit()
    save()
    await screen.findByText(L.unknown)
    expect(screen.queryByText(C.saved)).toBeNull()
    save()
    await screen.findByText(C.saved)
    expect(writes[0].key).toBeTruthy()
    expect(writes[1].key).toBe(writes[0].key)
  })

  it('只读平台可查详情，不开放写和测试，不把响应附带的凭据带入缓存或详情', async () => {
    const { writes, client } = mount({
      path: platform,
      permissions: ['system.integration:read', 'env.settings:write'],
    })
    await screen.findByText(first.name, {}, { timeout: 3500 })
    expect(screen.queryByText(L.add)).toBeNull()
    expect(row().queryByText(C.test)).toBeNull()
    expect(row().queryByText(C.edit)).toBeNull()
    click(first.name)
    await screen.findByText(L.detail)
    expect(dialog().getByDisplayValue(config.endpoint)).toBeTruthy()
    expect(dialog().queryByLabelText(ST.accessKey)).toBeNull()
    expect(dialog().queryByText(C.save)).toBeNull()
    expect(
      JSON.stringify(
        client
          .getQueryCache()
          .getAll()
          .map((q) => q.state.data),
      ),
    ).not.toContain(hidden)
    expect(writes).toHaveLength(0)
  })

  it('环境设置写权不能进入平台登记页', async () => {
    const { reads } = mount({ path: platform })
    await screen.findByText(/没有权限/)
    expect(reads).not.toContain(base)
  })

  it.each([403, 404])('登记详情返回 %i 不泄漏原文，清除或锁定已失效的编辑器', async (status) => {
    mount({
      ...registry,
      respond: () => reject(status),
      read: (path, count) =>
        path === base && count > 1 ? Response.json({ items: [] }) : undefined,
    })
    await edit()
    save()
    await screen.findByText(status === 403 ? L.denied : L.stale)
    if (status === 403) expect(screen.queryByRole('dialog')).toBeNull()
    expect(screen.queryByText(first.name)).toBeNull()
    expect(document.body.innerHTML).not.toContain(hidden)
  })
})

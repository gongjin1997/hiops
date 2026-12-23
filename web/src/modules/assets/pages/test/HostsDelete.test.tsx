// 删除主机（P6-09，docs/design/页面设计.md 7.6，决策 D59）：勾选后批量操作条里“删除”；只打删除标记。
// 一台、非生产环境是普通确认；多台输入环境名称，生产环境的一台输入主机名（DESIGN 8.3 的 L3）；
// 有一台不能删时整批不删，原因留在确认框里；只读成员没有勾选框。
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { msg } from '@/i18n'
import { ConfirmProvider } from '@/kit'
import { HostsPage } from '../HostsPage'

const H = msg.assets.hosts

afterEach(() => {
  cleanup()
  window.localStorage.clear()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

const host = (id: string, hostName: string, address: string) => ({
  id,
  hostName,
  address,
  lifecycleStatus: 'active',
  channelType: 'agent',
  revision: 1,
})

function mount(
  opts: {
    envClass?: string
    envName?: string
    write?: boolean
    refuse?: { value: string }
    count?: number
    refuseRetire?: string
  } = {},
) {
  let hosts = opts.count
    ? Array.from({ length: opts.count }, (_, i) =>
        host(`h${i + 1}`, `bulk-node-${String(i + 1).padStart(2, '0')}`, `10.0.1.${i + 1}`),
      )
    : [
        host('h1', 'app-node-01', '10.0.0.11'),
        host('h2', 'app-node-02', '10.0.0.12'),
        host('h3', 'db-node-03', '10.0.0.13'),
      ]
  const posts: unknown[] = []
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.me, {
    user: { id: 'u1', name: '运维', isAdmin: false, subjectType: 'user' },
  })
  client.setQueryData(envKeys.list, [
    {
      id: 'lab',
      appId: 'app-lab',
      name: opts.envName ?? '实施验证',
      class: opts.envClass ?? 'staging',
    },
  ])
  client.setQueryData(authKeys.navigation('lab'), {
    environmentId: 'lab',
    permissions:
      opts.write === false
        ? ['cmdb.asset:read', 'node.agent:read']
        : ['cmdb.asset:read', 'cmdb.asset:write', 'node.agent:read'],
  })
  vi.stubGlobal('fetch', async (url: string, init?: RequestInit) => {
    const path = new URL(url, 'http://local').pathname
    if (path.endsWith('/hosts/batch-delete') && init?.method === 'POST') {
      const body = JSON.parse(String(init.body)) as { ids: string[] }
      posts.push(body)
      if (opts.refuse?.value)
        return Response.json({ error: { message: opts.refuse.value } }, { status: 409 })
      hosts = hosts.filter((h) => !body.ids.includes(h.id))
      return Response.json({ deleted: body.ids.length, ids: body.ids })
    }
    const life = path.match(/\/hosts\/([^/]+)\/lifecycle$/)
    if (life && init?.method === 'PUT') {
      const body = JSON.parse(String(init.body)) as { status: string; revision: number }
      posts.push({ id: life[1], ...body })
      if (life[1] === opts.refuseRetire)
        return Response.json({ error: { message: '主机有在途作业' } }, { status: 409 })
      hosts = hosts.map((h) =>
        h.id === life[1] ? { ...h, lifecycleStatus: body.status, revision: h.revision + 1 } : h,
      )
      return Response.json(hosts.find((h) => h.id === life[1]))
    }
    if (path.endsWith('/hosts')) return Response.json({ total: hosts.length, items: hosts })
    return Response.json({ items: [], total: 0 })
  })
  const router = createMemoryRouter(
    [{ path: '/console/env/:env/assets/hosts', element: <HostsPage /> }],
    {
      initialEntries: ['/console/env/lab/assets/hosts'],
    },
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
  return posts
}

const rowOf = async (name: string) =>
  (await screen.findByRole('link', { name })).closest('tr') as HTMLElement
const tick = async (name: string) =>
  fireEvent.click(within(await rowOf(name)).getByRole('checkbox'))
const listed = (name: string) => screen.queryByRole('link', { name, hidden: true }) !== null

describe('删除主机（P6-09）', () => {
  it('一台、非生产环境：普通确认，确认后按编号删除，主机离开列表', async () => {
    const posts = mount()
    await tick('app-node-01')
    fireEvent.click(screen.getByRole('button', { name: H.deleteSelected }))
    const ask = within(await screen.findByRole('dialog'))
    expect(ask.getByText(H.deleteTitle(1, 'app-node-01'))).toBeTruthy()
    expect(ask.getByText(H.deleteBody)).toBeTruthy()
    expect(ask.getByText(H.deleteRule)).toBeTruthy()
    expect(ask.queryByRole('textbox')).toBeNull()
    expect(ask.queryByText(msg.common.productionTarget('实施验证'))).toBeNull()
    fireEvent.click(ask.getByRole('button', { name: H.deleteOk }))
    expect(await screen.findByText(H.deleted(1))).toBeTruthy()
    await waitFor(() => expect(listed('app-node-01')).toBe(false))
    expect(listed('app-node-02')).toBe(true)
    expect(posts).toEqual([{ ids: ['h1'] }])
  })

  it('多台：列出主机名，输入环境名称后才能删；有一台不能删时原因留在确认框里，整批不删', async () => {
    const refuse = {
      value: '主机 app-node-02：主机仍有未结或已分配的资源申请，无法删除。这一批都没有删除',
    }
    const posts = mount({ refuse })
    await tick('app-node-01')
    await tick('app-node-02')
    fireEvent.click(screen.getByRole('button', { name: H.deleteSelected }))
    const ask = within(await screen.findByRole('dialog'))
    expect(ask.getByText(H.deleteTitle(2, 'app-node-01'))).toBeTruthy()
    expect(ask.getByText(H.deleteNames(['app-node-01', 'app-node-02']))).toBeTruthy()
    expect(ask.getByText(msg.common.typeEnvToConfirmBefore, { exact: false })).toBeTruthy()
    const ok = ask.getByRole<HTMLButtonElement>('button', { name: H.deleteOk })
    expect(ok.disabled).toBe(true)
    fireEvent.change(ask.getByRole('textbox'), { target: { value: '实施' } })
    expect(ok.disabled).toBe(true)
    fireEvent.change(ask.getByRole('textbox'), { target: { value: '实施验证' } })
    expect(ok.disabled).toBe(false)
    fireEvent.click(ok)
    expect(await ask.findByText(refuse.value)).toBeTruthy()
    expect(listed('app-node-01')).toBe(true)

    refuse.value = ''
    fireEvent.click(ok)
    expect(await screen.findByText(H.deleted(2))).toBeTruthy()
    await waitFor(() => expect(listed('app-node-02')).toBe(false))
    expect(listed('app-node-01')).toBe(false)
    expect(listed('db-node-03')).toBe(true)
    expect(posts).toEqual([{ ids: ['h1', 'h2'] }, { ids: ['h1', 'h2'] }])
  })

  it('生产环境：确认框顶部有红色环境标签，一台也要输入主机名', async () => {
    const posts = mount({ envClass: 'production', envName: '华东生产' })
    await tick('db-node-03')
    fireEvent.click(screen.getByRole('button', { name: H.deleteSelected }))
    const ask = within(await screen.findByRole('dialog'))
    expect(ask.getByText(msg.common.productionTarget('华东生产'))).toBeTruthy()
    const ok = ask.getByRole<HTMLButtonElement>('button', { name: H.deleteOk })
    expect(ok.disabled).toBe(true)
    fireEvent.change(ask.getByRole('textbox'), { target: { value: '华东生产' } })
    expect(ok.disabled).toBe(true)
    fireEvent.change(ask.getByRole('textbox'), { target: { value: 'db-node-03' } })
    fireEvent.click(ok)
    await waitFor(() => expect(posts).toEqual([{ ids: ['h3'] }]))
    await waitFor(() => expect(listed('db-node-03')).toBe(false))
  })

  it('只读成员没有勾选框，也就没有删除', async () => {
    mount({ write: false })
    const row = await rowOf('app-node-01')
    expect(within(row).queryByRole('checkbox')).toBeNull()
    expect(screen.queryByRole('button', { name: H.deleteSelected })).toBeNull()
  })

  it('U-06 主机多时按页渲染：每页 20 台，总数写全量，翻页看到后面的主机', async () => {
    mount({ count: 25 })
    expect(await screen.findByRole('link', { name: 'bulk-node-01' })).toBeTruthy()
    expect(listed('bulk-node-20')).toBe(true)
    expect(listed('bulk-node-21')).toBe(false)
    expect(screen.getByText(msg.common.total('25'))).toBeTruthy()
    // jsdom has no Element.scrollTo; the table scrolls to the top on a page change.
    Object.defineProperty(HTMLElement.prototype, 'scrollTo', {
      value: () => {},
      configurable: true,
      writable: true,
    })
    const two = screen.getByRole('button', { name: /^第 2 页/ })
    fireEvent.click(two.querySelector('a') ?? two)
    expect(await screen.findByRole('link', { name: 'bulk-node-25' })).toBeTruthy()
    expect(listed('bulk-node-01')).toBe(false)
    delete (HTMLElement.prototype as { scrollTo?: unknown }).scrollTo
  })
})

// 页面设计 7.6：批量退役排在删除前面，可以在单台主机上恢复；逐台退役，个别失败不影响其余。
describe('批量退役主机', () => {
  const batchRetire = () => {
    const buttons = screen.getAllByRole('button', { name: H.retireSelected })
    const bar = buttons.find((b) => !b.closest('tr'))
    if (!bar) throw new Error('no batch retire button')
    fireEvent.click(bar)
  }
  it('多台输入环境名称后逐台按修订退役，结果写明没退役的主机', async () => {
    const posts = mount({ refuseRetire: 'h2' })
    await tick('app-node-01')
    await tick('app-node-02')
    batchRetire()
    const ask = within(await screen.findByRole('dialog'))
    expect(ask.getByText(H.retireBatchTitle(2, 'app-node-01'))).toBeTruthy()
    expect(ask.getByText(H.retireBatchBody)).toBeTruthy()
    fireEvent.change(ask.getByRole('textbox'), { target: { value: '实施验证' } })
    fireEvent.click(ask.getByRole('button', { name: H.retireOk }))
    expect(await screen.findByText(H.retireBatchPartial(1, ['app-node-02']))).toBeTruthy()
    expect(posts).toEqual([
      { id: 'h1', status: 'retired', reason: '', revision: 1 },
      { id: 'h2', status: 'retired', reason: '', revision: 1 },
    ])
  })
})

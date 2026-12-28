import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryRouter, RouterProvider } from '@/lib/router'

import { TestShell } from '@/testing/shell'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { msg } from '@/i18n'
import { groupListKey } from '@/lib/query/hosts'
import { deliveryKeys } from '../api'
import { ParamsPage } from '../pages/ParamsPage'
import { fileLimit } from '../paramImport/file'
import L from '../paramImport/messages.json'

const P = msg.delivery.params
const secret = 'synthetic-only-571'
const csv = 'key,value,sensitive\nlimit,' + secret + ',true'
const route = (env: string, tab: string) => '/console/env/' + env + '/delivery/params/' + tab
const base = '/api/v1/environments/lab/delivery/params/'
const permissions = (write: boolean) => ({
  permissions: write ? ['delivery.param:read', 'delivery.param:write'] : ['delivery.param:read'],
})
const ok = (imported = 1) => Response.json({ imported })
const denied = (status: number, fields: string[] = []) =>
  Response.json(
    {
      error: {
        message: secret,
        details: { fields: fields.map((field) => ({ field, message: secret })) },
      },
    },
    { status },
  )

function mount({
  tab = 'environment',
  write = true,
  withVersion = false,
  post = () => ok(),
}: {
  tab?: string
  write?: boolean
  withVersion?: boolean
  post?: (index: number) => Response | Promise<Response>
} = {}) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.bootstrap, { site: { timezone: 'Asia/Shanghai' } })
  client.setQueryData(envKeys.list, [])
  const version = {
    id: 'v',
    product: 'test',
    version: '1',
    services: [{ name: 'orders' }],
    parameters: [],
  }
  client.setQueryData(deliveryKeys.version('v'), version)
  for (const env of ['lab', 'next']) {
    client.setQueryData(authKeys.navigation(env), permissions(write))
    client.setQueryData(deliveryKeys.envVersions(env), { items: withVersion ? [version] : [] })
    client.setQueryData(deliveryKeys.sitePlan(env, 'test', 'v'), { product: 'test', bindings: [] })
    client.setQueryData(groupListKey(env), { items: [] })
    client.setQueryData(deliveryKeys.globalParams(env), { items: [] })
    client.setQueryData(deliveryKeys.serviceParams(env), { items: [] })
    client.setQueryData(deliveryKeys.paramHistory(env, {}), { items: [] })
    client.setQueryData(deliveryKeys.paramHistory(env, { category: 'global', q: 'filtered' }), {
      items: [],
    })
  }

  const writes: {
    path: string
    method: string
    data: string
    key: string
    signal?: AbortSignal | null
  }[] = []
  const reads: string[] = []
  vi.stubGlobal('fetch', async (path: string, init: RequestInit) => {
    const method = init.method ?? 'GET'
    if (method !== 'GET') {
      writes.push({
        path,
        method,
        data: String(init.body),
        key: new Headers(init.headers).get('Idempotency-Key') ?? '',
        signal: init.signal,
      })
      return post(writes.length)
    }
    reads.push(path)
    if (path.includes('/site/plan?')) return Response.json({ product: 'test', bindings: [] })
    if (path.startsWith(base + 'history?')) {
      return Response.json({
        items: [
          {
            id: 'h',
            envId: 'lab',
            paramKey: 'history-loaded',
            category: 'global',
            action: 'import',
            sensitive: true,
            oldValue: secret,
            newValue: secret,
            createdAt: '',
          },
        ],
      })
    }
    return Response.json({
      items: [
        {
          id: 'p',
          key: 'list-loaded',
          mapping: 'orders',
          appid: 'lab',
          value: secret,
          hasValue: true,
          sensitive: true,
          updatedAt: '',
        },
      ],
    })
  })
  const router = createMemoryRouter(
    [{ path: '/console/env/:env/delivery/params/:tab', element: <ParamsPage /> }],
    {
      initialEntries: [route('lab', tab)],
    },
  )
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </TestShell>,
  )
  return {
    client,
    writes,
    reads,
    go: (env: string, target = tab) =>
      act(async () => {
        await router.navigate(route(env, target))
      }),
  }
}

const button = (name: string) => screen.getByRole<HTMLButtonElement>('button', { name })
const click = (name: string) => fireEvent.click(button(name))
const upload = (text: BlobPart = csv, name = 'params.csv') => {
  const input = screen.getByLabelText<HTMLInputElement>(L.file)
  fireEvent.change(input, { target: { files: [new File([text], name)] } })
  expect(input.value).toBe('')
}
async function preview(text = csv, name = 'params.csv') {
  click(L.open)
  expect(button(L.submit).disabled).toBe(true)
  upload(text, name)
  await screen.findByText(L.preview)
  expect(button(L.submit).disabled).toBe(false)
}
const clean = () => expect(document.body.innerHTML).not.toContain(secret)

beforeEach(() => {
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

it('无产品版本时按当前环境导入环境配置，预览不显示值与说明，按回执计数并重新读取列表与全部历史筛选', async () => {
  const { client, writes, reads } = mount()
  const items = [
    { key: 'limit', value: secret, encrypt: true, description: 'private-note' },
    { key: 'region', appid: 'All', value: 'not-in-preview' },
  ]
  await preview(JSON.stringify(items), 'environment.JSON')
  const dialog = within(screen.getByRole('dialog'))
  expect(dialog.getByText(P.scopeCurrentEnv)).toBeTruthy()
  expect(dialog.getByText(P.scopeAllEnvs)).toBeTruthy()
  expect(dialog.getAllByText(L.mask)).toHaveLength(2)
  expect(dialog.queryByText(/private-note|not-in-preview/)).toBeNull()
  expect(writes).toEqual([])
  clean()
  click(L.submit)
  await screen.findByText('已导入 1 项参数')
  expect(writes).toHaveLength(1)
  expect(writes[0]).toMatchObject({ method: 'POST', path: base + 'global/import' })
  expect(writes[0].key).toBeTruthy()
  expect(JSON.parse(writes[0].data)).toEqual({
    items: [
      { appid: 'lab', key: 'limit', value: secret, sensitive: true, description: 'private-note' },
      { appid: 'ALL', key: 'region', value: 'not-in-preview', sensitive: false, description: '' },
    ],
  })
  expect(reads).toEqual([base + 'global'])
  expect(screen.getByText('list-loaded')).toBeTruthy()
  expect(
    client.getQueryState(deliveryKeys.paramHistory('lab', { category: 'global', q: 'filtered' }))
      ?.isInvalidated,
  ).toBe(true)
  expect(client.getQueryState(deliveryKeys.paramHistory('next', {}))?.isInvalidated).toBe(false)
  expect(client.getQueryState(deliveryKeys.sitePlan('lab', 'test', 'v'))?.isInvalidated).toBe(true)
  expect(client.getQueryState(deliveryKeys.sitePlan('next', 'test', 'v'))?.isInvalidated).toBe(
    false,
  )
  expect(client.getMutationCache().getAll()).toHaveLength(0)
  fireEvent.click(screen.getByRole('tab', { name: P.tabs.history }))
  await screen.findByText('history-loaded')
  expect(screen.getAllByText(L.savedEncrypted)).toHaveLength(2)
  expect(screen.getAllByText(L.mask)).toHaveLength(2)
  expect(reads[1]).toContain(base + 'history?')
  clean()
})

it('服务页保留原版本工具栏，按映射提交并刷新服务参数，零回执不以行数替换', async () => {
  const { writes, reads } = mount({ tab: 'service', withVersion: true, post: () => ok(0) })
  expect(button(P.addParam)).toBeTruthy()
  await preview('mapping,key,value,appid,sensitive\n服务甲,端口,0,ALL,false\norders,端口,,lab,true')
  expect(screen.getByText('服务甲')).toBeTruthy()
  expect(screen.getByText(L.emptyValue)).toBeTruthy()
  click(L.submit)
  await screen.findByText('已导入 0 项参数')
  expect(writes).toHaveLength(1)
  expect(writes[0]).toMatchObject({ method: 'POST', path: base + 'services/import' })
  expect(JSON.parse(writes[0].data)).toEqual({
    items: [
      {
        mapping: '服务甲',
        key: '端口',
        appid: 'ALL',
        value: '0',
        description: '',
        sensitive: false,
      },
      { mapping: 'orders', key: '端口', appid: 'lab', value: '', description: '', sensitive: true },
    ],
  })
  expect(reads).toEqual([base + 'services', expect.stringContaining('/lab/site/plan?')])
  expect(screen.getByText('list-loaded')).toBeTruthy()
  expect(screen.getByText(L.savedEncrypted)).toBeTruthy()
  expect(screen.getByText(P.scopeCurrentEnv)).toBeTruthy()
  clean()
})

it.each(['environment', 'service'])(
  '%s 只随接口截断标记提示列表与预览范围，不根据条数猜测',
  async (tab) => {
    const { client, writes } = mount({ tab })
    const key =
      tab === 'environment' ? deliveryKeys.globalParams('lab') : deliveryKeys.serviceParams('lab')
    const row = {
      id: '1',
      key: 'other',
      appid: 'lab',
      mapping: 'svc',
      sensitive: false,
      value: '',
      hasValue: false,
    }
    fireEvent.change(screen.getByPlaceholderText(P.search), { target: { value: 'not-listed' } })
    click(msg.common.query)
    await act(async () => {
      client.setQueryData(key, {
        items: Array.from({ length: 500 }, (_, i) => ({ ...row, key: 'other' + i, id: String(i) })),
        truncated: false,
      })
    })
    click(L.open)
    const dialog = within(screen.getByRole('dialog'))
    expect(dialog.queryByText(L.partial)).toBeNull()
    await act(async () => {
      client.setQueryData(key, { items: [row], truncated: true })
    })
    expect(await dialog.findByText(L.partial)).toBeTruthy()
    upload(tab === 'environment' ? csv : 'mapping,key,value\nsvc,other,ordinary')
    await dialog.findByText(L.preview)
    expect(button(L.submit).disabled).toBe(false)
    click(msg.common.cancel)
    expect(await screen.findByText(P.partial)).toBeTruthy()
    expect(writes).toEqual([])
  },
)

it('跨环境、缺映射和重复行整批阻断，错误不带原文，选择修正文件后可取消', async () => {
  const { writes } = mount({ tab: 'service' })
  click(L.open)
  upload('mapping,key,value,appid\n,port,' + secret + ',next\norders,port,a,\norders,port,b,ALL')
  await screen.findByText(/第 2 行 · appid/)
  expect(screen.getByText(/第 2 行 · mapping/)).toBeTruthy()
  expect(screen.getByText(/第 4 行 · key/)).toBeTruthy()
  expect(button(L.submit).disabled).toBe(true)
  clean()
  upload('mapping,key,value\norders,port,' + secret)
  await screen.findByText(L.preview)
  expect(screen.queryByRole('alert')).toBeNull()
  click(msg.common.cancel)
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(writes).toEqual([])
  clean()
})

it('422 的 items 索引对应多行 CSV 起始行，只展示白名单列，修正后新批重试', async () => {
  const { writes } = mount({
    post: (i) =>
      i === 1
        ? denied(422, ['items[1].key', 'items[0].appid', 'items[8].value', 'items[0].' + secret])
        : ok(),
  })
  await preview('key,value\nfirst,"a\nb"\n\nsecond,' + secret)
  click(L.submit)
  await screen.findByText(/第 5 行 · key/)
  expect(screen.getByText(/第 2 行 · appid/)).toBeTruthy()
  expect(button(L.submit).disabled).toBe(true)
  expect(screen.queryByText(/已导入/)).toBeNull()
  clean()
  upload()
  await screen.findByText('limit')
  click(L.submit)
  await screen.findByText('已导入 1 项参数')
  expect(writes).toHaveLength(2)
  expect(writes[1].key).not.toBe(writes[0].key)
})

it.each(['environment', 'service'])(
  '%s 收到 value 的 422 后保留脱敏草稿，同名修正重选后独立确认',
  async (tab) => {
    const service = tab === 'service'
    const kind = service ? 'services' : 'global'
    const name = service ? 'services.json' : 'environment.csv'
    const marker = 'rejected-example-only'
    const ordinary = 'orders:v1:opaque'
    const source = (value: string) =>
      service
        ? JSON.stringify({
            items: [
              { mapping: 'app', key: 'first', value: ordinary },
              {
                mapping: 'app',
                key: 'second',
                value,
                sensitive: true,
                description: 'private-note',
              },
            ],
          })
        : 'key,value,sensitive,description\nfirst,' +
          ordinary +
          ',false,"a\nb"\n\nsecond,' +
          value +
          ',false,private-note'
    const { writes, reads, client } = mount({
      tab,
      post: (i) =>
        i === 1
          ? denied(422, [
              'items[1].value',
              'items[1].value',
              'items[9].value',
              'items[0].' + secret,
            ])
          : ok(2),
    })
    await preview(source(marker), name)
    expect(writes).toEqual([])
    expect(document.body.innerHTML).not.toContain(marker)
    click(L.submit)
    const summary = await screen.findByText(L.invalid)
    await waitFor(() => expect(document.activeElement).toBe(summary))
    expect(
      screen.getByText((service ? '第 2 项' : '第 5 行') + ' · value · ' + L.rejectedValue),
    ).toBeTruthy()
    expect(screen.getByText(name)).toBeTruthy()
    expect(screen.getByText('second')).toBeTruthy()
    expect(screen.getAllByText(L.mask)).toHaveLength(2)
    expect(screen.queryByText(/已导入/)).toBeNull()
    expect(screen.queryByText(L.retry)).toBeNull()
    expect(button(L.submit).disabled).toBe(true)
    expect(button(L.reselect).disabled).toBe(false)
    expect(writes).toHaveLength(1)
    expect(writes[0].path).toBe(base + kind + '/import')
    expect(JSON.parse(writes[0].data).items.map((r: { value: string }) => r.value)).toEqual([
      ordinary,
      marker,
    ])
    expect(reads).toEqual([])
    expect(client.getQueryState(deliveryKeys.paramHistory('lab', {}))?.isInvalidated).toBe(false)
    expect(client.getMutationCache().getAll()).toHaveLength(0)
    for (const hidden of [marker, ordinary, secret, 'private-note'])
      expect(document.body.innerHTML).not.toContain(hidden)
    click(L.submit)
    const picker = vi.spyOn(screen.getByLabelText<HTMLInputElement>(L.file), 'click')
    click(L.reselect)
    expect(picker).toHaveBeenCalledOnce()
    expect(screen.getByText(L.invalid)).toBeTruthy()
    upload(source('corrected'), name)
    await waitFor(() => expect(button(L.submit).disabled).toBe(false))
    expect(screen.queryByText(L.invalid)).toBeNull()
    expect(writes).toHaveLength(1)
    expect(document.body.innerHTML).not.toContain('corrected')
    click(L.submit)
    await screen.findByText('已导入 2 项参数')
    expect(writes).toHaveLength(2)
    expect(writes[1].path).toBe(writes[0].path)
    expect(writes[0].key).toBeTruthy()
    expect(writes[1].key).toBeTruthy()
    expect(writes[1].key).not.toBe(writes[0].key)
    expect(JSON.parse(writes[1].data).items.map((r: { value: string }) => r.value)).toEqual([
      ordinary,
      'corrected',
    ])
    expect(reads).toEqual([base + kind])
    expect(client.getQueryState(deliveryKeys.paramHistory('lab', {}))?.isInvalidated).toBe(true)
    clean()
  },
)

it('提交中双击和 Esc 不重复或关闭，网络异常、500 和回执不明时原键原文重试', async () => {
  let finish!: (res: Response) => void
  const first = new Promise<Response>((resolve) => {
    finish = resolve
  })
  const { writes } = mount({
    post: (n) => {
      if (n === 1) return first
      if (n === 2) throw new TypeError(secret)
      if (n === 3) return Response.json({ imported: '1' })
      return ok()
    },
  })
  await preview()
  const submit = button(L.submit)
  fireEvent.click(submit)
  fireEvent.click(submit)
  fireEvent.keyDown(screen.getByRole('dialog'), { key: 'Escape', keyCode: 27 })
  expect(button(msg.common.cancel).disabled && button(L.choose).disabled).toBe(true)
  expect(writes).toHaveLength(1)
  finish(denied(500))
  await screen.findByText(L.uncertain)
  clean()
  click(L.retry)
  await waitFor(() => expect(writes.length).toBe(2))
  await screen.findByText(L.uncertain)
  click(L.retry)
  await screen.findByText(L.unknownResult)
  expect(screen.queryByText(/已导入/)).toBeNull()
  click(L.retry)
  await screen.findByText('已导入 1 项参数')
  expect(writes).toHaveLength(4)
  expect(new Set(writes.map((w) => w.key))).toEqual(new Set([writes[0].key]))
  expect(new Set(writes.map((w) => w.data)).size).toBe(1)
  clean()
})

it.each(['environment', 'service'])('仅有读取权限的 %s 页无导入入口', (tab) => {
  const { writes } = mount({ write: false, tab })
  expect(screen.queryByText(L.open)).toBeNull()
  expect(screen.queryByLabelText(L.file)).toBeNull()
  expect(writes).toEqual([])
})

it('预览后切页签、换环境或撤销写权限均丢弃文件', async () => {
  const { client, go, writes } = mount()
  await preview()
  await go('lab', 'service')
  expect(screen.queryByRole('dialog')).toBeNull()
  await preview('mapping,key,value\nsvc,k,v')
  await go('next')
  expect(screen.queryByText(L.preview)).toBeNull()
  await preview()
  act(() => {
    client.setQueryData(authKeys.navigation('next'), permissions(false))
  })
  await waitFor(() => expect(screen.queryByText(L.open)).toBeNull())
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(writes).toEqual([])
  clean()
})

it('请求未完成时换环境，中止原请求，迟到的成功回执不关闭新环境的草稿', async () => {
  let finish!: (res: Response) => void
  const delayed = new Promise<Response>((resolve) => {
    finish = resolve
  })
  const { go, writes, reads } = mount({ post: () => delayed })
  await preview()
  click(L.submit)
  await go('next')
  expect(writes[0].signal?.aborted).toBe(true)
  await preview('key,value\nnext-key,1')
  await act(async () => {
    finish(ok())
    await delayed
  })
  expect(screen.getByText('next-key')).toBeTruthy()
  expect(screen.queryByText(/已导入/)).toBeNull()
  expect(writes.map((w) => w.path)).toEqual([base + 'global/import'])
  expect(reads).toEqual([])
  clean()
})

it('403 不成功、不刷新或回显错误，重新选文件还会复核已知密参', async () => {
  const { client, reads, writes } = mount({ post: () => denied(403) })
  await preview()
  click(L.submit)
  await screen.findByText(L.denied)
  expect(button(L.submit).disabled).toBe(true)
  expect(reads).toEqual([])
  expect(screen.queryByText(/已导入/)).toBeNull()
  act(() => {
    client.setQueryData(deliveryKeys.globalParams('lab'), {
      items: [
        { id: 'orig', appid: 'lab', key: 'limit', value: secret, sensitive: true, hasValue: true },
      ],
    })
  })
  upload('key,value\nlimit,1')
  await screen.findByText(/已有参数已加密/)
  expect(button(L.submit).disabled).toBe(true)
  expect(writes).toHaveLength(1)
  clean()
})

it('文件类型、大小和 UTF-8 错误移除已有预览且不发请求', async () => {
  const { writes } = mount()
  await preview()
  upload(csv, 'file.txt')
  expect(screen.getByText(L.format)).toBeTruthy()
  upload(new Uint8Array(fileLimit + 1))
  expect(screen.getByText(L.fileSize)).toBeTruthy()
  upload(new Uint8Array([255, 254, 192]))
  await screen.findByText(L.unreadable)
  expect(screen.queryByText(L.preview)).toBeNull()
  expect(button(L.submit).disabled).toBe(true)
  expect(writes).toHaveLength(0)
})

it('键盘打开、选择、Tab、Esc 取消并返回焦点，明确回车才提交', async () => {
  const user = userEvent.setup()
  const { writes } = mount()
  const start = button(L.open)
  start.focus()
  await user.keyboard('{Enter}')
  await waitFor(() => expect(document.activeElement === button(L.choose)).toBe(true))
  const input = screen.getByLabelText<HTMLInputElement>(L.file)
  const picker = vi.spyOn(input, 'click')
  await user.keyboard('{Enter}')
  expect(picker).toHaveBeenCalledOnce()
  await user.upload(input, new File([csv], 'sample.csv'))
  await screen.findByText(L.preview)
  button(L.choose).focus()
  await user.tab()
  expect(document.activeElement?.textContent).toContain(L.sample)
  await user.keyboard('{Escape}')
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(document.activeElement === start).toBe(true)
  expect(writes).toHaveLength(0)
  await user.keyboard('{Enter}')
  await waitFor(() => expect(document.activeElement === button(L.choose)).toBe(true))
  await user.upload(screen.getByLabelText<HTMLInputElement>(L.file), new File([csv], 'sample.csv'))
  await screen.findByText(L.preview)
  button(L.submit).focus()
  expect(document.activeElement === button(L.submit)).toBe(true)
  await user.keyboard('{Enter}')
  await screen.findByText('已导入 1 项参数')
  expect(writes).toHaveLength(1)
})

it('服务映射缺失时定位 JSON 序号，大批预览可以翻页且切换文件不沿用旧页', async () => {
  const { writes } = mount({ tab: 'service' })
  click(L.open)
  upload(JSON.stringify([{ key: 'key', value: secret }]), 'missing.json')
  await screen.findByText(/第 1 项 · mapping/)
  expect(button(L.submit).disabled).toBe(true)
  const items = Array.from({ length: 12 }, (_, n) => ({
    mapping: 'app',
    key: 'key-' + n,
    value: secret,
  }))
  upload(JSON.stringify({ items }), 'large.json')
  await screen.findByText('key-0')
  expect(screen.queryByText('key-11')).toBeNull()
  fireEvent.click(within(screen.getByRole('dialog')).getByText('2'))
  expect(screen.getByText('key-11')).toBeTruthy()
  clean()
  upload('mapping,key,value\nmain,from-small,' + secret)
  await screen.findByText('from-small')
  expect(screen.queryByText('key-11')).toBeNull()
  expect(writes).toHaveLength(0)
  clean()
})

it('当前列表更新时重新核对已预览的服务参数，不静默改写既有范围', async () => {
  const { writes, client } = mount({ tab: 'service' })
  await preview('mapping,key,value,appid\norders,limit,5,ALL')
  act(() => {
    client.setQueryData(deliveryKeys.serviceParams('lab'), {
      items: [
        { id: 'old', appid: 'lab', mapping: 'orders', key: 'limit', sensitive: false, value: '4' },
      ],
    })
  })
  await screen.findByText(/已有其他适用范围/)
  expect(button(L.submit).disabled).toBe(true)
  expect(writes).toHaveLength(0)
})

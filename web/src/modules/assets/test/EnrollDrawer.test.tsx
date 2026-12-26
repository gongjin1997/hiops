import {
  act,
  cleanup,
  configure,
  fireEvent,
  getConfig,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { assetKeys } from '../api'
import { EnrollDrawer } from '../sections/EnrollDrawer'
import { buildEnrollCommand } from '../util'

const host = { name: 'sample-a', address: '192.0.2.10', nodeId: 'demo-node' }
const target = { name: '合成目标', id: 'sample-target' }
const alternate = { name: '备用目标', id: 'sample-alternate' }
const originalError = getConfig().getElementError
const originalClipboard = Object.getOwnPropertyDescriptor(navigator, 'clipboard')

beforeEach(() => {
  // 查询失败时也不让测试框架打印持有样例的 DOM。
  configure({ getElementError: () => new Error('交互控件未命中') })
  const computed = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => computed(el))
})
afterEach(() => {
  cleanup()
  configure({ getElementError: originalError })
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
  if (originalClipboard) Object.defineProperty(navigator, 'clipboard', originalClipboard)
  else Reflect.deleteProperty(navigator, 'clipboard')
})

type Props = {
  env: string
  open: boolean
  prefill: { name: string; address: string; nodeId?: string }
}
type Options = {
  ttl?: number
  denyCopy?: boolean
  delay?: Promise<void>
  wrongTarget?: boolean
  failRevoke?: boolean
  arches?: string[]
}

function mount(options: Options = {}) {
  // 仅内存生成占位值；所有断言只保留布尔值和计数。
  const marker = '!' + crypto.randomUUID()
  const includes = (v: unknown) => JSON.stringify(v)?.includes(marker) ?? false
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity }, mutations: { retry: false } },
  })
  const result = {
    copied: 0,
    exact: true,
    closed: 0,
    issues: 0,
    arch: '',
    revoked: 0,
    cached: false,
    leaked: false,
    unexpected: 0,
  }
  const inspect = () => {
    const cache = [...client.getMutationCache().getAll(), ...client.getQueryCache().getAll()]
    result.cached ||= cache.some((entry) => includes(entry.state))
  }
  client.getQueryCache().subscribe(inspect)
  client.getMutationCache().subscribe(inspect)
  for (const env of ['lab', 'second']) {
    client.setQueryData(authKeys.navigation(env), {
      permissions: ['node.agent:write', 'env.settings:read'],
    })
  }

  Object.defineProperty(navigator, 'clipboard', {
    configurable: true,
    value: {
      writeText: async (value: string) => {
        result.copied++
        result.exact &&= value === buildEnrollCommand(window.location.origin) && !includes(value)
        if (options.denyCopy) throw new Error('denied')
      },
    },
  })

  const row = { ...host, id: 'record', environment: target.id, expiresAt: '', status: 'issued' }
  vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
    result.leaked ||= includes([url, init.body])
    const path = new URL(url, 'http://localhost').pathname
    if (init.method === 'GET' && path.endsWith('/deployment-targets'))
      return Response.json({ items: [target, alternate] })
    if (init.method === 'GET' && path.endsWith('/node-enrollments/agent/builds'))
      return Response.json({
        items: (options.arches ?? ['amd64', 'arm64']).map((arch) => ({
          arch,
          sha256: '0'.repeat(64),
          sizeBytes: 1,
        })),
      })
    if (init.method === 'GET' && path.endsWith('/node-enrollments')) {
      return Response.json({ items: row.expiresAt && path.includes('/lab/') ? [row] : [] })
    }
    if (init.method === 'POST' && path === '/api/v1/environments/lab/node-enrollments') {
      result.issues++
      const body = JSON.parse(String(init.body))
      row.environment = body.environment
      result.arch = body.arch
      await options.delay
      row.expiresAt = new Date(Date.now() + (options.ttl ?? 900_000)).toISOString()
      return Response.json(
        { ...row, environment: options.wrongTarget ? 'other' : target.id, token: marker },
        { status: 201 },
      )
    }
    if (
      init.method === 'POST' &&
      path === '/api/v1/environments/lab/node-enrollments/record/revoke'
    ) {
      result.revoked++
      if (options.failRevoke)
        return Response.json({ error: { message: '撤销失败' } }, { status: 409 })
      row.status = 'revoked'
      return Response.json(row)
    }
    result.unexpected++
    throw new Error('意外请求')
  })

  let props: Props = { env: 'lab', open: true, prefill: host }
  const view = () => (
    <TestShell>
      <QueryClientProvider client={client}>
        <EnrollDrawer
          {...props}
          onClose={() => {
            result.closed++
          }}
        />
      </QueryClientProvider>
    </TestShell>
  )
  const { rerender, unmount } = render(view())
  function change(next: Partial<Props>) {
    props = { ...props, ...next }
    rerender(view())
  }
  const shown = () => {
    const box = document.querySelector<HTMLInputElement>('[aria-label="一次性凭证"]')
    return !!(box?.value ?? box?.textContent)?.includes(marker)
  }
  function clean() {
    inspect()
    expect(
      result.cached || result.leaked || includes([location.href, localStorage, sessionStorage]),
    ).toBe(false)
    expect(result.unexpected).toBe(0)
    expect(includes(document.body.textContent)).toBe(false)
    expect(document.querySelector('pre')).toBeNull()
  }
  const refresh = (status: string) =>
    act(() => {
      client.setQueryData(assetKeys.enrollments('lab'), { items: [{ ...row, status }] })
    })
  return { result, change, unmount, clean, shown, refresh }
}

async function issue() {
  fireEvent.mouseDown(screen.getByRole('combobox'))
  fireEvent.click(await screen.findByText(target.name))
  fireEvent.click(screen.getByText('生成接入凭证'))
}
const copyButton = () => screen.getByRole('button', { name: '复制命令' })
const confirm = (name: string) => {
  const title = screen.getByText('确认已保存凭证？')
  fireEvent.click(
    within(title.closest('[role="dialog"]') as HTMLElement).getByRole('button', { name }),
  )
}
async function displayed(options: Options = {}) {
  const fixture = mount(options)
  await issue()
  await waitFor(() => expect(fixture.shown()).toBe(true))
  await waitFor(() =>
    expect((screen.getByRole('button', { name: '完成' }) as HTMLButtonElement).disabled).toBe(
      false,
    ),
  )
  expect(fixture.result.cached).toBe(false)
  return fixture
}

it('命令按钮可键盘复制，剪贴板只有展示的固定文件路径命令', async () => {
  const f = await displayed()
  const command = document.querySelector('pre')?.textContent
  expect(command === buildEnrollCommand(window.location.origin)).toBe(true)
  expect(command?.includes('--ticket-file ./enroll-ticket.json')).toBe(true)
  expect([host.address, host.nodeId, host.name, target.id].some((s) => command?.includes(s))).toBe(
    false,
  )
  copyButton().focus()
  await userEvent.keyboard('{Enter}')
  await screen.findByText('已复制')
  expect(f.result.copied).toBe(1)
  expect(f.result.exact && f.shown()).toBe(true)
  f.unmount()
  f.clean()
})

it('替身剪贴板拒绝时保留固定命令和手动复制提示', async () => {
  const f = await displayed({ denyCopy: true })
  fireEvent.click(copyButton())
  await screen.findByText('未能复制，请手动复制下方命令。')
  expect(f.result.exact && f.shown()).toBe(true)
  expect(f.result.closed).toBe(0)
  f.unmount()
  f.clean()
})

it.each(['完成', '取消'])('从%s关闭，取消确认保留，确认后父状态和缓存无明文', async (name) => {
  const f = await displayed()
  fireEvent.click(screen.getByRole('button', { name }))
  await screen.findByText('确认已保存凭证？')
  confirm('取消')
  await waitFor(() => expect(screen.getAllByRole('dialog').length).toBe(1))
  expect(f.shown() && f.result.closed === 0).toBe(true)
  fireEvent.click(screen.getByRole('button', { name }))
  await screen.findByText('确认已保存凭证？')
  confirm('完成')
  await waitFor(() => expect(f.result.closed).toBe(1))
  // 外层故意保持 open，证明确认主动清除了抽屉状态。
  await screen.findByText('生成接入凭证')
  f.clean()
})

it.each(['环境', '节点', '无编号主机', '外层关闭'])(
  '切换%s立即销毁上一步及旧确认，返回不恢复',
  async (kind) => {
    const f = await displayed()
    if (kind === '无编号主机') {
      f.change({ prefill: { ...host, nodeId: undefined } })
      await issue()
      await waitFor(() => expect(f.shown()).toBe(true))
    }
    fireEvent.click(screen.getByRole('button', { name: '完成' }))
    await screen.findByText('确认已保存凭证？')
    if (kind === '环境') f.change({ env: 'second' })
    if (kind === '节点') f.change({ prefill: { ...host, nodeId: 'other-node' } })
    if (kind === '无编号主机') f.change({ prefill: { name: 'sample-b', address: '192.0.2.11' } })
    if (kind === '外层关闭') f.change({ open: false })
    expect(screen.queryByText('确认已保存凭证？') === null).toBe(true)
    f.clean()
    f.change({ env: 'lab', open: true, prefill: host })
    await screen.findByText('生成接入凭证')
    f.clean()
  },
)

it('签发迟回不能进入切换后的环境', async () => {
  let resolve!: () => void
  const f = mount({
    delay: new Promise<void>((done) => {
      resolve = done
    }),
  })
  await issue()
  await waitFor(() => expect(f.result.issues).toBe(1))
  f.change({ env: 'second' })
  await act(async () => {
    resolve()
  })
  f.clean()
})

it('响应部署目标与提交目标不符时不显示一次性值或命令', async () => {
  const f = mount({ wrongTarget: true })
  await issue()
  await screen.findByText('接入凭证不完整，请撤销该记录后重新生成。')
  f.clean()
})

it.each(['revoked', 'claimed', 'online', 'expired'])(
  '列表刷新为 %s 后父状态清除且旧列表不会复原',
  async (status) => {
    const f = await displayed()
    f.refresh(status)
    await screen.findByText('生成接入凭证')
    f.refresh('issued')
    f.clean()
  },
)

it('到期自动清除上层状态，重新渲染不复原，再关闭无需确认', async () => {
  const f = await displayed({ ttl: 1800 })
  await screen.findByText('已过期', {}, { timeout: 3500 })
  await screen.findByText('生成接入凭证')
  f.change({ prefill: { ...host } })
  f.clean()
  fireEvent.click(screen.getByRole('button', { name: '取消' }))
  expect(f.result.closed).toBe(1)
})

it.each([false, true])('抽屉内撤销，失败为 %s，只有确认成功才清除', async (failRevoke) => {
  const f = await displayed({ failRevoke })
  fireEvent.click(screen.getByRole('button', { name: '撤销' }))
  const prompt = await screen.findByText('撤销 sample-a 的接入凭证？')
  fireEvent.click(
    within(prompt.closest('[role="dialog"]') as HTMLElement).getByRole('button', { name: '撤销' }),
  )
  await waitFor(() => expect(f.result.revoked).toBe(1))
  if (failRevoke) {
    await within(prompt.closest('[role="dialog"]') as HTMLElement).findByText('撤销失败')
    expect(f.shown()).toBe(true)
    f.unmount()
  } else {
    await screen.findByText('生成接入凭证')
  }
  f.clean()
})

it('再次打开后选另一部署目标，旧状态不回填、不自动签发', async () => {
  const f = await displayed()
  f.change({ open: false })
  f.change({ open: true })
  fireEvent.mouseDown(screen.getByRole('combobox'))
  fireEvent.click(await screen.findByText(alternate.name))
  expect(f.result.issues).toBe(1)
  expect(screen.getAllByText(alternate.name).length > 0).toBe(true)
  f.clean()
})

it('确认框打开期间到期，取消关闭也无法找回已清除的值', async () => {
  const f = await displayed()
  fireEvent.click(screen.getByRole('button', { name: '完成' }))
  await screen.findByText('确认已保存凭证？')
  f.refresh('expired')
  confirm('取消')
  await screen.findByText('生成接入凭证')
  expect(f.result.closed).toBe(0)
  f.clean()
})

it('按目标机的 CPU 架构签发凭证，并下载同一架构的程序', async () => {
  const f = mount()
  fireEvent.click(screen.getByRole('radio', { name: 'ARM64' }))
  await issue()
  await waitFor(() => expect(f.shown()).toBe(true))
  expect(f.result.arch).toBe('arm64')
  const link = screen.getByRole('button', { name: '下载 hiops-agent（ARM64）' }).closest('a')
  expect(link?.getAttribute('href')).toContain('/node-enrollments/agent?arch=arm64')
  f.unmount()
  f.clean()
})

it('安装包没带的架构不能选', async () => {
  const f = mount({ arches: ['amd64'] })
  const arm = await screen.findByRole('radio', { name: 'ARM64（安装包未带）' })
  expect((arm as HTMLButtonElement).disabled).toBe(true)
  f.clean()
})

it('选系统服务后，命令换成 root 的装法', async () => {
  const f = await displayed()
  expect(document.querySelector('pre')?.textContent).not.toContain('--system')
  fireEvent.click(screen.getByRole('radio', { name: '系统服务（root）' }))
  expect(document.querySelector('pre')?.textContent).toBe(
    buildEnrollCommand(window.location.origin, 'system'),
  )
  expect(screen.getByText(/CentOS 7 没有用户级服务/)).toBeTruthy()
  f.unmount()
  f.clean()
})

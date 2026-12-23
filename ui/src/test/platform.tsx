import { act, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { App } from '@/app/app'
import { router } from '@/app/router'
import { watchSession } from '@/app/start'
import { setTransport } from '@/lib/http'
import { queryClient } from '@/lib/query'
import { useAuthStore } from '@/stores/auth'
import type { Host, Me, Role } from '@/types/api'

export interface Call {
  method: string
  /** 去掉 /api 的地址，带查询参数 */
  url: string
  body: unknown
}

/** 假平台返回一个错误：fail(409, '已经有了', { code: 'exists' }) */
export class Fail {
  constructor(
    readonly status: number,
    readonly data: object,
  ) {}
}
export const fail = (status: number, error: string, more: object = {}) =>
  new Fail(status, { error, ...more })

export const makeMe = (role: Role = 'operator', over: Partial<Me> = {}): Me => ({
  user: {
    id: 1,
    username: 'wang',
    name: '',
    role,
    mustChange: false,
    disabled: false,
    createdAt: 1,
  },
  settings: { site: '', timezone: 'Asia/Shanghai' },
  envs: [{ id: 'e1', name: '默认环境' }],
  version: '1',
  addresses: [],
  importDir: '/data/incoming',
  ...over,
})

export const makeHost = (id: string, over: Partial<Host> = {}): Host => ({
  id,
  env: 'e1',
  name: `node-${id.slice(1)}`,
  ip: `10.0.0.${id.slice(1)}`,
  online: true,
  lastSeen: 1,
  createdAt: 1,
  installs: [],
  facts: {
    os: 'Ubuntu 24.04',
    kernel: '6.8',
    arch: 'amd64',
    cpu: 4,
    memory: 8 * 2 ** 30,
    disks: [{ path: '/', total: 200 * 2 ** 30, free: 100 * 2 ** 30 }],
    ips: [`10.0.0.${id.slice(1)}`],
    root: true,
  },
  ...over,
})

/**
 * 打开真的页面（真的路由、权限、接口层），只有平台是假的。
 * answers 是“地址 → 返回什么”，改东西的写“POST /installs”，没写的返回空列表；值可以是函数。
 * 返回改东西的那些请求。
 */
export async function openApp(
  path: string,
  answers: Record<string, unknown> = {},
  me: Me = makeMe(),
): Promise<Call[]> {
  const calls: Call[] = []
  useAuthStore.getState().clear()
  queryClient.clear()
  watchSession()
  setTransport(async (req) => {
    const url = req.url.replace(/^\/api/, '')
    const read = req.method === 'GET'
    if (!read) calls.push({ method: req.method, url, body: req.body })
    const key = read ? url : `${req.method} ${url}`
    const all: Record<string, unknown> = { '/me': me, ...answers }
    const found = key in all ? all[key] : read ? [] : {}
    const data: unknown = typeof found === 'function' ? found(req.body) : found
    const bad = data instanceof Fail
    return {
      status: bad ? data.status : 200,
      headers: { 'content-type': 'application/json' },
      data: JSON.parse(JSON.stringify((bad ? data.data : data) ?? null)),
    }
  })
  render(<App />)
  // 路由是全局的，还停在上一个用例的页面：挂上去以后再走，它才会加载
  await act(async () => router.history.push(path))
  return calls
}

/** 在选择框或机器选择器里选一项 */
export async function choose(label: string, option: string | RegExp) {
  await userEvent.click(await screen.findByRole('combobox', { name: label }))
  await userEvent.click(await screen.findByRole('option', { name: option }))
}

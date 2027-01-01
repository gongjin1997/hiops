import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { api } from '@/lib/request/client'
import { ApiError } from '@/lib/request/errors'
import { Component } from '../routes'
import D from '@/domain/DatabaseSelect/databaseMessages.json'
import {
  databases,
  fieldName,
  initialFields,
  receiptFor,
  targetChanged,
  writeInput,
  type Detail,
  type Fields,
  type Receipt,
  type Summary,
} from '@/domain/DatabaseSelect/databaseConnections'

const saved: Receipt = {
  status: 'success',
  time: '2026-11-01T00:00:00Z',
  message: '测试已完成',
  revision: 2,
  requestId: 'received',
}
const summary: Summary = {
  id: 'test',
  name: '本地样例',
  dbname: 'sample',
  hasPassword: true,
  revision: 2,
  lastTest: saved,
}
const detail: Detail = {
  ...summary,
  host: 'sample.invalid',
  port: 5432,
  username: 'sample-user',
  settings: [
    { key: 'currentSchema', value: 'site' },
    { key: 'sslmode', value: 'require' },
  ],
}
const values = initialFields(detail) as Fields
const page = (id: string) => '/console/admin/environments/' + id + '/database-connections'
const root = '/environments/a/database-connections'
const entry = root + '/test'
const button = (name: string) => screen.getByRole('button', { name })
const click = (name: string) => fireEvent.click(button(name))

function mount(write = true) {
  const permissions = ['env.settings:read', ...(write ? ['env.settings:write'] : [])]
  let current = detail
  let actor = 'member'
  const get = vi.spyOn(api, 'get').mockImplementation(async (url, options) => {
    if (url === '/me') return { user: { id: actor } }
    if (url === '/environments')
      return [
        { id: 'a', name: '示例环境' },
        { id: 'b', name: '另一环境' },
      ]
    if (url === '/me/navigation') return { environmentId: options?.query?.environment, permissions }
    if (url === root)
      return {
        items: [
          {
            ...summary,
            name: current.name,
            revision: current.revision,
            lastTest: current.lastTest,
          },
        ],
        nextCursor: '',
      }
    if (url === '/environments/b/database-connections') return { items: [], nextCursor: '' }
    if (url === entry) return current
    throw new Error('unexpected GET')
  })
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 60000 } },
  })
  const router = createMemoryRouter([{ path: '/console/admin/*', element: <Component /> }], {
    initialEntries: [page('a')],
  })
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </TestShell>,
  )
  return {
    get,
    client,
    router,
    replace: (d: Detail) => {
      current = d
    },
    switchUser: () => {
      actor = 'other'
      return client.invalidateQueries({ queryKey: ['auth', 'me'] })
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
})

describe('登记字段与目标', () => {
  it('响应出现多余字段也不预填密码，默认启用严格 SSL 校验', () => {
    const extra = { ...detail, password: 'never-render' }
    expect(initialFields(extra)).not.toHaveProperty('password')
    expect(initialFields().sslmode).toBe('verify-full')
    expect(values.currentSchema).toBe('site')
  })
  it.each([undefined, '', '   '])('空密码 %j 不出现在更新请求体', (password) => {
    const body = writeInput({ ...values, password }, detail)
    expect(body).not.toHaveProperty('password')
    expect(body.revision).toBe(2)
    expect(body.settings).toEqual([
      { key: 'sslmode', value: 'require' },
      { key: 'currentSchema', value: 'site' },
    ])
  })
  it('新建不传修订，密码不裁剪，按真实提交顺序映射参数错误', () => {
    const input = writeInput({
      ...values,
      connect_timeout: 4,
      password: ' sample ',
      name: ' 测试 ',
    })
    expect(input).toMatchObject({ name: '测试', password: ' sample ' })
    expect(input).not.toHaveProperty('revision')
    expect(input.settings?.[1]).toEqual({ key: 'connect_timeout', value: '4' })
    expect(fieldName('settings[1].value', input)).toBe('connect_timeout')
    expect(fieldName('settings[2].key', input)).toBe('currentSchema')
    expect(fieldName('settings[99].value', input)).toBeUndefined()
    expect(fieldName('password', input)).toBe('password')
  })
  it('仅变更地址、端口或 SSL 模式需要重填', () => {
    expect(targetChanged(detail, { ...values, host: ' SAMPLE.INVALID ', dbname: 'changed' })).toBe(
      false,
    )
    for (const change of [{ host: 'other.invalid' }, { port: 5433 }, { sslmode: 'disable' }]) {
      expect(targetChanged(detail, { ...values, ...change })).toBe(true)
    }
  })
  it('旧修订的回执无效，未测试的空回执也可处理', () => {
    expect(receiptFor({ ...summary, revision: 3 })).toBeUndefined()
    expect(receiptFor({ ...summary, lastTest: undefined })).toBeUndefined()
  })
})

describe('环境管理中的数据库连接', () => {
  it('只读成员只能打开摘要，既不取详情也不取平台管理数据', async () => {
    const { get } = mount(false)
    fireEvent.click(await screen.findByText(summary.name))
    const box = within(await screen.findByRole('dialog'))
    expect(box.getByText(D.summary)).toBeTruthy()
    expect(box.queryByText(D.host)).toBeNull()
    expect(get.mock.calls.map(([url]) => url)).not.toContain(entry)
    expect(get.mock.calls.some(([url]) => url.startsWith('/system/'))).toBe(false)
    for (const name of [D.add, '编辑', D.test])
      expect(screen.queryByRole('button', { name })).toBeNull()
  })
  it('保存后立刻回读新修订，密码留空沿用，不能复用旧详情与旧回执', async () => {
    const { get, replace, client } = mount()
    const updated = { ...detail, revision: 3, name: '新名称样例', lastTest: undefined }
    const put = vi.spyOn(api, 'put').mockImplementation(async () => {
      replace(updated)
      return updated
    })
    await screen.findByText(summary.name)
    click('编辑')
    const name = await screen.findByDisplayValue(summary.name)
    const pass = document.querySelector<HTMLInputElement>('input[type="password"]')
    expect(pass?.value).toBe('')
    fireEvent.change(name, { target: { value: updated.name } })
    click(D.save)
    await screen.findByText(D.keep)
    click(D.confirm)
    await waitFor(() => expect(get.mock.calls.filter(([url]) => url === entry)).toHaveLength(2))
    const box = within(await screen.findByRole('dialog'))
    expect(await box.findByText(updated.name)).toBeTruthy()
    expect(box.getByText(D.untested)).toBeTruthy()
    expect(put.mock.calls[0]?.[1]).not.toHaveProperty('password')
    expect(put.mock.calls[0]?.[1]).toMatchObject({ name: updated.name, revision: 2 })
    expect(client.getMutationCache().getAll()).toHaveLength(0)
  })
  it('测试只提交已存修订，200 的 failed 按失败处理', async () => {
    const { replace } = mount()
    const failed = {
      ...saved,
      status: 'failed' as const,
      message: '连接不可用',
      requestId: 'new-attempt',
    }
    const post = vi.spyOn(api, 'post').mockImplementation(async () => {
      replace({ ...detail, lastTest: failed })
      return failed
    })
    await screen.findByText(summary.name)
    click(D.test)
    await screen.findByText(D.failed)
    expect(post).toHaveBeenCalledWith(entry + '/test', { revision: 2 }, expect.anything())
    expect(post).toHaveBeenCalledTimes(1)
  })
  it('请求中断只回读，不重发，不把旧回执当作本次结果', async () => {
    const { get } = mount()
    const post = vi.spyOn(api, 'post').mockRejectedValue(new ApiError(0, 'network'))
    await screen.findByText(summary.name)
    click(D.test)
    await screen.findByText(D.waiting)
    expect(get.mock.calls.some(([url]) => url === entry)).toBe(true)
    click(D.refresh)
    await screen.findByText(D.waiting)
    expect(post).toHaveBeenCalledTimes(1)
  })
  it('切换环境时取消旧请求，迟到的回执不进入新环境', async () => {
    const { router } = mount()
    let resolve!: (value: Receipt) => void
    const delayed = new Promise<Receipt>((done) => {
      resolve = done
    })
    const post = vi.spyOn(api, 'post').mockReturnValue(delayed)
    await screen.findByText(summary.name)
    click(D.test)
    await screen.findByText(D.testing)
    await act(async () => {
      await router.navigate(page('b'))
    })
    await screen.findByText(D.empty)
    expect(post.mock.calls[0]?.[2]?.signal?.aborted).toBe(true)
    await act(async () => {
      resolve(saved)
      await delayed
    })
    expect(screen.queryByText(summary.name)).toBeNull()
    expect(screen.queryByText(saved.message)).toBeNull()
  })
  it('更换账号后移除原账号的配置和编辑值', async () => {
    const { switchUser } = mount()
    await screen.findByText(summary.name)
    click('编辑')
    await screen.findByDisplayValue(detail.host)
    await act(async () => {
      await switchUser()
    })
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(screen.queryByDisplayValue(detail.host)).toBeNull()
  })
  it('测试期间权限失效不展示服务端异常细节', async () => {
    mount()
    vi.spyOn(databases, 'test').mockRejectedValue(new ApiError(403, 'private-error'))
    await screen.findByText(summary.name)
    click(D.test)
    await screen.findByText(D.denied)
    expect(screen.queryByText('private-error')).toBeNull()
  })
})

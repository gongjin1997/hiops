import { afterEach, expect, it, vi } from 'vitest'
import { requestRaw, setUnauthenticatedHandler } from '../client'
import { ApiError } from '../errors'

afterEach(() => {
  setUnauthenticatedHandler(null)
  document.cookie = 'hiops_csrf=; Max-Age=0; Path=/'
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

it.each([200, 401, 422, 502])(
  '%i 原样返回状态码、响应头和正文，不抛错也不跳登录页',
  async (status) => {
    const expired = vi.fn()
    setUnauthenticatedHandler(expired)
    vi.stubGlobal(
      'fetch',
      vi
        .fn()
        .mockResolvedValue(
          new Response('raw body', { status, headers: { 'X-HiOPS-Call-ID': 'c1' } }),
        ),
    )
    const res = await requestRaw('GET', '/items', { query: { q: 'a' } })
    expect(res.status).toBe(status)
    expect(res.headers.get('X-HiOPS-Call-ID')).toBe('c1')
    expect(res.text).toBe('raw body')
    expect(expired).not.toHaveBeenCalled()
  },
)

it('POST 带 CSRF 和 JSON 正文，路径和查询串与 request 相同', async () => {
  document.cookie = 'hiops_csrf=t1; Path=/'
  const send = vi.fn().mockResolvedValue(new Response(null, { status: 204 }))
  vi.stubGlobal('fetch', send)
  const res = await requestRaw('post', '/items', { body: { a: 1 } })
  expect(res).toMatchObject({ status: 204, text: '' })
  expect(send).toHaveBeenCalledWith(
    '/api/v1/items',
    expect.objectContaining({
      method: 'POST',
      credentials: 'same-origin',
      body: '{"a":1}',
      headers: expect.objectContaining({
        'X-CSRF-Token': 't1',
        'Content-Type': 'application/json',
      }),
    }),
  )
})

it('没收到响应时抛 ApiError(0)，取消照常抛出', async () => {
  vi.stubGlobal('fetch', vi.fn().mockRejectedValue(new TypeError('Failed to fetch')))
  await expect(requestRaw('GET', '/items')).rejects.toMatchObject({ status: 0 })
  await expect(requestRaw('GET', '/items')).rejects.toBeInstanceOf(ApiError)
  vi.stubGlobal('fetch', vi.fn().mockRejectedValue(new DOMException('aborted', 'AbortError')))
  await expect(requestRaw('GET', '/items')).rejects.toMatchObject({ name: 'AbortError' })
})

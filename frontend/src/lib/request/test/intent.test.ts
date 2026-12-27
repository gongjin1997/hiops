import { afterEach, expect, it, vi } from 'vitest'
import { api, setUnauthenticatedHandler } from '../client'

afterEach(() => {
  setUnauthenticatedHandler(null)
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

const keyOf = (send: ReturnType<typeof vi.fn>, call: number) =>
  (send.mock.calls[call][1] as { headers: Record<string, string> }).headers['Idempotency-Key']

it('U-04：没收到响应就再提交同一内容时复用幂等键，收到响应后换新键', async () => {
  const send = vi
    .fn()
    .mockRejectedValueOnce(new TypeError('network down'))
    .mockResolvedValueOnce(Response.json({ id: 'a' }, { status: 201 }))
    .mockResolvedValueOnce(Response.json({ id: 'b' }, { status: 201 }))
  vi.stubGlobal('fetch', send)
  const body = { name: '订单服务' }
  await expect(api.post('/things', body, { idempotent: true })).rejects.toMatchObject({ status: 0 })
  await api.post('/things', body, { idempotent: true })
  await api.post('/things', body, { idempotent: true })
  const [first, retry, next] = [keyOf(send, 0), keyOf(send, 1), keyOf(send, 2)]
  expect(first).toBeTruthy()
  expect(retry).toBe(first)
  expect(next).not.toBe(first)
})

it('U-04：内容不同时各用各的键，显式传入的键优先', async () => {
  const send = vi.fn().mockRejectedValue(new TypeError('network down'))
  vi.stubGlobal('fetch', send)
  await expect(api.post('/things', { n: 1 }, { idempotent: true })).rejects.toBeDefined()
  await expect(api.post('/things', { n: 2 }, { idempotent: true })).rejects.toBeDefined()
  await expect(
    api.post('/things', { n: 1 }, { idempotent: true, idempotencyKey: 'fixed' }),
  ).rejects.toBeDefined()
  expect(keyOf(send, 1)).not.toBe(keyOf(send, 0))
  expect(keyOf(send, 2)).toBe('fixed')
})

it('U-05：POST 的 skipAuthRedirect 写成 getter 时，按响应回来那一刻的值判断', async () => {
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue(Response.json({}, { status: 401 })))
  const redirect = vi.fn()
  setUnauthenticatedHandler(redirect)
  let stale = false
  const pending = api.post(
    '/things',
    {},
    {
      get skipAuthRedirect() {
        return stale
      },
    },
  )
  stale = true
  await expect(pending).rejects.toMatchObject({ status: 401 })
  expect(redirect).not.toHaveBeenCalled()
})

import { afterEach, expect, it, vi } from 'vitest'
import { api, getItems, request, setUnauthenticatedHandler } from '../client'
import { ApiError } from '../errors'

function reply(response: Response) {
  const send = vi.fn().mockResolvedValue(response)
  vi.stubGlobal('fetch', send)
  return send
}

afterEach(() => {
  setUnauthenticatedHandler(null)
  document.cookie = 'hiops_csrf=; Max-Age=0; Path=/'
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

it.each([200, 201])('按约定返回 %i 的正文，保留 CSRF 与传输选项', async (status) => {
  document.cookie = 'hiops_csrf=local%20test; Path=/'
  const send = reply(Response.json({ id: 'ok' }, { status }))
  const signal = new AbortController().signal
  const write = status === 201 ? api.post : api.put
  await expect(write('/items', {}, { expectedStatus: status, signal })).resolves.toEqual({
    id: 'ok',
  })
  expect(send).toHaveBeenCalledOnce()
  expect(send).toHaveBeenCalledWith(
    '/api/v1/items',
    expect.objectContaining({
      credentials: 'same-origin',
      signal,
      method: status === 201 ? 'POST' : 'PUT',
      headers: expect.objectContaining({ 'X-CSRF-Token': 'local test' }),
    }),
  )
  expect(send.mock.calls[0][1]).not.toHaveProperty('expectedStatus')
})

it.each([
  ['POST', 201, 202],
  ['PUT', 200, 202],
  ['DELETE', 200, 202],
  ['POST', 201, 200],
  ['PUT', 200, 201],
  ['DELETE', 200, 204],
] as const)(
  '%s 期望 %i，收到 %i 后只报实际状态且不重发',
  async (method, expectedStatus, status) => {
    const response =
      status === 204
        ? new Response(null, { status })
        : Response.json({ id: 'unconfirmed' }, { status })
    const read = vi.spyOn(response, 'text')
    const send = reply(response)
    const pending = request(method, '/items', { expectedStatus })
    await expect(pending).rejects.toBeInstanceOf(ApiError)
    await expect(pending).rejects.toMatchObject({
      status,
      code: 'UNEXPECTED_SUCCESS_STATUS',
      message: '',
      details: {},
    })
    await expect(pending).rejects.not.toHaveProperty('body')
    expect(read).not.toHaveBeenCalled()
    expect(send).toHaveBeenCalledOnce()
  },
)

it('未指定时保留已有的 202、204、文本和二进制返回行为', async () => {
  reply(Response.json({ id: 'accepted' }, { status: 202 }))
  await expect(api.post('/jobs', {})).resolves.toEqual({ id: 'accepted' })
  reply(new Response(null, { status: 204 }))
  await expect(api.delete('/items')).resolves.toBeUndefined()
  reply(new Response('text'))
  await expect(api.get('/file', { responseType: 'text' })).resolves.toBe('text')
  reply(new Response('abc'))
  await expect(api.get('/file', { responseType: 'blob' })).resolves.toMatchObject({ size: 3 })
})

it.each([401, 403, 409, 422, 500])('保留 %i 错误与现有认证处理', async (status) => {
  const expired = vi.fn()
  setUnauthenticatedHandler(expired)
  const data = { error: { code: 'REJECTED', message: 'invalid', details: { field: 'key' } } }
  const send = reply(Response.json(data, { status }))
  const pending = api.put('/items', {}, { expectedStatus: 200 })
  await expect(pending).rejects.not.toHaveProperty('body')
  await expect(pending).rejects.toMatchObject({
    status,
    code: 'REJECTED',
    message: 'invalid',
    details: { field: 'key' },
  })
  expect(expired).toHaveBeenCalledTimes(status === 401 ? 1 : 0)
  expect(send).toHaveBeenCalledOnce()
})

it('保留跳过登录跳转的选项', async () => {
  const expired = vi.fn()
  setUnauthenticatedHandler(expired)
  reply(new Response(null, { status: 401 }))
  await expect(
    api.post('/items', {}, { expectedStatus: 201, skipAuthRedirect: true }),
  ).rejects.toMatchObject({ status: 401 })
  expect(expired).not.toHaveBeenCalled()
})

it('列表只接受包含 items 的响应，缺失和畸形数据不能算空结果', async () => {
  const send = reply(Response.json({ items: [] }))
  await expect(getItems('/list')).resolves.toEqual([])
  for (const payload of [[], [{ id: 1 }], {}, null, { items: null }, { items: '1' }]) {
    send.mockResolvedValueOnce(Response.json(payload))
    await expect(getItems('/list')).rejects.toThrow('列表数据不完整')
  }
  send.mockResolvedValueOnce(Response.json({ items: [{ id: 1 }], total: 20 }))
  await expect(getItems('/list')).resolves.toEqual([{ id: 1 }])
})

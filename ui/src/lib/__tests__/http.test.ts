import { afterEach, describe, expect, it, vi } from 'vitest'
import {
  ApiError,
  configureHttp,
  http,
  request,
  serializeQuery,
  setTransport,
  type Transport,
} from '../http'

const json = (status: number, data: unknown) => ({
  status,
  headers: { 'content-type': 'application/json' },
  data,
})

afterEach(() => configureHttp({ getEpoch: () => 0, onUnauthorized: () => {} }))

describe('serializeQuery', () => {
  it('跳过空值，数组展开为重复 key', () => {
    const { qs, query } = serializeQuery({ a: 1, b: '', c: undefined, d: ['x', 'y'], e: null })
    expect(qs).toBe('a=1&d=x&d=y')
    expect(query).toEqual({ a: '1', d: ['x', 'y'] })
  })
})

describe('request', () => {
  it('返回的内容原样给出，每个请求都带防冒用的请求头和查询参数', async () => {
    const spy = vi.fn<Transport>(async () => json(200, { id: 1 }))
    setTransport(spy)
    expect(await http.get('/hosts', { page: 2 })).toEqual({ id: 1 })
    const req = spy.mock.calls[0]![0]
    expect(req.url).toBe('/api/hosts?page=2')
    expect(req.path).toBe('/hosts')
    expect(req.headers['X-Hiops']).toBe('1')
  })

  it('平台说的错误原样带出来：原因、是哪一项、程序要认的代码', async () => {
    setTransport(async () => json(400, { error: '端口不对', field: 'params.PORT', code: 'bad' }))
    await expect(request('POST', '/installs')).rejects.toMatchObject({
      name: 'ApiError',
      status: 400,
      message: '端口不对',
      field: 'params.PORT',
      code: 'bad',
    })
  })

  it('HTTP 错误没有提示时使用默认文字', async () => {
    setTransport(async () => json(503, null))
    const e = (await request('GET', '/x').catch((err) => err)) as ApiError
    expect(e).toBeInstanceOf(ApiError)
    expect(e.status).toBe(503)
    expect(e.message).toBe('服务暂时不可用')
  })

  it('上一次登录时发的请求晚到的 401 不会踢掉新登录', async () => {
    const onUnauthorized = vi.fn()
    let epoch = 1
    configureHttp({ onUnauthorized, getEpoch: () => epoch })
    setTransport(async () => {
      epoch = 2 // 请求发出后用户重新登录了
      return json(401, { error: '请先登录' })
    })
    await expect(request('GET', '/x')).rejects.toMatchObject({ status: 401 })
    expect(onUnauthorized).not.toHaveBeenCalled()
  })

  it('401 当作登录过期；不用登录的接口不算', async () => {
    const onUnauthorized = vi.fn()
    configureHttp({ onUnauthorized })
    setTransport(async () => json(401, { error: '密码不对' }))
    await expect(request('POST', '/login', { anonymous: true })).rejects.toMatchObject({
      message: '密码不对',
    })
    expect(onUnauthorized).not.toHaveBeenCalled()
    await expect(request('GET', '/x')).rejects.toMatchObject({ status: 401 })
    expect(onUnauthorized).toHaveBeenCalledOnce()
  })

  it('网络异常转换成友好的错误', async () => {
    setTransport(async () => {
      throw new TypeError('Failed to fetch')
    })
    await expect(request('GET', '/x')).rejects.toMatchObject({
      status: 0,
      message: '连不上平台，检查网络后重试',
    })
  })

  it('超时', async () => {
    setTransport(
      (req) =>
        new Promise((_, reject) =>
          req.signal.addEventListener('abort', () =>
            reject(new DOMException('aborted', 'AbortError')),
          ),
        ),
    )
    await expect(request('GET', '/slow', { timeout: 20 })).rejects.toMatchObject({ status: 408 })
  })
})

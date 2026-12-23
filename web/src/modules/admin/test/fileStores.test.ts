import { afterEach, expect, it, vi } from 'vitest'
import { api } from '@/lib/request/client'
import { ApiError } from '@/lib/request/errors'
import { fileStores, problem, type Store } from '../fileStores/api'
import { buildStore, validEndpoint } from '../fileStores/StoreEditor'
import L from '../fileStores/messages.json'

const signal = new AbortController().signal
const config = {
  endpoint: 'https://files.invalid',
  bucket: 'inbox',
  region: 'ea-1',
  signatureVersion: 'v4' as const,
}
const store: Store = {
  id: 'store/#1',
  name: 'archive',
  envId: 'lab',
  revision: 3,
  hasCredentials: true,
  config,
}
const fields = { envId: 'lab', name: ' archive ', ...config }
const secret = 'hidden-value'
const credentials = { accessKey: 'access', secretKey: secret }
const binding = { function: 'file_collect', storeId: store.id, revision: 1, stores: [store] }
const path = '/system/integrations/object-stores'
const single = path + '/store%2F%231'

afterEach(() => {
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

it.each(['https://lab.invalid', 'http://127.0.0.1:9000', 'https://lab.invalid/sub'])(
  '接受正常端点 %s',
  (endpoint) => {
    expect(validEndpoint(endpoint)).toBe(true)
  },
)

it.each([
  '',
  'ftp://lab.invalid',
  'https://user:secret@lab.invalid',
  'https://lab.invalid?token=x',
  'https://lab.invalid#abc',
  'http://',
  'https://bad host',
  '//no-scheme',
])('拒绝无效或带凭据的端点 %s', (endpoint) => {
  expect(validEndpoint(endpoint)).toBe(false)
})

it('首次登记必须成对提供凭据，固定 v4，不携带多余字段', async () => {
  expect(() => buildStore(fields)).toThrow(L.credentialError)
  expect(() => buildStore({ ...fields, accessKey: 'only' })).toThrow(L.credentialError)
  expect(() => buildStore({ ...fields, ...credentials, secretKey: '字'.repeat(171) })).toThrow(
    L.credentialError,
  )
  const post = vi.spyOn(api, 'post').mockResolvedValue({ ...store, revision: 1 })
  const body = buildStore({ ...fields, ...credentials })
  await fileStores.save(undefined, body, 'one', signal)
  expect(post).toHaveBeenCalledWith(
    path,
    { envId: 'lab', name: 'archive', config, credentials },
    { idempotencyKey: 'one', signal },
  )
})

it('编辑锁住原环境与修订，未换端点可省略凭据，换端点必须重填', async () => {
  const body = buildStore({ ...fields, envId: 'wrong', accessKey: ' ', secretKey: '' }, store)
  expect(body).toEqual({ name: store.name, envId: 'lab', config })
  const put = vi.spyOn(api, 'put').mockResolvedValue({ ...store, revision: 4 })
  await fileStores.save(store, body, 'edit', signal)
  expect(put).toHaveBeenCalledWith(
    single,
    { ...body, revision: 3 },
    { idempotencyKey: 'edit', signal },
  )
  expect(() => buildStore({ ...fields, endpoint: fields.endpoint + '/' }, store)).toThrow(
    L.credentialError,
  )
  expect(() => buildStore({ ...fields, secretKey: 'only' }, store)).toThrow(L.credentialError)
  expect(() => buildStore(fields, { ...store, hasCredentials: false })).toThrow(L.credentialError)
  expect(
    buildStore({ ...fields, endpoint: 'https://new.invalid', ...credentials }, store).credentials,
  ).toEqual(credentials)
  await expect(
    fileStores.save(store, { ...body, envId: 'wrong' }, 'edit', signal),
  ).rejects.toThrow()
  expect(put).toHaveBeenCalledOnce()
})

it('测试和删除只发原修订，DELETE 的 JSON 正文与幂等键经过公共请求层', async () => {
  const requests: RequestInit[] = []
  vi.stubGlobal('fetch', async (url: string, options: RequestInit) => {
    requests.push(options)
    return Response.json(url.endsWith('/test') ? { revision: 3, passed: false } : { id: store.id })
  })
  expect(await fileStores.test(store, signal)).toBe(false)
  await fileStores.remove(store, 'delete-id', signal)
  expect(
    requests.map((r) => [r.method, r.body, new Headers(r.headers).get('Idempotency-Key')]),
  ).toEqual([
    ['POST', '{"revision":3}', null],
    ['DELETE', '{"revision":3}', 'delete-id'],
  ])
})

it('平台只缓存可读配置，环境选用回执按白名单投影，路径编码', async () => {
  const row = { ...store, credentials, config: { ...config, secretKey: secret } }
  const get = vi
    .spyOn(api, 'get')
    .mockResolvedValueOnce({ items: [row] })
    .mockResolvedValueOnce({ ...binding, stores: [{ ...row, envId: 'lab/1' }], config })
  expect(await fileStores.list(signal)).toEqual([store])
  expect(await fileStores.binding('lab/1', signal)).toEqual({
    ...binding,
    stores: [{ id: store.id, name: store.name, revision: 3 }],
  })
  expect(get).toHaveBeenLastCalledWith(
    '/environments/lab%2F1/integrations/storage-bindings/file_collect',
    { signal },
  )
})

it.each([
  { ...binding, function: 'other' },
  { ...binding, revision: -1 },
  { ...binding, stores: [store, store] },
  { ...binding, revision: 0 },
  { ...binding, storeId: 'gone' },
  { ...binding, stores: [{ ...store, envId: 'alien' }] },
  { ...binding, stores: [{ ...store, revision: 0 }] },
])('环境或修订无效的读取不可当作空绑定 %#', async (value) => {
  vi.spyOn(api, 'get').mockResolvedValue(value)
  await expect(fileStores.binding('lab', signal)).rejects.toThrow(L.readError)
})

it('不采信错位的保存、删除、测试或选用回执', async () => {
  vi.spyOn(api, 'post')
    .mockResolvedValueOnce({ revision: 2, passed: true })
    .mockResolvedValueOnce({ revision: 3, passed: 'false' })
  await expect(fileStores.test(store, signal)).rejects.toThrow()
  await expect(fileStores.test(store, signal)).rejects.toThrow()
  vi.spyOn(api, 'delete').mockResolvedValue({ id: 'other' })
  await expect(fileStores.remove(store, 'k', signal)).rejects.toThrow()
  vi.spyOn(api, 'put')
    .mockResolvedValueOnce(store)
    .mockResolvedValueOnce(binding)
    .mockResolvedValueOnce(binding)
  await expect(fileStores.save(store, buildStore(fields, store), 'k', signal)).rejects.toThrow()
  await expect(
    fileStores.bind('lab', { revision: 0, storeId: store.id, storeRevision: 2 }, 'k', signal),
  ).rejects.toThrow()
  await expect(
    fileStores.bind('lab', { revision: 1, storeId: store.id, storeRevision: 3 }, 'k', signal),
  ).rejects.toThrow()
})

it.each([
  [403, L.denied],
  [404, L.missing],
  [409, L.conflict],
  [422, L.invalid],
  [500, L.unknown],
] as const)('错误状态 %i 不含服务端原文', async (status, text) => {
  const error = new ApiError(
    status,
    secret,
    'internal',
    { endpoint: config.endpoint },
    { credentials },
  )
  expect(problem(error, L.unknown)).toBe(text)
  vi.spyOn(api, 'get').mockRejectedValue(error)
  const result = await fileStores.binding('lab', signal).catch((e) => e)
  expect(result.status).toBe(status)
  expect(JSON.stringify(result)).not.toContain(secret)
  expect(JSON.stringify(result)).not.toContain(config.endpoint)
})

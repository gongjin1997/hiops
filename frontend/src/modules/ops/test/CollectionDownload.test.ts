import { createHash, webcrypto } from 'node:crypto'
import { Blob as NodeBlob } from 'node:buffer'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { collectedFileResponse } from '@/lib/request/collectedFile'
import {
  capability,
  inlineDigestLimit,
  VerificationError,
  verifyCollection,
} from '../collectionDownload'
import { digestBlob, sliceSize } from '@/lib/transfer/digest'
import T from '../i18n/zh-CN/collect.json'

const largeBytes = 10 * 1024 ** 3 + 2
const digest = createHash('sha256').update('abc').digest('hex')
const path = '/api/v1/environments/lab/ops/file-collect/r/targets/t/download'
const receipt = (size: number) => ({
  sha256: digest,
  expiresAt: new Date(Date.now() + 120_000).toISOString(),
  size,
})
const verify = (size: number, signal = new AbortController().signal, progress = vi.fn()) =>
  verifyCollection('lab', 'r', 't', receipt(size), signal, progress)
const response = (size: number, body = 'abc', status = 200) =>
  new Response(body, {
    status,
    headers: {
      'Content-Type': 'application/octet-stream',
      'Content-Length': String(size),
      ETag: '"' + digest + '"',
    },
  })

class MockWorker {
  static current?: MockWorker
  constructor() {
    MockWorker.current = this
  }
  postMessage = vi.fn()
  terminate = vi.fn()
  onmessage?: (event: { data: unknown }) => void
  send(data: unknown) {
    this.onmessage?.({ data })
  }
}

beforeEach(() => {
  MockWorker.current = undefined
  vi.stubGlobal('Worker', MockWorker)
  vi.stubGlobal('crypto', webcrypto)
  vi.stubGlobal('Blob', NodeBlob)
})
afterEach(() => {
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

it.each([
  0,
  1,
  3,
  55,
  56,
  63,
  64,
  65,
  119,
  120,
  127,
  128,
  129,
  1_000_000,
  sliceSize - 1,
  sliceSize,
  sliceSize + 1,
  inlineDigestLimit + 57,
])('SHA-256 与 Node 独立实现一致，覆盖填充和分片边界 %i 字节', async (size) => {
  const contents = Buffer.alloc(size, 'a')
  const value = await digestBlob(new NodeBlob([contents]) as Blob, () => {})
  expect(value).toBe(createHash('sha256').update(contents).digest('hex'))
  if (size === 1_000_000)
    expect(value).toBe('cdc76e5c9914fb9281a1c7e284d73e67f1809a48a497200e046d39ccc7112cd0')
})

it('分块核验只复用 1 MiB 缓冲，非对齐短读拼成整块后处理，原文件不转数组', async () => {
  const data = Buffer.alloc(sliceSize * 3 + 61)
  for (let i = 0; i < data.length; i++) data[i] = i * 23 + (i >> 5)
  let offset = 0
  const original: ArrayBuffer[] = []
  const read = async (view: Uint8Array<ArrayBuffer>) => {
    original.push(view.buffer)
    const length = Math.min(9743, view.byteLength, data.length - offset)
    view.set(data.subarray(offset, offset + length))
    offset += length
    return { done: false, value: view.subarray(0, length) }
  }
  const cancel = vi.fn(),
    releaseLock = vi.fn(),
    arrayBuffer = vi.fn()
  const blob = {
    size: data.length,
    arrayBuffer,
    stream: () => ({ getReader: () => ({ read, cancel, releaseLock }) }),
  }
  const updates: number[] = []
  const result = await digestBlob(blob as unknown as Blob, (n) => updates.push(n))
  expect(result).toBe(createHash('sha256').update(data).digest('hex'))
  expect(new Set(original).size).toBe(1)
  expect(original[0].byteLength).toBe(1024 ** 2)
  expect(updates).toEqual([sliceSize, 2 * sliceSize, 3 * sliceSize, data.length])
  expect(cancel).toHaveBeenCalledOnce()
  expect(releaseLock).toHaveBeenCalledOnce()
  expect(arrayBuffer).not.toHaveBeenCalled()
})

it('短读提前结束不发布摘要', async () => {
  const broken = {
    size: 50,
    stream: () => ({
      getReader: () => ({
        read: async () => ({ done: true }),
        cancel: vi.fn(),
        releaseLock: vi.fn(),
      }),
    }),
  }
  await expect(digestBlob(broken as unknown as Blob, vi.fn())).rejects.toThrow()
})

it('小文件按回执核对长度、ETag 和摘要再保存', async () => {
  const get = vi.fn(async () => response(3))
  vi.stubGlobal('fetch', get)
  const result = await verify(3)
  expect(result?.size).toBe(3)
  expect(get).toHaveBeenCalledWith(
    path,
    expect.objectContaining({
      method: 'GET',
      credentials: 'same-origin',
      mode: 'same-origin',
      redirect: 'error',
      cache: 'no-store',
      headers: { Accept: 'application/octet-stream' },
    }),
  )
  expect(MockWorker.current).toBeUndefined()
})

it.each(['Content-Length', 'ETag'])('小文件缺少 %s 也拒绝保存', async (key) => {
  const res = response(3)
  res.headers.delete(key)
  vi.stubGlobal('fetch', async () => res)
  await expect(verify(3)).rejects.toThrow(T.badFile)
})

it.each([0, -1, NaN, 0.5, Number.MAX_SAFE_INTEGER + 1])(
  '非法或无法精确表示的大小 %s 不触发请求',
  async (n) => {
    const get = vi.fn()
    vi.stubGlobal('fetch', get)
    await expect(verify(n)).rejects.toThrow(T.badFile)
    expect(get).not.toHaveBeenCalled()
  },
)

it.each([
  'https://external.invalid/object',
  '//external.invalid',
  '/ops/file-collect/r/targets/t/download',
  path + '?signed=1',
  path + '#hash',
  '/environments/../ops/file-collect/r/targets/t/download',
  '/environments/lab/ops/file-collect/%2e%2e/targets/t/download',
  '/environments/lab/ops/file-collect/not-download',
])('拒绝外链和非下载路径 %#', async (link) => {
  const get = vi.fn()
  vi.stubGlobal('fetch', get)
  await expect(collectedFileResponse(link, new AbortController().signal)).rejects.toMatchObject({
    status: 404,
  })
  expect(get).not.toHaveBeenCalled()
})

it.each([
  'Content-Length',
  'ETag',
  'Content-Type',
  'Content-Range',
  'Content-Encoding',
  'missingLength',
  'missingETag',
  'redirected',
  'partial',
])('大文件响应头 %s 不可信或缺失时不读取正文', async (key) => {
  const res = response(largeBytes, 'abc', key === 'partial' ? 206 : 200)
  if (key === 'missingLength') res.headers.delete('Content-Length')
  else if (key === 'missingETag') res.headers.delete('ETag')
  else if (key === 'redirected') Object.defineProperty(res, 'redirected', { value: true })
  else res.headers.set(key, 'wrong')
  const body = vi.spyOn(res, 'blob')
  vi.stubGlobal('fetch', async () => res)
  await expect(verify(largeBytes)).rejects.toThrow(T.badFile)
  expect(body).not.toHaveBeenCalled()
  expect(MockWorker.current).toBeUndefined()
})

it('大文件长度与实际正文不符时即使头部一致也拒绝', async () => {
  vi.stubGlobal('fetch', async () => response(largeBytes))
  await expect(verify(largeBytes)).rejects.toThrow(T.badFile)
  expect(MockWorker.current).toBeUndefined()
})

function virtualFile() {
  const res = response(largeBytes)
  const blob = {
    size: largeBytes,
    type: 'application/octet-stream',
    arrayBuffer: vi.fn(),
  } as unknown as Blob
  vi.spyOn(res, 'blob').mockResolvedValue(blob)
  vi.stubGlobal('fetch', async () => res)
  return blob
}

it('无文件写入接口时，模拟超过 10 GiB 的回执以 Blob 交给 Worker，只有完整摘要匹配才放行', async () => {
  const blob = virtualFile()
  const progress = vi.fn()
  const pending = verify(largeBytes, undefined, progress)
  await vi.waitFor(() => expect(MockWorker.current?.postMessage).toHaveBeenCalledWith(blob))
  const worker = MockWorker.current!
  worker.send({ bytes: largeBytes / 2 })
  expect(progress).toHaveBeenLastCalledWith(50)
  worker.send({ bytes: largeBytes, digest })
  expect(await pending).toBe(blob)
  expect(blob.arrayBuffer).not.toHaveBeenCalled()
  expect(worker.terminate).toHaveBeenCalledOnce()
})

it.each([
  { bytes: largeBytes, digest: 'f'.repeat(64) },
  { bytes: largeBytes - 1, digest },
  { failed: true },
])('摘要、字节数或 Worker 异常不返回文件 %#', async (result) => {
  virtualFile()
  const pending = verify(largeBytes)
  await vi.waitFor(() => expect(MockWorker.current).toBeTruthy())
  MockWorker.current!.send(result)
  await expect(pending).rejects.toBeInstanceOf(VerificationError)
  expect(MockWorker.current?.terminate).toHaveBeenCalledOnce()
})

it('校验中取消会终止 Worker，已经排队的正确回执也不能提交', async () => {
  virtualFile()
  const controller = new AbortController()
  const pending = verify(largeBytes, controller.signal)
  await vi.waitFor(() => expect(MockWorker.current).toBeTruthy())
  controller.abort()
  MockWorker.current!.send({ bytes: largeBytes, digest })
  await expect(pending).rejects.toMatchObject({ name: 'AbortError' })
  expect(MockWorker.current?.terminate).toHaveBeenCalled()
})

it('无 Worker 时保留小文件，不取大文件，拒绝降级为整份数组', async () => {
  vi.stubGlobal('Worker', undefined)
  const get = vi.fn()
  vi.stubGlobal('fetch', get)
  expect(capability(inlineDigestLimit)).toBe('')
  await expect(verify(inlineDigestLimit + 1)).rejects.toThrow(T.unsupported)
  expect(get).not.toHaveBeenCalled()
})

it('无按字节读取时使用分片校验，不安全上下文仍阻断', () => {
  vi.spyOn(Blob.prototype, 'stream').mockImplementation(() => {
    throw new Error('unsupported')
  })
  expect(capability(largeBytes)).toBe('')
  vi.stubGlobal('isSecureContext', false)
  expect(capability(1)).toBe(T.insecure)
})

it('超时、已取消或 Worker 启动失败均不会回退', async () => {
  virtualFile()
  const controller = new AbortController()
  controller.abort()
  await expect(verify(largeBytes, controller.signal)).rejects.toMatchObject({
    name: 'AbortError',
  })
  await expect(
    verifyCollection(
      'lab',
      'r',
      't',
      { ...receipt(largeBytes), expiresAt: '2024-01-01T00:00:00Z' },
      new AbortController().signal,
      vi.fn(),
    ),
  ).rejects.toThrow(T.expired)
  vi.stubGlobal(
    'Worker',
    class {
      constructor() {
        throw new Error('blocked')
      }
    },
  )
  await expect(verify(largeBytes)).rejects.toThrow(T.unsupported)
})
it.each(['save', 'digest', 'cancel', 'changed', 'short', 'excess'] as const)(
  '流式写盘 %s 仅在摘要、长度和当前授权有效时提交，不构造整份 Blob',
  async (mode) => {
    const controller = new AbortController()
    const size = inlineDigestLimit + 61
    const bytes = Buffer.alloc(size, 33)
    const hash = createHash('sha256').update(bytes).digest('hex')
    const expected = mode === 'digest' ? 'e'.repeat(64) : hash
    const actual = mode === 'short' ? size - 1 : mode === 'excess' ? size + 1 : size
    let sent = 0
    const body = new ReadableStream<Uint8Array>({
      pull(channel) {
        if (sent === actual) return channel.close()
        const length = Math.min(actual - sent, 90713)
        sent += length
        channel.enqueue(new Uint8Array(length).fill(33))
      },
    })
    const res = new Response(body, {
      headers: {
        'Content-Type': 'application/octet-stream',
        'Content-Length': String(size),
        ETag: '"' + expected + '"',
      },
    })
    vi.spyOn(res, 'blob')
    vi.stubGlobal('fetch', async () => res)
    const sum = createHash('sha256')
    let current = true
    const dest = {
      write: vi.fn(async (part: Uint8Array) => {
        expect(part.byteLength).toBeLessThanOrEqual(sliceSize)
        sum.update(part)
        if (mode === 'cancel') controller.abort()
        if (mode === 'changed') current = false
      }),
      close: vi.fn(async () => {}),
      abort: vi.fn(async () => {}),
    }
    vi.stubGlobal('showSaveFilePicker', async () => ({ createWritable: async () => dest }))
    vi.stubGlobal('Worker', undefined)
    const pending = verifyCollection(
      'lab',
      'r',
      't',
      { ...receipt(size), sha256: expected },
      controller.signal,
      vi.fn(),
      () => current,
    )
    if (mode === 'save') {
      expect(await pending).toBeUndefined()
      expect(dest.close).toHaveBeenCalledOnce()
      expect(dest.abort).not.toHaveBeenCalled()
      expect(sum.digest('hex')).toBe(hash)
    } else {
      if (mode === 'cancel') await expect(pending).rejects.toMatchObject({ name: 'AbortError' })
      else await expect(pending).rejects.toThrow(mode === 'changed' ? T.unavailableFile : T.badFile)
      expect(dest.close).not.toHaveBeenCalled()
      expect(dest.abort).toHaveBeenCalledOnce()
    }
    expect(res.blob).not.toHaveBeenCalled()
    expect(body.locked).toBe(false)
  },
)
it('取消选择保存位置不会开始网络传输', async () => {
  const get = vi.fn()
  vi.stubGlobal('fetch', get)
  vi.stubGlobal('showSaveFilePicker', async () => {
    throw new DOMException('', 'AbortError')
  })
  await expect(verify(largeBytes)).rejects.toMatchObject({ name: 'AbortError' })
  expect(get).not.toHaveBeenCalled()
})

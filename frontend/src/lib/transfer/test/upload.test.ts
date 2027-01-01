import { createHash } from 'node:crypto'
import { afterEach, expect, it, vi } from 'vitest'
import { uploadFile } from '../upload'
import { readSlice } from '../digest'

const base = '/system/environments/lab/delivery-files'
const sha = (v: string) => createHash('sha256').update(v).digest('hex')
const data = new File(['abcdefg'], 'binary.bin')
const state = (received: number) =>
  Response.json({
    id: 'session',
    ready: received === data.size,
    chunkBytes: 3,
    receivedBytes: String(received),
  })
afterEach(() => vi.unstubAllGlobals())

it('先按文件内容恢复进度。断线前已入库的块无需再传，最后只传余量', async () => {
  const sent: string[] = []
  const starts: unknown[] = []
  vi.stubGlobal('fetch', async (path: string, init: RequestInit) => {
    if (init.method === 'POST') {
      starts.push(JSON.parse(String(init.body)))
      return state(starts.length === 1 ? 3 : 6)
    }
    const block = new TextDecoder().decode(await readSlice(init.body as Blob))
    sent.push(block)
    expect(path).toMatch('/parts/' + (sent.length === 1 ? '3' : '6') + '/' + sha(block))
    if (sent.length === 1) throw new Error('Lost response')
    return state(7)
  })
  const progress = vi.fn()
  const result = await uploadFile(base, data, new AbortController().signal, progress)
  expect(result).toEqual({ uploadId: 'session', sha256: sha('abcdefg') })
  expect(starts).toEqual(Array(2).fill({ sizeBytes: '7', sha256: sha('abcdefg') }))
  expect(sent).toEqual(['def', 'g'])
  expect(progress).toHaveBeenLastCalledWith({ phase: 'upload', percent: 100, bytes: 7 })
})

it('已完成的会话只取回上传编号，空文件也无需额外分块', async () => {
  const fetch = vi.fn(async () =>
    Response.json({ id: 'empty', ready: true, chunkBytes: 4194304, receivedBytes: '0' }),
  )
  vi.stubGlobal('fetch', fetch)
  expect(await uploadFile(base, new File([], 'empty'), new AbortController().signal)).toEqual({
    uploadId: 'empty',
    sha256: sha(''),
  })
  expect(fetch).toHaveBeenCalledOnce()
})

it('中断保留进度，不开始下一片', async () => {
  const ctrl = new AbortController()
  const fetch = vi.fn(async () => {
    ctrl.abort()
    return state(3)
  })
  vi.stubGlobal('fetch', fetch)
  await expect(uploadFile(base, data, ctrl.signal)).rejects.toMatchObject({ name: 'AbortError' })
  expect(fetch).toHaveBeenCalledOnce()
})

it.each([-1, 2, 8])('拒绝错误的偏移量 %s', async (n) => {
  const fetch = vi.fn(async () => state(n))
  vi.stubGlobal('fetch', fetch)
  await expect(uploadFile(base, data, new AbortController().signal)).rejects.toThrow()
  expect(fetch).toHaveBeenCalledOnce()
})

import type { StartUpload, UploadProgress, UploadReference } from '@/api/schema'
import { api, enc } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import { digestBlob, readSlice } from './digest'
import { checkSignal, workerDigest } from './worker'
import t from './messages.json'

export type Progress =
  { phase: 'digest'; percent: number } | { phase: 'upload'; percent: number; bytes: number }
export type Report = (progress: Progress) => void

export function transferFailure(error: unknown, fallback = t.interrupted): string {
  if (isApiError(error)) {
    if (error.status === 507) return t.capacity
    if (error.status === 503) return t.storage
  }
  return fallback
}

const chunkBytes = 4 * 1024 * 1024

export async function hashFile(
  blob: Blob,
  signal: AbortSignal,
  progress: (v: number) => void = () => {},
) {
  checkSignal(signal)
  if (blob.size <= chunkBytes && globalThis.crypto?.subtle) {
    const buf = await readSlice(blob)
    checkSignal(signal)
    if (buf.byteLength !== blob.size) throw new Error(t.changed)
    const sum = await crypto.subtle.digest('SHA-256', buf)
    return Array.from(new Uint8Array(sum), (v) => v.toString(16).padStart(2, '0')).join('')
  }
  if (blob.size > chunkBytes && typeof Worker === 'function')
    return workerDigest(blob, signal, progress)
  return digestBlob(blob, (n) => {
    checkSignal(signal)
    progress(Math.floor((100 * n) / blob.size))
  })
}

export type Uploaded = UploadReference & { sha256: string }

// A retry after closing the page only needs the same file. No local token,
// file or bucket credential is stored in the browser.
export async function uploadFile(
  base: string,
  file: Blob,
  signal: AbortSignal,
  report?: Report,
): Promise<Uploaded> {
  const root = base + '/uploads'
  report?.({ phase: 'digest', percent: 0 })
  const sha256 = await hashFile(file, signal, (percent) => report?.({ phase: 'digest', percent }))
  checkSignal(signal)
  const start = { sizeBytes: String(file.size), sha256 } satisfies StartUpload
  const options = {
    signal,
    get skipAuthRedirect() {
      return signal.aborted
    },
  }
  const begin = () => api.post<UploadProgress>(root, start, options)
  let status = await begin()
  const id = status.id
  let offset = 0
  let retry = true
  for (;;) {
    checkSignal(signal)
    const received = Number(status.receivedBytes)
    if (
      !id ||
      status.id !== id ||
      !Number.isSafeInteger(received) ||
      received < offset ||
      received > file.size ||
      String(received) !== status.receivedBytes ||
      status.ready !== (received === file.size) ||
      !Number.isSafeInteger(status.chunkBytes) ||
      status.chunkBytes <= 0 ||
      status.chunkBytes > chunkBytes ||
      (!status.ready && received % status.chunkBytes !== 0)
    )
      throw new Error(t.invalidProgress)
    report?.({
      phase: 'upload',
      bytes: received,
      percent: status.ready ? 100 : Math.floor((100 * received) / file.size),
    })
    if (status.ready) return { uploadId: id, sha256 }
    offset = received
    const end = Math.min(file.size, received + status.chunkBytes)
    const chunk = file.slice(received, end, 'application/octet-stream')
    if (chunk.size !== end - received) throw new Error(t.changed)
    const digest = chunk.size === file.size ? sha256 : await hashFile(chunk, signal, () => {})
    checkSignal(signal)
    try {
      status = await api.put<UploadProgress>(
        `${root}/${enc(id)}/parts/${received}/${digest}`,
        chunk,
        {
          signal,
          headers: { 'Content-Type': 'application/octet-stream' },
          get skipAuthRedirect() {
            return signal.aborted
          },
        },
      )
      if (Number(status.receivedBytes) < end) throw new Error(t.invalidProgress)
      retry = true
    } catch (error) {
      checkSignal(signal)
      if (isApiError(error) && error.status === 422) {
        // A corrupt local read should not poison a subsequent re-selection.
        await api.delete(root + '/' + enc(id), options).catch(() => undefined)
      }
      if (!retry || !isApiError(error) || ![0, 502, 503, 504].includes(error.status)) throw error
      retry = false
      status = await begin()
    }
  }
}

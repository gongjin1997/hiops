import { collectedFileResponse } from '@/lib/request/collectedFile'
import { collectionPath } from './api'
import { collectionLimit, legacyCollectionLimit, type FileReceipt } from './collection'
import T from './i18n/zh-CN/collect.json'

export class VerificationError extends Error {}
const mime = 'application/octet-stream'

export function capability(size: number) {
  if (!globalThis.crypto?.subtle || globalThis.isSecureContext === false) return T.insecure
  if (
    typeof AbortController !== 'function' ||
    typeof AbortSignal !== 'function' ||
    typeof AbortSignal.prototype.throwIfAborted !== 'function' ||
    typeof Blob !== 'function' ||
    typeof URL.createObjectURL !== 'function' ||
    typeof URL.revokeObjectURL !== 'function' ||
    typeof HTMLAnchorElement !== 'function' ||
    !('download' in HTMLAnchorElement.prototype) ||
    typeof Blob.prototype.arrayBuffer !== 'function'
  )
    return T.unsupportedSave
  if (size > legacyCollectionLimit) {
    if (typeof Worker !== 'function' || typeof Blob.prototype.stream !== 'function')
      return T.unsupported
    try {
      new Blob().stream().getReader({ mode: 'byob' }).releaseLock()
    } catch {
      return T.unsupported
    }
  }
  return ''
}

function largeDigest(blob: Blob, signal: AbortSignal, progress: (value: number) => void) {
  return new Promise<string>((resolve, reject) => {
    signal.throwIfAborted()
    let worker: Worker
    try {
      worker = new Worker(new URL('./collection.worker.ts', import.meta.url), { type: 'module' })
    } catch {
      reject(new VerificationError(T.unsupported))
      return
    }
    function cleanup() {
      worker.onmessage = worker.onerror = worker.onmessageerror = null
      signal.removeEventListener('abort', abort)
      worker.terminate()
    }
    function abort() {
      cleanup()
      reject(signal.reason)
    }
    function fail() {
      cleanup()
      reject(new VerificationError(T.unsupported))
    }
    signal.addEventListener('abort', abort, { once: true })
    worker.onerror = (event) => {
      event.preventDefault()
      fail()
    }
    worker.onmessageerror = fail
    worker.onmessage = ({ data }) => {
      if (
        data?.failed ||
        !Number.isSafeInteger(data?.bytes) ||
        data.bytes < 0 ||
        data.bytes > blob.size
      ) {
        cleanup()
        reject(new VerificationError(T.badFile))
      } else if (data.digest !== undefined) {
        cleanup()
        if (data.bytes === blob.size && typeof data.digest === 'string') resolve(data.digest)
        else reject(new VerificationError(T.badFile))
      } else {
        progress(Math.min(99, Math.floor((100 * data.bytes) / blob.size)))
      }
    }
    try {
      worker.postMessage(blob)
    } catch {
      fail()
    }
  })
}

export async function verifyCollection(
  env: string,
  run: string,
  target: string,
  receipt: FileReceipt,
  signal: AbortSignal,
  progress: (value: number) => void,
): Promise<Blob> {
  const { size, sha256, expiresAt } = receipt
  const until = Date.parse(expiresAt)
  const check = () => {
    signal.throwIfAborted()
    if (!Number.isFinite(until) || Date.now() >= until) throw new VerificationError(T.expired)
  }
  check()
  if (
    !Number.isSafeInteger(size) ||
    size <= 0 ||
    size > collectionLimit ||
    !/^[a-f0-9]{64}$/.test(sha256)
  ) {
    throw new VerificationError(T.badFile)
  }
  const unsupported = capability(size)
  if (unsupported) throw new VerificationError(unsupported)
  const large = size > legacyCollectionLimit
  const response = await collectedFileResponse(collectionPath(env, run, target), signal)
  const length = response.headers.get('Content-Length')
  const etag = response.headers.get('ETag')
  if (
    response.status !== 200 ||
    response.redirected ||
    (response.headers.get('Content-Encoding') ?? 'identity') !== 'identity' ||
    response.headers.get('Content-Type') !== mime ||
    response.headers.has('Content-Range') ||
    (length !== null && length !== String(size)) ||
    (etag !== null && etag !== '"' + sha256 + '"') ||
    (large && (!length || !etag))
  ) {
    await response.body?.cancel().catch(() => {})
    throw new VerificationError(T.badFile)
  }
  check()
  // Retain the browser's immutable native Blob. Only the bounded legacy branch may use WebCrypto on the whole file.
  const blob = await response.blob()
  check()
  if (blob.type !== mime || blob.size !== size) throw new VerificationError(T.badFile)
  progress(0)
  let digest: string
  if (large) {
    digest = await largeDigest(blob, signal, progress)
  } else {
    const data = await blob.arrayBuffer()
    check()
    const raw = await crypto.subtle.digest('SHA-256', data)
    digest = Array.from(new Uint8Array(raw), (n) => n.toString(16).padStart(2, '0')).join('')
  }
  check()
  if (digest !== sha256) throw new VerificationError(T.badFile)
  return blob
}

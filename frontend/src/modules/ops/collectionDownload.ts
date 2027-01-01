import { DigestError, workerDigest } from '@/lib/transfer/worker'
import { collectedFileResponse } from '@/lib/request/collectedFile'
import { collectionPath } from './api'
import { collectionLimit, type FileReceipt } from './collection'
import T from './i18n/zh-CN/collect.json'

export class VerificationError extends Error {}
const mime = 'application/octet-stream'

// Bound the contiguous buffer used by WebCrypto. Larger files are hashed in a worker.
export const inlineDigestLimit = 8 * 1024 * 1024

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
  if (size > inlineDigestLimit) {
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

export async function verifyCollection(
  env: string,
  run: string,
  target: string,
  receipt: Pick<FileReceipt, 'size' | 'sha256' | 'expiresAt'>,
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
  const large = size > inlineDigestLimit
  const response = await collectedFileResponse(collectionPath(env, run, target), signal)
  const length = response.headers.get('Content-Length')
  const etag = response.headers.get('ETag')
  if (
    response.status !== 200 ||
    response.redirected ||
    (response.headers.get('Content-Encoding') ?? 'identity') !== 'identity' ||
    response.headers.get('Content-Type') !== mime ||
    response.headers.has('Content-Range') ||
    length !== String(size) ||
    etag !== '"' + sha256 + '"'
  ) {
    await response.body?.cancel().catch(() => {})
    throw new VerificationError(T.badFile)
  }
  check()
  const blob = await response.blob()
  check()
  if (blob.type !== mime || blob.size !== size) throw new VerificationError(T.badFile)
  progress(0)
  let digest: string
  if (large) {
    try {
      digest = await workerDigest(blob, signal, progress)
    } catch (error) {
      if (error instanceof DigestError)
        throw new VerificationError(error.invalid ? T.badFile : T.unsupported)
      throw error
    }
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
